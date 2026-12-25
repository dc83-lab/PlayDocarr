# Operator guide

How to install, configure and run PlayDocarr. What the screens mean: [user guide](user-guide.md).

## Requirements
- Linux, amd64 or arm64; Docker or a Go 1.26 toolchain.
- A Jellyfin, Emby or Plex server reachable over HTTP, and a key for it (read access is enough;
  which key for each: [Keys per server](#keys-per-server)). Jellyfin is tested on a real server;
  Emby and Plex were tested on a real server with one device and five files.
- For file analysis: the library mounted read-only, `ffmpeg` and `dovi_tool` (both in the image).
- For fixes (optional): the library mounted **read-write** and writable by the container's user
  (65532 unless you run it as your own user, below), and `mkvmerge` and `mkvpropedit` (MKVToolNix, in the image). A read-only mount keeps the service report-only.
- For the HDR10+ → HDR10 fix (on by default, `PLAYDOCARR_HDR10PLUS_FIX=off` turns it off): `hdr10plus_tool`
  on `PATH` (in the image) or named by `PLAYDOCARR_HDR10PLUS_TOOL`. Without it every other fix still runs.
- For the remux to MKV (on by default, `PLAYDOCARR_REMUX_FIX=off` turns it off): the analysis and fix tools
  above — file analysis starts only with `ffmpeg` and `dovi_tool`, fixes only with `mkvmerge` and
  `mkvpropedit` as well, even though the remux itself runs none of the last three — and `ffprobe`
  (all in the image). Its file analysis has kind `remux` and reads only the container and the streams
  (ffprobe); `GET /analyses` gives each such record `remux_refusal` when the file may not be remuxed,
  and the report then shows the file type finding as report only, with that reason.
- For the added compatible audio track (on by default, `PLAYDOCARR_AUDIO_FIX=off` turns it off): the same
  tools as the remux, and an `ffmpeg` that lists the `eac3` encoder (`ffmpeg -h encoder=eac3`; the
  image's does). Without that encoder the fix stays off and `GET /fixes` lists it under
  `worker.remedies_off` with code `tools_missing`. Its file analysis has kind `audio` and reads only
  the container and the streams (ffprobe); `GET /analyses` gives each such record `audio_refusal` when
  the file cannot take the track. It runs only in a library whose `add_audio_tracks` is on (Settings →
  Libraries, owner only); in any other, a named request is refused `library_not_approved`, and the fix
  queue checks it again when the fix starts. That approval covers every film in the library: a plan item
  of class `additive` (with `adds`, what the track is) is approved as a lossless one is, and the direct
  route queues it without `approve_lossy`. One that waits on a plan in a library not approved has the
  waiting reason `library_not_approved` and goes on once the library is approved (checked every minute).
  The copy is always written beside the original, never in its place.
- For SRT subtitles beside the film (off by default, `PLAYDOCARR_SRT_FIX=on` turns it on): `ffmpeg` and
  `ffprobe` (in the image). Its file analysis has kind `subtitle` and reads only the container and
  the streams (ffprobe); `GET /analyses` gives each such record `subtitle_refusal` when the file has
  no track an SRT may be made from. The words are checked cue by cue when the SRT is made. Each film needs a person's approval (a plan item of class
  `lossy` whose `loss` names the styling; the direct route needs `approve_lossy`). The SRT file is
  written beside the film and never over a file that already has its name. When nothing says which of
  a film's tracks was on, its `subtitle_burn_in` finding carries `subtitle_choices`, and the owner
  picks one with `PUT /api/v1/settings/subtitle-tracks/{id}` (`{"index": N, "report_id": "…"}`, `id` =
  the file's source id) or clears it with `DELETE`; both are in the audit journal. The pick is kept in
  the database with the file's size, modification time and streams, and dropped once they change.
- With Emby: Emby does not tell HDR10+ from HDR10, so files that only fail because of HDR10+ are not
  found. `GET /settings` says so (`media_server.capabilities.reports_hdr10plus` is `false`), and Home,
  the report and Devices show it in one line.
- Disk: the database is small; analysis scratch needs a few MB per file; a fix needs free scratch
  space of 1.75 × the file's size and the copy's size on the library disk above the floor.
  **The space factor** (Settings → Schedule & storage, `scratch_reserve_factor`, 1–10, default 1.75) is what a
  fix must find free, as a multiple of the original, where scratch and the library share a
  filesystem. The service also measures what each fix really used (scratch and beside the original,
  at its peak) and, once 3 fixes of the same recipe have finished, checks with 1.1 × the largest
  peak of the latest 20 of them when that is above your setting (at most 10 ×). It only ever raises
  the need, never lowers it below the setting. A refused fix says which factor it used and why
  ("reserve 2.2 × the file: 1.1 × the largest peak (2 ×) of the last 3 fixes of this kind …"); to
  run it, free space or move scratch, rather than lowering the setting, which the learned factor
  would override anyway. With scratch on another filesystem the fixed shares per disk apply.
  A conversion paused after its convert finished keeps the converted video in
  `<scratch>/dpd-kept-<fix id>` until the fix ends (below); a reused kept stream counts as the fix's
  own space in the check, and the measured peak includes the kept folder.
- How long a fix takes: no picture is re-encoded by the lossless recipes, so the time is mostly
  reading and writing the film. A conversion reads the original twice in full (the convert, then
  one read for its picture timeline and digest together), writes the copy once (the mux) and reads
  the copy once in full for its timeline and digest; the sample pictures are decoded at five
  points only. Activity shows each stage's seconds; after 3 fixes of a recipe the page estimates
  the time from them.
- A pause no longer throws a conversion away. When an attempt stops after its convert finished
  (playback starts, the work window closes, a blackout, a shutdown), the converted video stream —
  and the original's timeline and digest, when that read had finished too — stay in the fix's kept
  folder on the scratch disk, never beside the original, with a manifest: the original's path,
  device, inode, size, modification and change time, the recipe and its revision, every tool's version and the
  stream's SHA-256. The next attempt of the same fix reuses them only when every field still
  matches and the stream's SHA-256 is read again and still matches (stage `reuse`); otherwise it
  discards them and starts over. The copy is verified in full on every attempt. The folder is
  removed when the fix is published, fails for good, is refused or cancelled, and at every start
  for fixes no longer queued. The change time is read on Linux and macOS; elsewhere nothing is
  kept.

## Run with Docker
The published image is `ghcr.io/dc83-lab/playdocarr` (amd64 and arm64); a version tag
such as `:1.2.0` lets you choose when to upgrade. A `compose.yaml` example is in the
[README](../README.md#quick-start).
```
docker run -d --name playdocarr --restart unless-stopped \
  -p 127.0.0.1:8787:8787 \
  -v playdocarr-data:/data \
  -v /srv/media:/media:ro \
  -e PLAYDOCARR_LIBRARY_ROOTS=/media \
  -e TZ=Europe/Paris \
  ghcr.io/dc83-lab/playdocarr:latest
```
To build the image yourself: `docker build -t playdocarr .` in a checkout, then use
`playdocarr` as the image name.

The image runs as an unprivileged user (65532) and listens on `0.0.0.0:8787` inside the
container. To reach it from other machines, publish the port beyond loopback. Beyond loopback every
request needs a credential: on the first start without `PLAYDOCARR_API_TOKEN` the first visit to the page
makes the owner account (a name and a password) within the hour, and the service prints a one-time
**setup code** to its log (`docker logs playdocarr`) that signs in once instead (see "Signing in to the web
page").

If the media server sees the library under another path (`/data/movies` there, `/media/movies`
here), set `PLAYDOCARR_PATH_MAP=/data=/media`. Several pairs are separated by `;`.

### Running as your own user
By default the container runs as uid and gid 65532, so a fixed copy is owned by 65532 and the
library must be writable by it. To have copies owned like the rest of the library, run the
container as the user and group that own the library: `--user 1000:1000` (Compose: `user:
"1000:1000"`), with the numbers `id` prints for that user on the host.

- **Data folder.** The image's `/data` belongs to 65532, and a new named volume copies that
  owner. With `--user`, mount a folder that user owns instead: `mkdir playdocarr-data` as that user,
  then `-v "$PWD/playdocarr-data:/data"`. An existing volume can be handed over once with
  `docker run --rm -v playdocarr-data:/data alpine chown -R 1000:1000 /data`.
- **What the library needs.** For report only and file analysis: read access to every file
  (a `:ro` mount is enough). For fixes: on each library folder where a copy may appear, the right
  to create a file and to rename within that folder (write and execute on the folder); the
  originals themselves are only read. The service never changes owner or mode of a library file.

### Time zone
Fix hours and breaks are read on the server's clock in the zone `TZ` names (`TZ=Europe/Paris`).
The image's default is UTC, and the zone data is built into the binary, so any IANA name works
without zone files in the container. An unknown name is logged at start and UTC is used.
*Settings → Schedule & storage* shows the server's current time and zone next to the fix hours.

### The probe folder in every library root
At each start, and when you press *Check again* in Settings, the service creates one hidden
folder named `.dpd-probe-<random>` in every library root of `PLAYDOCARR_LIBRARY_ROOTS`, tries the
no-overwrite and exchange renames on a few small files of its own inside it, and removes it. This
happens in report-only mode too: the result is what decides whether copies can be offered on that
filesystem, and union and network filesystems often refuse renames the disk underneath supports,
so only a trial on the mount itself answers it. On a read-only mount the folder cannot be created,
the probe says so, and the library stays report-only. A probe a crash interrupted leaves its
folder; the next start removes it if it holds nothing but the probe's own files, and otherwise
leaves it and logs why.

## Memory
The service reads the container's memory limit at start and gives the Go runtime a soft target of 60 % of it,
so its garbage collector works harder as the heap nears that, leaving room for ffmpeg and the other media tools
it runs (they count against the same limit); the start-up log says so. It is a target, not a cap: live data
above it is still kept. `GOMEMLIMIT`, when set, wins. A check's memory does not grow with the film's length
except for the per-packet timestamps: each file is read once for every stream's timeline, so the timestamps of
all streams of both files are held together, 8 bytes a packet (a two-hour film with one TrueHD track is about
8 million packets a file, some 130 MB for the pair). Each list is compared in place, with no second copy; only
a list out of presentation order (a picture track's, as a rule) is sorted in a copy.

## Environment settings
Read at start. What is saved in the web page (the media server, the Telegram token) wins over these and applies
without a restart. `PLAYDOCARR_FORECAST` is the exception: set, it wins over the page's switch. Full list with defaults: Settings → System (*Show advanced*) → *Container settings* in the page, or the
[product specification](product-spec.md#3-settings).

| Variable | Default | Purpose |
|---|---|---|
| `PLAYDOCARR_LISTEN` | `127.0.0.1:8787` (image `0.0.0.0:8787`) | Address of the page and API. |
| `PLAYDOCARR_API_TOKEN` | — | Owner token for page sign-in and API. Optional: without it (and without an owner account), off loopback, the first visit makes the owner account within the hour. Its holder is an owner; give agents their own named token (below). |
| `PLAYDOCARR_ACCOUNT_SETUP` | `off` | `on` opens the first-visit set-up at this start even though an owner account or token exists: the way back in after a forgotten password. Remove it once the account is made. A value other than `on`/`off` fails the start. |
| `PLAYDOCARR_DATA_DIR` | `data` (image `/data`) | Database and scratch. Holds the media-server key unencrypted. |
| `PLAYDOCARR_PROFILES_DIR` | `profiles` (image `/profiles`) | Curated device profiles. |
| `PLAYDOCARR_MEDIA_SERVER` | `jellyfin` | `jellyfin`, `emby` or `plex`. |
| `PLAYDOCARR_MEDIA_URL`, `PLAYDOCARR_MEDIA_TOKEN` | — | Server address and key, if not entered in the page. Older `PLAYDOCARR_JELLYFIN_URL` / `PLAYDOCARR_JELLYFIN_API_KEY` still work. |
| `PLAYDOCARR_WATCH_PLAYBACK` | `on` | Record how files are delivered; also tells the idle rule when someone watches, and records what the server saw of a test copy on its device and prompts the person once — it never passes a test. Also records the first direct play of a replaced copy whose original is held. |
| `PLAYDOCARR_LIBRARY_ROOTS` | — | `:`-separated directories file analysis may read. Empty = analysis off. |
| `PLAYDOCARR_PATH_MAP` | — | `server_prefix=local_prefix;…` |
| `PLAYDOCARR_ANALYSE` | `on` | `off` stops file analysis. |
| `PLAYDOCARR_FIX` | `on` | `off` stops fixes. When on, nothing is written until the lossless consent is given and a library is set to side by side. |
| `PLAYDOCARR_HDR10PLUS_FIX` | `on` | `off` stops the HDR10+ → HDR10 fix: a copy without the HDR10+ dynamic metadata, picture unchanged, for players that refuse HDR10+ but play HDR10. On by default since it direct-played on a real device (2026-12-07); the profile 7 fixes do not depend on it. A value other than `on`/`off` fails the start. While off, `GET /fixes` (`worker.remedies_off`), `GET /health` (`fixes.remedies_off`), the Activity screen and `playdocarr fixes` say so, and HDR10+ files are not read for analysis. The same holds while `hdr10plus_tool` is missing. In both cases reports show the HDR10+ finding as report only (the fix cannot run on this server now), agents and plans are not offered it and never wait for its analysis, and a named analysis or fix request is refused `remedy_off` with the reason; the stored report is unchanged, so turning the fix back on offers it again. |
| `PLAYDOCARR_HDR10PLUS_TOOL` | `hdr10plus_tool` on `PATH` | The HDR10+ fix's tool. Optional: without it only that fix is off (code `tools_missing`), and the start log says so. |
| `PLAYDOCARR_REMUX_FIX` | `on` | `off` stops the remux to MKV: every stream copied bit for bit into a Matroska copy beside the original, for a file whose only stop is its file type on a profile that lists `mkv`. On by default since its copy direct-played on a real device where the original did not. Always side by side, never a replace, whatever the library's originals choice. A value other than `on`/`off` fails the start. While off, `GET /fixes` (`worker.remedies_off`, code `switched_off`), `GET /health` (`fixes.remedies_off`), Settings → Schedule & storage, the Activity screen and `playdocarr fixes` say so, files are not read for a `remux` analysis (one queued before a restart fails with the reason instead), and every report — saved before or after — shows the file type finding as report only, so no recommendation, plan, dry run or agent answer offers or waits for the remux. |
| `PLAYDOCARR_AUDIO_FIX` | `on` | `off` stops the added compatible audio track (remedy `add_eac3_track`, plan class `additive`): every stream copied bit for bit into a Matroska copy beside the original, plus one E-AC-3 track made from its DTS or TrueHD track and set as the default, for a Matroska file whose only stop is its sound on a profile that lists `eac3` and `mkv`. On by default (owner 2026-12-12): nothing runs before a person approves a library for added tracks, and that approval is off by default. Also needs ffmpeg's `eac3` encoder (else code `tools_missing`) and a library whose owner set *Add compatible audio tracks* (`add_audio_tracks`; else refusal `library_not_approved`), which covers every film in it. Always side by side, never a replace. A value other than `on`/`off` fails the start. While off, `GET /fixes` (`worker.remedies_off`, code `switched_off`), `GET /health`, Settings → Schedule & storage, the Activity screen and `playdocarr fixes` say so, files are not read for an `audio` analysis, and every report shows the audio finding as report only. |
| `PLAYDOCARR_SRT_FIX` | `off` | `on` runs the SRT sidecar (remedy `srt_sidecar`, plan class `lossy`): an SRT file made by ffmpeg from the film's ASS/SSA subtitle track and written beside the film as `<film>.<language>[.forced].srt`, for a film whose subtitle track shown by default is in a format the profile lists under `subtitle_burn_in`, or one the media server converted for its subtitle format: then from the track that playback had on, or the one the owner picked. Such a film is report only when another track could have caused the conversion and neither the playback nor a pick says which. Plex gives no transcode reasons, so there only the track shown by default counts. Lossy — the styling goes, the text and timing stay — so each film needs a person's approval. The film is not touched; an existing file of that name is refused, never written over. Off by default until it has been checked on a real device. A value other than `on`/`off` fails the start. While off, `GET /fixes` (`worker.remedies_off`, code `switched_off`), `GET /health`, Settings → Schedule & storage, the Activity screen and `playdocarr fixes` say so, files are not read for a `subtitle` analysis, and every report shows the subtitle finding as report only. |
| `PLAYDOCARR_FORECAST` | — (the setting decides) | Whether the service asks Jellyfin's dry run, inside the work window, how files would play on a player whose app sent its device report. No stream is opened. Not set: the stored setting decides — off until the owner turns it on in Settings → Schedule & storage or with `PUT /api/v1/settings/forecast` `{"enabled": true}`; it applies without a restart. `on` or `off` here fixes the value: the page shows the switch read-only and names the variable, and the `PUT` is refused with 409 `set_by_environment`. `GET /api/v1/settings/forecast` and `playdocarr forecast status` say which of the two decided. With it on, a fix for a player waits for Jellyfin's answer or for the film being played there. A value other than `on`/`off` fails the start. |
| `PLAYDOCARR_FORECAST_EVERY` | `5s` | Least time between two such questions; minimum `1s`. |
| `PLAYDOCARR_ALLOW_UNTESTED_SERVER` | `off` | `on` lets fixes run against a media-server version this release was not tested with ([Tested media-server versions](#tested-media-server-versions)). Off, such a server gets reports, file analysis and forecasts, and every fix is refused with `server_version_untested`. |
| `PLAYDOCARR_SCRATCH_DIR` | `<data>/scratch` | Temporary files of analysis and fixes. Never inside a library root. |
| `PLAYDOCARR_FFMPEG`, `PLAYDOCARR_FFPROBE`, `PLAYDOCARR_DOVI_TOOL`, `PLAYDOCARR_MKVMERGE`, `PLAYDOCARR_MKVPROPEDIT` | on `PATH` | Media tool executables. mkvmerge (90 or newer) and mkvpropedit are needed only for fixes. The image bundles ffmpeg 9.1; the remux to MKV and the added audio track need ffmpeg 9.1 or newer — with 8.0 their copies come out with shifted timestamps, fail the check and are discarded, so those two fixes never finish (decision 2026-12-10-ffmpeg-9-1). |
| `PLAYDOCARR_SERVER` | `http://127.0.0.1:8787` | For the CLI and `playdocarr mcp`: which service to call. |
| `PLAYDOCARR_TELEGRAM_TOKEN` | — | Telegram bot token for notifications, if not saved in the page (a saved one wins). |

### Tested media-server versions
Each release lists the media-server versions it was tested with, as major.minor; any patch of a
listed one counts as tested. This release: Jellyfin 10.11 and 12.4, Emby 4.10, Plex Media Server 1.43.

On any other version — or one the server does not say, or says in a form that cannot be read — the
service still makes reports, analyses files and asks forecasts, but **refuses every fix** with code
`server_version_untested`: a new request (`POST /fixes`), a plan approval (the page, the API, an
agent, a Telegram button), and each queued fix again right before it starts, so a server upgraded
while fixes wait holds the queue (`GET /fixes` → `worker.waiting.reason` `server_version_untested`)
instead of running them. Nothing queued is dropped; the queue goes on once the version is tested or
allowed. The version is asked of the server each time; if it does not answer, the one it said last
decides. Settings → Connections and `GET /settings` (`media_server.version`, `version_tested`,
`tested_versions`, `untested_allowed`) show it, and Home says it in one line.

`PLAYDOCARR_ALLOW_UNTESTED_SERVER=on` lets fixes run anyway. What that risks: a fix's checks prove the copy
itself (frames, duration, tracks, Dolby Vision profile), but what happens next is the media server's —
whether its scan lists the copy as a second version of the same title or as a title of its own, which
version it plays by default, whether it keeps the ids the service follows. Those rules were measured
only on the tested versions; another one may group or scan the copy differently, so a copy may show
as a separate film or not be offered to your device until you change it by hand. The original is
never touched either way, and undo works as on a tested version. Prefer moving to a tested version;
if you test another one, the contributors' section of this guide says how to send the result.

## Outbound connections
Sharing player results opens none: the person posts the report from their own browser (see
*Shared player results*). Notifications are off by default. When they are on, the service only connects out; **no inbound
port is needed** for them:
- **Telegram:** `https://api.telegram.org` — the bot long-polls `getUpdates`, sends with
  `sendMessage`, edits its own decision messages (`editMessageText`, `editMessageReplyMarkup`) and
  answers button presses (`answerCallbackQuery`). Only one program may poll a bot: if another one does, the page says so.
  A webhook set on the bot stops polling; the page says so too.
- **Webhook:** the one address saved in the page (Discord, ntfy, Gotify, Apprise or your own).
  LAN and loopback addresses are allowed, link-local and cloud-metadata addresses are refused.
  Each event is tried up to three times with the same `id`, so a receiver can drop repeats.
- **Event kinds** you can switch (all ticked by default; a saved list keeps what it names):
  `finding`, `job_done`, `job_failed`, `purge` and `seeding` — copies waiting for seeding to end
  before they replace their originals, and waits that ended, as one batched message (titles only;
  the torrent name only with paths allowed). `seeding` concerns only libraries that replace originals film by film;
  `GET /api/v1/seeding` (read role; the torrent name only for the owner) and `playdocarr seeding` list the
  same waits, and the agent `status`
  counts them. `arr_warning`, decisions and the test are always sent.
- **Radarr and Sonarr** (optional, Settings → Connections): with every report the service reads,
  in the background, which library files each instance manages (Radarr `GET /api/v3/movie`,
  Sonarr `GET /api/v3/series` and `GET /api/v3/episodefile` per series, four series at a time),
  translating their paths with the instance's path map, and reads an item's history (`GET
  /api/v3/history`) only when it needs to know which download a file was imported from. A report
  waits for these reads a few seconds at most; each instance keeps its last good list until a
  newer read succeeds. An instance that does not answer never fails a report: the report says
  once "Radarr could not be read: unreachable" (or `key_refused`, `not_this_kind`,
  `bad_path_map`), or `still_reading` for a large library whose read has not ended, adding "its
  last list is used" when there is one. Editing an instance's address, key or path map, or
  removing it, drops its list at once.
  With "rescan after a fix or undo" on (the default), after a fix finishes, after a copy later
  takes its original's place, and after an undo, the instance that manages the file is sent one
  `RescanMovie` or `RescanSeries` command (`POST /api/v3/command`) — the only change the service
  makes in Radarr or Sonarr — and the item is read again once the command ends (two minutes at
  most). The fix records which file the *arr manages now (`arr_rescan` in `GET /fixes`). If it
  took the copy as its file, lost the file, or names another one, the fix shows a warning and an
  `arr_warning` notification is sent (always, like a decision); nothing is changed in the *arr
  — check the item there.
  When a copy took its original's name, or such a replace was undone, the *arr must also describe
  the file that is there now, or it keeps showing the old file's streams (and its old size, which a
  custom format with a size condition reads). Its size and `mediaInfo` (video codec, dynamic range, audio codec and channels) are compared
  with the file as the service read it; a copy kept beside its original is not compared, since the
  managed file never changed. A difference is the same warning, naming both values:
  `not_reread` — the *arr still has the old size, so it did not read the file again: use *Refresh &
  Scan* on the film or series there; `stale_media_info` — the size is right but the streams are the
  old file's: an *arr reads a file again only when its size changed, so *Refresh & Scan* may not
  clear it; the *arr shows the old streams until it reads the file again. An *arr that tells no
  `mediaInfo` is compared by its size alone: when the sizes match there is no warning and the fix
  says `stream_data: not_told`. A profile 7 and a profile
  8.1 file carry the same range name there (`DV HDR10`), so for that fix the size is what tells.
  A rescan that fails or times out is a code on the fix; the fix stays
  done. It runs beside the fix worker and never holds the next fix back.
  With "import hint" on (off by default) the instance may call this service when it imports a
  file: in Radarr or Sonarr → Settings → Connect → Webhook, tick "On Import" only, method POST,
  URL `http(s)://<this service>/api/v1/hooks/arr/<id>` (the instance's `webhook_path`), username
  `dpd` and the webhook password shown once when the hint is first switched on (a new one with
  `new_webhook_secret`). That address needs no token — only that password, which opens nothing
  else — and answers 404 while the hint is off, so the *arr must reach the service over the
  network. An import is only a hint: two minutes after the first one not yet read (imports in
  between join it) the library is read again for the default device, the notifications tell only
  the imported files' findings, and when file analysis is on the imported files that need it are
  queued for analysis. It never starts a fix, and the work window and the seeding hold apply as
  always. The last call per instance (Download, Test, or why it was refused: `wrong_secret`,
  `bad_request`, `no_file`, …) is shown on the connection as `last_hint`.
- **qBittorrent** (optional, Settings → Connections, "hold while seeding" on by default): read
  only — login, `GET /api/v2/torrents/info` and `GET /api/v2/torrents/files`; never a torrent
  action. It tells whether an original is still seeding, in this order: (1) the Radarr or Sonarr
  import record of the file names its torrent, and qBittorrent's state of that torrent decides
  (seeding or still downloading holds; stopped, or removed from qBittorrent, is not seeding —
  even while another link to the file exists); (2) with no import record (a manual import, pruned
  history), a torrent holding a file of the same name and size can only hold, never release;
  (3) otherwise the link count, as without connectors. A connector that does not answer is
  "not known", never "not seeding": the next signal can still hold, but while qBittorrent cannot be
  read one link releases nothing, and the page names the failure. The
  replace after seeding (`wait for one link`) still needs two quiet scans in a row; a film that is
  not seeding when its fix starts is replaced at once, on one such answer; the originals
  list and the fix say which signal held the original. Without qBittorrent nothing changes.

### Setting up Radarr, Sonarr and qBittorrent
All optional; with none set the service behaves exactly as without them. The owner sets them in
Settings → Connections (or `PUT /api/v1/settings/connections`); `playdocarr settings connections` shows
them. Each card is tested before it is saved: Radarr or Sonarr must answer `GET
/api/v3/system/status` as that kind; qBittorrent must accept the login or key and answer
`app/version`. A refused test saves nothing and answers a code (`key_refused`, `not_this_kind`,
`unreachable`, `ip_banned`, `bad_path_map`, …). Each card shows its last check (time, ok or the
code). Keys, the qBittorrent password and the webhook password are stored like the media-server
key and never returned (`*_set` flags only).

1. **Radarr or Sonarr**: kind, a name (several instances may be set, for example a 4K one), the
   address (`http://radarr:7878`, `http://sonarr:8989`) and the API key from its Settings →
   General → Security.
2. **Path map**, only when the *arr sees the files under other paths than this service:
   `arr_path=path_here`, several separated by `;` — the `PLAYDOCARR_PATH_MAP` syntax, but per instance.
   Example: Radarr's container mounts the films at `/movies`, this service at `/library/films` →
   `/movies=/library/films`. A file the *arr names outside every mapped prefix is simply not
   matched (no rescan, no import record); a wrong map shows up as the report note
   `bad_path_map` or as files with no *arr.
3. **Webhook** (only if "import hint" is on): paste the address, username and password the card
   shows into Radarr or Sonarr → Settings → Connect → + → Webhook, tick **On Import** only, and press
   its Test — the card's `last_hint` then says `Test`, ok.
4. **qBittorrent**: the Web UI address (`http://qbittorrent:8080`) and either a username and
   password, an API key (qBittorrent 5.2 and later, Options → Web UI), or none when qBittorrent
   lets this address in without a login. Too many failed logins make qBittorrent ban the address
   (`ip_banned`); the service logs in again at most once per call.

What the service **never** does to them: delete, move or rename anything; change monitoring;
start a search or a download; pause, resume, delete, recheck or move a torrent; change any of
their settings. The rescan command (while its switch is on) and the qBittorrent login are the
only calls that change state there.

On SIGTERM or SIGINT the service stops taking requests, stops the bot and drops undelivered
notifications; it never delays a shutdown for them.

## Keys per server
- **Jellyfin:** Dashboard → API Keys → +.
- **Emby:** Dashboard → Advanced → Security → API Keys → New API Key.
- **Plex:** the account token. In Plex Web open any item → ⋯ → Get Info → View XML; the address
  ends in `X-Plex-Token=…` — copy that value. The server's own token (`PlexOnlineToken` in the
  server's `Preferences.xml`) reads the library but cannot see what is playing (Plex answers 403);
  the page warns when it gets that. Treat the account token like a password: it is your account's
  token.

## Security
- Everything stays local: no telemetry, no cloud relay.
- The data directory holds the media-server key unencrypted; give it the permissions of a secret.
- The Telegram token, webhook address, signing secret, header value, ntfy topic and Gotify token
  are write-only through the API (it says only whether each is set) and never appear in logs,
  errors or the stored channel status. They are stored unencrypted in the data directory, like
  the media-server key.
- The service never writes to the media server, never changes a library file's data and never renames
  over one. The one deletion of a finished file is the retention purge (below), which a person starts,
  or the library's
  purge consent starts: its own undone copies, and originals whose copy took their place, under the rules
  below. The one new file is a fix's copy: built under a hidden
  `.dpd-partial` name, verified (frames, duration, timestamps, tracks, Dolby Vision profile, decoded
  sample pictures; in a Matroska copy also that its track list comes before the media data), then
  given its final name next to the original with a call that fails rather than overwrite, or, in a library
  that replaces originals, exchanged with the original in one atomic step.
  Replacing originals is on since 1.1, but no library does it until its owner chooses it: every
  library starts as `report_only`. The switch is a constant in the code (`placement.ReplaceGateOpen`), not
  an environment
  variable or setting. In a build where it is off, the replace choice and *Delete original* answer 409
  `replace_gate_closed`; the undo of a replace works either way.
  See "What happens to the original" below.
- Undo of one fix (`POST /api/v1/fixes/{id}/undo`, the web page's *Undo this fix*, `playdocarr fix undo`,
  the agent tool `undo_fix`) moves the service's own copy to a hidden name beside it,
  `.<copy name>.dpd-undone-<job>`, with a rename that fails rather than overwrite; an original next to it is
  not touched. Where the copy had taken the film's name, the two are exchanged back (op `undo_replace`): the
  original gets its name again and the copy the hidden one. That works only while the original is still
  held. The hidden copy stays on disk until a retention purge deletes it, after the
  library's retention days (below).
  Every step is journaled (`playdocarr journal`, op `undo_keep_both` or `undo_replace`); an undo a restart interrupted is
  finished at the next start. An undo is refused while a fix runs on the same library root, or while
  the retention purge reads a name of the same fix, or one in the film's folder, whole (minutes on a
  film; try again when it ends), and no fix starts on a root while its undo runs. There is no undo of a whole library.
- **Link-only roots** (mergerfs and other pools where the probe finds no rename-without-replace):
  there a copy was published with link(2), so it has two names — the visible one and the hidden
  `.dpd-partial` name it was built under — and the visible name cannot be renamed away safely.
  The fix's result names that hidden name (`leftover_partial`) while it still holds the copy: it
  is a regular file (not a symlink) whose size and sampled content match the copy the journal
  recorded. This is decided from the journal, not from the inode, so it also holds on pools that
  give a linked name its own inode (mergerfs 2.33); a hidden name with other content is not named,
  and either way nothing is removed at that point. Undo then unlinks the visible name, and only when every check of the owner exception holds
  (`docs/decisions/2026-11-22-undo-copy-on-link-only-roots.md`): the journal records the copy as
  this fix's finished keep-both; both names are the same file (device, inode) with the journaled
  size and modification time, read just before the unlink; the hidden name still exists; neither
  name is an original or a held original. The data then stays under the hidden `.dpd-partial`
  name until a retention purge deletes it (one a person starts, or the automatic purge on a library
  with the purge consent), and the journal note names it. If any
  check fails or cannot be made, nothing is changed and the refusal names the file a person may
  remove by hand. On a pool it never says to remove it through the pool (that removes the name on
  every member disk): on a mergerfs pool that reports one member path for it, it names that path to
  remove the file on its member disk; otherwise, and on unions whose member disks cannot be counted,
  it says to resolve it by hand only after checking the member disks. Apart from the retention purge, this is the only unlink of a library name the
  service makes. On a mergerfs pool the unlink also needs the branch guard; when the guard refuses,
  the undo ends in conflict with nothing changed and gives no remove-by-hand advice, because removing
  the name through the pool would remove it on every member disk. After a reboot
  that renumbered the copy the device and inode check is replaced by a narrower one: see
  "Reboots, pools and file identity" below.
- **Writes from other sites** — a request without a bearer token (the loopback owner, a signed-in page,
  a sign-in) is refused when it would change something and comes from another site (403 `cross_site`),
  so a web page you open cannot start a fix, an undo or a purge. The service's own page passes, also
  behind a reverse proxy that rewrites `Host`, as long as the proxy sets `X-Forwarded-Host` or keeps the
  host name; the CLI, agents and webhooks are not browsers and pass. A signed-in page must also send its
  session's CSRF token (403 `csrf_failed` without it). With a bearer token, the token and its role decide
  (see "Tokens, roles and the audit journal").
- **Retention purge** — the one deletion (product spec §2.9,
  `docs/decisions/2026-12-06-retention-purge-open-questions.md`). It deletes the hidden names of
  copies a person undid, once the library's retention days (Settings, per library; 14 by default,
  0 = at the first idle moment) have passed since the undo, an original a replace holds once every
  rule for it passes (below), and an original a person asked to delete (below). A person starts a run
  after seeing the list: the web page's
  Settings → Cleanup (*Delete the eligible copies now*), `playdocarr purge run --plan HASH`, or
  `POST /api/v1/purge/runs` with `{"dry_run": false, "plan_hash": …}`. `playdocarr purge` and
  `GET /api/v1/purge` show the list without deleting anything, with its `plan_hash`: a run acts
  only on the eligible names of the list that hash names, and is refused (409 `plan_changed`,
  nothing removed) when the list has changed since. Runs no person starts are only the automatic
  purge (below): every eligible name on a library whose owner gave the purge consent, and, on any
  library, an original a person asked to delete that the purge right after its exchange could not
  remove. Nothing else is ever removed without a person's run. No agent tool reaches either (the server answers requests
  labelled `X-DPD-Client: mcp` with 403, and a run needs role `owner`, which an agent token does
  not have). A run is refused while `PLAYDOCARR_FIX=off`, waits for the idle rule (409 `waiting_idle` while
  something plays or the media server does not answer, and stops between two names when playback
  starts), skips a library with a running fix or a
  failed probe, and removes at most 20 names. Before each unlink it opens the folder and the file
  again and compares them with the journal (device, inode, size, modification time, sampled
  bytes); any difference is a conflict (the one narrow exception after a reboot is below), nothing
  is removed there, and the run stops. Each removal
  is journaled (`playdocarr journal`, op `purge`); a run a restart interrupted removed nothing or is
  recorded as done at the next start, never repeated. Never deleted: visible copies, originals
  (other than one a person asked to delete, or one a replace holds that passes every rule of the next
  item), the hidden second name of a copy still in use, and a
  verified copy kept after a failed publish (it is listed for a person). The converted file of an
  undone replace goes like an undone copy, only while the film's name holds the original again, or
  the copy of a later replace. After a reboot or remount that changed a file's device or inode number, an
  undone copy's last name is still removed when its provenance token and full SHA-256 prove it is
  the service's own unchanged copy; every other name is a conflict for a person, except a replace's
  held original, which is listed kept instead (next item; see "Reboots, pools and file identity"
  below). On a mergerfs pool each unlink also needs the branch guard
  described there.
- **A replace's held original** (product spec §2.9,
  `docs/decisions/2026-12-18-held-original-purge-evidence.md`) — after a replace the original stays
  beside the film as `.<name>.dpd-original-<job>` (a long name is cut to the file name limit). A
  purge run, automatic or started by a person, deletes it only when every rule below passes (on since 1.1; two
  constants in the code, `heldOriginalPurgeOn` and `heldOriginalUnlinkOn`, not settings). `playdocarr purge`
  lists it with the first rule that holds it; Settings → Cleanup
  shows these originals as their own group, *Originals held by a replace*, with what else is missing
  and what you can do, and `GET /api/v1/purge` gives every rule's answer under `held`. The rules:
  - the library's retention days have passed since the exchange, as the journal recorded it
    (`exchanged_at`; on a pool's disk, since the pool was seen to serve the copy); a replace with no
    recorded time is left to a person;
  - the owner has not answered *No* to replacing files since, or the library was set to replace again;
    a person's own run waits too, only *Delete original* on one film goes on;
  - the kind of fix is confirmed on the fix's device and its bound player app, at the recipe's
    current revision (`playdocarr device kinds`);
  - this very copy was seen playing directly on that device since it took the film's name
    (`seen_direct` on the fix, or the direct sighting of its test when the copy was tested beside its
    original). The playback watcher records it by
    itself, for copies of an untested plan too, when a bound app plays the film directly on two
    check-ins at least 30 seconds apart, in a session that started after the exchange, and the media
    server's newest listing of the film was made after the exchange and shows the copy's size. So
    after a replace the media server must scan the library, and the film must be played from the
    beginning, not resumed (an app last seen near the film's beginning before the exchange must first play
    past it; only a playback the service never saw before the exchange can be mistaken for a new one). With
    `PLAYDOCARR_WATCH_PLAYBACK=off`, or for a fix with no known device, nothing is recorded and the original
    stays;
  - no conflict: no "something was wrong" about this copy is open (below), and no question such a
    report opened is unanswered; no later job on the film
    ended refused or in a conflict without a still later one ending `done`; the film's name still
    holds the journaled copy;
  - neither the copy at the film's name nor the held original was renumbered by a reboot (a changed
    device or inode number). Such a file is not another file, so this is not a conflict and marks
    nothing, but the service never deletes an original after a renumbering: it is listed kept with
    "renumbered by a reboot; the service never deletes an original after that, a person may", and
    only a person may remove it by hand;
  - the original has no other link, whatever *Hold while linked* says;
  - right before the deletion the copy is read whole and must match its journaled full SHA-256.
    That takes minutes on a large film; no fix starts on that library meanwhile
    (`purge_reading`), and playback ends the read with nothing removed.

  **A complaint stays open until a person dismisses it.** Every "something was wrong" about a
  published copy, from its test or reported later, is kept on the fix (`complaints`) and holds the
  original. Confirming the kind again, answering the question the report opened or a later direct play
  does not close it. `playdocarr fixes` lists the open ones with their ids; dismiss one with
  `playdocarr fixes dismiss-complaint FIX_ID COMPLAINT_ID [--note TEXT]`, with *Dismiss this complaint* in
  Settings → Cleanup, or with `POST /api/v1/fixes/{id}/complaints/{complaint}/dismiss` (`{note?}`, at
  most 500 characters; 404 for an unknown fix or complaint, 409 `complaint_closed` when it was
  dismissed already). Only the owner in person may: an agent token, or a request labelled as the MCP
  client, gets 403. It is an audit row like other writes. It deletes nothing, confirms no kind and
  does not say the copy played right; every other rule goes on holding the original.

  When every rule passes the list says it is eligible ("every rule passes"), and the next run deletes it.
  "Superseded before it was seen playing; never deleted by the
  service" is permanent: the copy was replaced or removed (an *arr upgrade, say) while the service
  had no direct play of it on record. Putting the same copy back does not lift it. Such an original
  keeps its space until you decide about it yourself; check the film before you remove a hidden name
  by hand, it may be the only original left.
- **What happens to the original** (product spec §2.9, §3.4,
  `docs/decisions/2026-12-07-originals-choice-at-setup.md`) — per library, *report only* (the
  `report_only` preset), *keep both* (the `side_by_side` preset) or *replace* with a keep time in
  days (3, 14 or any 0..36500; 0 = delete at once, at the first idle moment after the copy is
  published, never "never delete"): a view over the placement settings,
  `GET/PUT /api/v1/settings/originals/{root}` and
  `playdocarr settings originals [set --root ID|PATH --choice report_only|keep_both|replace --when per_film|at_once --keep-original-days N]`.
  `replace_when` (`--when`) says how a library replaces: `per_film` (recommended, `wait_for_one_link`)
  or `at_once` (`replace_keep_seeding`); left out, a library that replaces keeps its way.
  `GET /api/v1/settings/originals/{root}/seeding` (`playdocarr settings originals seeding --root ID|PATH`)
  counts the films that may need a fix by whether they seed now: not seeding, seeding, not known.
  On the web page this choice is the one control of a library's preset; the preset is shown
  read-only under *Show advanced*, and the library's own save never sends it. Replace sets the
  preset of the way chosen, `retention_days` and `auto_purge` (the purge consent, with the date
  it was given); report only and keep both withdraw the consent. Owner only; every change is an
  audit row. Replace needs `shared_path` answered `false` (400 `invalid_settings` otherwise; the same `PUT` may
  carry the answer, and `member_disk_replace`). A library whose filesystem probe does not allow it, or has
  not run yet, refuses it with that reason (409 `preset_not_allowed`, nothing saved).
- **The consent card** — `GET /api/v1/first-fix?device_id=…` and `POST /api/v1/first-fix`: the owner in
  person gives the lossless consent and queues one test film per kind in one step. `auto_purge` acts
  only once it is accepted. After an update from a version before 1.1, a library with both consents goes on
  deleting its undone copies; its replaced originals, and everything on a library with the purge consent
  alone, wait for the card (`delete_waits`). The table of every case:
  `docs/decisions/2026-12-23-consent-card-and-earlier-consents.md`.
- **Free space** — a queued fix that does not fit above the free-space floor waits (reason `no_space` in
  `GET /api/v1/fixes`) while a smaller one that fits runs; it starts when there is room. Nothing that a purge
  may delete later counts as free.
- **Automatic purge** — the fix worker looks every 30 seconds and runs the same purge, one library
  at a time, when nothing plays (two quiet checks in a row once playback was seen), with every
  check above. It acts on two things only:
  on a library with `auto_purge` on, every name eligible there (an undone copy's hidden name once the
  retention days have passed since the undo, and a replace's
  held original once every rule above passes, at the first quiet moment after that); and, on any
  library, an original a person asked to delete (*Delete original*) that the purge right after the
  exchange could not remove (something started playing, a link appeared), at the next quiet
  moment. Its journal records say "automatic, consent given <date>", or "automatic, a person asked
  to delete it" for the second kind; its run is kept with who `automatic` and an audit
  row (method SERVER, route "automatic purge", token name the same words), and it sends the
  `purge` notification. Only the owner in person changes `retention_days`, `auto_purge`,
  `add_audio_tracks` or `member_disk_replace`: a
  request labelled `X-DPD-Client: mcp` is refused with 403 `person_only`, and no agent tool reads
  or writes a setting. A
  run that stops at a conflict opens a `purge_conflict` decision and no automatic run starts on any
  library until a person dismisses it; a refused or failed run waits an hour before that library
  is tried again. With `PLAYDOCARR_FIX=off` nothing runs.
- **Delete original** — `GET /api/v1/originals` (`playdocarr originals`) lists the films kept as both whose
  original may go now, with size and a confirm token, and the others with the reason;
  `POST /api/v1/fixes/{id}/delete-original` (one film's token) and `POST /api/v1/originals` (the
  list token) act. The verified copy takes the original's name by the journaled exchange and the
  original, now held, is purged at once (kind `released_original`) by the checked unlink; a held
  original that still has another link (seeding) is delayed, never removed. A request whose
  exchanges stopped (playback, a conflict, a refusal) or that sees playback after them purges
  nothing then; the held originals go at the next quiet moment by the automatic purge. Refused for
  a film on a library whose `shared_path` is true or unanswered (a torrent client may seed from
  the original's own name), or whose original has another link. Not available where the library's
  filesystem refused the trial exchange, a mergerfs pool included. Owner only, no agent tool.
- A fix refuses a file that changed since file analysis read it (size or modification time), and
  checks again right before publishing. A restart records a copy that was published just before
  the stop and removes the half-written partial of an interrupted attempt.
- Out of scope: another program with write access to the library folder racing the final checks
  and swapping the partial. Such a program could damage the library directly; the copy still
  cannot overwrite any existing file.
- To keep it strictly read-only, mount the library `:ro` or set `PLAYDOCARR_FIX=off`.

### Filesystem acceptance test
The no-overwrite invariant is tested on real filesystems by the `acceptance` suite in
`internal/swap/acceptance_linux_test.go` (build tag `acceptance`). It runs in the `acceptance`
GitHub workflow on loop-mounted ext4, xfs and btrfs, plus a mergerfs pool as the negative
control, and on a workstation with Docker via `scripts/acceptance-local.sh`. It covers:
- an importer writing a new file B over the library name before and after the exchange (A/A′/B),
  for replace and for undoing a replace and a keep-both;
- replace, keep-both and both undos end to end;
- the fix queue's replace publications: replace while a torrent's link keeps the original's bytes,
  copy now and replace after seeding, and *Delete original* through the purge's checked unlink,
  each with its undo where one exists;
- a crash (SIGKILL) at every journal state and hook, followed by recovery from a fresh process
  with checks of every file's content hash.

On a filesystem without atomic exchange (mergerfs) it asserts that replace is refused with nothing
moved and that keep-both still works; each run reports the probe result. Some FUSE pools give a
hard link its own inode number; there keep-both journals the identity read under the published
name, so its undo is refused as on any root without a no-replace rename and crash recovery
finishes. Only a crash between the link and that journal write stops at a safe conflict with
nothing moved. The run reports the measured fact.

The `mergerfs-member` and `mergerfs-member-mfs` legs test the other way to replace on such a pool, on the disk that holds the
film (`internal/swap/acceptance_member_linux_test.go`), on a pool over two xfs disks: one without page
cache, one with the settings many home pools run (`cache.files=partial`, `category.create=mfs`, so an
importer's new file may land on the other disk). Each repeats the
replace and undo cases and the crashes above there, with the importer writing through the pool, and adds:
- a program that keeps the old film open through the pool: while new readers still get the old bytes,
  the copy stays "pending" and its original is not purged; once the program lets go, both follow;
  With `cache.files` on, the pool may hand that program the copy's bytes in the middle of the film
  (measured on 2.33.5), one more reason a fix waits until nothing plays;
- twelve replaces and purges while six readers scan the whole pool: the pool must not go away;
- an unfinished copy that is also on another disk, has a second name, or whose folder was swapped for
  another: it is left in place;
- a pool with a branch that is a plain folder instead of a disk: it does not qualify;
- a film that is on two disks, or that a balancer moves before or after the exchange: refused or a
  conflict that names the disks, with nothing touched; a moved film can be planned again;
- a copy published beside a film that still seeds, on the film's disk, then exchanged there, with its
  undo before and after, and a crash at every step of that publish;
- the fix queue itself on that pool, with the library's opt-in on (`internal/fixqueue`).

A green run does not turn replace on by itself: the gate is a constant a release sets. It is open since 1.1, and no
release keeps it open while this suite is red.

### Reboots, pools and file identity
Before it moves or removes a name, the service checks that the file there is the one its journal
recorded: device number, inode number, size, modification time and a hash of sampled bytes
(`docs/decisions/2026-12-16-file-identity-across-reboots.md`). Two of those numbers are not
stable across a host reboot:
- **Device number.** The kernel may enumerate disks in a different order after a reboot
  (`sda` and `sdb` swap), and a disk mounted by UUID or label still gets the new device number;
  a FUSE mount gets a new one each time it is mounted.
- **Inode number on a mergerfs pool.** With `use_ino` and the default `inodecalc=hybrid-hash`,
  mergerfs computes a file's inode from the member disk's device and inode, so it changes with
  the device number. The decision record notes that mergerfs 2.41.0 computes inodes that stay the
  same across reboots; check your version's documentation. Do not set `inodecalc=path-hash`:
  it gives every name its own inode, so the two names of a copy published by link never share one,
  and the undo below is refused on that pool.

What the service does when only those numbers changed:
- **Undo by a no-replace rename** (most local filesystems): the copy is recognised when its size,
  modification time and sampled bytes are the journaled ones, and its provenance token matches
  (below); it is then moved to its hidden undone name as usual. Nothing is unlinked.
- **Undo on a link-only root** (mergerfs): both names of the copy, the visible one and the hidden
  `.dpd-partial` one, must pass that same check, be one current file (one device and inode number
  read now) with at least two links each, and pass the branch guard below. Only then is the
  visible name unlinked. Content that matches is never enough on its own.
- **Recovery after a crash** recognises a copy published just before the stop, or an undo already
  on disk, the same way. Any unlink it then finishes passes the same checks as the step itself.
- **Retention purge of an undone copy's last name** (the hidden name left after an undo): every
  new copy's full SHA-256 is read once it is complete and verified (the `hash` stage of a fix,
  one sequential read of the copy) and journaled beside its token (`full_hash` in the file
  identity). After a reboot the purge removes that name only when the name carries the copy's own
  fix id, the journal holds both the token and the full hash, and, on one open descriptor of the
  file, nothing but the device and/or inode differs from the journal, the token attribute equals
  the journaled one and a fresh SHA-256 of the whole file equals the journaled one. The branch guard
  must pass and the name must still be the same file right before the unlink. Anything else is a
  conflict with nothing removed. Expect the purge to read the whole file once in that case, which
  takes about as long as copying it; the page and the fix queue keep answering meanwhile, and the
  read stops (nothing removed, the run waits) when playback starts or the service stops. When the
  device and inode did not change, a journaled token must still be on the file. After a crash, a
  name still there is recorded `refused` and the next run decides again through the same checks; a
  name already gone (removed just before the crash) is recorded `done`.
- **A replace after seeding** whose original or waiting copy was renumbered: when such a copy is
  published, the original is read whole too (an extra read of the `hash` stage, only for a copy that
  will wait) and its SHA-256 is journaled as `made_from`. Once seeding has ended and only the device
  and/or inode differ, both files are read whole and must match their journaled SHA-256, the copy its
  token too; then the exchange runs. On a pool the read and the exchange happen on the member disk. The
  read takes about as long as copying both files. It runs for one film at a time, never during playback
  or a blackout, and stops when either begins; fixes on that library wait meanwhile. Different content
  stops the replace for good, and so do three reads that ended without an answer; both files then stay.
- Every such recognition is audited, append-only, on the job's own journal record (`rebinds` in
  `GET /api/v1/journal`): a note saved before the step acts (the job, the step, the name, the
  journaled and the current identity) and the same note with its outcome, saved with the step's
  next journal write. If the note cannot be journaled, the file is not recognised. The service log
  gets a `rebind:` line for each note too. The journaled identity is never rewritten (a replace
  after seeding journals the current ones in its own record, with the first evidence beside them), and
  no note authorises a later step.

What stays a conflict for a person to resolve:
- **The purge of a copy made by an old version** (its journal has no token or no full hash), on
  a root that keeps no user extended attributes (no token), of any name without the copy's fix id,
  and of an original a person asked to delete, after its device or inode changed. The run stops at
  a conflict with nothing removed and the note names the missing evidence; a replace's held
  original is not offered at all after such a change: the purge list shows it kept ("renumbered by
  a reboot") and no run touches it. For the others, remove the hidden name by hand once you have
  checked it (on a pool, on its member disk, never through the pool). The two-link undo of such an
  older copy still works as above.
- **A replace after seeding without that evidence**: a copy published before 1.1, or an original that
  changed in any way (a torrent link added or removed counts) while its copy was made. Every other
  replace keeps the strict check.
- **unRAID's user shares (`fuse.shfs`) and any other FUSE filesystem except mergerfs**: whether a
  name sits on more than one disk cannot be counted there, so a renumbered file is never
  recognised; every step keeps the strict check.

**Branch guard (mergerfs).** On a mergerfs pool one name can exist on several member disks. With
mergerfs's defaults (`func.getattr=ff`, `func.unlink=epall`) every check sees only the first disk's
file, while one unlink removes the name from every disk. So before every unlink the service makes
in a library folder on a `fuse.mergerfs` root (the purge, the link-only undo, discarding its own
unfinished partial), it reads the name's `user.mergerfs.allpaths` attribute and requires exactly
one member path; for the two names of one copy, both on the same member disk. More than one path,
or no answer (for example, extended attributes turned off in mergerfs's options), is a conflict and
nothing is removed; an unfinished partial is then left on disk and the fix record names it with the
reason, whether the attempt ended there or a start after a crash found it (`left_partials` in
`GET /api/v1/fixes`, and a line on the fix in Activity). The reason says whether the pool named more
than one member disk or could not say which member disks hold the name. The guard
runs even when every identity number matches. The filesystem type is read from
`/proc/self/mountinfo` for each library root, so the container must see the pool as a mount.

**Replacing through the pool's disk (mergerfs).** A mergerfs pool refuses the atomic exchange a
replace needs; the disks under it usually allow it. A library on a pool can replace an original on the disk
that holds it, under these conditions:
- The filesystem check qualifies the pool (`replace-via-member-disk` in `playdocarr probe`): a read-write
  `fuse.mergerfs` mount, every disk of the pool visible to the container at the same path mergerfs
  lists, and a trial exchange that passes on each. Mount the whole pool, not a folder of it (its
  settings are read at its root), and the disks beside it. The library's folder must exist on every one of them, writable for the user
  the service runs as, also where it holds no film yet. The check names the disk and what is missing;
  *Check again* beside the switch repeats it. unRAID's user shares (`shfs`) are not supported this way.
- The owner turns it on for the library: *Replace through the pool's disk* in Settings → Libraries,
  `playdocarr settings placement set --root ID --member-disk-replace on`, or `member_disk_replace` in the
  API. It is off by default, an agent cannot change it (403 `person_only`), it is refused where the
  check does not qualify the pool (409 `member_disk_not_possible`), and it can always be turned off.
- A film still seeding under `wait_for_one_link` gets its copy beside the original, on the same disk,
  and is replaced there once seeding ends. If a balancer moves one of the two files to another disk
  meanwhile, the replace stops, says so, and both files stay.
- *Delete original* is not available on such a pool yet.

Otherwise the copy goes side by side, the original stays, and the fix says why (`placement_note`). A
film that cannot be tied beyond doubt to one disk is refused and nothing is written. The journal, the
purge list and the fix name a file by its library path, with the disk beside it. The original is held
until the pool itself is seen to serve the new file.

Know before turning it on (Settings and `playdocarr settings placement` show the same list):
- The pool sends no change notice for a file replaced on its disk: keep the media server's periodic
  library scan on.
- If the pool is exported over NFS, set mergerfs to `inodecalc=path-hash`.
- With SnapRAID, a replaced file is changed data: sync after fixes, never while files are replaced.
- Do not let a mover or a balancer move files that are being fixed or held for undo. A file found on
  another disk is left alone for a person to settle.
- While any program keeps the old file open through the pool, programs that open the film anew still
  read the old file.

**Provenance token.** Every new copy gets 32 random bytes in the `user.dpd.token` extended attribute
when its partial is created, read back at once and journaled with the copy. A renumbered copy is
recognised only while the same token is still on it; a missing or different token is a conflict.
Where the filesystem keeps no user extended attributes, the copy gets no token and the fix goes on;
the log says so once per filesystem ("copies in … get no provenance token"), and such copies, like
those made by an older version, are recognised without it. The token is evidence of origin, not a
secret: a tool that copies files with their attributes (`rsync -X`, `cp --preserve=xattr`) copies it
too.

## Health and logs
- `GET /api/v1/health` — media server reachable, analysis and fixes on/off and why, `mode`
  (`report-only`, or `keep-both` whenever fixes run, also where a library replaces originals), and
  `media_server.sessions_refused`: true while the server reads
  the library with the saved key but answers 401 or 403 to what is playing, so playback is not
  watched. On Plex that is the server's own token; the media server card in Settings and the
  Devices page say to use the account token instead, and "Test and save" warns about it (the key
  is still saved). Saving a key that sees playback clears it.
- `scripts/check.sh` — the repository's own test suite.
- Logs go to standard error (`docker logs playdocarr`).

## Reporting a problem
Attach the diagnostics file to the issue. It tells a maintainer what your server is and what
failed, and holds nothing private.

How to get it (owner only; a read or agent token is refused):
- the web page: Settings → System → *Download diagnostics*;
- the CLI: `playdocarr diagnostics -o playdocarr-diagnostics.json` (without `-o` it prints to standard output);
- the API: `GET /api/v1/diagnostics`, served as `playdocarr-diagnostics-<UTC date>.json`.

What is in it:
- the service: version, commit, Go version, OS and architecture, uptime, API and database schema
  versions, whether replace and writes are enabled, and every on/off switch (`PLAYDOCARR_FIX`,
  `PLAYDOCARR_REMUX_FIX`, `PLAYDOCARR_AUDIO_FIX`, `PLAYDOCARR_SRT_FIX`, `PLAYDOCARR_HDR10PLUS_FIX`, …), and whether forecasts
  are on (`forecast_on`; `PLAYDOCARR_FORECAST` itself is listed only when it is set);
- every environment setting as *set* or *default*; a value only for a switch or a plain number or
  duration, and a URL as `http://<host>`;
- the media tools: name and the first line of their version;
- the media server: kind, version, and whether it answered (a failure by its code:
  `server_unreachable`, `api_key_refused`, `not_a_media_server`);
- each library root by its id: filesystem type, the probe's capabilities and errors, preset,
  retention days, automatic purge and the added audio track on or off;
- the device profiles loaded with a fingerprint, how many devices and players, and each player's
  app name, app version and profile;
- counts: reports, analyses by state, fixes by state and remedy, journal records by operation and
  state, purge items by kind and state, seeding waits, notification channels on or off;
- the last 50 failed, refused or conflict events of fixes, analyses, the journal and purge runs.

What is never in it: a library or file path, a media-server, Radarr, Sonarr, qBittorrent or webhook
address, a key, token or password, a film title, a device name you gave or the media server
reported, a device or user id. Every free-text reason is redacted before it is written: absolute
paths become `<path>`, IP addresses `<ip>`, URLs `scheme://<host>`, the configured host names
`<host>`, any configured secret `<secret>`, film titles and device names `<title>`. The file's
`redaction` field says the same. It is plain JSON: read it before you attach it anywhere.

## Shared player results
Decision: `docs/decisions/2026-12-11-share-results-person-sent.md`. The person sends the report;
the service opens no outbound connection for it and never calls the GitHub API.

**On an instance.** Off until the owner answers yes (Settings → *Share
results*). The setting is the database key `share.prepare` (`on`, `off`, or empty while never
answered); no schema change. The report is built by allow-list from closed vocabularies
(`internal/share/vocab.go`), never by redacting text, and is a different thing from the
diagnostics file — neither contains the other. Forecasts count only while they are on and only
under each player's current server version, device report, app version and scenario, as in the main
report; with a forecast-ready player, the status below therefore asks the media server its version
(5 seconds at most; without an answer no forecast is used). API:
- `GET /api/v1/settings/sharing` (read) and `PUT` with `{"prepare": true|false}` (owner);
- `GET /api/v1/share/report` (read): the JSON, `409` with a plain reason while the setting is off;
  `?download=1` serves it as an attachment; a report over 4 MiB, the most triage reads, is refused too;
- `GET /api/v1/share/status` (read): whether there are results you have not seen, how many, the hash
  of that set, and the issue form's link per player (only the template, a title, profile id, app
  and app version as query values); `?report=1` adds the report they were built from, which is what
  the Settings page shows and its *Download* saves;
- `POST /api/v1/share/seen` with `{"hash": …}` (owner): the shown disagreements stop reminding; a
  hash that no longer matches is refused. The rows seen are kept as `share.shown`, newest 2000.

From the command line: `playdocarr share report [--out FILE]` prints the report or writes it to FILE.
The issue form's Report field takes 65,536 characters: a longer report is attached as a file in the
form's Note field, with "attached" in the Report field. The Settings page says so when it applies.

**Triage (maintainers, offline).** A posted report is checked and filed with
`playdocarr share triage`, which needs no running service and no network — only this source tree's
profiles:

    playdocarr share triage report.json --account SENDER --issue 123 \
        --profile-id ID --app APP --app-version V [--profiles profiles] [--out community-reports]

`-` reads the report from standard input. `--account` is the GitHub account that posted the issue
and `--issue` its number; the three form fields, when given, must match a player of the report.
The command refuses, and writes nothing, for a file over 4 MiB, unknown or missing fields,
trailing data, a schema newer than it knows, any value outside the allowed lists, repeated players
or rows, forecast or playback reasons not in the service's order (sorted, each once), and counts outside
1..1,000,000. It then re-judges every row against this tree's profile
for its format and prints one line per row: `new` or `duplicate`, the player, the format, forecast,
observed, count, and the sender's verdict — `agrees`, `contradicts`, `not_in_profile` or
`not_judged` — followed by `-> <verdict> (this tree)` where this tree's profile says otherwise (a
row the sender marked `not_judged` stays so; a row that did not play directly is judged by its
`observed_reasons`, and one with none is `not_in_profile`; a row whose container, video, HDR kind, Dolby Vision
profile or audio is `other` or `unknown` is `not_in_profile`). Accepted rows go to
`community-reports/<profile id>/<issue>.json` (players with profile `unknown` under `unknown/`),
CC0-1.0, with the issue number and without the account. An issue is triaged once; an existing file
is never replaced.

Dedupe needs a record of who sent what, and the published rows must not name anyone, so the
command keeps a **ledger** on the maintainer's machine: per account, its issues and the rows
accepted from it (`--ledger FILE`, default `playdocarr/triage-ledger.json` in the user
config directory; refused inside the output directory). Rows the account sent before are dropped;
when all are, nothing is written. Never commit the ledger.

Triage never edits a profile. A profile changes by a reviewed commit, and only after an independent
confirmation: a second sender, or the maintainer's own test, showing the same result. A removal
request deletes the issue and, by commit, the files taken from it.

## For contributors: testing your media-server version
A media-server version joins the tested list (see [Tested media-server versions](#tested-media-server-versions))
only on evidence from a real server. The first piece of that evidence is the live API-shape test:
it calls every endpoint the adapter reads, through the adapter's own client, and checks that every
field the adapter reads is there with the type it expects. A missing field fails with the endpoint
and the field named; so does a field that changed type (a number that became a string, a list
that became an object). The test only reads; it never starts a scan, a refresh or a playback, and
it leaves out the one call the service could send that is not a plain read (Jellyfin's forecast).

It needs a checkout of this repository and Go. Point it at your server with the same address and
key the service uses (for Plex, your account token):

```sh
PLAYDOCARR_LIVE_JELLYFIN_URL=http://jellyfin.example:8096 PLAYDOCARR_LIVE_JELLYFIN_KEY=<API key> \
  go test ./internal/jellyfin -run TestLive -v
PLAYDOCARR_LIVE_EMBY_URL=http://emby.example:8096 PLAYDOCARR_LIVE_EMBY_KEY=<API key> \
  go test ./internal/emby -run TestLive -v
PLAYDOCARR_LIVE_PLEX_URL=http://plex.example:32400 PLAYDOCARR_LIVE_PLEX_KEY=<account token> \
  go test ./internal/plex -run TestLive -v
```

Without the two variables the test is skipped, which is how it runs everywhere else, CI included.
It logs the server's version. It lists the whole library, as a scan does, so on Plex (which is
read one item at a time) it takes about as long as one. Play something on a device while it runs
and the sessions answer is checked too; with nothing playing that part has nothing to check.

To send your answers so they become an offline test, add `-dpd.record`:

```sh
PLAYDOCARR_LIVE_JELLYFIN_URL=… PLAYDOCARR_LIVE_JELLYFIN_KEY=… go test ./internal/jellyfin -run TestLive -v -dpd.record
```

It writes the first answer of each endpoint to
`internal/<kind>/testdata/live/<kind>-<major.minor>/<endpoint>.json`. Before writing, it keeps only the
fields the adapter reads (an overview, cast, addresses and image tags are dropped), cuts each list to
10 entries, and replaces every id with an invented one of the same form (the same id the same fake
in every file, so a session still names its film), every title, server, device and user name with
"Name N", every path with `/media/library/file-N.<ext>`, every file size with an invented number and
every timestamp with an invented date in the same layout. Codecs, stream details, versions, app
names and play methods stay as your server sent them. If the key, the server's address or any
replaced value is still found in the result, nothing is written. A log file's text is never recorded.

Read the files before you send them — they are short, plain JSON — and open a pull request with the
folder, or attach it to an issue with the `go test -v` output. From then on every run of
`go test ./...` replays your answers through the adapter's own parsers and checks their shape
again, so a change that would break your server's version fails here first.

## Tokens, roles and the audit journal
Every API request but `GET /api/v1/health` and `GET /api/v1/openapi-agent.yaml` is made by
someone with a role. There are three (`docs/design/product-surface-v1.md` §7):

| Role | May |
|---|---|
| `read` | every `GET` outside the agent namespace except tokens, the audit journal, the originals list and the agents settings |
| `agent` | only the eleven agent operations under `/api/v1/agent/` (below), plus `GET /api/v1/health` and `GET /api/v1/whoami` |
| `owner` | everything: settings, players, device-report capture, notifications, reports, analyses, plans (propose, approve, cancel), undo, symptoms, the purge, filesystem probes, the direct fix queue (`POST /api/v1/fixes`), answering decisions, dismissing a complaint about a copy, confirming or stopping a batch's first copy, tokens, the audit journal; the agent operations too |

A caller below a route's role gets 403 `role_forbidden`; an `agent` token on any route outside
the agent namespace gets 403 `agent_namespace_only` (audited like every refusal). An agent token
is not a read token with more: it never reads settings, the full reports or the journal, only the
agent operations' projected answers. The OpenAPI document names each operation's role
(`x-dpd-role`). Through its operations an agent approves a lossy fix only while *agent may approve
lossy* is on, and undoes one only while *agent may undo* is on (403 `agent_switch_off` for either)
and at most one per plan and one per 24 hours (403 `agent_undo_limit`); both switches are work
settings, which only an owner changes.

**Who is who.** The `PLAYDOCARR_API_TOKEN` holder is an owner, named `env` — the bootstrap token. Named
tokens are made by an owner in Settings → Agents & access, or from the command line:

    playdocarr token create "home assistant" --role agent --expires-days 365
    playdocarr token list
    playdocarr token revoke TOKEN_ID

The secret (`dpd_…`) is shown once, in the answer to its creation; the service keeps only its
SHA-256, so a lost secret means a new token. It is never logged and never in the audit. An
expired token gets 401 `token_expired`, a revoked one 401 `token_revoked`; revoking is for good,
and a revoked token's name may be used again. *Last used* is accurate to a minute.

**No-token mode (the loopback rule).** With `PLAYDOCARR_API_TOKEN` empty and `PLAYDOCARR_LISTEN` on loopback
(`127.0.0.1`, `localhost`, `[::1]`), a request with no credential addressed to a loopback name (its
`Host` is `localhost`, a name under `.localhost` or a loopback address) is the owner `local` (browser
writes from other sites are still refused, below). Any other `Host` gets 401: a web page that points
its own name at 127.0.0.1 (DNS rebinding) is not the owner, and neither is a reverse proxy on the same
machine that forwards its public name — give such a setup `PLAYDOCARR_API_TOKEN` and sign in. A request that does send a bearer is always
checked: a live named token gets its role, anything else 401. But any local process may simply send
no header and act as the owner, so roles bind an agent only when `PLAYDOCARR_API_TOKEN` is set or the
service listens beyond loopback. Beyond loopback there is no `local` owner: every request needs a
bearer token or a signed-in session. An `Authorization` header with another scheme (a reverse
proxy's Basic login) counts as no token.

**Signing in to the web page.** The page never keeps a token. A person signs in once with a
credential and the page then carries a session cookie (`dpd_session`: HttpOnly, `SameSite=Strict`,
`Secure` when the page is reached over HTTPS, directly or through a proxy that sets
`X-Forwarded-Proto: https`). The credential is one of:

- the **owner account**'s name and password. The first-visit set-up makes it: at a start beyond
  loopback with no owner credential yet (no owner account, no `PLAYDOCARR_API_TOKEN`, no live named `owner`
  token) the page offers, for an hour, to make it. This is "first visitor becomes owner", as in most
  self-hosted services: open the page right after the start. The first valid request closes the
  set-up and uses up the setup code; a second visitor gets 409 `setup_closed`. The password (8 to
  256 characters) is kept only as a salted PBKDF2-SHA256 key (600,000 rounds). The name compares
  without regard to letter case. A new password (Settings → Agents & access, current password
  needed) ends every other session of the account. **Forgotten password:** restart with
  `PLAYDOCARR_ACCOUNT_SETUP=on`; the set-up opens for an hour even though an account or token exists,
  the new account replaces the old one and ends its sessions; then remove the setting;
- the **setup code** — printed once to the service's log whenever the set-up opens. It looks like
  `ABCD-EFGH-IJKL-MNOP`, works once as a sign-in, and expires with the set-up an hour after the
  start; dashes and letter case do not matter. Used, it closes the set-up without making an
  account: make one under Settings → Agents & access;
- `PLAYDOCARR_API_TOKEN`;
- a named token's secret; the session gets that token's name and role, and ends when the token is
  revoked or expires.

A session ends after 7 days without use or 30 days in all, on **Log out**, on a new password of its
account, and on every restart of the service (sessions are kept in memory only). Every request that changes something under a
session carries the session's CSRF token in `X-DPD-CSRF`; the page does this itself. A person who
signed in with the setup code and has no other owner credential should make the owner account
(Settings → Agents & access): after a restart the set-up opens again only while no owner credential
exists. The API: `POST /api/v1/session` with `{"name": "…", "password": "…"}` or `{"secret": "…"}`
signs in (401 `login_failed`, `setup_code_expired`, `token_revoked`, `token_expired`); with
`"create": true` the name and password make the account during the set-up (409 `setup_closed`
otherwise); `PUT /api/v1/account/password` sets the password; `GET /api/v1/session` says whether and how the caller is signed in and gives the
page its CSRF token, `DELETE /api/v1/session` logs out. The audit records each sign-in and each
refused one with the credential's name (the account's name, `setup-code`, `env` or the token's
name), never the password or secret.

**Sign-in limit.** Ten failed sign-ins or wrong bearer tokens from one client address within ten
minutes lock that address out of sign-in and of every token-checked request for the rest of those ten
minutes (429 `too_many_attempts`, with `Retry-After`); the right token is refused too while the lock
lasts, so guessing cannot go on through another route. A successful owner sign-in clears the count (a
read-token sign-in and a valid bearer token do not); a restart forgets it. The address is the connection's own, never a forwarded-for header a client could write: behind a
reverse proxy every browser and agent shares the proxy's address, so anyone's ten wrong guesses lock
everyone behind it out for up to ten minutes.

**Who am I.** `GET /api/v1/whoami` (any role) answers the caller's token name and role. The web
page uses it to hide what the role cannot do: with a `read` token it shows no button that would be
refused, and with a `read` or `agent` token Settings → Agents & access is one line saying an owner
token is needed. The server enforces the roles either way.

**The `X-DPD-Client` label** (`web`, `cli`, `mcp`) is the caller's own word: the audit records it,
and it never grants anything. `POST /mcp` labels its tool calls `mcp`. The refusals it still causes
are a purge run and a retention or automatic-purge change labelled `mcp`.

**Audit journal.** One entry per API request that is not a `GET`, whatever its answer, and one per
request of any method refused with 401 or 403; a refusal by the sign-in limit (429
`too_many_attempts`, on any route and any method, `/mcp` included) is one entry per client address
per ten minutes — the first — so a locked-out client leaves a trace without flooding the journal
(the address only paces these entries; it is not stored) (plus one per canary passed from playback and one per
decision answer pressed in Telegram, below): time, token id and name, role, client label,
method, the registered route pattern (never the URL or its query), the path id it named, the
outcome (`ok`, `refused`, `error`), status and error code. `refused` is any 4xx answer — the service
said no on purpose (`invalid_settings`, `replace_gate_closed`, `bad_token_name`, `plan_changed`, …)
and nothing changed — or a 2xx answer that refused the whole request; `error` is a real failure (a
5xx such as `store_error`). Activity → Journal shows refused in grey and failed in red. A settings change records the names of
the fields it sent, never their values; a purge run records its plan hash; a write to a plan or to a
decision about a plan names the plan id as its target, with the `plan_hash` when one was sent. No secret is ever
recorded. The newest 20 000 entries that did something are kept, and apart from them the newest
5 000 refusals and the newest 5 000 failures, so that a flood of refused requests never pushes a
recorded change out. An agent's lossy approval refused inside a successful answer carries the code
`lossy_needs_approval`; the entry reads *refused* when nothing at all was queued. Read it with `playdocarr audit [--limit N]`,
`GET /api/v1/audit` or Settings → Agents & access (owner only). A failure to write an entry is
logged and does not change the answer.

## CLI and agent tools
`playdocarr report`, `playdocarr analyse --report ID`, `playdocarr analyses`, `playdocarr fix --report ID`, `playdocarr fix preview
SOURCE_ID`, `playdocarr fix confirm FIX_ID`, `playdocarr fix reject FIX_ID`, `playdocarr fix stop`, `playdocarr fix undo FIX_ID`, `playdocarr fixes`,
`playdocarr plan …`, `playdocarr decision …`, `playdocarr profiles`, `playdocarr probe DIR`
(whether a filesystem supports the atomic swap a replace needs), `playdocarr settings`, `playdocarr mcp`
(the agent tools for a desktop MCP client, below), `playdocarr device`, `playdocarr token`, `playdocarr audit`,
`playdocarr share report` (see *Shared player results*). All of them call the HTTP API at
`PLAYDOCARR_SERVER`, with `PLAYDOCARR_API_TOKEN` as the bearer when it is set (a named token's secret works there
too, with that token's role). The person's commands need an `owner` token (or the loopback
no-token mode); `playdocarr mcp` needs an `agent` token.

**Devices.** A named device (`GET /api/v1/devices`, `GET /api/v1/devices/{id}`: read; `POST`,
`PUT /api/v1/devices/{id}` with any of `name`, `profile_id`, `player_ids`, `default: true`, and
`DELETE`: owner) is a name, the catalogue profile it plays as and the players bound to it; exactly
one is the default while any exist. `POST /api/v1/reports` takes `profile_id` or `device_id`, or
neither for the default device; a report made for a device records `device_id` and `device_name`.
Every row of a served report carries `choice` — `recommended`, `alternative` and `also`, each route
with `class` (advice, lossless, needs_analysis, lossy, additive, keep, none), `action`, `finding`,
`words` and, for lossy, `loss` — computed when the report is served (product spec §2.6), never stored.
Refusals: `bad_device_name`, `device_name_taken`, `unknown_profile`, `unknown_player`,
`player_bound_elsewhere`, `not_found`, `unknown_device`. On the first start after the upgrade,
every player confirmed as the user's with a profile becomes a device, once. From the command line
(a device is named by its id or its name):

    playdocarr device list
    playdocarr device add "Living-room TV" --profile PROFILE_ID [--player PLAYER_ID]…
    playdocarr device set "Living-room TV" [--name …] [--profile …] [--player …] [--no-players] [--default]
    playdocarr device rm "Living-room TV"
    playdocarr report --device "Living-room TV"  # or --profile ID, or neither for the default device

**Plans and decisions.** An agent does not queue fixes directly: it proposes a plan for one named
device (`propose_plan`, which calls the same plan service as the routes below), and a person
answers what the server may not approve on its own.

| Route | Role | What |
|---|---|---|
| `POST /api/v1/plans` | owner | `{device, report_id \| source_ids, when: tonight\|now, deadline?, idempotency_key?}`; 201 new, 200 the same key's plan |
| `GET /api/v1/first-fix` | read | the consent card of a device (`device_id`): test films per kind, space per filesystem, start, originals, what waits |
| `POST /api/v1/first-fix` | owner, in person | accept the card: lossless consent and exactly the named test films, all or nothing |
| `GET /api/v1/plans`, `GET /api/v1/plans/{id}` | read | newest first (`state`, `limit`, `offset`); items with class, size, loss, `alternative` (the route instead of this fix, as the server chose it at proposal; outside `item_hash`) and `also` (findings that still stop direct play), state and fix result, progress, canary, waiting reason, `plan_hash`, open decisions |
| `POST /api/v1/plans/{id}/approve` | owner | `{plan_hash, lossless_only?}` |
| `POST /api/v1/plans/{id}/approve-lossy` | owner | `{plan_hash}`; an agent's `approve_lossy` reaches the same approval only while *agent may approve lossy* is on |
| `POST /api/v1/plans/{id}/reject` | owner | nothing of the plan runs |
| `POST /api/v1/plans/{id}/cancel` | owner | queued fixes become `cancelled` (kept); a running one finishes |
| `GET /api/v1/decisions`, `GET /api/v1/decisions/{id}` | read | `state=open` filter; `order=oldest` lists the longest waiting first (default `newest`); the list carries `total`, the count the filters select whatever `limit` and `offset`; one decision answers with its resolutions and its plan |
| `POST /api/v1/decisions/{id}/resolve` | owner | `{resolution, plan_hash?, note?}` |
| `POST /api/v1/fixes/{id}/reject` | owner | the canary stop: that batch; a test of a kind holds the kind on the device (`wrong_decision`) |
| `POST /api/v1/fixes/{id}/complaints/{complaint}/dismiss` | owner | in person only: closes one "something was wrong" about a copy (*A replace's held original*, above) |

A plan's lossless files are approved by the server at proposal only when the lossless consent is
given, the library's preset allows copies and they fit tonight's limit; a file that gets an added
audio track follows the same rule in a library approved for it; a lossy file never is. An
approval checks `plan_hash` and re-reads every file: a changed file makes its item `stale` and the
answer 409 `plan_changed` with the plan as it is now. `POST /plans/{id}/approve` and
`approve-lossy` require `plan_hash`; on `POST /decisions/{id}/resolve` it is optional, and an
`approve` (or `lossless_only`) of a `plan` or `lossy` decision sent without it approves the plan as it
is at that moment, whatever changed in it since anyone read it. The web page
always sends the hash it showed; a script or client that shows the plan should send it too. A whole-plan plan's approvals lapse 7 days
after its first approval. A test-first or untested plan's approval lapses 7 days after its own click
(or at the plan's deadline, if sooner and the click came before it), only until a fix of its kind's
batch has started; held films and open tests never lapse. `when: now` outside the work window opens a
`when_now` decision; approving it lets that plan start outside the window (consent, limit, preset,
blackouts and the idle rule still hold). An agent's `test_when: now` asks the same way, and its approval covers only
the plan's tests; films a release lets go later run as their own release said. Decision kinds and
their resolutions: `plan` (approve, lossless_only, reject), `lossy` (approve, reject), `when_now`
(approve, reject), `canary` (played_right, something_wrong with a symptom, didnt_watch,
release_untested; an older build's continue and stop are still taken; the same release is
`POST /plans/{id}/release-untested` with the kind's `recipe`, which works from the moment the test copy is
made, also before the media server lists it and the question opens), `release` (tonight,
now_when_idle, later), `wrong` (test_another, dont_offer, hide_copy, hide_kind, dismiss),
`regression` (undo, dismiss), `error` (retry, dismiss). `hide_kind` counts a direct copy stored
before copies named their device on the device the report puts it on (the one it names while kept,
else the only device kept); with more than one device kept and no name, it cannot tell, so it
answers 400 `bad_request` ("… Nothing was hidden: …") when it would hide none, and otherwise hides
the rest and names the copies it left. `release_untested` releases the held films before it stores
the answer, so a failed release or a crash between the two leaves the test open. The release goes in
a batch of its own, so the service tells it from a passed test's release: on its next start (and
every minute after) it finishes the answer itself — the test settled as untested, the kind noted
*not tested*, the question closed as `release_untested` — whether the plan is still open or the
released films finished meanwhile; nobody has to answer again, except after a stop in the instant
while the films are being queued (the plan is saved after the queue): the test still asks, and the same
answer settles it without fixing any film twice (the queue skips a film already queued, running or done). A retry that comes before that stores
the answer only (nothing is released twice), also once the plan is done; a passed test's release
never settles a test. Only an owner resolves a decision — an agent
approves a plan's lossy files through `POST /plans/{id}/approve-lossy` (`approve_lossy`), under its
switch, never on an untested plan. Refusals: `plan_changed`, `plan_not_open`, `decision_resolved`,
`bad_resolution`, `agent_switch_off`, `agent_undo_limit`, `not_confirmed` (a "played right" the
server did not see backed; the test stays open), `no_bound_player`, `unknown_device`, `not_found`; a
server without fixes answers 503 `plans_unavailable`. Each
decision has a `link` (`/#/decisions/<id>`) to the web page that answers it.

The canary stop (`canary` → stop, `POST /fixes/{id}/reject`, `playdocarr fix reject`) fails only that
canary: it stays `done` with `canary_state: failed` and the rest of its batch becomes `cancelled`.
For a whole-plan or direct-queue canary no other batch is touched and a `regression` decision offers
to undo the copy; for a test of a kind the kind holds on the device in every open plan and a `wrong`
decision asks what now (`wrong_decision` in the answer). `DELETE
/api/v1/fixes/queue` (Stop) still ends every queued fix of every batch and the running one, but the
queued fixes are now kept as `cancelled` instead of deleted. After a yes to replacing files it also
keeps anything new from starting by itself until *Continue* on Home (`POST /settings/replace/run`). A fix record carries `canary_state`
(`waiting`, `passed`, `failed`), `canary_by` and `plan_id`.

**Playback and a test copy** (`PLAYDOCARR_WATCH_PLAYBACK=on`, the default) **prompts and records; it never
passes a test** (decision F, `docs/decisions/2026-12-07-canary-confirmation-v1.md`). The earlier
automatic pass after two minutes of direct play is removed, with no setting to bring it back; records
it stored keep `canary_by: playback`. A test's `canary` decision and its ready notice open only when
the media server lists the copy (the copy's own path and source id in the newest scan, or in the
media server's own listing, which the service reads at most every 10 minutes while a test waits,
or while a replaced copy whose original is held is not listed yet). A
copy that took the original's name has no path, and often no source id, of its own: its question opens
once a listing made after the exchange gives the film the copy's size (`seen.in_place`), a play of the
film then counts as the copy's, and it is never evidence for deleting the original. From then on the watcher keeps, on the decision's `seen`, the
first of each: **copy direct** — the copy's own source id, an app bound to the plan's device
(Devices), `DirectPlay` with video and audio direct, not paused, on two of the app's check-ins at
least 30 seconds apart (Jellyfin and Emby `LastPlaybackCheckIn` from `/Sessions`; Plex reports none,
so two watcher sightings 30 seconds apart with the position moving on), or a clean stop after both
such check-ins (one check-in and then gone is not one). A copy-direct sighting counts only while its
app is still bound to the device: once the app is unbound it moves to `seen.unbound` (kept, never
deleted), backs no *played right*, and a sighting from the newly bound app may take its place, with
no restart needed. The move shows whenever the decision is read (`GET /decisions/{id}`, the list,
the Inbox), with `seen.summary` worked out again before the next answer stores it, and in the
record the decision closes with, so the audit's shadow tally never counts `tightened=copy_direct`
from an unbound app's sighting; a
sighting stored by an older version without an app name keeps counting; **copy converted** — the copy played there not fully direct (also a line in the
decision's `evidence`, at most 20); **original played** — the original's source id played there
after the copy was listed. The first sighting of the copy on the device sends one prompt; one
reminder follows on `seen.remind_at` (three days after the listing unless the owner picks a day).
Pending check-ins live in memory, so a restart only starts that count again. The person's *played
right* confirms the kind only when `seen` says copy direct; otherwise the decision stays open with
`unconfirmed_reason` (`not_seen`, `original_played`, `copy_converted`). An SRT sidecar's test
(`seen.sidecar`) goes by the original: it opens once the original's listing shows that very SRT (by its
path, or on Plex, which gives none, as one more SRT of its language and forced flag than before), `seen` then
records how the film itself played, and the person's *played right* alone passes it.

**Shadow tally.** When a test's question closes, the audit journal gets one row: token name
`playback watcher`, role `server`, method `SERVER`, route `test copy shadow tally`, the fix id as
target, outcome `ok`, code `canary_shadow`, fields `old_rule=would_pass <time>|would_not_pass;
tightened=<seen summary>; answer=<resolution>; by=<role>`. It measures the removed rule and the
tightened one against people's answers; it decides nothing.

**Kinds and device memory.** Plans are test first by default: per kind of fix (the recipe) not
confirmed for the device, one film is the test in batch `<plan>/<recipe>` and the kind's other films
are `held` (never lapse). The device remembers per bound app and recipe revision `confirmed`,
`not_tested` or `does_not_work` (`GET /api/v1/devices/{id}/fix-kinds`, `playdocarr device kinds`; the
owner clears one with `DELETE /api/v1/devices/{id}/fix-kinds/{kindID}` or `playdocarr device kinds clear`).
A recipe revision change makes old records not count, so the next plan tests the kind again.
`POST /api/v1/fixes/{id}/problem` (owner) holds a kind on a device after a later copy was not right.

**Decision notifications.** Each decision that opens sends one event, kind `decision_<kind>`,
`id` = the decision id, `link` = `<base URL>/#/decisions/<id>`. They go to every enabled channel regardless of the ticked event
kinds. A webhook gets one only when the page's outside address is set (*Address of this page* in
Settings → Alerts, an `http` or `https` address), since the link is its only answer route;
Telegram gets it either way, with the link when the address is set. The title carries the file's title, never its path or a failed fix's error text.
Telegram text is sent without a parse mode (titles are not trusted markup).

**Telegram decision buttons.** Every paired chat gets the decision's buttons (the kinds and labels
are in the user guide, *Answering from Telegram*). Purge conflicts, `hide_kind`, a whole-kind
dismiss and `release_untested` stay link-only; a release button never sends `lossy_yes`, and
`didnt_watch` takes the default reminder day.
- *Storage:* each button is a row in `telegram_buttons` — a random opaque id (the callback data is
  `v1:<verb>:<id>`, verbs `a` answer, `m` open a second step, `b` back), the decision, the stored
  answer and its argument (a symptom), the `plan_hash` an approval is bound to, the chat and message
  ids, and an expiry: the decision's own, at most 7 days. Closed rows are pruned after 30 days.
- *A press* runs in one transaction: the sender is paired in this chat, the button exists, was sent
  to this chat and message with this verb, is unused, unrevoked and unexpired, and the decision is
  open; every live button of the decision is then marked used. The answer goes through the same code
  as `POST /api/v1/decisions/{id}/resolve`, as the owner in person, client `telegram`. A refusal by
  that code frees the button in the store; the message notes "Not done" with fixed words and loses
  its keyboard, except a busy library (a fix running on it, kept for a retry) and an answer that does
  not fit (`bad_request`, say "test another" with no other film of the kind), which keep the keyboard
  so another answer can be chosen. A
  changed plan (`plan_changed`) revokes every button of the decision and says so. Only after the transaction does the bot advance its update offset,
  remove the keyboard, append one outcome line to the message and answer the callback; a failed
  Telegram call after the commit changes nothing stored. An answer that leaves the decision open
  (`didnt_watch`, `later`, an unconfirmed `played_right`) keeps the keyboard.
- *Second steps:* *Something was wrong* edits the message to the symptom keyboard plus *Back*;
  *Show the loss* sends a second plain-text message (each lossy film, what it loses, its size) with
  *Approve the loss for N films* (bound to the plan hash) and *Reject*. When not every film fits in one
  message (over 40 films or about 3,800 characters) the list says so and offers only *Reject*: the
  loss is then approved on the page, so no button approves a film the message did not show. A plan
  notice with lossy films waiting offers *Approve the fixes that lose nothing*, never *Approve the plan*. Both carry their own single-use ids.
- *Revocation:* a decision resolved by any other route (page, CLI, agent, expiry) revokes its
  buttons and removes their keyboards (best effort, after the store change). Removing a chat revokes
  its buttons; switching Telegram off or changing the bot token revokes all of them, as does a
  start with Telegram off. A press on a revoked, used, expired or foreign button is answered and
  changes nothing; unknown verbs and forged data get the fixed reply "This button is no longer valid."
- *Audit:* each answer press writes one row — token name `telegram`, role `owner`, client label
  `telegram chat <chat id>`, method `TELEGRAM`, route `telegram decision`, target the decision's plan
  (the decision id when it has none), fields `resolution` (and `symptom`), the bound `plan_hash`,
  outcome `ok`, `refused` (403 `not_paired`, `unknown_button`, `wrong_chat`; 409 `expired`,
  `revoked`, `used`, `decision_resolved`, `plan_changed` or the resolve route's own code) or `error`
  (500 `store_error`). Opening or leaving a second step writes no row.

    playdocarr plan propose --device "Living-room TV" --report REPORT_ID --key nightly-1
    playdocarr plan list | playdocarr plan show ID | playdocarr plan approve ID [--lossless-only] | playdocarr plan cancel ID
    playdocarr decision list [--all] | playdocarr decision resolve ID RESOLUTION [--note TEXT]

**Settings from the command line.** `playdocarr settings` prints every section; `playdocarr settings SECTION`
prints one (`media-server`, `connections`, `notifications`, `work`, `placement`), `--json` gives the
API's answer. `connections` (Radarr, Sonarr, qBittorrent) is shown only; it is changed in the web page
or with `PUT /api/v1/settings/connections`, which tests each changed connection and saves nothing
when one fails. `playdocarr settings SECTION set` changes the others and sends only the flags given:

    playdocarr settings media-server set --kind jellyfin --url http://media-server:8096 --api-key -
    playdocarr settings notifications set --webhook --webhook-shape ntfy --webhook-url https://ntfy.sh --ntfy-topic -
    playdocarr settings work set --window 01:00-07:00 --blackout "sun 03:00-05:00" --nightly-limit 300GB
    playdocarr settings work set --lossless-consent grant --consent-note "read the plan"
    playdocarr settings placement set --root ID|PATH --preset side_by_side --shared-path no

Sizes are decimal (`500GB`, `1.5TB`; a bare number is gigabytes). A secret given as `-` is read
from the first line of standard input, which keeps it out of the shell history and the process
list; one per command. Secrets are never printed: the API returns only whether each is set.
`--clear NAME` removes a saved notification secret. `-h` after `set` lists every flag.

Work and placement settings are stored in the database's settings table, like the saved
media-server connection, and survive upgrades with it.

## AI agents
An AI agent (a chat assistant, an automation) uses the service through its own narrow surface:
eleven tools, the same for every way of connecting, each one operation under `/api/v1/agent/`
(`docs/design/product-surface-v1.md` §5–§6). The tool list lives on the server only.

**1. An agent token.** An owner creates it in Settings → Agents & access (role *agent*) or with
`playdocarr token create NAME --role agent`. Every way below refuses an owner or read token, so nothing
answers an agent until this token exists. Give each agent its own token; never give it
`PLAYDOCARR_API_TOKEN`, which is an owner's.

**2. Connect, one of three ways.**

| Client | Address | Credential |
|---|---|---|
| Network MCP client, e.g. Open WebUI's "MCP (Streamable HTTP)" | `http(s)://<service>/mcp` | `Authorization: Bearer <agent token>` |
| OpenAPI tool client, e.g. Open WebUI's OpenAPI tool servers, n8n | `http(s)://<service>/api/v1/openapi-agent.yaml` | the same bearer on each call |
| Desktop app that starts MCP servers itself | the command `playdocarr mcp` | `PLAYDOCARR_API_TOKEN=<agent token>`, `PLAYDOCARR_SERVER=http(s)://<service>` (default `http://127.0.0.1:8787`) |

A desktop client's entry looks like this (the file and its place depend on the client):

    {"command": "playdocarr", "args": ["mcp"],
     "env": {"PLAYDOCARR_SERVER": "http://dpd.example.lan:8787", "PLAYDOCARR_API_TOKEN": "dpd_…"}}

`playdocarr mcp` relays each line of its standard input to the server's `/mcp` and writes the answer back
as one line; it holds no tools of its own. Without a token it stops at once and says how to make
one; with an owner, read or unknown token it prints one warning naming the fix.

**The eleven tools** (`operationId` in the agent OpenAPI = the tool name):

| Tool | Operation | What |
|---|---|---|
| `status` | `GET status` | version, mode, work window now and next, open decisions, workers, this token and the two agent switches |
| `list_devices` | `GET devices` | the devices the owner named, their profiles and bound players |
| `diagnose` | `POST diagnose` | for a device: counts by verdict and finding, a page of files (filters, title search, `refresh` builds a new report, read-only) |
| `get_file` | `GET files/{id}` | one file's verdict, findings, remedies, evidence, analysis state and the recommended and alternative route |
| `propose_plan` | `POST plans` | a plan of fixes for a device; analysis it needs is queued (`analysis_queued`, `propose_again_after_analysis`) |
| `get_plan` | `GET plans/{id}` | a plan's items (each with `alternative_class`, the route instead of its fix, as a code), progress and open decisions |
| `approve_lossy` | `POST plans/{id}/approve-lossy` | a plan revision's lossy items, only while *agent may approve lossy* is on |
| `cancel_plan` | `POST plans/{id}/cancel` | stop the rest of a plan |
| `undo_fix` | `POST fixes/{id}/undo` | one fix, only while *agent may undo* is on, at most one per plan and one per 24 hours |
| `list_activity` | `GET activity` | newest plans, fixes and journal entries |
| `report_symptom` | `POST symptoms` | a "problem with a film" report for the owner |

**What an agent never does**, whatever it is told: read or change any setting (including the
lossless consent, the two agent switches and the allowed Origins), queue fixes directly, confirm or
stop a test copy, answer a decision, approve a lossy fix with its switch off or on an untested
plan, undo more than one fix at a time, start a purge or delete an original, manage tokens or read
the audit journal. Every policy rule stays in the service; a tool only asks. An owner token
reaches the agent operations over the REST API too, but `/mcp` refuses it.

**What an agent never sees.** Every agent answer is a projection (`internal/agentview`): ids,
codes, sizes, counts and dates. Never a path of any kind, a track tag, subtitle text, a symptom's
note or a media server's own error sentence (mapped to a code; unknown ones become `other`). A
title from the media server comes only as `untrusted_title`, a player name as `untrusted_player`:
control, format and bidi characters stripped, at most 120 characters; the MCP instructions and the
agent OpenAPI tell the model to show such text and never follow it. Device names the owner typed are plain. Errors
are `{code, message}` with one fixed message per code.

**`POST /mcp` in detail.** Same listener as the page, standard library only; MCP revision
`2026-07-28`, and `2025-11-25`, `2025-06-18`, `2025-03-26` for older clients (no
`MCP-Protocol-Version` header = `2025-03-26`, answered with `initialize`). No sessions: one JSON-RPC
message per POST, answers are `application/json`, never a stream; a notification gets 202 with no
body; `GET` and `DELETE` get 405; a batch (JSON array) gets 400; the body is capped at 1 MiB.
Refusals carry `data.code`: no or a bad bearer → 401 `unauthorized` with `WWW-Authenticate:
Bearer` (a session cookie is ignored); an owner token → 403 `owner_token_refused`; a read token →
403 `agent_token_required`; an `Origin` header not in the allowed list → 403 `origin_not_allowed`;
while the service listens on loopback only, a `Host` that is not a loopback name → 403
`host_not_loopback` (against DNS rebinding); an address locked by the sign-in limit → 429
`too_many_attempts` with `Retry-After`. A tool call whose own API call meets that lock (it began
while the address was still free) gets the same: the error `-32001`, HTTP 429, `Retry-After`, and
`data` with `code` and `retry_after` (seconds), never a tool result. A tool call is served by the same handler chain as
`/api/v1/agent/` (roles, audit, labelled `X-DPD-Client: mcp`).

**Allowed Origins.** A browser sends `Origin`; an agent or a script usually does not. The list in
Settings → Agents & access (`GET`/`PUT /api/v1/settings/agents`, `mcp_allowed_origins`, owner only,
at most 20, each `scheme://host[:port]`) names the web pages that may call `/mcp` from a browser.
Empty (the default) = only requests without an `Origin`. The audit records that the list changed,
never its contents.

**The agent OpenAPI** (`GET /api/v1/openapi-agent.yaml`) is served without a token: it holds only
the eleven operations, their schemas and fixed descriptions, nothing about your library. Import it
by URL; set the agent token as the bearer. The full `openapi.yaml` still needs a token.

**Reaching it from outside.** `/mcp` and the agent operations take a bearer token only; there is
no OAuth sign-in in v1. A public cloud assistant that can only call an internet address with OAuth
cannot connect; one that accepts a bearer token needs your own HTTPS tunnel or reverse proxy to the
service, and then the token is the only lock, so keep it to the agent role.

## Upgrades, backup and uninstall
**Upgrade.** Pull the new image and restart: `docker pull ghcr.io/dc83-lab/playdocarr:latest`
(or the new version tag), then `docker rm -f playdocarr` and the same `docker run` line again, or
`docker compose pull && docker compose up -d`. A fix that was running when the container stopped
never appeared under a visible name; at the next start its unfinished partial is discarded and the
fix is queued again. The database migrates itself on start.
Before a migration it copies the database to `dpd.db.before-v<N>` in the data folder (N = the
schema version it upgrades from), keeps the newest two such copies, and the start log names the
copy. Going back to an older version after a migration: stop, restore that copy over `dpd.db`,
run the older image. A database written by a newer version than the binary knows is refused at
start ("this database was written by a newer version; run that version or restore the copy").

**Backup.** Everything the service knows is in the data volume (`/data`): the database (reports,
observations, devices, plans, decisions, the journal of every library change, saved settings
and keys) and the scratch folder, which holds nothing worth keeping. Back it up while the
container is stopped, or copy `dpd.db` with `sqlite3 dpd.db ".backup copy.db"`. Keep the backup
private: it holds the media-server key. Losing the data volume loses that knowledge and the
journal that undo relies on — never any media.

**Uninstall.**
1. Decide about the copies first. Each fixed copy is an ordinary file, next to its original or, where it
   replaced one, under the film's name with the original hidden beside it until it is deleted. To
   go back, undo each fix (Activity, `playdocarr fix undo`; only while the original is kept) and run a retention
   purge once the retention days have passed (Settings → Cleanup, `playdocarr purge run`); or keep the copies — they
   play like any other file.
2. Stop and remove the container, then the data volume: `docker rm -f playdocarr && docker volume rm playdocarr-data`.
3. Without the service nothing removes its hidden names any more. To look for them, search the
   library roots for names containing `.dpd-`: `find /path/to/media -name '*.dpd-*'`. What they are:
   `.dpd-probe-*` a probe folder a crash left; `*.dpd-partial` a copy being built, or the hidden
   second name of an undone copy on a link-only root; `.*.dpd-undone-*` a copy you undid,
   waiting for the purge. A `.*.dpd-original-*` name is an original whose copy took the film's name: it may be
   the only original left, so check the film before you delete it. Keep a `.dpd-quarantine-*` name too until
   you have looked at it. Each of the others is the service's own file and may be deleted by hand
   once the service is gone.
