# mkvmerge truncates its output path; Jellyfin's scanner skips the partial

Date 2026-12-06. The two pipeline release gates from `docs/decisions/2026-11-21-conversion-pipeline.md`
that had not been run (release plan C8).

## 1. How mkvmerge 103 opens its output (Astra's strace gate)
Setup: the product image built for linux/arm64 (mkvmerge v103.0, ffmpeg 8.0), plus strace, on a tmpfs.
A 3 s HEVC test stream muxed into `.film.1.dpd-partial`, the name created empty beforehand as the
pipeline's claim does.

- mkvmerge opens the output with `openat(".film.1.dpd-partial", O_RDWR|O_CREAT|O_TRUNC)`: no `O_EXCL`,
  no temporary name, no rename. An existing path is truncated and written in place.
- Hazard reproduced: after a `link(2)` publish (partial and published name are one inode, two links),
  a second mkvmerge run given the old partial name rewrote the published copy (its sha256 changed,
  inode unchanged).

So the hazard in the decision is real, and nothing in mkvmerge protects against it. The guard is the
product's: every attempt claims a new name with `O_EXCL` (`ClaimPartial`), and `Claim.Check` refuses
unless the path is still the claimed inode with exactly one link, before the mux, after it and before
publishing (`internal/fix/claim.go`, `claim_test.go`). With that check a partial that has become a
second link of a published file (2 links) is never handed to a writer.

Not run: the full pipeline interrupted right after `link(2)` and retried against real mkvmerge; the
retry path is covered by the claim tests with a fake tool.

## 2. Does the media server's scanner pick up the partial?
By source, not by a live scan: Jellyfin's `Emby.Server.Implementations/Library/IgnorePatterns.cs`
contains the pattern `**/.*` ("Unix hidden files") at tags v10.11.0 and v12.4, so every name starting
with a dot — `.<name>.<attempt>.dpd-partial` included — is ignored by the library scan. Emby, Plex,
Radarr and Sonarr are not checked; the connectors work (release plan D) has to.
