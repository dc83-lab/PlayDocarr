#!/usr/bin/env bash
# Runs the filesystem acceptance suite (internal/swap, build tag `acceptance`)
# the way .github/workflows/acceptance.yml does, but on this machine: inside a
# privileged Linux container, on loop-mounted ext4, xfs and btrfs images, a
# mergerfs pool over two ext4 images (the negative control: the pool itself
# cannot replace), and a mergerfs pool over two xfs images whose films are
# replaced on the disk that holds them (mergerfs-member, with the fix queue's
# own test on the same pool).
#
#   scripts/acceptance-local.sh                # every leg
#   scripts/acceptance-local.sh ext4 mergerfs  # some legs
#
# A leg the container's kernel cannot mount is reported as unavailable, not
# as passed; the script fails if a leg that ran failed or if no leg ran.
# The test binaries are cross-compiled here and piped into the container (no
# bind mount), as in scripts/test-linux.sh. The mkfs tools and mergerfs come
# from a small local image built on first use (cached by Docker afterwards).
# The base defaults to ubuntu:24.04, the CI runner's release, so mergerfs is
# the same version CI tests; PLAYDOCARR_ACCEPT_IMAGE=debian:trixie-slim tries another.
# PLAYDOCARR_MERGERFS_DEB=/path/to/mergerfs_….deb installs that upstream package over
# the distribution's for both mergerfs legs; it must be built for the base image's
# release and this machine's architecture. The script fetches nothing itself:
# check the file's SHA-256 against the upstream release first.
set -euo pipefail
cd "$(dirname "$0")/.."
legs=${*:-ext4 xfs btrfs mergerfs mergerfs-member mergerfs-member-mfs}
arch=$(docker info --format '{{.Architecture}}' | sed 's/aarch64/arm64/; s/x86_64/amd64/')
out=$(mktemp -d); trap 'rm -rf "$out"' EXIT
for pkg in swap fixqueue; do
  GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go test -c -tags acceptance -o "$out/$pkg.test" "./internal/$pkg"
done
if [ -n "${PLAYDOCARR_MERGERFS_DEB:-}" ]; then cp "$PLAYDOCARR_MERGERFS_DEB" "$out/mergerfs.deb"; fi

