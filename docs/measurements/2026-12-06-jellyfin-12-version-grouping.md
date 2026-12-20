# How Jellyfin 12.4 groups a keep-both copy with its original

Date 2026-12-06. Input for release plan B3 (scope record item 8, Q2-A): predict the copy's tile and
default version before writing, and name episode copies so they keep their episode.

## Setup
A throwaway Jellyfin 12.4.0 (official image) on a local Docker VM, no internet metadata, two libraries
(`movies`, `tvshows`) of 2 s test files with synthetic names; versions read from `/Items` with
`Fields=MediaSources` after a full scan. Rules cross-checked in the source at tags v12.4 and v10.11.0
(`Emby.Naming/Video/VideoListResolver.cs`).

## Movies (folder `Film X (2023)/`, copy `Film X (2023) - direct play.mkv`)
| original file name (stem) | grouped | default version (first MediaSource) |
|---|---|---|
| `Film A (2023)` (same as the folder) | yes | original |
| `Film C (2023) - 2160p Remux` | yes | original |
| `Film D (2023) [2160p]` | yes | original |
| `Film H (2023) - Remux 2160p`, copy `… - 2160p direct play` | yes | copy |
| `Film I (2023) - Remux` | yes | copy |
| `Film L (2023) - remux` | yes | copy |
| `Film K (2023) - BluRay` | yes | original |
| `Film B (2023) [Remux-2160p][DV HDR10][TrueHD 7.1]-GRP` | no, two tiles | — |
| `Film G (2023) [Remux-2160p]`, copy `… [direct play]` | no, two tiles | — |
| `Film.E.2023.2160p.UHD.BluRay.Remux` (scene name) | no, two tiles | — |

Rules this agrees with (source, both versions): a folder groups only if every non-extra video in it
is eligible — its name starts with the folder name (case-insensitive) and the rest, after Jellyfin's
clean-string pass, is empty, starts with `-` (12.4 also `_` or `.`), or is a leading `[...]` block.
The default version is the file named exactly like the folder; otherwise files whose name holds a
resolution token (`[0-9]{2}[0-9]+[ip]`) come first, highest first, then by name in a culture-aware,
case-insensitive, numeric order — so the copy " - direct play" becomes the default whenever the
original has no resolution token and its suffix sorts after "direct play".

## Episodes (`Show X (2020)/Season 01/`)
| copy name | result |
|---|---|
| `Show X (2020) - S01E01 - Pilot [Remux-2160p] - direct play` (original stem + ` - <label>`) | grouped with S01E01, original first |
| `Show.Y.S01E01.2160p.WEB-DL - direct play` | grouped, original first |
| `Season 01 - direct play` (today's `SiblingPath`: `<folder> - <label>`) | a separate episode guessed as S01E01, not grouped |

The two grouped episode copies were separate episodes after the first scan and versions of the
original after the second (seen once; not explained). Jellyfin 10.11's resolver has no episode
grouping at all (`GetEpisodesGroupedByVersion` exists only from 12.x), so there an episode copy is
always a second episode.

## Consequences for the product
- Episode copies must be named `<original stem> - <label><ext>`; `<folder> - <label>` breaks them.
- A movie's grouping can be predicted from the folder's file names only as "groups" (every name is
  the folder name or folder name + `-`/`_`/`.`), "will not group" (a name does not start with the
  folder name), or "uncertain" (anything else, decided by Jellyfin's clean-string pass); the scan
  then settles it.
- The default version must be shown: with common names the copy becomes the default.
