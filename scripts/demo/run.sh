#!/usr/bin/env bash
# Runs the real web page on demo data: a fake Jellyfin (with a fake Radarr,
# Sonarr and qBittorrent under path prefixes) on 127.0.0.1:8096, a
# freshly seeded database in a temporary directory, and `playdocarr serve` on
# 127.0.0.1:8787. Ctrl-C stops both and removes the directory.
# The seed leaves empty sparse stand-ins for the library under $dir/media so
# that stored analyses apply. File analysis and fixes (stage 3 ones too) are
# on so that their screens show, but the tools are stubs that only answer a
# version question and ffmpeg's encoder list, and fail anything else, and the fake media server always reports someone
# watching, so both workers stay paused and touch nothing.
set -euo pipefail
cd "$(dirname "$0")/../.."

FAKE_ADDR=${DEMO_FAKE_ADDR:-127.0.0.1:8096}
PLAYDOCARR_ADDR=${DEMO_LISTEN:-127.0.0.1:8787}
# The temp dir with symbolic links resolved (/tmp is /private/tmp on macOS):
# the doctor records a file's resolved local path, and the page finds a
# file's library as the root that path lies under, so the roots and the
# seed's placement settings use the resolved path too.
dir=$(mktemp -d /tmp/dpd-demo.XXXXXX)
dir=$(cd "$dir" && pwd -P)
bin="$dir/bin"
pids=()

cleanup() {
  for p in "${pids[@]:-}"; do [ -n "$p" ] && kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  rm -rf "$dir"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

mkdir -p "$bin"
go build -o "$bin/demo" ./scripts/demo
go build -o "$bin/playdocarr" ./cmd/playdocarr
# Stand-ins for the media tools (stubs.go): the server locates them and asks
# their version at start, and ffmpeg's lists its encoders (eac3 among them,
# so the added-track fix is on); any real call fails loudly.
"$bin/demo" -stubs "$bin/tools"
"$bin/demo" -seed "$dir" -listen "$FAKE_ADDR"

"$bin/demo" -listen "$FAKE_ADDR" 2>"$dir/fake.log" &
pids+=($!)

PLAYDOCARR_LISTEN="$PLAYDOCARR_ADDR" \
PLAYDOCARR_DATA_DIR="$dir" \
PLAYDOCARR_PROFILES_DIR=profiles \
PLAYDOCARR_MEDIA_SERVER=jellyfin \
PLAYDOCARR_MEDIA_URL="http://$FAKE_ADDR" \
PLAYDOCARR_MEDIA_TOKEN=demo-api-key \
PLAYDOCARR_LIBRARY_ROOTS="$dir/media/movies:$dir/media/shows" \
PLAYDOCARR_PATH_MAP="/media=$dir/media" \
PLAYDOCARR_FFMPEG="$bin/tools/ffmpeg" \
PLAYDOCARR_FFPROBE="$bin/tools/ffprobe" \
PLAYDOCARR_DOVI_TOOL="$bin/tools/dovi_tool" \
PLAYDOCARR_MKVMERGE="$bin/tools/mkvmerge" \
PLAYDOCARR_MKVPROPEDIT="$bin/tools/mkvpropedit" \
PLAYDOCARR_SRT_FIX=on \
  "$bin/playdocarr" serve 2>"$dir/dpd.log" &
pids+=($!)

# Wait for the API, then build one report for the current device (an empty
# body names the default device) so Home, the report page and Library have a
# result, and the report page shows the choice and the open plans.
for _ in $(seq 1 50); do
  curl -fsS "http://$PLAYDOCARR_ADDR/api/v1/health" >/dev/null 2>&1 && break
  sleep 0.2
done
# Test the seeded Radarr, Sonarr and qBittorrent once (the page's "Test
# again"), so Settings → Connections shows each with an ok check; the fake
# serves all three on its port.
curl -fsS -X PUT -H 'Content-Type: application/json' -d '{"retest":true}' \
  "http://$PLAYDOCARR_ADDR/api/v1/settings/connections" >/dev/null
curl -fsS -X POST -H 'Content-Type: application/json' -d '{}' \
  "http://$PLAYDOCARR_ADDR/api/v1/reports" >/dev/null

# The new-user journey, only on request: each set-up step and Home state as a view of this demo.
if [ -n "${DEMO_VIEWS:-}" ]; then
  "$bin/demo" -views "http://$PLAYDOCARR_ADDR" -listen "$DEMO_VIEWS" 2>"$dir/views.log" &
  pids+=($!)
  echo "New-user journey, step by step: http://$DEMO_VIEWS/demo/"
fi
echo "PlayDocarr demo: http://$PLAYDOCARR_ADDR"
echo "  no API token needed (loopback). Logs: $dir/dpd.log, $dir/fake.log"
echo "  Ctrl-C stops it and deletes $dir"
tail -f "$dir/dpd.log" "$dir/fake.log" &
pids+=($!)
wait "${pids[1]}"
