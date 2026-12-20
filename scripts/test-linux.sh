#!/usr/bin/env bash
# Runs the whole test suite on real Linux. The file-safety tests (fsops, swap)
# only exist there, so a green `go test` on macOS or Windows proves nothing
# about them. On Linux this is plain `go test`; elsewhere the test binaries
# are cross-compiled and piped into a throwaway container (no bind mount, so
# it works with any Docker file-sharing setup).
set -euo pipefail
cd "$(dirname "$0")/.."
if [ "$(uname -s)" = "Linux" ]; then
  exec go test ./...
fi
arch=$(docker info --format '{{.Architecture}}' | sed 's/aarch64/arm64/; s/x86_64/amd64/')
out=$(mktemp -d); trap 'rm -rf "$out"' EXIT
pkgs=$(go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ./... 2>/dev/null; GOOS=linux go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ./...)
root=$(pwd)
mkdir -p "$out/bin" "$out/src"
# Each test runs from its own package directory, as `go test` does, so tests
# that read files next to them (sources, testdata) work in the container too.
git ls-files -co --exclude-standard | grep -v '^\.claude/' | COPYFILE_DISABLE=1 tar -cf - -T - | tar -C "$out/src" -xf -
n=0
for p in $(printf '%s\n' $pkgs | sort -u); do
  n=$((n+1))
  name="$n-$(basename "$p").test"
  GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go test -c -o "$out/bin/$name" "$p"
  dir=$(go list -f '{{.Dir}}' "$p"); printf '%s %s\n' "$name" "${dir#"$root"}" >> "$out/manifest"
done
# A failing test must fail this script: the exit status is the test's, not
# that of a pipe after it.
COPYFILE_DISABLE=1 tar -C "$out" -cf - . | docker run --rm -i "${PLAYDOCARR_TEST_IMAGE:-debian:trixie-slim}" sh -c '
  mkdir /t && tar -C /t -xf - 2>/dev/null; rc=0
  while read -r name dir; do
    printf "%s: " "$name"
    if (cd "/t/src$dir" && "/t/bin/$name" > /tmp/out 2>&1); then tail -1 /tmp/out
    else rc=1; echo FAIL; tail -40 /tmp/out; fi
  done < /t/manifest; exit $rc'
