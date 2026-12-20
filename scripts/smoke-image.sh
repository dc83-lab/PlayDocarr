#!/usr/bin/env bash
# Smoke-tests a built image before it is published: the binary answers `version`, `serve` starts
# on an empty data directory and answers GET /api/v1/health with 200, and every media tool the
# service calls runs inside the image, and the root certificates for https are there. Exit 0 = the image is fit to push.
#
#   scripts/smoke-image.sh IMAGE [PLATFORM] [EXPECTED_VERSION]
#
# PLATFORM (e.g. linux/arm64) runs a foreign-architecture image under the emulator; the publish
# workflow calls this once per platform. EXPECTED_VERSION, when given, must equal `playdocarr version`.
set -euo pipefail
img=${1:?usage: scripts/smoke-image.sh IMAGE [PLATFORM] [EXPECTED_VERSION]}
plat=${2:-}
want=${3:-}
run=(docker run --rm)
[ -z "$plat" ] || run+=(--platform "$plat")

got=$("${run[@]}" "$img" version)
echo "smoke: playdocarr version: $got"
test -n "$got" || { echo "smoke: playdocarr version printed nothing"; exit 1; }
if [ -n "$want" ] && [ "$got" != "$want" ]; then
  echo "smoke: playdocarr version is $got, expected $want"; exit 1
fi

# Each tool's own version flag: ffmpeg and ffprobe take -version, the others --version.
for t in /usr/local/bin/ffmpeg:-version /usr/local/bin/ffprobe:-version /usr/bin/mkvmerge:--version \
         /usr/bin/mkvpropedit:--version /usr/local/bin/dovi_tool:--version /usr/local/bin/hdr10plus_tool:--version; do
  bin=${t%%:*} flag=${t#*:}
  out=$("${run[@]}" --entrypoint "$bin" "$img" "$flag") || { echo "smoke: $bin $flag failed"; exit 1; }
  test -n "$out" || { echo "smoke: $bin $flag printed nothing"; exit 1; }
  echo "smoke: ${out%%$'\n'*}"
done

# Root certificates: without them every https call (Telegram, webhooks, an https media server) fails.
"${run[@]}" --entrypoint /bin/sh "$img" -c 'test -r /etc/ssl/certs/ca-certificates.crt && grep -q "BEGIN CERTIFICATE" /etc/ssl/certs/ca-certificates.crt' \
  || { echo "smoke: the image has no readable root certificates"; exit 1; }
echo "smoke: root certificates present"

# serve on a fresh data directory (the service creates it), published on a free loopback port.
name=dpd-smoke-$$
trap 'docker rm -f "$name" >/dev/null 2>&1 || true' EXIT
# No --rm here: if serve dies, its logs must still be readable; the trap removes the container.
serve=(docker run -d)
[ -z "$plat" ] || serve+=(--platform "$plat")
"${serve[@]}" --name "$name" -e PLAYDOCARR_DATA_DIR=/tmp/dpd-smoke-data -p 127.0.0.1::8787 "$img" serve >/dev/null
port=$(docker port "$name" 8787/tcp | head -1)
port=${port##*:}
# The emulated platform starts slowly: allow up to two minutes.
code=000
for _ in $(seq 1 120); do
  if [ "$(docker inspect -f '{{.State.Running}}' "$name" 2>/dev/null)" != true ]; then
    echo "smoke: playdocarr serve exited"; docker logs "$name" 2>&1 | tail -40; exit 1
  fi
  code=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/api/v1/health" || true)
  [ "$code" = 200 ] && break
  sleep 1
done
if [ "$code" != 200 ]; then
  echo "smoke: GET /api/v1/health answered $code, expected 200"; docker logs "$name" 2>&1 | tail -40; exit 1
fi
echo "smoke: GET /api/v1/health = 200"
echo "smoke: ok ${plat:-native}"
