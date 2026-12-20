# Emby and Plex: what their APIs give the doctor
2026-11-21 · read from public sources only; nothing here was tested on a real Emby or Plex server.
The adapters (`internal/emby`, `internal/plex`) are built on this and tested against simulated
APIs, so both declare `Verified: "fake"` and the UI labels them "preview".

Sources: Emby's OpenAPI document (Emby.SDK repository, server 4.10) and the last open-source
Emby server code (`MediaSourceManager`); Plex's PMS API reference (developer.plex.tv/pms), the
plex.tv token and webhook support articles, and the field names read by python-plexapi
(`media.py`, `video.py`, `server.py`) and Tautulli (`pmsconnect.py`).

| What the doctor needs | Jellyfin | Emby | Plex |
|---|---|---|---|
| Library with streams | `/Items` | `/Items`, `Fields=MediaSources` | per item: `/library/metadata/{id}?skipRefresh=1` |
| Dolby Vision facts | profile, level, compat, EL | one value: `ExtendedVideoSubType` = `DoviProfile81` … | `DOVIProfile`, `DOVIBLCompatID`, `DOVIELPresent` |
| What is playing, how | `/Sessions` | `/Sessions` | `/status/sessions` (`Part.decision`) |
| Why it transcodes | yes | yes (`TranscodeReasons`) | no — only which stream is transcoded |
| App's device profile | in the session | no | no |
| Dry-run | `PlaybackInfo` (guarded) | `PlaybackInfo` exists, not used | `transcode/universal/decision`, not used |
| Push events | plugin | needs Emby Premiere | needs Plex Pass |

## Emby
- Token: `X-Emby-Token` header (or `api_key` query, not used: a query token leaks into logs).
- Enhancement layer: Emby has no flag; profiles 4 and 7 are dual-layer by definition, so the
  adapter infers it. A single-layer profile 7 file would be misread — none is known to exist.
- `/Sessions` cannot be filtered by recent activity; the adapter keeps only sessions with a
  `NowPlayingItem`.
- Dry-run not used: its answer carries no per-source transcode reason, it is unverified whether
  it follows the posted profile, and the open-source code refreshes unprobed items when asked —
  the same risk the Jellyfin admission rule guards against.

## Plex
- Token: a plex.tv account token in `X-Plex-Token`; JSON with `Accept: application/json`. The
  newer plex.tv sign-in issues short-lived tokens that need a refresh; a long-lived token from
  the server's own web app works for a read-only service. A PIN sign-in flow is not built.
- `/library/sections/{id}/all` lists items without streams, so a scan reads every item once more.
  `skipRefresh=1` is always sent; `checkFiles` never is (it makes the server touch the file).
- A session's `Part.decision` is `directplay`, `copy` (direct stream) or `transcode`; the reason
  is not given, so a Plex verdict rests on the stream facts plus the observed method.
- Dry-run not used: whether the decision endpoint leaves a transcode session or other state on
  the server is unverified.

## What would raise either to "live"
A tester with that server runs `playdocarr serve` read-only, watches one film on each kind of player,
and compares the Devices screen with the server's own dashboard. For Plex that needs a Plex
account, which the project's test bed does not have.
