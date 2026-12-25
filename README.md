<h1 align="center"><picture>
<source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-dark.svg">
<img src="docs/assets/logo-light.svg" width="440" alt="PlayDocarr">
</picture></h1>

**Finds the files that make Jellyfin, Emby or Plex transcode on your TV, phone or streaming box, shows why with
evidence, and fixes them with the least lossy change** — advice first, a lossless rewrite next, a
lossy one only with your yes. Every fix is a verified copy. It sits beside the original or, where you
choose it, takes its place; you can undo it as long as the original is kept.

![Licence: GPL-3.0-or-later](https://img.shields.io/badge/licence-GPL--3.0--or--later-blue)
![Go 1.26](https://img.shields.io/badge/go-1.26-00ADD8)
![Status: early](https://img.shields.io/badge/status-early-orange)

<p align="center"><img src="docs/screenshots/home.png" width="820" alt="Home: one question about the test film with two answers, how many files the TV cannot play directly, and the fixed films with Undo"></p>

## Why
Your media server transcodes when the device cannot play a file as it is: the picture is
re-encoded on the fly, HDR or Dolby Vision may be lost, and a small server stutters. Usually a
few kinds of file cause it on one device — and often they can be fixed without losing anything,
once you know which and why. PlayDocarr answers that for the device **you** name, and
never makes your library smaller.

## What it does
- **Reads your media server** with a key you give it — it never writes there.
- **Learns your players from ordinary viewing.** The Devices screen shows each app on each device,
  how files were delivered (direct play, direct stream, transcode) and, where the server says, why.
- **Diagnoses every film and episode** for your device: verdict, reason, the least lossy remedy,
  and the evidence — what your device actually did beats similar files beats the device's own
  report beats a curated profile. Sources that disagree give "unknown", and "unknown" never
  changes a file.
- **Reads files when it must** (read-only, while the server is idle): whether a Dolby Vision
  profile 7 file converts losslessly depends on what is inside it.
- **Fixes by plan, one kind at a time.** A plan tests one film of each kind first; you play the
  copy on your TV and say whether it played right, then the rest follow during your fix hours,
  while nothing plays. The device remembers what worked, so the next plan needs no test.
- **Tells you** — your own Telegram bot (answer from the message), or a webhook for Discord, ntfy,
  Gotify, Apprise or your own code.
- **One API, three clients:** the web page, the `playdocarr` CLI, and eleven tools for AI agents over MCP
  (`/mcp`, `playdocarr mcp`) or OpenAPI. An agent proposes plans with its own token; a person keeps every
  setting and every lossy approval, and the agent never sees a file path.

| Fix | Loss | When |
|---|---|---|
| Advice (a player setting, another app) | none | always first |
| Dolby Vision profile 7 (minimal enhancement layer) → 8.1 | none: the picture is bit for bit the same | file analysis proves the layer is minimal |
| HDR10+ → HDR10 | none to the picture: only the dynamic metadata goes | the device shows HDR10 but not HDR10+ |
| Another file type (remux to Matroska) | none: every stream copied bit for bit | the device plays every stream but not the file type |
| A compatible audio track (E-AC-3) | the new track only: encoded; every original stream copied bit for bit | no audio track the device plays (DTS, TrueHD); runs only in a library where you allowed it |
| Dolby Vision profile 7 (full enhancement layer) → 8.1 | the enhancement layer's picture data | only with your yes, per plan |

## What it changes on your disk
Nothing until you say *Yes, replace files* or allow fixes for a library: every library starts as *report only*. With
*Keep both* it **adds** a copy next to the original — `Film (2020) - direct play.mkv` beside `Film
(2020).mkv` — and your media server shows
both as versions of one film. The copy appears only after it is verified: frames, duration,
timestamps, tracks, Dolby Vision profile and non-black picture samples, never just "the tool
exited 0". Undo hides the copy at once; it is deleted after the library's retention days.

**An original is replaced only in a library where you chose *Replace*** ([how it works](#replacing-originals)).
The copy then takes the film's name, and the original stays hidden beside it, unchanged, so you can undo.
It is deleted only after the days you chose and only when every safety check passes, or when you ask for
it yourself (*Delete original*). Library files change only through atomic no-overwrite renames. Apart from
such an original, the service deletes only its own files: an undone copy, its own unfinished partial, the
hidden test folder it makes at each start. Nothing leaves your machine: no telemetry, no cloud component.

## Works with
| | Status |
|---|---|
| Jellyfin | supported; tested on real servers: 10.11 and 12.4 |
| Emby, Plex | supported; tested on a real server with one device and five files: Emby 4.10, Plex Media Server 1.43. Emby does not report HDR10+, so files that fail only because of HDR10+ are not found there |
| Other server versions | reports, file analysis and forecasts only; fixes are refused until a release tests that version (`PLAYDOCARR_ALLOW_UNTESTED_SERVER=on` overrides, at your risk). Any patch of a tested `major.minor` counts as tested |
| Any playback app | learned from what it played; Jellyfin's Android TV app can also send its own device report |
| Device profiles | see the table below — [add yours](profiles/README.md) |
| Radarr, Sonarr | optional: rescan after a fix and an undo (then confirm which file they manage), "On Import" webhook as a hint (off by default); tested on real Radarr and Sonarr instances |
| qBittorrent | optional, read-only: is a file still seeding, so its original is kept; tested on a real instance (the answer matters in a library that replaces originals) |
| Docker image | amd64 and arm64, with FFmpeg, MKVToolNix, dovi_tool and hdr10plus_tool inside |

What each player app did with each format on a real box: [docs/players.md](docs/players.md).

Tested setups, generated from the shipped device profiles. "Tested on one device" means we measured it on one
real box; for yours it is a forecast until playback there confirms it. A second, independent report turns the
row into "Verified", so if you have one of these, [tell us what played](docs/user-guide.md#sharing-what-your-players-did).

<!-- setups:begin -->
| Server | Device | App | Status |
|---|---|---|---|
| emby | Google TV Streamer (4K) | Emby for Android TV 2.5.05g | Tested on one device |
| jellyfin | Google TV Streamer (4K) | Jellyfin for Android TV | Tested on one device |
| jellyfin | Mecool KM2 Plus (Amlogic S905X4, Android TV 14) | Jellyfin for Android TV 0.20.1 | Tested on one device |
| plex | Google TV Streamer (4K) | Plex for Android (TV) 2026.24.0 | Tested on one device |
<!-- setups:end -->

## Quick start
The image is `ghcr.io/dc83-lab/playdocarr` (amd64 and arm64). One command:
```
docker run -d --name playdocarr --restart unless-stopped \
  -p 127.0.0.1:8787:8787 \
  -v playdocarr-data:/data \
  -v /path/to/media:/media:ro \
  -e PLAYDOCARR_LIBRARY_ROOTS=/media \
  -e TZ=Europe/Paris \
  ghcr.io/dc83-lab/playdocarr:latest
```
Or with Docker Compose, as `compose.yaml`:
```yaml
services:
  playdocarr:
    image: ghcr.io/dc83-lab/playdocarr:latest   # or a version tag, e.g. :1.2.0
    container_name: playdocarr
    restart: unless-stopped
    # Optional: run as the user that owns the library, so fixed copies are owned like the
    # originals. Then use a data folder that user owns instead of the named volume:
    # user: "1000:1000"
    ports:
      - "127.0.0.1:8787:8787"     # drop 127.0.0.1: to reach the page from other machines
    environment:
      PLAYDOCARR_LIBRARY_ROOTS: /media/movies:/media/tv
      # Only when the media server sees the files under other paths (server_path=path_here;…):
      # PLAYDOCARR_PATH_MAP: /data/movies=/media/movies;/data/tv=/media/tv
      TZ: Europe/Paris            # the zone your fix hours are read in; the image's default is UTC
    volumes:
      - playdocarr-data:/data            # the database and saved settings: back this up
      # - ./playdocarr-data:/data        # with user: above, a folder that user owns
      - /path/to/movies:/media/movies:ro   # :ro = report only; drop it to allow fixes
      - /path/to/tv:/media/tv:ro
volumes:
  playdocarr-data:
```
`:ro` keeps a library strictly read-only: the service reports and never writes there. Mount it
read-write (and writable by the container's user, 65532 unless you set `user:`) to allow fixes;
even then no copy is made until you allow it on the page. The one write before that: at each start
the service creates and removes a small hidden test folder (`.dpd-probe-…`) in each library root, to
learn what the filesystem allows ([operator guide](docs/operator-guide.md)).

**First visit.** Open http://127.0.0.1:8787 within an hour of the first start. The page asks you to
make the **owner account**: a name and a password you sign in with from then on, on any device. (Late?
Restart the container and the offer is back while no account exists.) Then
three more screens: connect your media server (its address and an API key, tested before saving), pick
the device you watch on, and answer one question: **replace the files your TV can't play?** *No* only
lists them. *Yes* starts with one test film of each kind and waits until you say it played right.
Details: the
[user guide](docs/user-guide.md#first-run); every setting, running as your own user, upgrades and
backup: the [operator guide](docs/operator-guide.md).

From source: `go build -o playdocarr ./cmd/playdocarr && ./playdocarr serve` (Go 1.26; ffmpeg, ffprobe and dovi_tool on `PATH`
for file analysis, mkvmerge and mkvpropedit as well for fixes, hdr10plus_tool for the HDR10+ to HDR10 fix).

## Screenshots
<table><tr>
<td><img src="docs/screenshots/plan.png" width="400" alt="A plan for the Living room TV: the test copy of one kind waits for your check on the TV, and the next film of that kind waits for the answer"><br>A plan: one film of each kind is tested first; the rest wait for your answer.</td>
<td><img src="docs/screenshots/history.png" width="400" alt="Activity, History: a copy that waits for your check, an SRT file beside a film and an added E-AC-3 track, each with its checks and an Undo button"><br>History: every fix with its checks, your test answer and Undo.</td>
</tr><tr>
<td><img src="docs/screenshots/devices.png" width="400" alt="Devices: the Living room TV, the fixes it remembers as playing right, and the players seen on the media server"><br>Devices: what each device was seen to play.</td>
<td><img src="docs/screenshots/library.png" width="400" alt="Library: 9 files will not play directly, each with its reason and fix type"><br>Library: every file, its reason and its fix.</td>
</tr><tr>
<td><img src="docs/screenshots/cleanup.png" width="400" alt="Settings, Cleanup: hidden undone copies, one waiting until its date and one that can go now"><br>Cleanup: undone copies are deleted by a purge you start, or by themselves in a library where you agreed to it.</td>
<td><img src="docs/screenshots/share.png" width="400" alt="Settings, Share results: the report exactly as it would be posted, with no titles, paths or names"><br>Share results: opt-in, you see and post every report yourself.</td>
</tr></table>

Try it without a media server: `scripts/demo/run.sh` runs the real page on invented films
([demo](scripts/demo/README.md)).

## How it decides
For each file and your device it asks, in order: did this device already play this file directly
or transcode it (the server's own record)? Did it play files like it? What does the app's own
device report say? What does a curated profile say? The first that knows decides; when two
disagree the answer is "unknown" and nothing is changed. Then it picks the least lossy remedy and,
where the remedy depends on what is inside the file, reads the file first. Details: the
[user guide](docs/user-guide.md#where-the-evidence-comes-from).

## FAQ
**Does it delete or replace my files?** Not unless you choose it. Every library starts as *report only*;
*Keep both* only adds verified copies beside the originals. *Replace* puts the copy in the original's place
and deletes the original later, under strict conditions: [replacing originals](#replacing-originals).

**Does it re-encode video?** The lossless fixes rewrite the container and the HDR metadata, never
the picture. The lossy fix drops a Dolby Vision enhancement layer; it still does not re-encode
the base picture, and it runs only with your yes.

**How much disk space does it need?** A copy is about the size of its original, so a fixed film takes
twice its space until its original is deleted (with *Keep both*, for as long as you keep both). The page
says before a plan starts whether the copies fit, keeping a reserve you set free.

**Emby or Plex?** Both are supported. Each was tested on a real server with one device and
five files — less than Jellyfin, so reports from Emby and Plex users are welcome. Emby does not
tell HDR10+ from HDR10, so there a file that fails only because of HDR10+ is not found; the page
says so. On Plex use your account token, not the server's own one: that one cannot see what is
playing.

**Why not Tdarr or Unmanic?** They transcode a library by rules you write. PlayDocarr
starts from one device, finds only what that device cannot play, says why, prefers advice and
lossless fixes, and keeps the original unless you choose to replace it.

**My device is not listed.** It does not need to be: watch a few films and it learns from what
the device did. A curated profile makes the first report sharper — [add one](profiles/README.md),
or share what your players did ([how](docs/user-guide.md#sharing-what-your-players-did)).

## Replacing originals
With *Replace*, a fixed film stops taking its space twice. It is off by default.
- **How.** Answer *Yes, replace files* once, in the first run or in Settings; a single library can differ
  under *Show advanced*.
- **When.** Film by film (recommended): a film that is not seeding is replaced at once; one that still
  seeds, or that nothing can tell about, gets a copy beside it and is replaced after seeding ends. Or every
  film at once: seeding goes on from the hidden original. The page counts how many films are in each group.
- **Undo.** The original is held hidden beside the film for the days you choose. While it is held, undo
  gives it its name back.
- **Deletion.** The original goes by itself only when the days are up, this kind of fix is confirmed on your
  device, this very copy was seen playing directly there, no "something was wrong" is open, nothing else
  links to the original, and the copy still matches its recorded checksum. Otherwise it stays, and
  Settings → Cleanup says why.
- **Where it cannot.** Not in a library a torrent client seeds from directly, nor where the filesystem
  refuses a safe swap. On a mergerfs pool the swap is made on the disk that holds the film, and *Delete
  original* is not available. A changed file type, an added audio track and an SRT file always stay
  beside the original.

This is new. Its safety test passes in CI on ext4, XFS, Btrfs and mergerfs pools; on real hardware it has run
only on the project's own test bed. Start with one library, and keep the originals for a while.

## Documentation
- [User guide](docs/user-guide.md) — the screens, what the verdicts mean, what is safe.
- [Operator guide](docs/operator-guide.md) — install, every environment setting, mounts,
  security, upgrades.
- [Product specification](docs/product-spec.md) — every function and setting, and what is built.
- [Decisions](docs/decisions/) — why it is built this way.
- [Device profiles](profiles/README.md) — how to add your device.

## Built on
The image runs these programs, each a separate executable: [FFmpeg](https://ffmpeg.org) (LGPL-2.1-or-later, built in the image),
[MKVToolNix](https://mkvtoolnix.download) (GPL-2.0), and [dovi_tool](https://github.com/quietvoid/dovi_tool)
and [hdr10plus_tool](https://github.com/quietvoid/hdr10plus_tool) (both MIT) by quietvoid; the database is [modernc.org/sqlite](https://gitlab.com/cznic/sqlite). Thanks to their
authors. Every licence and notice: [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md), also inside the image at
`/usr/share/doc/playdocarr/`.

## Contributing
Device reports are the most valuable contribution: which device, which app, which file played
or did not. Code: one Go process, SQLite, the standard library preferred; `scripts/check.sh` must
pass. Media tools are separate programs, never linked. How to build and what a change must keep:
[CONTRIBUTING.md](CONTRIBUTING.md). A security problem: [SECURITY.md](SECURITY.md), not a public
issue. What changed: [CHANGELOG.md](CHANGELOG.md).
Reporting a problem: attach the diagnostics file (Settings → System → *Download diagnostics*, or
`playdocarr diagnostics`); it holds no paths, addresses, keys or titles ([what is in it](docs/operator-guide.md#reporting-a-problem)).

## Support
PlayDocarr is free, and nothing in it is locked behind a payment. If it helped, you can
[chip in through a monobank jar](https://send.monobank.ua/jar/9FtoYZptLF): Apple Pay, Google Pay or a card,
amounts in hryvnia, 2 % fee for a card issued outside Ukraine.

Licence: code GPL-3.0-or-later ([LICENSE](LICENSE)); device profiles and recipes CC0-1.0
([profiles/LICENSE](profiles/LICENSE)); shared player results CC0-1.0
([community-reports/](community-reports/README.md)). Not affiliated with Dolby,
Jellyfin, Emby or Plex.
