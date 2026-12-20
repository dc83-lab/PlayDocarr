# A converted copy next to its original: what the library manager and the media server do

Measured 2026-11-20 on one home server: a pooled filesystem (mergerfs over single disks),
Radarr managing the movie folder, Jellyfin serving it. One film, Dolby Vision profile 7 (FEL),
46.2 GB; its profile 8.1 copy, 42.5 GB, was placed in the same folder. The copy drops the
enhancement layer, so it is a lossy version — acceptable here only because the original stays.

## How the copy was placed
- Converted in a scratch folder on the **same member disk** as the original (second run of the
  same input: byte-identical output size, convert 594 s, mux 1243 s).
- Placed with a hard link under its final name (`link(2)` fails if the name exists — the
  no-overwrite guarantee), then the scratch name was removed. Owner and mode were set to the
  library's before the link. Peak scratch use: 79 GB for a 46 GB film.
- Name: `<folder name> - <label>.mkv`, the media server's multi-version convention.

## Library manager (Radarr), after it re-read the folder
- Its record still points at the original: same file id, same size. One movie file, not two.
- The copy shows up only as an unmapped file in manual import, **rejected as "not an upgrade"**:
  with no quality words in the name it was parsed as a lower quality than the original.
- No history event, no rename, no delete. Radarr's "import extra files" was off.
- Lesson for the naming rule: keep quality words (`Remux`, `Bluray`, resolution) **out** of the
  copy's label, so the manager can never judge it equal or better than the original.

## Media server (Jellyfin)
- Ten minutes after the link the film still showed one version, although live folder
  monitoring is on for that library. Not yet explained: the likely cause is that a file created
  through a member disk raises no change event on the pooled mount — unverified.
- **Read 2026-11-21, after the nightly scan: two separate movie items, not one item with two
  versions.** Both carry the same TMDb id; the original reads `DOVIWithEL` (profile 7), the copy
  `DOVIWithHDR10` (profile 8.1). Jellyfin picked the copy up some time between 10 min and 3 h
  after the link (first log line: chapter images 2 h 57 min after it) — what triggered it is not
  known. The library therefore shows the film twice, and whichever tile the viewer opens plays.
- Not grouped, so the multi-version rule did not apply. **Cause, verified 2026-11-29** against
  Jellyfin 10.11 (`Emby.Naming/Video/VideoListResolver.cs`, `IsEligibleForMultiVersion`) and a
  second keep-both copy that again became a separate item: a folder groups only if *every* file
  is eligible. A file is eligible when its name starts with the folder name and the rest, after
  Jellyfin's clean-string pass (`NamingOptions.CleanStrings`), is empty, starts with `-`, or is a
  whole `[...]` block. The clean pass cuts `[Remux-2160p][DV HDR10][…]` at `-2160p`, leaving
  `[Remux` — no closing bracket, not eligible — so the original disqualifies the whole folder.
  The copy's ` - <label>` is eligible; no copy name can fix the original's. A simulation of the
  10.11 rules: ` - direct play` ✓, ` [direct play]` ✓, ` [Remux-2160p][…]` ✗.
  Consequence: with the common quality-in-brackets naming of library managers, keep-both shows
  the film twice (backlog `keep-both-not-grouped-with-bracketed-originals`).

## Open
- Playback of the copy on the device (needs a person in front of the TV).
- Whether placing through the pooled mount instead of the member disk triggers live monitoring.
