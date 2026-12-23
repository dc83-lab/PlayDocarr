# Demo harness

Runs the real web page on invented data, with no media server and no media
files, for screenshots, design reviews and trying the page out. Works on
macOS and Linux; needs Go and curl.

```sh
scripts/demo/run.sh        # then open http://127.0.0.1:8787; Ctrl-C stops it
```

What it starts, all on loopback and in one temporary directory under `/tmp`
that Ctrl-C removes (taken with symbolic links resolved, so on macOS it
shows as `/private/tmp/dpd-demo.…`: the library roots, the seeded placement
settings and the files' local paths then agree, and the undo confirm row
names the library's retention days):

- **A fake Jellyfin** on `127.0.0.1:8096` (`go run ./scripts/demo`): an
  invented library of 17 films and episodes chosen so that every verdict and
  remedy shows up, and three connected players, one of them transcoding
  right now. It answers only what the doctor asks a real Jellyfin; any other
  request is logged as `unknown request`. The same port serves a fake
  Radarr, Sonarr and qBittorrent under `/radarr`, `/sonarr` and
  `/qbittorrent`, answering reads only.
- **A seeded database** (`go run ./scripts/demo -seed DIR`): the TV named
  "Living room TV" as the current device, finished, lossy and queued file
  analyses, two plans made by the real plans service, a device memory,
  History, two reported problems, work and placement settings, and
  notifications set up but off. The seed also writes an empty sparse
  stand-in for each library file under `DIR/media`, so the stored analyses
  apply to the report; they take no disk space.
- **`playdocarr serve`** on `127.0.0.1:8787` with file analysis and fixes on, so
  their screens show as they do on a working install, stage 3 fixes included
  (`PLAYDOCARR_SRT_FIX=on`; the ffmpeg stand-in lists an eac3 encoder), so no
  "off" line shows for the added audio track or SRT subtitles. The media
  tools are stub scripts in the temporary directory (`demo -stubs DIR`) that
  answer only a version question and ffmpeg's encoder list and fail any
  other call, and the fake media server always reports
  someone watching, so both workers stay paused: nothing reads or writes a
  file, and no result is faked. After start the script builds one report
  for the current device.

What each screen shows:

- **Home**: the verdict and, as its main card, two open questions —
  the test copy of The Quiet Orchard waiting for "did it play right?" on the
  TV (with "Fix the remaining 1 anyway, untested"), and the agent's plan
  whose lossy film waits for your yes. The "Player results to share" card
  reminds of the player results the shipped profiles do not cover (the
  Kitchen Tablet's), with a link to Settings → Share results.
- **Report** (`#/report`): what the check found for Living room TV; the
  choice links to the two open plans instead of offering a new one; films
  that no plan holds yet can still be planned from there.
- **Plans**: the owner's test-first plan (one test film of the Dolby Vision
  kind, one film held for its answer) and the assistant's plan for Northern
  Static, which loses the enhancement layer.
- **Library**: every film with its verdict, remedy and evidence; Glass
  Harbour still waits for file analysis.
- **Activity**: the waiting test card. History has two undone copies, each
  with the date its hidden copy goes (Paper Moons, The Quiet Orchard), one
  fix that failed verification (Saltwater Rooms), and the three stage 3
  fixes, each with the count of passed checks from the check report its
  recipe writes (History shows "N of N checks passed"; the checks
  themselves, and the SRT's approval of its loss, are in the fix's API
  record, `GET /api/v1/fixes`, not on the page) and offered "Undo this
  fix" (its confirm row shows on click, with the movies library's retention
  days; nothing is undone unless you confirm;
  confirming on Linux hides the copy's empty stand-in in the temp dir as a
  real undo does, while on macOS the undo is refused with nothing moved, as
  the doctor changes library files only on Linux):
  Lantern Street remuxed to MKV (every stream identical), Ember and Ash
  with an added E-AC-3 5.1 track (whose copy shows Radarr's rescan
  confirmation), and Velvet Frequency with an SRT sidecar. The fake media server lists
  each copy as a second version of its film and the SRT as an external
  subtitle of its film, as a library scan after the fix does, so History
  shows each copy's tile (one title with the original, the original playing
  by default) and no "Not in the latest scan yet"; Library lists the two
  copies, and Velvet Frequency's result points to the SRT this service made.
  The remux and the sidecar are each the remedy the report gave its film,
  before the fix, on the analysis it rests on:
  Lantern Street is a QuickTime file whose streams the TV plays, and Velvet
  Frequency was seen converted for its first ASS track. The added track is
  not: the TV's bundled profile plays TrueHD and has not checked DTS, so its
  report offers the added track for no film: Library and Report show Ember
  and Ash as "Plays directly" while History lists its added-track fix.
- **Devices**: Living room TV bound to its Jellyfin app, the bundled
  profile, and one kind it remembers as confirmed (HDR10+ to HDR10). Under
  "Players seen on your media server" both the TV's app and the Kitchen
  Tablet's app are confirmed as yours (films open in their own app); no
  bundled profile describes the tablet.
- **Settings**: fix hours with a Sunday break, lossless consent, the movies
  library writing copies next to originals and approved for added audio
  tracks, notifications off.
  - **Connections**: Radarr, Sonarr and qBittorrent connected with invented
    keys on the fake's port, each with an ok check and the version it
    reported (run.sh presses "Test again" once at start). Radarr's and
    Sonarr's path map reads `/media=` followed by the temp dir's `media`
    folder: the map turns an *arr path into this machine's path, and on this
    machine the library is the temp dir's, so no shorter rule exists. qBittorrent has
    one torrent still seeding (Ember and Ash) and one stopped; the page shows
    seeding holds only for a library that replaces originals.
  - **Cleanup**: one undone copy eligible now (The Quiet Orchard, past the 14
    retention days) and one waiting with its date (Paper Moons). No library
    purges by itself; the purge button still needs your click, and the demo
    never presses it.
  - **Share results**: preparing shareable results is on, so the page
    previews a report of two players (the TV, covered by the bundled
    profile, and the Kitchen Tablet's app, not covered by any) and the JSON a
    person would post. Nothing is sent: the demo has no network.

`DEMO_LISTEN` and `DEMO_FAKE_ADDR` change the two addresses.

## The new-user journey

The demo is always mid-way: set up, with a test film waiting for its answer. To see every step of set-up and
every state of Home, start it with an address for the views and open the list they serve:

```sh
DEMO_VIEWS=127.0.0.1:8788 scripts/demo/run.sh   # then open http://127.0.0.1:8788/demo/
```

A view is the same page with a few API answers changed on the way (`journey.go`): a server with nothing set up,
the consent card with and without enough space, tonight, the morning after, fixes off, an error, another role.
Nothing is written: the clicks that lead to the next screen show it, any other is refused with a message. The
views share one state, so open one at a time. Their numbers and films are invented, the replacing disk too.

The documentation's screenshots (`docs/screenshots/`) come from the running
demo, with headless Chrome:

```sh
scripts/demo/shots.py http://127.0.0.1:8787 docs/screenshots
```

Headless Chrome on macOS does not make a window narrower than about 500
pixels. For a phone width, frame the page in a 390-pixel `<iframe>` and crop.

`go test ./scripts/demo` checks that the fake still answers everything the
Jellyfin adapter and the three connectors ask, that the seed fills every
screen as listed above (History's stage 3 rows and their undo, the cleanup
list's eligible and waiting copies, the connected connectors, the sharing
preview — each read through the API as the page reads it), and that the
report with forecasts off still matches its golden file.
