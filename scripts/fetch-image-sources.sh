#!/usr/bin/env bash
# Downloads the source of every third-party program the container image ships, at the versions the
# Dockerfile pins, into one folder that can be published next to a release (the GPL source offer;
# docs/image-sources.md says what each part is and what is still to verify).
#
#   scripts/fetch-image-sources.sh DEST [IMAGE]
#
# DEST must not exist yet or be empty. IMAGE is a locally built image of this repository
# (docker build -t playdocarr .); its Debian packages are listed from it. Without docker
# the FFmpeg configure line and the Debian sources are skipped, and the script says so.
# Needs curl and python3; cargo, or docker with the rust image, for the vendored Rust crates. Writes only
# inside DEST.
set -euo pipefail

if [ $# -lt 1 ] || [ $# -gt 2 ]; then
  echo "usage: $0 DEST [IMAGE]" >&2
  exit 2
fi
dest=$1
image=${2:-}
root=$(cd "$(dirname "$0")/.." && pwd)
dockerfile=$root/Dockerfile

if [ -e "$dest" ] && [ -n "$(ls -A "$dest" 2>/dev/null)" ]; then
  echo "fetch: $dest is not empty" >&2
  exit 1
fi
mkdir -p "$dest"
dest=$(cd "$dest" && pwd)

have() { command -v "$1" >/dev/null 2>&1; }
for t in curl python3; do have "$t" || { echo "fetch: $t is needed" >&2; exit 1; }; done
if have sha256sum; then sha256() { sha256sum "$1" | cut -d' ' -f1; }
else sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }; fi

# get URL FILE [SHA256] — download once, check the checksum when one is known.
get() {
  local url=$1 out=$2 sum=${3:-}
  mkdir -p "$(dirname "$out")"
  echo "fetch: $url"
  curl -fsSL --retry 3 -o "$out" "$url"
  if [ -n "$sum" ] && [ "$(sha256 "$out")" != "$sum" ]; then
    echo "fetch: checksum mismatch for $url" >&2
    exit 1
  fi
}

# arg NAME — the default value of `ARG NAME=…` in the Dockerfile.
arg() { sed -n "s/^ARG $1=//p" "$dockerfile" | head -n1; }

dovi=$(arg DOVI_TOOL_VERSION)
hdr=$(arg HDR10PLUS_TOOL_VERSION)
mkv=$(arg MKVTOOLNIX_VERSION)
ffver=$(arg FFMPEG_VERSION)
ffsum=$(arg FFMPEG_SHA256)
for v in dovi hdr mkv ffver ffsum; do
  [ -n "${!v}" ] || { echo "fetch: could not read the $v pin from the Dockerfile" >&2; exit 1; }
done
mkvup=${mkv%%-*}
skipped=()

# --- FFmpeg ----------------------------------------------------------------------------------
# The image builds FFmpeg itself from this tarball (Dockerfile stage "ffmpeg"); the libraries it
# links are Debian packages of the image, fetched with the other Debian sources below.
ff=$dest/ffmpeg
get "https://ffmpeg.org/releases/ffmpeg-$ffver.tar.xz" "$ff/ffmpeg-$ffver.tar.xz" "$ffsum"
get "https://ffmpeg.org/releases/ffmpeg-$ffver.tar.xz.asc" "$ff/ffmpeg-$ffver.tar.xz.asc"
sed -n '/^FROM .* AS ffmpeg$/,/^FROM /p' "$dockerfile" | sed '$d' > "$ff/build-stage.Dockerfile"
if [ -n "$image" ] && have docker; then
  docker run --rm --entrypoint cat "$image" /usr/share/doc/playdocarr/ffmpeg-buildconf.txt \
    > "$ff/configure-line.txt" || skipped+=("FFmpeg configure line (could not read it from $image)")
else
  skipped+=("FFmpeg configure line (needs docker and an IMAGE argument)")
fi

# --- MKVToolNix ------------------------------------------------------------------------------
mk=$dest/mkvtoolnix
get "https://mkvtoolnix.download/sources/mkvtoolnix-$mkvup.tar.xz" "$mk/mkvtoolnix-$mkvup.tar.xz"
pool=https://mkvtoolnix.download/debian/pool/trixie/main/m/mkvtoolnix
dsc=mkvtoolnix_$mkv.dsc
if curl -fsSL --retry 3 -o "$mk/$dsc" "$pool/$dsc"; then
  # The files a .dsc lists under Checksums-Sha256: " <sha256> <size> <name>".
  python3 - "$mk/$dsc" > "$mk/dsc-files.tsv" <<'PY'