base=${PLAYDOCARR_ACCEPT_IMAGE:-ubuntu:24.04}
image=dpd-acceptance:$(printf '%s' "$base" | tr -c 'a-zA-Z0-9.' '-')
docker build -q -t "$image" - >/dev/null <<EOF
FROM $base
RUN for i in 1 2 3 4; do apt-get update -qq && \
      apt-get install -y -qq --no-install-recommends e2fsprogs xfsprogs btrfs-progs mergerfs fuse3 && break; \
      sleep 5; done; rm -rf /var/lib/apt/lists/*; command -v mkfs.xfs mkfs.btrfs mergerfs
EOF

cat > "$out/run.sh" <<'EOF'
set -u
work=/tmp/work; mkdir -p "$work"
ran=0; bad=0
if [ -f /t/mergerfs.deb ]; then
  dpkg -i /t/mergerfs.deb > "$work/deb.log" 2>&1 || { echo "the given mergerfs package does not install here:"; cat "$work/deb.log"; exit 1; }
fi
img() { # img NAME FS: make and loop-mount an image at /mnt/NAME
  truncate -s 512M "$work/$1.img" && mkdir -p "/mnt/$1" || return 1
  case $2 in
    ext4) mkfs.ext4 -q -F "$work/$1.img" ;;
    xfs) mkfs.xfs -q -f "$work/$1.img" ;;
    btrfs) mkfs.btrfs -q -f "$work/$1.img" ;;
  esac >/dev/null 2>&1 && mount -o loop "$work/$1.img" "/mnt/$1" 2>/dev/null
}
suite() { # suite LEG DIR EXPECT [BINARY TEST]
  mkdir -p "$2"; ran=$((ran+1))
  PLAYDOCARR_ACCEPT_DIR="$2" PLAYDOCARR_ACCEPT_EXPECT="$3" PLAYDOCARR_ACCEPT_PROBE_OUT="$work/$1.probe" \
    "/t/${4:-swap}.test" -test.run "^${5:-TestAcceptance}\$" -test.v -test.count=1 > "$work/$1.log" 2>&1
  rc=$?
  p=$(grep -c -- '--- PASS' "$work/$1.log"); s=$(grep -c -- '--- SKIP' "$work/$1.log"); f=$(grep -c -- '--- FAIL' "$work/$1.log")
  if [ $rc -eq 0 ]; then st=ok; else st=FAIL; bad=$((bad+1)); fi
  echo "$1 ($3): $st  pass=$p skip=$s fail=$f"
  echo "  probe: $(cat "$work/$1.probe" 2>/dev/null || echo none)"
  grep -E 'NEGATIVE CONTROL INVERTED|LINK LOSES IDENTITY|HELD READER NOT STALE|reads of the pool under load' "$work/$1.log" | sed 's/^ */  /' | head -3
  [ $rc -eq 0 ] || grep -E -e '--- FAIL' -e '_test.go:[0-9]+' -e '^ *(got|want): ' -e '^panic' "$work/$1.log" | head -60
}
pool_version() { echo "  mergerfs $(dpkg-query -W -f="\${Version}" mergerfs 2>/dev/null)"; }
for leg in "$@"; do
  case $leg in
    ext4|xfs|btrfs)
      if img "$leg" "$leg"; then suite "$leg" "/mnt/$leg/accept" work; umount "/mnt/$leg"
      else echo "$leg: unavailable (this kernel or container cannot make or mount it)"; fi ;;
    mergerfs)
      if img b1 ext4 && img b2 ext4 && mkdir -p /mnt/pool &&
         mergerfs -o allow_other,category.create=mfs,minfreespace=1M /mnt/b1:/mnt/b2 /mnt/pool 2>/dev/null; then
        pool_version
        suite mergerfs /mnt/pool/accept refuse; umount /mnt/pool
      else echo "mergerfs: unavailable (no mergerfs or FUSE here)"; fi
      umount /mnt/b1 /mnt/b2 2>/dev/null ;;
    mergerfs-member|mergerfs-member-mfs)
      # /mnt/wrong has a branch that is a plain folder of the container, not a
      # disk: what a forgotten -v mount looks like.
      opts=allow_other,cache.files=off,category.create=epmfs,minfreespace=1M
      # As many home pools run: pages cached, a new file goes to the emptiest disk.
      [ "$leg" = mergerfs-member ] || opts=allow_other,default_permissions,cache.files=partial,cache.attr=1,cache.entry=1,inodecalc=hybrid-hash,category.create=mfs,minfreespace=1M
      if img m1 xfs && img m2 xfs && mkdir -p /mnt/mpool /mnt/wrong /srv/not-a-disk /mnt/m1/films /mnt/m2/films &&
         mergerfs -o "$opts" /mnt/m1:/mnt/m2 /mnt/mpool 2>/dev/null &&
         mergerfs -o "$opts" /mnt/m1:/srv/not-a-disk /mnt/wrong 2>/dev/null; then
        pool_version
        export PLAYDOCARR_ACCEPT_POOL=/mnt/mpool/films PLAYDOCARR_ACCEPT_MEMBERS=/mnt/m1/films:/mnt/m2/films PLAYDOCARR_ACCEPT_WRONG_POOL=/mnt/wrong
        suite "$leg" "$PLAYDOCARR_ACCEPT_POOL" member
        suite "$leg-queue" "$PLAYDOCARR_ACCEPT_POOL" member fixqueue TestAcceptanceMember
      else echo "$leg: unavailable (no mergerfs, FUSE or xfs here)"; fi
      umount /mnt/wrong /mnt/mpool 2>/dev/null; umount /mnt/m1 /mnt/m2 2>/dev/null ;;
    *) echo "unknown leg $leg"; bad=$((bad+1)) ;;
  esac
done
echo "legs run: $ran, failed: $bad"
[ $ran -gt 0 ] && [ $bad -eq 0 ]
EOF

COPYFILE_DISABLE=1 tar -C "$out" -cf - . | docker run --rm -i --privileged "$image" \
  bash -c 'mkdir /t && tar -C /t -xf - 2>/dev/null && bash /t/run.sh "$@"' _ $legs
