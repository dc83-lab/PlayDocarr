#!/usr/bin/env bash
# The one command that says whether this repo is healthy. Exit 0 = healthy.
# Agents must run this instead of guessing a test command.
set -euo pipefail
cd "$(dirname "$0")/.."
# Only the module's own tracked tree: agent worktrees under .claude/ are other checkouts.
unformatted=$(git ls-files -z -- '*.go' | xargs -0 gofmt -l)
test -z "$unformatted" || { echo "check: gofmt wants changes:"; echo "$unformatted"; exit 1; }
python3 scripts/third-party-notices.py --check
# The Rust crate notices must be the ones for the pinned dovi_tool and hdr10plus_tool (regenerate with
# scripts/rust-crate-notices.py after scripts/fetch-image-sources.sh when a pin changes).
for v in "dovi_tool $(sed -n 's/^ARG DOVI_TOOL_VERSION=//p' Dockerfile)" "hdr10plus_tool $(sed -n 's/^ARG HDR10PLUS_TOOL_VERSION=//p' Dockerfile)"; do
  sed -n 3p notices/rust-crates.md | grep -qF "$v" || { echo "check: notices/rust-crates.md is not for $v"; exit 1; }
done
go vet ./...
GOOS=linux go vet ./...
# The filesystem acceptance suite (scripts/acceptance-local.sh runs it) must at least compile.
GOOS=linux go vet -tags acceptance ./internal/swap ./internal/fixqueue
go test ./...
scripts/ui-budgets.sh
# The file-safety tests exist only on Linux; PLAYDOCARR_SKIP_LINUX=1 skips them where
# there is no Docker, and then this check says so instead of claiming health. On Linux (CI) the
# `go test` above already ran them, so they do not run twice.
if [ "$(uname -s)" = Linux ]; then echo "check: on Linux, go test above ran the file-safety tests"
elif [ "${PLAYDOCARR_SKIP_LINUX:-0}" = 1 ]; then echo "check: LINUX TESTS SKIPPED"
else scripts/test-linux.sh; fi
echo "check: ok"
