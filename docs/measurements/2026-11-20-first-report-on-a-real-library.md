# Measurement: the first report against a real library

Date: 2026-11-20 · Evidence: the report-only build run against a saved copy of one Jellyfin 12
server's `/Items` listing (1230 movies and episodes, 6.4 TB), profile
`google-tv-streamer-4k.jellyfin-androidtv` (unverified).

| Verdict | Files | Size |
|---|---|---|
| will not direct-play | 28 | 1.7 TB |
| unknown | 94 | 0.1 TB |
| direct play expected | 1108 | 4.7 TB |

- The 28 are exactly the set an independent analysis of the same library found ten days earlier by
  inspecting files with other tools: 25 Dolby Vision profile 7 and 3 profile 5. The media server's own
  stream fields (`DvProfile`, `ElPresentFlag`, `DvBlSignalCompatibilityId`) are enough to find them;
  they are **not** enough to tell a minimal enhancement layer from a full one — that needs the file.
- The 94 unknown are AVI/MPEG-4 episodes and files whose default audio is TrueHD or DTS. Nobody has
  checked them on this device; the first build called 92 of them "will not play", which was a guess.
  The `not_known` list in a profile exists because of this run.
- Only two failing playback sessions were ever observed on that server. A forecast from a profile
  over-reports by design; observed playback (evidence tiers 1–2) is what will narrow it.

Still to measure before any conversion code: whether a live session exposes the device's own profile
(needs someone to press Play), profile 7 → 8.1 time on spinning disks, the download manager's reaction
to a changed or sibling file, whether naming alone makes the compatible version the default, and
timestamp loss through an elementary-stream round trip. The last four need ffmpeg, dovi_tool and
mkvmerge available to the test.
