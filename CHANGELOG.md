# Changelog

Newest first. Versions before the first public release were tried on test installs only; their
entries are short.

## 1.2.0
- **One question instead of a settings tour.** The first run is four screens: account, media server, device,
  and *Replace the files your TV can't play?* Nothing is picked beforehand. One yes covers what took five
  steps: the lossless consent, each library's choice, the pool's disk, and deletion after the undo time. The
  service then checks the library, reads what it must and makes one test film of each kind by itself. Other
  films follow only after you say that film played right.
- **It finds out by itself what it used to ask.** Radarr's and Sonarr's path maps are worked out
  and checked on real files; seeding comes from links and qBittorrent; the pool's disk from the filesystem trial.
  What stays unknown stops the change, never the report.
- **A no pauses deletion.** Originals already held stay, also when you run a clean-up yourself. Only
  *Delete original* on one film still deletes that one.
- **Stop pauses a yes.** Nothing new starts until you press *Continue*.
- **While qBittorrent cannot be read, a film with one link is "not known"** and gets a copy beside it. It was
  taken as not seeding before.
- **The question about a test film says why it is asked and how often**: once per kind of problem on a device.
- **One yes is enough.** After *Yes, replace files*, the films waiting behind a test that played right follow by
  themselves in your fix hours; the second question is asked only without that yes or after *Stop*.
- **"It played right" works for a device picked by its TV profile.** Such a device had no player of the media server
  tied to it, so no play ever counted and the test could not be passed. Now a direct play in the profile's app
  counts, the card says where it was seen, and your answer ties that player to the device. A film seen only on
  another device is named as such.
- **The question about a replaced film on a pool no longer waits for the whole next fix.** The next fix waits for
  one look at whether the pool serves the new file, ten minutes at most. The question then comes within ten minutes
  of your media server's own library scan.
- **Home offers the other apps** (Radarr, Sonarr, qBittorrent, Telegram) once you have answered, until they are
  connected or you press *Not now*.
- **Home says when your films are not where the media server says**, and looks again by itself.
- **Older originals are announced before a renewed yes** that would let them be deleted at once.
- **A quieter page.** Home is a status line and at most three cards, with Undo and the deletion date on each
  film. Settings is two cards; everything else is under *Show advanced*, folded and shorter. Radarr, Sonarr and
  alerts are no longer part of the first run.
- **Fixed: on a mergerfs pool *Replace* was refused** until another part of the card was saved first. One save
  now covers both.
- **Settings from 1.1 keep their meaning.** Libraries that differ show as *Custom, per library*.
- API: `GET`/`PUT /api/v1/settings/replace` and `GET`/`POST /api/v1/settings/replace/run`.
- `scripts/check.sh` draws every screen in Chrome and fails when one breaks its limit on words, buttons or width.

## 1.1.0
- **A library can now replace its originals.** Off by default: every library starts as *report only*, and
  only the owner chooses *Replace the original with the copy*. The verified copy takes the film's name by an
  atomic swap, and the original stays hidden beside it for the days you choose. Undo gives it its name back.
  A remux to MKV, an added audio track and an SRT file still always stay beside the original.
- **After a restart the service asks Radarr and Sonarr again by itself**, so a stopped torrent still ends the
  wait of a film whose download was kept. Before, that waited for the next read of the whole library.
- **You choose when films are replaced** (`replace_when`, `playdocarr settings originals set --when`). Film by film
  (`per_film`, recommended): a film that is not seeding is replaced at once; one that still seeds, or that
  nothing can tell about, gets a copy beside it and is replaced after seeding ends. Or every film at once
  (`at_once`), with seeding going on from the hidden original. The page counts the films that may need a fix:
  not seeding, still seeding, not known (`GET /api/v1/settings/originals/{root}/seeding`,
  `playdocarr settings originals seeding`).
- **A replaced original is deleted by itself, but only when every check passes.** The days are up, the kind
  of fix is confirmed on the device, this very copy was seen playing directly there, no complaint or conflict
  is open, nothing else links to the original, no reboot renumbered the files since the replace, and the copy matches its
  recorded SHA-256. Otherwise it stays, and Settings → Cleanup says why.
- **A *Replace* saved before 1.1 does not start by itself.** Replacing could be saved before it worked. Such a
  library only reports until you choose again what happens to its originals; the page says so.
- ***Delete original* is available** for a film kept as both, on a filesystem that can swap two files itself.
  It is not available on a mergerfs pool.
- **Replacing works on a mergerfs pool**, on the disk that holds the film, once the owner turns on *Replace
  through the pool's disk* for the library. When a disk does not qualify, the page names it and says what to do.
  Replacing on a pool now includes a film that still seeds: its copy is made on
  the same disk and replaces the original there after seeding ends.
