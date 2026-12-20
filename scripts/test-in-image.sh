#!/usr/bin/env bash
# Runs the real-file tests (internal/tools, internal/fix, internal/verify) inside a built image, against the
# ffmpeg and ffprobe the image ships (mkvmerge, dovi_tool and hdr10plus_tool are only version-checked, by
# scripts/smoke-image.sh). The image's ffmpeg has no x264, x265
# or AV1 encoder, which the tests only need to build their samples, so a throwaway test image adds Debian's
# ffmpeg as the sample builder (PLAYDOCARR_TEST_FIXTURE_FFMPEG); the product never calls it.
#
#   scripts/test-in-image.sh IMAGE [PLATFORM]
#
# Exit 0 = every package had at least one real-file test pass, nothing failed, and nothing skipped for a missing
# encoder or for tools not found.
# Run it on the image's own architecture: under an emulator (qemu-user) the Go test binaries fail at random
# (fork/exec "bad address", runtime faults), measured 2026-12-16 with the amd64 image on an arm64 host.
set -euo pipefail
cd "$(dirname "$0")/.."
img=${1:?usage: scripts/test-in-image.sh IMAGE [PLATFORM]}
plat=${2:-}
arch=${plat#linux/}
[ -n "$arch" ] || arch=$(docker image inspect --format '{{.Architecture}}' "$img")
test_img="dpd-real-tests:$arch"
printf 'FROM %s\nUSER root\nRUN apt-get update && apt-get install -y --no-install-recommends ffmpeg && rm -rf /var/lib/apt/lists/*\nENV PLAYDOCARR_TEST_FIXTURE_FFMPEG=/usr/bin/ffmpeg\nENTRYPOINT []\n' "$img" |
  docker build -q ${plat:+--platform "$plat"} -t "$test_img" - > /dev/null
out=$(mktemp -d); trap 'rm -rf "$out"' EXIT
mkdir -p "$out/bin"
for p in tools fix verify; do
  GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go test -c -o "$out/bin/$p.test" "./internal/$p"
done
git ls-files internal | COPYFILE_DISABLE=1 tar -cf "$out/src.tar" -T -
COPYFILE_DISABLE=1 tar -C "$out" -cf - bin src.tar | docker run --rm -i ${plat:+--platform "$plat"} "$test_img" sh -c '
  mkdir /t && cd /t && tar -xf - 2>/dev/null && mkdir s && tar -C s -xf src.tar 2>/dev/null; rc=0
  for p in tools fix verify; do
    st=0; (cd "s/internal/$p" && "/t/bin/$p.test" -test.v -test.run Real > "/t/$p.log" 2>&1) || st=$?
    pass=$(grep -c -- "--- PASS" "/t/$p.log" || true)
    printf "%s: pass %s skip %s fail %s\n" "$p" "$pass" \
      "$(grep -c -- "--- SKIP" "/t/$p.log" || true)" "$(grep -c -- "--- FAIL" "/t/$p.log" || true)"
    # -test.v prints a failure'"'"'s reason before its marker, and a panic prints none: show the whole log.
    if [ "$st" -ne 0 ]; then rc=1; cat "/t/$p.log"; fi
    # A skip for a missing encoder or for tools not found means the image'"'"'s tools were not tested.
    if grep -h "this ffmpeg has no\|ffmpeg and ffprobe are needed" "/t/$p.log"; then rc=1; fi
    if [ "$pass" -eq 0 ]; then echo "$p: no real-file test passed"; rc=1; fi
  done; exit $rc'
