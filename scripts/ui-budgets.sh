#!/usr/bin/env bash
# The page's size and word budgets (docs/decisions/2026-12-23-one-question-interface.md), measured on what a
# browser really draws: starts the demo on its own ports, walks every view on a phone and a desktop
# (scripts/demo/journey-shots.mjs), stops it all. Usage: scripts/ui-budgets.sh [DIR for the pictures]
set -euo pipefail
cd "$(dirname "$0")/.."
chrome=${CHROME:-}
for c in "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" google-chrome chromium chromium-browser; do
  [ -n "$chrome" ] || chrome=$(command -v "$c" || true)
done
if [ -z "$chrome" ] || ! node -e 'process.exit(typeof WebSocket === "function" ? 0 : 1)' 2>/dev/null; then
  [ -z "${CI:-}" ] || { echo "ui-budgets: CI must have Chrome and Node 22 or later"; exit 1; }
  echo "ui-budgets: SKIPPED (needs Chrome and Node 22 or later)"; exit 0
fi
work=$(mktemp -d); out=${1:--}; pids=()
stop() { for p in "${pids[@]:-}"; do [ -z "$p" ] || kill "$p" 2>/dev/null || true; done; wait 2>/dev/null || true; rm -rf "$work"; }
trap stop EXIT
trap 'exit 130' INT TERM
up() { for _ in $(seq 1 240); do curl -fs "$1" >/dev/null && return; sleep 0.25; done; echo "ui-budgets: $1 did not answer"; tail -20 "$work"/*.log; exit 1; }
DEMO_FAKE_ADDR=127.0.0.1:18096 DEMO_LISTEN=127.0.0.1:18787 DEMO_VIEWS=127.0.0.1:18790 scripts/demo/run.sh >"$work/demo.log" 2>&1 & pids+=($!)
up http://127.0.0.1:18790/demo/
CHROME=$chrome node scripts/demo/journey-shots.mjs http://127.0.0.1:18790 "$out"