- **A copy waiting for seeding to end still replaces its film after a restart that renumbered the disks.**
  Both files are first read whole and compared with their recorded SHA-256; anything else leaves both as they
  are. Copies made before 1.1 have no such record of the original and then wait for a person.
- **The *Replace* choice asks what it needs to know in the same place**, in the first run and in Settings:
  whether a torrent client seeds straight from these files and, on a pool, the pool's disk switch.
- **The converted file of an undone replace is deleted after the retention days**, counted from the undo. It
  goes only while the film's name holds the original, or the copy of a later replace. Before, it stayed on
  disk for good.
- **Connections say plainly what is connected.** Radarr, Sonarr and qBittorrent each have their own block, a
  connected service shows a *Connected* row, and the answer to a test appears on its own card.
- **One request allows the first fixes** (`GET` and `POST /api/v1/first-fix`). It shows one test film per kind
  of fix, its size against the free space, when it starts and what happens to the originals. Accepting it
  gives the lossless consent and queues exactly those films, all or nothing, and never a fix that loses something.
- **Originals are deleted by themselves only after that request is accepted.** After an update, a library
  that already deleted its undone copies by itself goes on doing so, if fixes were allowed too. Deleting
  replaced originals waits until you accept. A library with the deletion consent but no consent to fixes stops
  deleting until then.
- **A film without room waits.** A fix that does not fit above the free-space floor waits, and a smaller one
  runs first. Before, it failed.
- **The original of a test film stays until you answer the test**, whatever else allows its deletion.
- **The device picker shows recent devices first**: those active in the last 30 days, newest first. The rest
  are behind *Show older devices*.

## 1.0.1
- **The first visit makes the owner account.** Within an hour of the first start the page asks for a
  name and a password and signs you in; from then on you sign in with them, on any device. No more
  copying a code out of the container's log (it is still printed, as a fallback). The password is
  kept only as a salted PBKDF2-SHA256 key; change it under Settings → Agents & access (it signs out
  every other browser). Forgot it: restart with `PLAYDOCARR_ACCOUNT_SETUP=on`. Existing installs with
  `PLAYDOCARR_API_TOKEN` keep signing in with it and can make the account in the same place.

## 1.0.0
The surface a stranger meets on a first install.
- **New logo and icon**, new pictures in the README, and the page's header no longer touches the top edge in a narrow window.
- **Replacing originals on a mergerfs pool is built, switched off like every replace in this release**
  (decision 2026-12-18). Such a pool cannot swap two files itself, so the swap runs on the disk that
  holds the film. New per-library switch *Replace through the pool's disk* (`member_disk_replace`,
  `playdocarr settings placement set --member-disk-replace on`): off by default, the owner's in person, and
  offered only where the filesystem check qualifies the pool; what to know first is shown beside it.
  Without it the copy goes side by side and the fix says why. A film that cannot be tied to one disk
  is refused untouched. Where an importer's new version lands on another disk while the copy is made or
  swapped, nothing is renamed and the job ends at once, not at the next start. The journal, the purge list and the fixes show the library's name and the disk.
- **A shared player result says why a playback was not direct** (`observed_reasons`), and one converted
  only for its subtitles or a streaming limit no longer counts against the shipped profile.
- **The image now carries the root certificates.** Without them every https call from the container failed with
  `tls`: Telegram, https webhooks and a media server behind https. The image's smoke test checks for them.
