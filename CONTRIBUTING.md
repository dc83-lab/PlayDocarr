# Contributing

Thank you for helping. The most valuable contribution needs no code at all: **what played on your
device**. Which device, which app and its version, which media server, which file (its codec,
HDR format, Dolby Vision profile, audio, subtitles — `playdocarr report --json` or the Library screen shows
them) and whether it direct-played, direct-streamed or transcoded. Open an issue with the
*Device result* form.

## Build and check
- Go 1.26, nothing else for the code. `go build -o playdocarr ./cmd/playdocarr && ./playdocarr serve` runs it on
  `http://127.0.0.1:8787`.
- **`scripts/check.sh` must pass** before a change is proposed. It runs gofmt, `go vet` (also for
  Linux and the acceptance build tag), the third-party-notices check, `go test ./...`, and the
  file-safety tests on real Linux (`scripts/test-linux.sh`; on macOS or Windows it runs them in a
  throwaway Docker container, so Docker is needed there). `PLAYDOCARR_SKIP_LINUX=1` skips that last step,
  and the script then says the result is incomplete. CI runs this same script, nothing less.
- A changed `Dockerfile` is checked with `docker build -t dpd-local . && scripts/smoke-image.sh dpd-local`:
  `playdocarr version`, `playdocarr serve` healthy on an empty data directory, and every media tool answering inside
  the image. The publish workflow runs it for amd64 and arm64 before anything is pushed.
- The filesystem acceptance suite for replacing originals runs on real ext4, XFS and Btrfs
  filesystems and on mergerfs pools: `scripts/acceptance-local.sh` (needs Docker), and in CI.
- Media tools for running fixes locally: ffmpeg and ffprobe, dovi_tool, mkvmerge and mkvpropedit,
  hdr10plus_tool on `PATH` (or named by the `PLAYDOCARR_*` variables, `playdocarr` lists them). Tests that need
  a real tool skip when it is missing. The container image has all of them.
- A demo with made-up films, for trying the page without a media server: `scripts/demo/README.md`.

## What a change must keep
- **No overwrite, ever.** Library files are touched only through `renameat2` with
  `RENAME_EXCHANGE` or `RENAME_NOREPLACE` (or `link` where a filesystem has no no-replace rename).
  Never a plain rename over a path, a copy over a file or an unlink. The only deletions are the
  retention purge (the service's own undone copies, and an original whose copy took its place, once
  every rule for it passes or a person asked for it) and a fix discarding its own unfinished
  partial; each is written down in `docs/decisions/` with the checks it makes. Replacing originals
  is on since 1.1, per library and only where the owner chose it. No
  release ships with its switch (`placement.ReplaceGateOpen`) on while the acceptance test is red. A
  change that touches `internal/swap`, `internal/fsops`, `internal/purge` or
  `internal/fix` publishing gets a test that proves it keeps this.
- **Recipes are data, tools are primitives.** Each media tool is a separate executable, never
  linked or vendored. Every invocation of one is a tested Go primitive with fixed arguments; a
  recipe (`internal/fix/recipe.go`) only names which primitives it uses and what it checks. No
  command strings, arguments or expressions come from data — not from a profile, a setting or a
  media-server answer.
- **"Verified" is never "exit 0".** A copy is checked against its original: frames, duration,
  timestamps, tracks, Dolby Vision profile, decoded sample pictures.
- **One API.** The HTTP API described in `internal/server/openapi.yaml` is the source of truth;
  the web page, the `playdocarr` CLI and the agent tools are thin clients of it. A new capability goes
  into the API first, with a test.
- **The standard library first.** A new Go module dependency needs a good reason and the
  maintainers' agreement before the work starts.
- **Words.** What the page says follows `docs/design/user-flow-v1.md`; a word changed on the page
  is changed in `docs/user-guide.md` too.

## Device profiles
A device profile (`profiles/*.json`) is a claim about what a player does, so it names its source
and starts unverified. The format and the rules are in [profiles/README.md](profiles/README.md).
Profiles and recipes are **CC0-1.0**: by contributing one you put it in the public domain, so
anyone may reuse it. The code is GPL-3.0-or-later.

## Proposing a change
Open an issue first for anything larger than a small fix, so we can agree on the shape. Keep a
pull request to one subject, say what it changes and why, and include the tests. Security
problems go through [SECURITY.md](SECURITY.md), not a public issue.
