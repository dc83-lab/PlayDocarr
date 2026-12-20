# Connectors to the *arr stack and the download client in v1.0
2026-11-22 · owner decision (scope) · playdocarr / amends 2026-11-21-v1-roadmap.md

Owner (2026-11-22): v1.0 ships with connectors to the standard *arr services, so the service is
complete for a typical self-hosted media setup; not deferred to the replace work.
Scope chosen by Claude inside that order (tier 0, owner may widen):
1. Radarr (films) and Sonarr (series): API-key connectors, standard library HTTP only.
   - Import hint (connectors decision T2): a new import queues analysis; still a hint, never
     starts a fix by itself, off until the user enables it.
   - After a copy, swap or undo: ask the *arr to rescan that item and confirm its stream data
     against the file (roadmap item 5).
   - Read which file the *arr owns for an item, so reports and undo never confuse the copy
     with the managed file.
   - Before replace is enabled: measure on a test Radarr/Sonarr whether a fixed DV 8.1 file
     makes a custom-format score trigger an "upgrade" back to the original (a fix loop).
2. qBittorrent: read-only connector telling whether a file is still seeding — the reliable
   signal for the preset `copy now, replace after seeding` (link count is only a fallback).
3. Not in v1.0: Lidarr, Readarr (music, books), Prowlarr (indexers) — they do not touch video
   playback. Bazarr (subtitles) and other download clients (Transmission, Deluge) are later
   candidates; Bazarr matters where image subtitles force a transcode.
Every connector is optional: without it the service works as now. Credentials are stored like
the media-server key and never logged.
Reversal: connectors are separate packages behind settings; dropping one is a release note.
