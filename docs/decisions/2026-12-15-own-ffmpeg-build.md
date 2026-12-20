# How the image makes a complete, exact source offer for the FFmpeg it ships
2026-12-15 · tier 2 (expert council) · playdocarr, backlog image-source-offer-incomplete
Options: A keep mwader/static-ffmpeg 9.1-1 and reconstruct the sources of its ~70 libraries and ~40 Alpine static
packages · B build a minimal FFmpeg 9.1 in our Dockerfile from the signed release tarball, linked dynamically against
Debian packages of the runtime base · C build the static-ffmpeg recipe ourselves and offer what it fetched
Council: Fable 5.2 + codex astra + Gemini Carbon, all high, headless `agy-consult.sh expert` (one round)
Votes: Claude B (written first) · Fable B (the Alpine static packages' exact releases cannot be proved; dynamic
Debian links make every library an installed package with an exact version) · Astra B (a vendor attestation of
complete sources for both platform digests would be the only reason to keep A) · Carbon B (A's Alpine
reconstruction is unprovable: branch repositories overwrite older package releases; C builds ~70 unused libraries)
Decision: B, with the council's corrections:
- not --disable-everything: build every native component, `--disable-autodetect`, then explicitly
  `--enable-zlib --enable-bzlib --enable-iconv --enable-libdav1d` (FFmpeg 9.1's own av1 decoder is hwaccel-only;
  dav1d is BSD, from Debian); no --enable-gpl/--enable-version3/--enable-nonfree, so FFmpeg is LGPL-2.1-or-later.
  The code uses no GPL-only filter (lowpass, join, lavfi sources, framehash only).
- link dynamically on the same pinned Debian base; the offer per release = FFmpeg tarball (+ signature, SHA-256),
  the Dockerfile with the configure line, and the Debian source of every package in the final image (the fetch
  script's existing Debian step).
- acceptance: the full real-file test suite inside the final image on both architectures, including the four
  regressions that made 9.1 necessary and a CPU AV1 frame decode; the DV profile 7 gate on the NAS before any
  release that writes files. Real-file tests that make fixtures with libx264 switch to a native encoder.
Reversal: point the Dockerfile's ffmpeg stage back at mwader/static-ffmpeg:9.1-1 (one line).
Update 2026-12-16 (implementation, review own-ffmpeg/01): fixtures that need x264, x265 or SVT-AV1 are not moved
to native encoders; they are built by a second ffmpeg named in PLAYDOCARR_TEST_FIXTURE_FFMPEG (Debian's, added only to
the throwaway test image by scripts/test-in-image.sh), while the product ffmpeg stays under test via PLAYDOCARR_FFMPEG.
This keeps every existing sample (H.264/HEVC/AV1 pictures, which no native encoder makes). Real-file tests run in
the image natively on both architectures; CI runs amd64 before publishing; the pushed, still-private arm64 digest is
pulled and tested by hand on a native arm64 host before the package is made public (GitHub's arm64 runners are not
free for a private repo; under emulation the Go test binaries fail at random). AVS2, AVS3 and EVC pictures are
refused for a remux or an added track: the image builds in none of their external decoders (AVS2's libdavs2 is
GPL-only; libuavs3d and libxevd are outside the chosen dependency set).