import sys
inside = False
for line in open(sys.argv[1], encoding="utf-8"):
    if line.startswith("Checksums-Sha256:"):
        inside = True
        continue
    if inside:
        if not line.startswith(" "):
            break
        parts = line.split()
        if len(parts) == 3:
            print(f"{parts[2]}\t{parts[0]}")
PY
  while IFS=$'\t' read -r name sum; do
    get "$pool/$name" "$mk/debian-source/$name" "$sum"
  done < "$mk/dsc-files.tsv"
else
  rm -f "$mk/$dsc"
  skipped+=("MKVToolNix Debian source package ($pool/$dsc not found; see docs/image-sources.md)")
fi

rust_image=rust:1-slim-trixie
# --- dovi_tool and hdr10plus_tool --------------------------------------------------------------
for tool in "dovi_tool $dovi" "hdr10plus_tool $hdr"; do
  set -- $tool
  name=$1 ver=$2
  get "https://github.com/quietvoid/$name/archive/refs/tags/$ver.tar.gz" "$dest/$name/$name-$ver.tar.gz"
  if have cargo; then
    src=$dest/$name/src
    mkdir -p "$src"
    tar -xzf "$dest/$name/$name-$ver.tar.gz" -C "$src" --strip-components=1
    (cd "$src" && cargo vendor --locked "$dest/$name/vendor" > /dev/null)
    rm -rf "$src"
  elif have docker; then
    # No cargo here: the same `cargo vendor` in the official Rust image, the tag's source piped in and the
    # vendored crates piped out (no bind mount, so it works with any Docker file-sharing setup).
    mkdir -p "$dest/$name/vendor"
    docker run --rm -i --entrypoint sh "$rust_image" -c \
      'mkdir /src && tar -xzf - -C /src --strip-components=1 && cd /src && cargo vendor --locked /vendor >/dev/null && tar -C /vendor -cf - .' \
      < "$dest/$name/$name-$ver.tar.gz" | tar -xf - -C "$dest/$name/vendor"
  else
    skipped+=("$name vendored crates (no cargo, no docker)")
  fi
done

# --- Debian packages of the built image -----------------------------------------------------------
if [ -n "$image" ] && have docker; then
  deb=$dest/debian
  mkdir -p "$deb"
  docker run --rm --entrypoint dpkg-query "$image" -W -f '${source:Package} ${source:Version}\n' |
    sort -u > "$deb/source-packages.txt"
  # snapshot.debian.org: /mr/package/<src>/<ver>/srcfiles?fileinfo=1 lists each file's hash and
  # name; /file/<hash> serves it. One "name<TAB>hash" line per file.
  while read -r src ver; do
    # MKVToolNix's own package is not a Debian upload; its source is fetched above.
    [ "$src" = mkvtoolnix ] && continue
    python3 - "$src" "$ver" > "$deb/.files.tsv" <<'PY'
import json, sys, urllib.parse, urllib.request
src, ver = sys.argv[1], sys.argv[2]
url = "https://snapshot.debian.org/mr/package/%s/%s/srcfiles?fileinfo=1" % (
    urllib.parse.quote(src, safe=""), urllib.parse.quote(ver, safe=""))
with urllib.request.urlopen(url, timeout=60) as r:
    data = json.load(r)
for entry in data.get("result", []):
    h = entry["hash"]
    infos = data.get("fileinfo", {}).get(h, [])
    if infos:
        print(f"{infos[0]['name']}\t{h}")
PY
    while IFS=$'\t' read -r name hash; do
      get "https://snapshot.debian.org/file/$hash" "$deb/$src/$name"
    done < "$deb/.files.tsv"
  done < "$deb/source-packages.txt"
  rm -f "$deb/.files.tsv"
else
  skipped+=("Debian source packages (needs docker and an IMAGE argument)")
fi

echo "fetch: done, sources in $dest"
if [ ${#skipped[@]} -gt 0 ]; then
  echo "fetch: skipped — not a complete source offer until these are fetched:"
  printf '  - %s\n' "${skipped[@]}"
  exit 3
fi
