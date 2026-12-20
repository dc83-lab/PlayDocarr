# Sources of the programs in the image

The container image ships five third-party programs as separate executables, on a Debian base.
FFmpeg (LGPL, built in the image) and MKVToolNix (GPL) require whoever distributes the image to also
offer their complete corresponding source. This page lists, for each program, the version the
`Dockerfile` pins, its licence and where the source for exactly that version lives.
`scripts/fetch-image-sources.sh DEST [IMAGE]` downloads all of it into one folder, ready to publish
next to a release. Licence texts and notices: [THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md).

Everything below comes from the `Dockerfile` and `THIRD_PARTY_NOTICES.md` in this repository.
The fetch script was run on 2026-12-16 (below); a release that publishes the image runs it again for
that image.

| Program | Pinned in the Dockerfile | Licence | Source for that version |
|---|---|---|---|
| FFmpeg (ffmpeg, ffprobe) | Built in the `Dockerfile` (stage `ffmpeg`) from `ffmpeg-9.1.tar.xz`, `FFMPEG_SHA256` pinned, release signature by key `FCF986EA15E6E293A5644F10B4322F04D67658D8` | LGPL-2.1-or-later (no `--enable-gpl`, `--enable-version3` or `--enable-nonfree`) | https://ffmpeg.org/releases/ffmpeg-9.1.tar.xz and its `.asc`. The build stage of the `Dockerfile` is the build script; the exact configure line is in the image at `/usr/share/doc/playdocarr/ffmpeg-buildconf.txt`. The libraries it links (zlib, bzip2, dav1d) are Debian packages of the image: see the Debian row. |
| MKVToolNix (mkvmerge, mkvpropedit) | Debian package `mkvtoolnix_103.0-0~debian13bunkus01_<arch>.deb` from https://mkvtoolnix.download/debian/pool/trixie/main/m/mkvtoolnix/, SHA-256 per architecture | GPL-2.0-only; builds in libEBML and libMatroska (LGPL-2.1-or-later) | Upstream: https://mkvtoolnix.download/sources/mkvtoolnix-103.0.tar.xz. Debian source package for the exact build: `mkvtoolnix_103.0-0~debian13bunkus01.dsc` and the files it lists, in the same pool folder (checked 2026-12-16: the pool carries it). |
| dovi_tool | `DOVI_TOOL_VERSION=2.3.4`, the `*-unknown-linux-musl` release archive per architecture, SHA-256 pinned | MIT | https://github.com/quietvoid/dovi_tool/archive/refs/tags/2.3.4.tar.gz |
| hdr10plus_tool | `HDR10PLUS_TOOL_VERSION=1.7.2`, the `*-unknown-linux-musl` release archive per architecture, SHA-256 pinned | MIT | https://github.com/quietvoid/hdr10plus_tool/archive/refs/tags/1.7.2.tar.gz |
| Debian base packages | `debian:trixie-slim@sha256:a99cfc51…`, plus the packages `apt-get` installs for MKVToolNix and for FFmpeg (`zlib1g`, `libbz2-1.0`, `libdav1d7`) and `ca-certificates` with what it needs | each package's own (`/usr/share/doc/<package>/copyright` in the image) | https://snapshot.debian.org, by the source package and version `dpkg-query -W -f '${source:Package} ${source:Version}'` lists inside the image |

## Checked, and what is still open

Run on 2026-12-16 against an arm64 image of this `Dockerfile` (`scripts/fetch-image-sources.sh DEST IMAGE`, exit 0,
1.1 GB): every part below downloaded and matched its pinned checksum where one exists.

- **FFmpeg.** Since 2026-12-15 the image builds FFmpeg itself, LGPL, linked only to Debian
  packages (`docs/decisions/2026-12-15-own-ffmpeg-build.md`); its source is the release tarball
  (signature checked), the build stage and the configure line read from the image, plus those
  packages' Debian sources — nothing is reconstructed from a third-party build.
- **Debian packages.** All 70 source packages of the image (zlib, bzip2 and dav1d among them) came from
  snapshot.debian.org, each with its `.dsc`. MKVToolNix's own package is not a Debian upload and is
  skipped there; its sources come from its own pool (next item).
- **MKVToolNix's source package.** The pool carries `mkvtoolnix_103.0-0~debian13bunkus01.dsc` and the
  files it lists (`.orig.tar.xz`, `.debian.tar.xz`), downloaded with their SHA-256 checked, plus the
  upstream tarball.
- **The Rust crates inside dovi_tool and hdr10plus_tool.** `cargo vendor --locked` at each pinned tag
  (in the official Rust image when `cargo` is not installed) puts every crate's source and licence
  file next to the tool's source. Their notices — the 125 crates `cargo tree -e normal` lists for the
  two musl targets with the tools' release features (`--no-default-features --features internal-font`), each with its licence, authors and licence files — are `notices/rust-crates.md`,
  shipped in the image; `scripts/rust-crate-notices.py SOURCES` regenerates it, and `scripts/check.sh`
  fails when a tool's pin changes without it.
- **Per image.** The Debian list and the configure line are read from the image being published, so
  the bundle is made for each released image digest, not once.

## How to fetch everything

```
docker build -t playdocarr .                   # the image whose Debian packages to list
scripts/fetch-image-sources.sh /tmp/dpd-sources playdocarr
```

The script reads the pins from the `Dockerfile`, so it follows them when a tool is upgraded. It
needs `curl`, `python3` and `sha256sum` or `shasum`; `docker` and an IMAGE argument for the FFmpeg
configure line and the Debian list (without them those two parts are skipped and the script says so);
`cargo`, or `docker` with the official Rust image, for the vendored crates (skipped only when neither is
present). It writes only inside `DEST` and stops at the first failed
download or checksum.

Change this page, `scripts/third-party-notices.py`, `scripts/fetch-image-sources.sh` and (for the Rust
tools) `notices/rust-crates.md` together with the `Dockerfile` pins.