- **When a replace's held original may be deleted is now decided and built, but switched off**
  (decision 2026-12-18, part 1; replace itself stays off in this release). The chosen time counts
  from the exchange, journaled as `exchanged_at`; the kind of fix must be confirmed on the device and
  its bound player app; no conflict may be open (the copy's test answered "something was wrong", a
  later refused or conflicting job on the film, the film's name not holding the copy); the original
  must have no other link. Every held original stays in the purge list, with the first rule that holds
  it as the reason.
- **The playback watcher also watches replaced copies whose original is held** (decision 2026-12-18,
  part 2), those fixed without a test included. A copy's own direct play is kept on its fix
  (`seen_direct`) only when the session started after the exchange and the media server's listing shows
  the copy's size, not the original's. It confirms nothing and asks nothing. A held original now also
  waits for a direct play of its very own copy, whatever its kind's state.
- **A test whose copy took the original's name asks its question** (replace stays off in this release).
  Most media servers list such a copy under the original's own id, so the test waited for ever. It now
  opens once a library check gives the film the copy's size (`seen.in_place`), asks to play the film
  itself, and a play counts as the copy's. It opens even when the held original was deleted by hand. What the test saw is no evidence for deleting the original.
- **The web page says what this version may do to originals** by asking the server (`GET /health`,
  `fixes.replace_enabled` and `fixes.held_purge_enabled`), and a replaced film's row names the kept
  original, an open complaint and a pool that still shows the old file.
- **"Something was wrong" about a copy stays open until a person dismisses it** (`complaints` on the
  fix) and holds the copy's original meanwhile: confirming the kind again, on any device, or answering
  the question the report opened no longer releases it. New: `POST
  /api/v1/fixes/{id}/complaints/{complaint}/dismiss` (the owner in person), `playdocarr fixes
  dismiss-complaint` and a button in Settings → Cleanup. A dismissal deletes nothing and is not
  "played right".
- **Settings → Cleanup groups the originals held by a replace** and says for each why it is kept, what
  else is missing and what you can do; `GET /api/v1/purge` carries every rule's answer under `held`.
  The automatic purge of held originals stays off in this version.
- **An original whose copy was superseded before it was ever seen playing is never deleted by the
  service** (an *arr upgrade, a deletion). The fix remembers it, and putting the exact copy back does
  not lift it.
- **The purge of a held original reads the copy at the film's name whole first** and compares it with
  the full SHA-256 journaled at publication; no recorded hash, a read error or any difference is a
  conflict with nothing removed. Switched off with the rules above.
- **A Matroska copy must declare its tracks before its media data** (new check `matroska_layout`):
  some players fail to play a file laid out the other way (jellyfin-androidtv #5732). A copy that
  does not is refused like any failed check.
- **A very long film name no longer leaves a replace half done.** The hidden names of the original are
  cut to the file name limit, and a replace for which none fits is refused before anything moves.
- **A replace choice the filesystem cannot carry out is refused when it is saved**, with the probe's
  reason (409 `preset_not_allowed`), instead of being stored and never working.
- **`replace, keep seeding` holds the original beside the film, not in a `.dpd/` folder** (decision 2026-12-18,
  O8): the preset is allowed wherever a replace is (the same-folder exchange), the probe's `.dpd/` trial is
  informational, and the per-library setting "a cleanup tool ignores `.dpd` folders" (`dpd_ignored`,
  `--dpd-ignored`) is removed — a request that still sends it is refused as an unknown field. The cleanup-tool
  measurement passed on a test bed (2026-12-17); a "replace" choice still means copy now, replace after seeding
  (owner decision 2026-11-22). Replace stays off in this release.
- **On a mergerfs pool the seeding scan reads the original's link count on the member disks too** and takes the
  higher one: a stat through the pool was seen returning a stale count right after a link was added, which could
  have counted a seeding original as having one link (replace stays behind its shut gate).
- **An undo that stopped before touching any file no longer holds the retention purge** once a later undo of the same
  copy is done (it already did not for a refused undo). The journal marks such a conflict `untouched`; one that moved
  a file, even back, still holds the copy for a person. Records written before this release carry no mark and still hold.
- **A database error while the fix queue starts no longer stops it until a restart.** The start-up recovery
  (journal replay, requeue of attempts a dead process left running) is tried again with back-off (30 s, doubling,
  at most 10 min); until it passes no fix starts and the queue says so (wait reason `start_recovery`). Before, the
  queue stopped silently while the page still showed it active, and a journal that could not be read was never
  replayed for the life of the process. A placement the replay settled but could not save (its fix, the journal's end of the
  job, or any journal write the resume made) counts as a failure too, so the replay runs again before any fix starts.
- **The retention purge removes an undone copy after a reboot renumbered it** (decision 2026-12-16,
  conditions 4-5). Every new copy's full SHA-256 is now read once it is verified (fix stage `hash`)
  and journaled beside its provenance token (`full_hash`). After a device or inode change the purge
  removes an undone copy's last name only when the name carries the copy's fix id, the journal holds
  both the token and the full hash, and on one open descriptor the token attribute and a fresh
  full-file SHA-256 match them; then the branch guard and a last same-file check before the unlink.
  Before, every such name was a conflict and multi-gigabyte copies stayed behind after each reboot on
  hosts whose disks enumerate differently. Still a conflict for a person: copies journaled before this
  version, roots without user extended attributes, originals, names without the fix id, replace.
  The whole read runs without blocking the page or the fix queue; no fix starts on that library meanwhile
  (fix wait reason `purge_reading`), and playback or a stop ends the read with nothing removed.
- **Undo and crash recovery survive a reboot that renumbers disks** (decision 2026-12-16). A host reboot
  can change a file's device number (disk order) and, on a mergerfs pool with the default `inodecalc`,
  its inode; the identity check then refused every undo of an older copy. The keep-both undo and crash
  recovery now recognise such a copy when its size, modification time, sampled bytes and provenance token
  are unchanged and only the device or inode differs; on a link-only root both names must also be one
  current file with at least two links. Each recognition is audited on the job's journal record
  (`rebinds`, durable before the step acts, with the outcome after) and in the service log; the
  journaled identity is never rewritten. Still a conflict for a person: replace, and unRAID's `shfs` or
  any FUSE union other than mergerfs (the purge after such a change: the entry above).
- **No unlink on a mergerfs pool reaches a second disk.** With mergerfs's defaults one unlink removes a
  name from every member disk while every check sees only the first. Before each unlink in a library
  folder (purge, link-only undo, discarding its own partial) the service now requires
  `user.mergerfs.allpaths` to name exactly one member path; anything else is a conflict with nothing
  removed.
- **Every new copy carries a provenance token**: 32 random bytes in the `user.dpd.token` extended
  attribute, read back and journaled with the copy (`token` in the file identity). Where the filesystem
  keeps no user attributes the copy gets none and the fix goes on; the log says so once per filesystem.
- **The HDR10+ → HDR10 copy and its check read the Matroska header's own colour values.** ffprobe drops
  a content light level that has MaxCLL but no MaxFALL, and shows a luminance-only mastering block
  without chromaticities. The mux options and the HDR10 static check now also read the video track
  header through mkvmerge's identification, field by field: such a film keeps its MaxCLL (before, the
  copy went out without it and the check did not notice) and a luminance-only block passes (before,
  the copy was refused and the film stayed transcoding). The check never got looser: every value the
  original carries, in the stream or in the header, must be in the copy within the same tolerances; a
  value the two sources give differently is not passed and the copy is refused with both values named;
  a value only the copy carries is listed in the check's detail.
- **The HDR10+ → HDR10 copy keeps HDR10 metadata kept only in the Matroska header.** The copy's video
  track now gets the original's colour description, mastering display and content light level as
  mkvmerge track options. Before, values the original kept only in its track header (not in the
  stream's SEI) did not reach the copy, and the fix was refused with "static metadata lost". Each value
  is validated first; an unknown one is not passed.
- **A copy published by link names its leftover partial on every filesystem.** Whether the hidden
  `.dpd-partial` name is still on disk as a second copy is now decided from the journal: the name is a
  regular file (not a symlink) with the journaled copy's size and sampled content. Before, it was
  decided by inode equality, so on pools that give a linked name its own inode (mergerfs 2.33) the fix
  result's `leftover_partial` stayed empty although a copy-sized file was still there. A partial with
  other content is not named. This changes only what the fix record says; nothing is removed.
- **The image builds its own FFmpeg 9.1, LGPL** (decision 2026-12-15): from the signed release tarball,
  cross-compiled per architecture, linked only to Debian's zlib, bzip2 and dav1d. The source offer is now
  exact (the tarball plus Debian source packages) instead of a third-party static build of ~70 libraries.
  `scripts/test-in-image.sh` runs the real-file tests against the image's tools, CPU AV1 decoding included.
- **The image carries the notices of the 125 Rust crates compiled into dovi_tool and hdr10plus_tool**
  (`notices/rust-crates.md`); `scripts/fetch-image-sources.sh DEST IMAGE` fetches the complete source bundle.
- **Five screens** — Home, Library, Activity, Devices, Settings — and a seven-step first-run set-up
  that can be left and resumed; stopping it keeps the service report-only.
- **Jellyfin's forecast is offered, not imposed.** It stays off by default; the first run asks once
  whether to ask Jellyfin's own dry run how each file would play on your player, and Settings →
  Fixing carries the same switch (`GET`/`PUT /api/v1/settings/forecast`). It takes effect without a
  restart. `PLAYDOCARR_FORECAST` set to `on` or `off` still wins: the switch is then read-only and names the
  variable, and a change is refused (409 `set_by_environment`); not set, the switch decides. With
  Emby or Plex, which have no dry run, the question is skipped. `playdocarr forecast status` says what
  decided it.
- **A new copy is forecast first.** Once a finished keep-both fix's copy is listed, Jellyfin is asked
  about that copy and its original before the rest of the library (newest fix first; an undone fix's
  copy gets no priority), so the copy check can mark *Copy plays worse* soon after the next library
  check instead of after every other file. Same pace and wait rules; only the order changed.
- **When a copy would show as a separate title, the preview says how to name the files so it
  groups** (decision 2026-12-16, advice only): which file keeps the copy apart, an example name
  built from the real folder or episode name, and that a library manager's naming format and rename
  action can rename existing files (naming Radarr's or Sonarr's Settings → Media Management when one
  is connected). Shown on Jellyfin only, in the fix preview, the fix list's note and
  `playdocarr fix preview` (`tile_advice` in the API). The service never renames a file.
- **Sign-in** with a one-time setup code printed to the log, a session cookie with CSRF protection,
  and at most ten failed sign-ins per address per ten minutes. Named tokens with the roles owner,
  agent and read; an audit journal of every write and refusal.
- **Named devices** held by the server: reports by device, and a memory per device of which kinds
  of fix it confirmed.
- **Plans and decisions**: every fix goes through a plan for one device that tests one film of
  each kind first; a lossy film waits for its own yes; what needs a person is listed under
  *Needs you*. Telegram decision buttons.
- **A Telegram message Telegram accepted is not sent again**: the service remembers each accepted
  send per event and chat, so a repeat of the same event sends nothing. A send whose answer was lost
  (a timeout) is tried once more instead of up to three times; since the Bot API cannot say whether
  the lost one arrived, that case can still show the message twice, never three times.
- **Another file type (remux to MKV)**, on by default (`PLAYDOCARR_REMUX_FIX=off` turns it off): an MPEG-TS, MP4 or
  AVI file whose streams the device plays gets a Matroska copy beside it, every stream copied bit
  for bit and checked stream by stream; always side by side, never a replace. The stream check
  folds each stream's packets as it reads them, so its memory does not grow with the film (a
  two-hour TrueHD track is millions of packets; the first live check ran a 1 GB container out
  of memory), and it reads each file once for all the streams it compares by their packets and
  once for every timeline, not once per stream (a picture track compared by its coded units, and an
  AAC track of an MPEG-TS original, still take a read each; the same 46 GB film with twelve tracks took over
  four hours stream by stream). The service also gives the Go runtime a soft memory target of 60 % of the
  container's limit (`GOMEMLIMIT` wins when set), so the collector works harder before the
  media tools run short. The Matroska copy keeps every track's default flag as the original has
  it (left alone, ffmpeg switches on the first track of each kind, subtitles included), and Blu-ray
  PGS subtitles out of an MPEG-TS file are proved display set by display set: the transport
  stream holds each segment as its own packet, Matroska one display set per block. Both were
  found by the first full check of a 48 GB M2TS film, which refused the copy for them.
- **A compatible audio track (E-AC-3)**, on by default (`PLAYDOCARR_AUDIO_FIX=off` turns it off), in a library
  you approve for it (off until you do): a Matroska film whose
  only problem is its DTS or TrueHD sound gets a copy beside it with every stream copied bit for bit
  and one E-AC-3 track added and set as the default; the original track stays. Its sound is checked
  against the original at five points (level, sync, silence). Only in a library the owner approved
  for it (Settings → Libraries); that approval covers every film in the library, so a plan or a
  report-wide request runs it like a lossless fix. A film that waited for its own yes under an
  earlier unreleased build goes on once its library is approved.
- **SRT subtitles beside the film**, off by default (`PLAYDOCARR_SRT_FIX=on`): a device profile can list the
  subtitle formats its app shows only by burning them into the picture (`subtitle_burn_in`: ass, ssa),
  and a film whose subtitles shown by default are in one of them gets an SRT file written beside it,
  `<film>.<language>[.forced].srt`, made from that track. Lossy — the styling goes, the text and timing
  of every line stay, checked line by line against the track — so each film waits for a person's yes.
  The film is not touched; an existing file of that name is never written over; undo and the
  retention purge treat the SRT file like a keep-both copy. When a playback says which subtitle track
  was on, the SRT is made from that one. A film the same app version played directly and also converted
  is no contradiction, and the SRT is offered for the converted track alone, only when the subtitle
  format is the conversion's sole reason, the server named the track and it is ASS/SSA inside the
  film, and every direct playback under each player's newest app version is known to have had another track, a separate
  file or no subtitles on; otherwise it stays *Not known yet*. The service now records which subtitles
  each Jellyfin or Emby playback had on; playbacks recorded earlier count as not known.
  When nothing says which track it was and the film has several it could be,
  the report lists them and the owner picks one: on the Library page, with
  `PUT /api/v1/settings/subtitle-tracks/{id}` or with `playdocarr subtitle pick`. The pick is dropped when
  the film's file changes, and the approval names the track. Tracks are numbered inside the film,
  whatever files lie beside it, and a track whose title in the file is not the one the media server
  gave is refused. (A track named under an earlier unreleased build, which used the media server's
  numbers, is dropped and asked for again.) An SRT made from one track is never
  taken for another track of the same language: undo it to make one from that track. Plex gives no
  reason for a conversion, so there neither the playback's track nor the pick applies: the SRT comes
  only from the track shown by default.
  Undoing one is told as removing subtitles, never as a copy undone: *Remove these subtitles*, a
  confirm row that names the subtitle file and says the film is untouched, and *Subtitles removed* in
  History, the journal, `playdocarr fixes` and `playdocarr fix undo`; Telegram's buttons and answers speak of
  removing subtitles too. The API's `copy_bytes` for one is the
  subtitle file's own size, never its film's, so *Remove the subtitles of every film of this kind*
  counts files and shows no film-sized figure kept on disk; it says nothing changed when no such file
  was left, and it includes the tested film when the report was put on the only device because it
  named none. The Journal (web and `playdocarr journal`) tells a removed subtitle file's undo as its visible
  name removed and its hidden link kept until the retention purge, never as a copy unlinked, and names
  the row right even when the fix list cannot be read (`GET /journal` marks it `subtitle_file`).
  Hiding every copy of a kind or removing the subtitles of every film of a kind lists the files by name
  before the answer, the first ten in name order and *and N more* (a wrong decision's `copy_names`).
- **Share results**, off by default (asked once as set-up ends, changed in Settings): the
  service prepares a report of what each of your own players did with each kind of file — built
  only from fixed lists of values, never a title, path, address, user name or id — shows it whole,
  and reminds you on Home when a result contradicts the shipped profile or is not in it. You copy
  it and post it yourself through the new *Player results* issue form (or download it,
  `playdocarr share report`); the service opens no connection for it. Maintainers file posted reports
  with `playdocarr share triage` into the CC0 `community-reports/` directory; a profile changes only by
  a reviewed commit after an independent confirmation.
- **Radarr and Sonarr also confirm the stream data** after a copy took its original's name, or that
  was undone (behind the switched-off replace): the size, video codec, dynamic range and audio they
  store are compared with the file as this service read it. When they still describe the old file, the
  fix and the `arr_warning` notification name both values and what to do there (`not_reread`,
  `stale_media_info`, `stream_data` and `differences` on `arr_rescan`); nothing is changed in them,
  and one that tells no stream data is compared by its size alone. A conversion keeps the size and streams of
  both its files on the fix (`result.media`).
- Any fix a report offers is settled by one gate against what this server can run now: an HDR10+
  fix that is switched off, or missing its tool, is no longer offered or awaited.
- The image bundles **ffmpeg 9.1** (was 8.0): with 8.0 the remux and the added track's copies came
  out with shifted timestamps and were always discarded by the check.
- **What happens to the original**, chosen per library: report only or keep both. Replace and an
  automatic purge by consent are built but switched off in this version.
- Before replace and purge can ever be switched on, each now checks again at the very moment it
  acts, and keeps every file when what it finds has changed:
  - a purge of a released original first checks that the film's visible file is still the verified
    copy; if the copy is gone or another file took its name, the original is kept and a person is asked;
  - a replace first checks that the library name still holds the original the copy was verified
    against, and that the copy is still the verified one; otherwise nothing is renamed;
  - a replace also reads the library name right after the exchange: if another file had taken the
    copy's name in between, both files are put back, nothing is published and the fix ends as a
    conflict. A replace interrupted by a restart never ends as a success with another file in the
    copy's place: that file may be a later import, so it keeps its name, nothing is moved, and the
    fix says where the original is, also when the original was already under its held name and the
    film was replaced or moved afterwards. A fix whose replace left its original, or may have left
    it, anywhere but under the film's name is never retried, by a person or by itself: a retry
    would forget that place. A conflict never names another file as the copy, says when the
    replace did not end cleanly, and leaves a copy that was already published beside its original
    under its own name, whether a read failed or another file was found under the film's name, and
    also after a restart: only a copy that was never published is set aside under a hidden name.
    When the copy is found under the film's name but a place its original may be at cannot be read,
    the conflict names that place instead of saying the original is not where it was parked, and a
    fix whose copy has left its side-by-side name points at the copy's new one. A replace
    after seeding and a "delete original" that lose the copy this way end the fix as failed, with a
    notice, instead of leaving it marked as replaced. Notices and the *Needs you* card say "the
    original is unchanged" only of a fix that failed before putting its copy in the library had
    begun (`placement_begun` on the fix and on its error decision marks the others); of any other
    they point to Activity → History for the reason and the files' places, and the Journal tab no
    longer says "nothing overwritten" of every conflict;
  - "delete original" accepts only the very file the copy was verified against (device, inode, size,
    time and sampled content, kept with the fix), no longer any file of the same size and time. A
    fix verified before this, or whose original could not be read then, is listed as held with the
    reason and is never exchanged;
  - an automatic purge reads the library's consent and retention again before each file, so a
    consent withdrawn or a retention raised mid-run stops the rest of that run;
  - a playback seen during a purge run restarts the quiet period before the next file is removed;
  - a "something was wrong" report on a fix is read again right before its exchange and before each
    of its originals is purged, not only when the list was shown;
  - a purge conflict the service wrote down just before a crash still holds later automatic runs,
    and its question to a person is created once on the next start;
  - a purge's first read of the service's hidden name never follows a symlink and never waits on a
    FIFO: anything there but a regular file (a symlink, a FIFO, a folder) is a conflict that keeps
    everything and asks a person; only an absent name counts as already gone;
  - an undo that was refused once and then retried successfully no longer keeps the undone copy
    waiting for a person forever: the refused attempt moved nothing, so the purge offers the copy
    after its retention days like any other. Any other refused record on the file still holds it.
- **What a fix takes, measured**: every attempt records its stages with their seconds, the most
  space it used on scratch and beside the original, and the copy's size; Activity shows them on the
  fix's detail line. After 3 finished fixes of a kind, a plan says "about N min" from this server's
  own history, and the free-space check asks for 1.1 × the largest peak they used where that is
  above the setting (never less than the setting; a refusal names the factor and why).
- **A fix is no longer retried forever**: 3 attempts the service died during, or 50 stopped by
  playback, the window, a blackout or a shutdown without one finishing, fail the fix for a person
  to look at, told like any failure; its retry starts the counts again.
- **A conversion reads the film fewer times, and a pause keeps its work.** The original is read
  twice in full instead of three times and the copy once instead of twice: each file's picture
  timeline and digest now come from one read, with the same checks and tolerances. An attempt
  stopped after its convert finished keeps the converted stream (and the original's timeline and
  digest) in `<scratch>/dpd-kept-<fix id>` with a manifest; the next attempt reuses it only while
  the original (path, device, inode, size, mtime, ctime), the recipe and its revision, every tool's version and the
  stream's SHA-256 are unchanged, and still verifies the copy in full. The folder counts toward the
  space check and goes when the fix ends.
- **Kept totals**: `GET /fixes` and `GET /purge` carry `totals` — published copies, undone copies
  under hidden names and held originals, each counted with its bytes. Home shows the copies' bytes
  beside the originals' line; the purge card shows what the hidden names hold.
- **AI agents** get eleven tools of their own over MCP (`/mcp`, `playdocarr mcp`) or OpenAPI
  (`/api/v1/openapi-agent.yaml`), with an agent token that never sees a file path.
- Operations: the time-zone database is built in and `TZ` is honoured; the database is copied
  before each schema migration, and a database from a newer version is refused.
- The audit journal records a request the service said no to (any 4xx answer) as `refused`, shown
  grey; `error` is left for real failures.
- Fix: the remux and the added audio track judge each player's playback of a file by the newest app
  version that player played it with, so a newer app on one player no longer hides another player's
  transcode for a different reason; and with forecasts off, a fix is refused when the file has played
  directly under a player's current app version.
- Fix: a file replaced by another of exactly the same size is no longer judged on the forecast
  given for the file it replaced. A forecast's key now carries the file's modification time, read
  by the service itself through the library root when a report is built with forecasts on (0 when
  the file is not reachable, which matches on size alone as before). The schema migration rebuilds
  the forecasts table and drops the cached answers; they are asked again in the next work window.
- **Diagnostics file for a problem report**: `GET /api/v1/diagnostics` (owner only), `playdocarr
  diagnostics [-o FILE]` and *Download diagnostics* in Settings → System. One JSON file with the
  version, which settings are set, the tools, the media server's kind and version, each library's
  probe and preset by its id, counts, and the last 50 failed, refused or conflict events. Paths,
  addresses, URLs, keys, film titles and device names are left out, and every free-text reason is
  redacted before it is written.
- **Check the player before blaming a file.** A transcode because the bitrate is over a streaming
  limit (the app's maximum bitrate, or the server's limit for a user or remote connections) gets the
  advice finding `player_bitrate_cap`. When nothing else was found in the file it needs no fix and a
  fix request for it is refused with `player_setting`; anything else found stays, its fix waiting for
  evidence (the server checks nothing else while the bitrate is over the limit). Decoder bitrate limits
  a device profile declares are not a setting and are read as before. Device profiles may name the app's own settings (`player_settings`:
  `refresh_rate_switching`, `max_bitrate`, `default_max_bitrate_mbps`); when they do, the advice
  for a stutter or a server conversion names that setting first.
- **Fixes only on tested server versions.** This release was tested with Jellyfin 10.11 and 12.4,
  Emby 4.10 and Plex Media Server 1.43 (any patch of these). On another version, or one the server
  does not report, reports, file analysis and forecasts run as before, but fixes are refused with
  `server_version_untested`: a new request, a plan approval, and each queued fix at the start of
  every attempt, so a server upgraded while fixes wait holds the queue (nothing is dropped). `PLAYDOCARR_ALLOW_UNTESTED_SERVER=on`
  lets them run anyway. Settings shows the version, whether it is tested and the tested ones; Home
  says so in one line when it is not.
- **Ids that survive a rescan.** If a full rescan or a server upgrade gives a fixed film new ids,
  the fix list re-reads them by path from the newest scan, so the copy's tile, its default version
  and a regression mark are kept; the change is stored once with an audit row ("ids changed after
  a rescan", `ids_changed`) and the old ids stay on the fix (`past_ids`). Whether the supported
  servers renumber ids at all is not measured yet; this is built for the case.
- **A live API-shape test for contributors.** `go test ./internal/<jellyfin|emby|plex> -run TestLive`
  with `PLAYDOCARR_LIVE_<KIND>_URL` and `_KEY` checks every endpoint and field the adapter reads against
  your own server and logs its version; `-dpd.record` saves the answers, redacted, as fixtures the
  offline tests replay. Skipped without the variables, never run by CI. Operator guide: "For
  contributors: testing your media-server version".
- **Narrower test races.** *Fix the rest anyway, untested* releases the held films before it stores
  the answer, so a crash in between leaves the test still asking, never films held with no question;
  the service then finishes the answer itself on its next start, also when the released films
  finished meanwhile, so nobody answers twice (bar a stop while the films are being queued, when
  answering again fixes nothing twice; a retry before that stores the answer without
  releasing twice). A test answered while the listing watcher was reading gets no late question. *Hide every copy of
  this kind* counts a copy stored before copies named their device on the device the report puts it
  on; when it cannot tell (more than one device), it names the copies it left, or refuses rather
  than hide none and say it did.
- **A test's evidence is stricter.** A sighting of the copy playing directly counts only while its
  app is still bound to the device (one from an app unbound since is kept under `seen.unbound` and
  backs nothing — shown so whenever the decision is read and in the record it closes with, so the
  audit never counts it; a direct sighting from the app bound since counts without a restart), and
  a session that disappears is a clean stop only after the full rule held — two
  direct check-ins at least 30 s apart; one check-in and gone is not.
- **Home's *Needs you* shows the decisions that waited longest.** With more than 200 open it used to
  read the newest 200, so an expiring approval or a test holding a plan could be left out while the
  count said 200. `GET /api/v1/decisions` takes `order=oldest` (default `newest`; any other value is
  400 `bad_request`) and its answer carries `total`, the true count; Home asks oldest first and says
  *200 of N decisions, those waiting longest*.
- **A sign-in lock-out leaves a trace on every route, without a flood.** A 429 `too_many_attempts`
  from the sign-in limit used to be audited only on writes (each one) and never on reads, so an
  address hammering `GET` routes after its tenth guess left no trace. Now it is audited on any route
  and method, `/mcp` included, once per client address per ten minutes. Over `POST /mcp`, a tool
  call whose inner API call meets the lock is the JSON-RPC error `-32001` with HTTP 429,
  `Retry-After` and `data.retry_after`, instead of a tool result inside an HTTP 200.

## 0.9.0 — 2026-12-07
- Retention purge: the one deletion, of copies a person undid; started by a person, acts only on
  the list that person saw, waits while something plays.
- Writes from other web sites are refused without a token.
- Fixes to the HDR10+ copy.

## 0.8.0 — 2026-12-06
- HDR10+ → HDR10 copy (lossless, keep-both): for players that play HDR10 but not HDR10+. Off by
  default in this version; on by default since.
- hdr10plus_tool 1.7.2 in the image; third-party notices.

## 0.7.0 — 2026-12-06
- Undo of one fix from the page, CLI and agent tools.
- The copy's name and grouping are forecast before it is written.
- HDR10+ verdict rule; durable renames (folders synced before a step is recorded); arm64 image.

## 0.6.1 — 2026-11-30
- The forecast waits for a play when no user is known; the Jellyfin library is listed as a user
  sees it, so no film is missed.

## 0.6.0 — 2026-11-30
- Playback forecast from the app's own device report (`PLAYDOCARR_FORECAST`, off by default).
- A crash window in the undo of a keep-both copy closed.

## 0.5.7 — 2026-11-29
- A paused fix no longer counts twice against the nightly limit; keep-both on mergerfs pools.

## 0.5.6 — 2026-11-22
- MKVToolNix runs in UTF-8 (non-ASCII track names broke identification).

## 0.5.5 — 2026-11-22
- Lossy fixes of a full enhancement layer, with a person's approval per file (keep-both only).

## 0.5.4 — 2026-11-22
- The copy keeps the original's frame-duration header; journaled publishing, undo, second
  version of the root probe.

## 0.5.3 — 2026-11-21
- The base-layer check tolerates parameter sets the muxer repeats; a cover image listed first is
  not taken for the film's video track.

## 0.5.2 — 2026-11-21
- Cover images no longer block a conversion; every fix outcome is logged; dovi_tool errors are
  reported first. (0.5.1 was never published.)

## 0.5.0 — 2026-11-21
- Keep-both fix queue: Dolby Vision profile 7 → 8.1 copies next to the originals (off on
  read-only libraries).

## 0.4.0 — 2026-11-21
- Notifications (webhook, Telegram), Emby and Plex adapters (early), the Devices screen.

## 0.3.0 — 2026-11-20
- File analysis, with ffmpeg and dovi_tool in the image.

## 0.2.0 — 2026-11-20
- The media server's address and key can be set from the web page.

## 0.1.0 — 2026-11-20
- First image: diagnosis of a Jellyfin library for a device profile, the web page and the API.
