# PlayDocarr — product specification

What the finished product does, every setting it has, and what is built today. Architecture and
the reasons behind it: `docs/decisions/2026-11-20-playdocarr-architecture.md`. Measured
facts quoted here live in `docs/measurements/`.

**Status words used below:** *Built* (in the version named), *Next* (the stage being built now),
*Planned* (decided, not started), *Council* (decided in a later decision record, linked).

## 1. The promise

You name the device you watch on. The service finds every file in your library that this device
cannot play directly (so the media server would have to transcode it), says why and on what
evidence, and fixes it with the least lossy action available — advice first, then lossless
rewrites, lossy rewrites only with your approval — while nobody is watching. It never makes your
library smaller and never overwrites a library file. The only deletion is the retention purge (§2.9),
which you start yourself or agree to in advance for a library: of the service's own copies you undid,
after the retention days, and of an original whose copy took its place, once the rules in §2.9 say it
is safe or you ask for it.

## 2. Functions

### 2.1 Media-server connection — *Built v0.2*, Emby and Plex *Built v0.4, tested live 2026-12-09*, tested versions, live API-shape test and ids after a rescan *Built (unreleased)*
Jellyfin, Emby and Plex are equal adapters behind one contract (`internal/mediaserver`); nothing
in the core knows which one is connected, and a new server is one new package. The address and
key are tested with one read before they are saved. Every adapter only reads: the service never
writes to the media server. Each adapter declares what its server can do, and the UI shows it:

| | Jellyfin | Emby | Plex |
|---|---|---|---|
| Library and Dolby Vision facts | yes | yes | yes |
| What is playing, and how | yes | yes | yes |
| Why it transcodes | yes | yes | no |
| The app's own device profile | yes | no | no |
| Dry-run "would this direct-play?" | guarded, off until its trial | not used | not used |
| Tells HDR10+ from HDR10 | yes | no | yes |
| Tested against | a real server (10.11, 12.4) | a real server (4.10, tested live 2026-12-09) | a real server (1.43, tested live 2026-12-09) |

Emby and Plex were tested live on 2026-12-09 with one device and five files: the report compared
file by file with Jellyfin's over the same library, and playback watched in each server's own
Android TV app. Emby reports an HDR10+ stream exactly like HDR10, so a file that fails only because
of HDR10+ is not found there; the page says so once. On Plex the server's own token cannot see
what is playing (403); the account token can, and the page says which key to use. Sources and the
open questions per server: `docs/research/2026-11-21-emby-plex-apis.md`.

**Tested versions** — *Built (unreleased)*. Each release names the server versions its fixes were
tested with, as `major.minor` (any patch counts): Jellyfin 10.11 and 12.4, Emby 4.10, Plex Media
Server 1.43 (`internal/mediaserver/versions.go`, each row with its evidence). The Jellyfin rows rest
on fixes the server scanned and played; the Emby and Plex rows on the live test of reports and
playback (2026-12-09) only — a fix scanned and played on them is not measured yet. On any other version,
or one the server does not report, reports, file analysis and forecasts run as usual, but every fix
is refused with `server_version_untested` and a reason naming the version and the tested ones: a new
request, a plan approval, and each queued fix again at the start of every attempt (a server upgraded
while fixes wait holds the queue, `worker.waiting.reason` `server_version_untested`; nothing queued
is dropped). A newer server may list, group or scan a copy differently from what
the fix and its checks expect, and that is the risk the refusal keeps out. `PLAYDOCARR_ALLOW_UNTESTED_SERVER=on`
lets fixes run anyway (§3.1). Settings carries `version_tested`, `tested_versions` and
`untested_allowed` under the media server, and Home says so once a version read from the
server is untested ("<server> <version> has not been tested with this release: reports only", or
"fixes run anyway" with the override on).

**Live API-shape test** — *Built (unreleased)*. Each adapter has a test that a contributor points
at their own server (`PLAYDOCARR_LIVE_<KIND>_URL` and `_KEY`; skipped otherwise, and never run by the
project's CI, whose logs are public). It calls every endpoint the adapter uses through the
adapter's own client, fails naming the endpoint and field when a field the adapter reads is
missing or retyped, and logs the server's version. With `-dpd.record` it writes each answer,
redacted (ids, names, paths, titles and hosts replaced by invented ones), as a fixture under
`testdata/live/<kind>-<major.minor>/`; the offline tests replay every recorded fixture through the
adapter's parsers. How to run it: the operator guide, "For contributors: testing your media-server version".

**Ids after a rescan** — *Built (unreleased); the case itself not measured*. A full rescan or a
server upgrade may give a film new item and source ids; whether the supported servers do is not
measured, and the service is built for it. Undo finds a copy by its path and never needs ids. The
fix list's after-scan views (the copy's tile, its default version, the regression mark, playback
sightings) re-read each fix's ids by path — the original's and the copy's — from the newest library
scan, and use the stored ids only when the path is not listed. The duplicate check at enqueue reads
the stored ids, which a view updates; it does not re-read them itself. A change is stored once with an audit row "ids changed after a rescan: old → new" (code
`ids_changed`); the replaced ids stay on the fix (`past_ids`, at most eight), so answers and
playback recorded under them still count.

### 2.2 Device knowledge — *Built v0.1 (tiers 1 and 4)*, onboarding *Council* (§2.15)
What a device plays comes from four tiers, strongest first:
1. **Observed** — the media server reported how a file was actually delivered to this device
   (direct play, direct stream, transcode). *Built v0.1.*
2. **Similar files observed** — a file with the same container, codecs and Dolby Vision profile
   played directly. *Planned.*
3. **The device's own profile** as the app reports it to the server. *Built v0.4* for servers
   that expose it (Jellyfin): stored on first sight, used for a forecast only for a player the
   user confirmed, whose films open in that app (§2.15). Jellyfin 12 no longer passes it in the
   session; there the app's own device report is read in a capture window (§2.15).
4. **Curated profile** — a JSON file in `profiles/`, CC0, with its source and a verified flag.
   *Built v0.1;* four profiles ship today, each tested on one device.

Every conclusion carries its tier, source and date. Two sources that disagree make the verdict
"unknown", and "unknown" never leads to a change on disk. A direct playback and a conversion under the
same app version disagree, with one exception (`diagnose.SubtitleExplained`, the one rule for the
report and the fix gate): for every conversion by the app version each player last used, the subtitle format is its sole
reason and the playback names its track, an ASS/SSA track inside the film as it is now; and every direct
playback under each player's newest app version is known to have had another track, a separate file or no subtitles on. The
file then gets the `subtitle_burn_in` finding for that track (§2.7) and nothing else is proposed. One
playback that does not meet this keeps the disagreement for the whole film, and the verdict "unknown": a
conversion with another reason, for a picture-subtitle track or with its track not named, or a direct
playback whose subtitles are not known (older records name neither).

**Forecast** — *Built (unreleased), off by default*, offered in Settings (§3.3). For a player that is
ready (yours, films open in the app, its device report confirmed for the app version now in use),
the service asks Jellyfin's dry run how each file would be played: direct or transcoded, for which
reasons, and whether HDR is kept. Inside the work window, one question at a time; only local
files the server has already probed are asked about, because for anything else (a `.strm` link, an
item not probed yet) the question would make Jellyfin probe it. A forecast about the
current report decides the verdict over the curated profile; an observed playback decides over a
forecast. No lossless or lossy fix is offered or queued on general rules alone. With forecasts
off, a fix the report offered is refused (`needs_evidence`) when the file has played directly under
a player's current app version (any such playback, whether or not the report saw it). With forecasts on
or off, a direct playback does not refuse the SRT file for the one subtitle track the exception above
sets apart; it refuses every other fix of that file.

**Ground of a verdict.** With forecasts on, every report row says what its verdict rests on —
`observed`, `forecast` or `rules` — with the origin and date of the device profile, the reasons in
plain words and the HDR outcome (kept, drops to SDR, not known). The API, the web page and
`playdocarr report` show the same record; the agent tools show its ground and reasons as codes.

### 2.3 Library report — *Built v0.1*
For one device: every movie and episode with a verdict (plays directly · plays with reduced
quality · will not play directly · not known yet), the reasons, the least lossy remedy and its
provenance. Totals by verdict, in files and bytes. Reports are kept in the database.

### 2.4 File analysis — *Built v0.3*
Some fixes depend on what is inside the file. Today: Dolby Vision profile 7 — a minimal
enhancement layer (MEL) converts to 8.1 losslessly, a full layer (FEL) does not. The file is read
(never written) one at a time while nothing plays; the result is valid while path, size and
modification time are unchanged. Measured: ~7–9 min for a 46 GB film on one spinning disk.
HDR10+ (*Built, on by default*): for a file whose finding offers the HDR10+ → HDR10 fix, the
analysis counts the HDR10+ dynamic metadata messages in the first video stream (the service's own
reader over ffmpeg's copy of the stream; no extra tool). The record says which kind of analysis it
is, so a profile 7 analysis never stands in for an HDR10+ one. HDR10+ files are read only while
that fix can run (§2.7). Remux (`remux`) and added audio track (`audio`) analyses read only the
container and stream list (ffprobe) and answer, by the fix's own source rule, whether the fix may start
from the file (`remux_refusal`, `audio_refusal`: empty when it may; a refusal is still a finished
analysis). Each runs only while its fix can run on this server (§2.7), and an audio file only in a
library approved for added tracks (§3.4).

### 2.5 Advice without conversion — *Built v0.1 (as remedy "advice")*
When a setting on the device or a different player fixes it (for example "choose the second audio
track", "this external player direct-plays it"), that is offered first and nothing is converted.

### 2.6 Fix plan — *Built (unreleased)*
For each file: **recommended** fix and, where one exists, an **alternative**, each labelled
*lossless*, *additive* (adds a track, removes nothing) or *lossy* with what exactly is lost.
"Show plan" changes nothing; "run" takes the id of a current plan, and calling it twice does not
start a second job.

The server decides the choice once (`diagnose.Choose`); the web page, CLI and MCP only show it.
Recommended = the advice when the file has an advice finding (nothing is converted, §2.5); else the
fix a plan would run for the file, classed by its remedy (lossless, needs analysis, lossy with what
is lost, additive); else *keep* (no fix in this version: the media server converts it while you
watch); *none* when the file plays directly. Alternative = the next route for the same problem:
keep, after advice and after a fix alike; none after keep. A finding has one remedy, so advice and
a fix always rest on two findings, two problems: never alternatives to each other. A blocking finding
the recommended route does not remove — a fix's finding beside advice among them — is listed in
`also`. A plan item carries the choice with its own fix taken: keep as the alternative, and in `also`
every other blocking finding (advice included), never the one the item fixes. A fix that cannot
run on this server now is never recommended: while its fix is off on this server — the remux, the
added audio track, the HDR10+ to HDR10 fix (switched off, or its tool missing) — its finding is
report only and says so, and so is the file type or audio finding after its analysis refused the
file or in a report saved before that fix existed, and the audio finding of a file in a library not
approved for added tracks. One gate settles every offered fix this way each time a report is read; the
stored report keeps what the rules found, so a fix switched on later is offered again. Served on every report row (`choice`,
computed when the report is served, never stored), on plan items (`alternative` and `also`, set
when the plan is proposed — a dry run included — and outside the item hash, so approvals are not
affected), and to agents as codes only (`get_file` `recommended` / `alternative`, plan items
`alternative_class`). "Run by id" is the plan's approve (`POST /plans/{id}/approve` with the
plan's hash): approving the same plan twice queues each fix once.

*Plans and decisions — Built (unreleased), F5 step 3a* (`docs/design/product-surface-v1.md` §1, §6):
an agent proposes a plan for one named device (`POST /plans`, idempotent by key); lossless files are
approved by the server only under consent, preset and tonight's limit (added audio tracks too, in a
library approved for them, §3.4), lossy ones never; what waits
for a person is a decision (`GET /decisions`, web page `#/decisions/<id>`, Home's main card).
The operator guide lists the routes, roles and refusal codes.

### 2.7 Fix primitives — first one *Built v0.5*, in this order
| Primitive | Loss | Status |
|---|---|---|
| Dolby Vision 7 MEL → 8.1 | none | Built v0.5; may replace the original (unreleased, 1.1) |
| Dolby Vision 7 FEL → 8.1 | lossy | Built v0.5.5, per-file approval; may replace the original (unreleased, 1.1). The enhancement layer is not saved beside: with keep both the original stays untouched; with replace it can be restored only while the original is held, and the approval says so (*Lossy approval*, §2.9). |
| HDR10+ → HDR10 (remedy `hdr10plus_to_hdr10`) | none: every picture bit and the HDR10 static metadata stay; only the HDR10+ dynamic metadata goes | Built; may replace the original (unreleased, 1.1); **on by default** since its copy direct-played on a real device (2026-12-07); `PLAYDOCARR_HDR10PLUS_FIX=off` turns it off, and it needs `hdr10plus_tool`. For a plain HDR10+ file (no Dolby Vision) on a player whose profile refuses `HDR10Plus` but not `HDR10`: the report's `hdr_range_type` finding then offers it as lossless, otherwise it stays report-only. Takes Matroska with one HEVC video track first, constant frame rate, no Dolby Vision configuration, and HDR10+ found by file analysis. The copy's video track header gets the original's colour description (matrix, range, transfer, primaries) and its mastering-display and content-light-level values as mkvmerge track options, so values the original keeps only in its Matroska track header, not in the stream, are kept too; each value is read field by field from the original's probe and from its track header (mkvmerge's identification, which also shows what ffprobe cannot: MaxCLL without MaxFALL, a mastering block with luminance only) and validated (a known colour code, a chromaticity in 0–1, a luminance up to 10 000 cd/m² with the minimum below the maximum, a 16-bit light level); an unknown or out-of-range value, or one the probe and the header give differently, is not passed, leaving the check to decide. Verified: a picture digest that ignores only HDR10+ SEI messages is equal, the copy carries no HDR10+ message, keeps `smpte2084`, the original's primaries and matrix, and every colour code, mastering-display and content-light-level field the original carries — in its probe or its track header — present and equal in the copy (chromaticities within 0.00001, luminance within 0.00005 cd/m², codes and light levels exact); a field the original carries but gives two ways or cannot read refuses the copy with the values named, a field the original lacks is not required and, when the copy has it, is named in the check's detail; plus the shared checks below. While off (or while `hdr10plus_tool` is missing), `GET /fixes` lists it under `worker.remedies_off` with the reason, the finding is report only and says that this fix cannot run on this server now, no file is analysed or awaited for it, no plan holds it, and a request for it is refused `remedy_off` with that reason. |
| Container remux to MKV (remedy `remux_to_mkv`) | none: every stream copied bit for bit; only the file type changes | Built, keep-both only, **on by default** (`PLAYDOCARR_REMUX_FIX=off` turns it off) since its copy direct-played on a real device where the M2TS original did not (2026-12-11). For a file whose only finding that stops direct play (or is unknown) is `container`, on a profile that lists `mkv`: that finding then offers it as lossless (action `remux_container`); with any other blocking finding, or a profile without `mkv`, it stays report-only and says why. The same holds when the evidence names another cause: a Jellyfin answer for the file, or a playback of it under that player's own newest app version (each player is judged by the newest app version it played this file with, so a newer app on another player hides nothing; an older version of the same player is stale; a playback only under an app version the player has since replaced still counts, which only withholds a copy), that was not direct and gives any transcode reason besides `ContainerNotSupported` makes the finding report-only in the report (never advice; a fix asked for it is refused `not_lossless`), and when such evidence appears only after the report, refuses a fix asked for later (`needs_evidence`) — forecasts on or off (`diagnose.OtherCause`, the one rule). A remux file analysis (kind `remux`, ffprobe only) answers first whether the source may be remuxed. Sources proved end to end on real files: MPEG-TS (`.ts`, `.m2ts`), the MP4/QuickTime family and AVI; any other container, a file already in Matroska, a file without a video picture track and a file with a stream Matroska would drop (a data stream) are refused before anything is written. Verified: the stream-copy identity check below (every stream pair, the stream set, tracks, chapters, duration, every timeline, the Dolby Vision and HDR10 records) plus equal decoded-picture hashes at the five sample points. The copy is always written beside the original as `.mkv`, never in its place, whatever the library's originals choice. While off, `GET /fixes` lists it under `worker.remedies_off` with the reason and a request for it is refused. An MP4 target for a device without Matroska is not offered. |
| Add a compatible audio track (remedy `add_eac3_track`) | additive: every original stream copied bit for bit; one E-AC-3 track is newly encoded and added | Built, keep-both only, **on by default** (`PLAYDOCARR_AUDIO_FIX=off` turns it off; owner 2026-12-12), approved per library (that approval is off by default). Answers the `audio_codec` finding (no audio track in a format the profile's `audio_codecs` lists) only when it is the file's only finding that stops direct play (or is unknown), the profile lists `eac3` (not under `not_known`) and `mkv`, the file is Matroska and the track the diagnosis judged (the default track, else the first) is DTS (any profile: core, DTS-HD MA, DTS:X) or TrueHD (with or without Atmos; the decoder gives the bed); the finding then carries remedy additive and action `add_compatible_audio_track`, otherwise it stays report-only and its explanation names the one reason. A file that already has a playable track keeps the advice finding `audio_default_track`. The single-cause evidence rule of the remux holds (`AudioCodecNotSupported`), plus one more: a playback that was not direct and lists no reasons (Plex never lists them) counts as naming another cause when its stream flags say the video was converted or the audio was played unchanged. What is encoded: one track, by ffmpeg's built-in `eac3` encoder (no new tool), from the judged track; its layout when the encoder takes it, more than six channels (7.1 TrueHD) downmixed to 5.1(side), an unnamed or other layout refused; 48, 44.1 or 32 kHz kept, any other rate made 48 kHz; 640 kb/s for three to six channels, 256 kb/s stereo, 128 kb/s mono — enumerated Go constants, never from data. The new track takes the source track's language, is titled `E-AC-3 <layout> (from DTS|TrueHD)` and **becomes the default track** (the source track's default flag is cleared, so the device picks the new one by itself; every other flag, tag and stream stays, and the original track can still be chosen in the player). Stream order: every original stream except attachments, then the new track, then the attachments. An `audio` file analysis (ffprobe only) answers first whether the file can take the track. Verified: (a) every original stream by the stream-copy identity check below, with exactly one copy stream set aside as the added track and the cleared default flag the one allowed difference; (b) the added track's codec, layout, channel count, sample rate, default flag and language, its first timestamp and its last packet's end within one E-AC-3 frame (1536 samples) of the source track's; (c) decoded sound at the five sample points — the source decoded and downmixed to the target layout by the same decoder: at least three points must carry sound (above −60 dBFS) or the copy is refused as unprovable, each channel within 3 dB RMS of the source, the best lag of the mono sums at most 10 ms, silence where the source is silent; (d) equal decoded-picture hashes at the five points; never the tool's exit status. Refused before anything is written: any other container or codec, a layout the encoder does not take. It runs only in a library whose owner-only setting *Add compatible audio tracks* (`add_audio_tracks`) is on — checked when offered, when queued (`library_not_approved`) and again when the fix starts — and only when the ffmpeg in use lists the `eac3` encoder. That setting is the approval of every film in the library (owner, decision `2026-12-12-added-track-approved-per-library`); no film needs one of its own: a plan item of class `additive` says what it adds (`adds`) and is approved as a lossless one is, by the server under the standing rules or by the plan's own approval; in a library not approved it waits with the reason `library_not_approved` and goes on once the library is approved; a report-wide request queues it, and `approve_lossy` has no part in it. Always written beside the original as `.mkv`, never in its place, whatever the library's originals choice; "delete original" is never offered for it. While off, `GET /fixes` lists it under `worker.remedies_off` with the reason, the finding is report only and says so, and nothing is analysed or awaited for it. An AC-3 track (for a profile that lists `ac3` but not `eac3` — the shipped Emby and Plex ones) is not offered in this version. |
| SRT subtitles beside the film (remedy `srt_sidecar`) | lossy: the subtitles' styling (positions, fonts, colours, karaoke effects) goes; the text and timing of every line stay, and the film is not touched | Built, **off by default** (`PLAYDOCARR_SRT_FIX=on`) (decision `2026-12-11-srt-sidecar-when-offered`; kept off by default after the live check, owner 2026-12-15). Answers the `subtitle_burn_in` finding: the profile lists under `subtitle_burn_in` the subtitle formats its app shows only by burning them into the picture (`ass`, `ssa`), and a file whose delivered track (the first forced one, else the first default one) is in one of them — or whose observed or forecast transcode names the subtitle format — gets the finding. A transcode whose playback named its subtitle track is that track's (`subtitle_track`, by the stream's number inside the film; files beside the film are not counted), and only for the file it played: a playback last seen before the file was modified names no track. One that names no track is pinned to the delivered ASS/SSA track, or to the file's only one when no other track that is not SRT could have caused it; otherwise the finding is report-only, says why and lists the film's own ASS/SSA tracks (`subtitle_choices`). The owner picks one (`PUT /settings/subtitle-tracks/{id}`, the Library page, `playdocarr subtitle pick`; never an agent), and the finding, the analysis, the approval's `loss` and the fix are then for that track; the pick is kept with the file's size, modification time and streams, counts only while they are the same and is dropped by the next report once they differ. Plex gives no transcode reasons, so there neither a playback's track nor a pick applies: only the delivered track counts. The finding is advice when the file already has an SRT track in the same language with the same forced flag (pick it; two tracks without a language match only when the SRT is this service's own `<film>.und[.forced].srt`; an SRT this service made counts only for the track it was made from), report-only when the track is a separate file or when this service's SRT from another track of that language and forced flag is beside the film (until that fix is undone: both files would have one name), and otherwise remedy lossy with action `make_srt_sidecar`. A `subtitle` file analysis (ffprobe only) answers first whether the file has a track an SRT may be made from; it does not read the words. It refuses a file with no ASS/SSA track, several with none delivered, an unreadable language tag or a timeline that does not start at zero (`subtitle_refusal`). What is written: one SRT file by ffmpeg from the source track (the one a playback or the owner's pick named, else the delivered ASS/SSA track, else the only one), named `<original base>.<language>[.forced].srt` beside the film (`und` without a language tag), at most 32 MiB, which is what it counts toward the nightly limit. Verified against the track's own events (read from the track's packets by ffprobe, not decoded): the cues, in the file's own order and none starting before the one ahead of it, pair one to one with the events that show words in time order, each cue within 1 ms of its event at both ends, the same words line for line; never the tool's exit status. A track whose words ffmpeg cannot carry faithfully (brace comments, `\h`, drawings: it writes them out as text) fails that check, and the SRT is deleted, never offered. Published through the same journal as a keep-both copy (`RENAME_NOREPLACE` or a link), **never over an existing file**: if the name is taken (a person may have put an SRT there) the fix is refused with that reason and nothing is written; it is never a replace. Undo and the retention purge treat it as a keep-both copy. Each film needs a person's approval: a plan item of class `lossy` whose `loss` names the styling; the direct route needs `approve_lossy`. While off, `GET /fixes` lists it under `worker.remedies_off` with the reason, the finding is report only and says so, and nothing is analysed or awaited for it. |
| Video re-encode | lossy | Out of scope: hardware encoders cannot carry Dolby Vision |

Each primitive is tested Go code; recipes are data that only name primitives. "Verified" means
frames, duration, timestamps, declared frame rate, tracks, Dolby Vision profile and non-black
samples match — never "the tool exited 0". A Matroska copy must also declare its tracks before its
first block of media data (check `matroska_layout`: the Segment's `Tracks` element before its first
`Cluster`): some players fail to play a file laid out the other way (jellyfin-androidtv #5732).
*Built (unreleased).*

Stage 3 groundwork — the stream-copy mux primitive, *Built, used by the container remux*: one
primitive rewrites a file into Matroska or MP4 with every stream copied (ffmpeg `-c copy`, all
streams, metadata and chapters), refusing MP4 up front when the file has an attachment or a
subtitle MP4 cannot carry by copy. Its identity check proves each stream came through untouched,
as defined in `docs/decisions/2026-12-07-stream-copy-mux-identity.md`: H.264 and HEVC by a digest
of every NAL unit, AAC out of MPEG-TS through the ADTS normaliser (refused when its headers change
configuration mid-stream), Blu-ray PGS subtitles out of MPEG-TS into Matroska joined into display sets as the
Matroska muxer joins them, every other stream (attachments included) by its packet list, codec
configuration by content; the Dolby Vision and HDR10 records of the container must survive too
(MP4 refuses a Dolby Vision stream up front); plus the shared track, chapter and duration checks
and the timeline of every video, audio and subtitle stream. The allowances, each with its reason,
are listed in the decision. A framing change without a tested normaliser fails with that reason —
for example AAC or AC-3 from Matroska into MP4 when the ffmpeg in use carries the encoder delay a
few samples different (9.1 does, 8.0 does not). The container remux recipe (row above) uses it with a
Matroska target only; its picture check reads each file's samples from that file's own start, since an
MPEG-TS rarely starts at zero and a remux does. Nothing uses the MP4 target yet.

### 2.8 Placing the result — core *Built v0.1*, keep-both wired *Built v0.5*, root probe v2 *Built (unreleased)*
- **Keep both**: the fixed file is placed next to the
  original under a name the media server can group, with no quality words, so a library manager
  never treats it as an upgrade (measured with Radarr, 2026-11-20). Caveat measured 2026-11-21:
  Jellyfin shows the copy as a *second item*, not a version, when the original's name does not
  follow `<folder> - <label>`.
- **Replace**: only through an atomic name exchange (`renameat2` EXCHANGE), only where a trial
  exchange in the same folder passed, and only in a library whose owner chose it. On since 1.1
  (owner 2026-12-22; `placement.ReplaceGateOpen`). Pooled filesystems (mergerfs)
  refuse the exchange (measured) — keep-both there, unless the owner opted in to the pool's disk
  (§2.11). *Built (unreleased, 1.1):* a fix
  on a replace preset publishes by the journaled exchange — the verified copy takes the original's
  name and the original moves to a held hidden name beside it (`.<name>.dpd-original-<job>`, also
  for `replace, keep seeding`: no `.dpd/` folder, decision 2026-12-18 O8, after the cleanup-tool
  measurement M1 passed with this name; a name too long for the filesystem is cut at its end, and a
  replace for which no hidden name fits is refused before anything moves); the undo exchanges them
  back while the original is held. Tested on fakes and, under the `acceptance` build tag, on real ext4, xfs and
  btrfs; the shipped gate is a constant, shut in tests only by an unexported hook.
- **Report only**: never places anything.
- **Copy check** — *Built (unreleased), with forecasts on*, read-only
  (`docs/decisions/2026-11-29-v1-scope-after-the-rig.md`, item 4). Before a copy is queued, the HDR format it would have is
  compared with the device report of every ready player the report is about; a player that does
  not take it blocks the copy (`copy_format_not_supported`) with the reason. After the copy appears
  in a later report as a source of its own it is forecast like any file; an answer worse than the
  original's on the same player (transcode where the original plays directly, SDR where it keeps
  HDR) marks the fix `regression` with the reason. Nothing is undone because of the mark; the
  mark offers the undo of that one copy (§2.11) — *Built (unreleased); live run pending*.
- **Root probe** (roadmap item 2): every library root is probed at start and on request —
  rename without replace, link(2), exchange, and exchange into its own `.dpd/` folder, each
  reported apart; the filesystem's name is shown, never used. Keep-both is allowed where rename
  without replace or link(2) works, report-only where both fail; the fix engine decides by this
  run's probe only. Replace is allowed where the exchange passed, or through the pool's disk (§2.11).

### 2.9 Canary and retention — canary *Built v0.5 (confirmed by a person)*, test one film per kind *Built (unreleased)*, retention purge of undone copies *Built (unreleased); live run pending*, automatic purge by consent *Built (unreleased)*, "delete original" *Built (unreleased, 1.1)*, the purge of a replace's held original *Built (unreleased, 1.1)*
The first fixed file of a batch is a canary: the batch waits until that file is observed playing
directly on the device. *v0.5:* a person confirms it (web page Work screen, `playdocarr fix confirm`); an
agent cannot.

*Test one film per kind — Built (unreleased)* (`docs/design/user-flow-v1.md`,
`docs/decisions/2026-12-07-user-flow-test-per-kind.md`, `docs/decisions/2026-12-07-canary-confirmation-v1.md`).
A **kind** of fix is the recipe a plan item runs (same source problem, same recipe; not split by
resolution, bitrate or loss). Each device remembers, per player app bound to it and per recipe
revision, whether a kind is `confirmed`, `not_tested` or `does_not_work`, with how it became known,
the test film, a note and a date (`GET /api/v1/devices/{id}/fix-kinds`, `playdocarr device kinds`; the
owner clears a record). A kind counts as confirmed when a bound app has a `confirmed` record at the
recipe's current revision and no bound app has `does_not_work`.

A plan is **test first** by default; **untested** ("Fix everything without a test") is the other
mode and records nothing (an agent's untested plan waits for the owner's approval). In a test-first
plan, per kind not confirmed, one film — typical of the kind (its most common remedy), then the
quickest (smallest) — is the test: queued alone as the canary of its own batch (`<plan>/<recipe>`),
now under the idle rule when the owner chose "now", else in the work window. The kind's other films
are `held`: they wait for the test and never lapse. The owner can swap the test film while it has
not started. A confirmed kind queues at once with no canary; a `does_not_work` kind is refused
("this fix does not work on <device>").

The test's question and its ready notice open only when the media server lists the test copy
(after its scan), not at publish. The notice names the film, the device, which version to pick,
how many films wait, and that two minutes and one jump ahead is enough. **Only a person passes a
test; playback never does** (decision F). The playback watcher only prompts once when the copy is
first seen playing on the device (plus one reminder, on a day the owner picks, three days on by
default) and records what the server saw for the answer screen: *seen playing directly* (the copy's
own source id, an app bound to the plan's device, `DirectPlay` with video and audio untouched,
not paused, on two of the app's check-ins at least 30 seconds apart — Jellyfin and Emby
`LastPlaybackCheckIn`; Plex has none, so two watcher sightings 30 seconds apart with the position
moving — or a clean stop after both such check-ins; one check-in and then gone is not a clean stop).
A direct sighting counts only while its app is still bound to the device: one whose app was unbound
since is set aside (`seen.unbound`, kept, never deleted) and backs nothing; *seen converted* (the copy played there, not fully
direct); *original played* (the original played there after the copy was listed). A transcode
flip, retries or an error are evidence lines, never a fail. A shadow tally audit row per test copy
(code `canary_shadow`) says what the removed two-minute rule would have decided and what the
tightened rule saw. An SRT file beside the film (`srt_sidecar`) has no copy of its own to list or
play: its test opens once the original's listing shows that very SRT, what plays is the film itself
with those subtitles turned on, and the person's *played right* alone passes it (a direct play of
the film seen since only supports it).

Answers (owner only; no agent tool answers): *played right* — when the copy was seen playing
directly, the test passes (`canary_by: owner`), the device remembers the kind `confirmed` ("seen
playing directly") and the held films follow by themselves under a standing yes (*Yes, replace files*), else a `release` decision opens for them; otherwise (nothing seen, only
the original played, or the copy converted) nothing is remembered and the question stays open with
`unconfirmed_reason` (`not_seen`, `original_played`, `copy_converted`) in plain words. A device
with no player bound (chosen by its TV profile) hears its profile's app, except a player bound to
another device, and *played right* binds the player seen; a play elsewhere is only named. *Something was
wrong* with a symptom ends only that kind's batch: the kind holds on the device in every open plan,
a confirmed memory leaves confirmed, and a `wrong` decision offers advice by symptom (cheapest
first; "another recipe: none in this version"), *test another* film, *don't offer* (`does_not_work`,
its films not started refused in every open plan of the device), *hide this copy*, *hide every copy of this kind* (stating the GB kept until
cleanup; a direct copy stored before copies named their device counts on the device the report puts
it on, and when no device can be told for such copies — more than one device kept — it refuses if
it would hide none and otherwise names the copies it left) and *dismiss*. *I didn't watch* keeps waiting, with one reminder. *Fix the rest anyway,
untested* releases the held films, remembers `not_tested` ("rest fixed without a test, <date>") and
closes the test, in that order: a crash or a failed write in between leaves the films released and
the test still asking, never an answered test with films held and no question left; the next plan with the kind offers a test again. The release click (*tonight* or
*now when idle*, showing the films, nights and GB left) is the held films' approval — lossy films
only with their own yes — and lapses seven days after the click, only until the kind's first
released film starts. A plan with held films or an open test never expires. The same *Something was
wrong* reaches any later copy (`POST /api/v1/fixes/{id}/problem`, owner): the kind holds on that
device (queued fixes cancelled back to held), memory leaves confirmed, other kinds go on. Either
answer is also kept on that copy's fix as a complaint, which holds a replaced original until a person
dismisses it (*Complaints*, below). Nothing is hidden or deleted on its own. A `canary` decision stored by an older build still answers:
*continue* is *played right*, *stop* is *something was wrong* with no symptom.

*Removed: the canary passed from observed playback.* An unreleased build passed a waiting canary by
itself after two minutes of direct play; decision F switched it off with no toggle (a lab run saw a
server report a session moving on while the app showed one frame). Records it stored keep
`canary_by: playback`; nothing sets it now.

*Canary states — Built (unreleased), F5 step 3a.* A canary record carries `canary_state`:
`waiting` (published, nobody has answered), `passed` (a person said it played right and, for a test
of a kind other than an SRT sidecar's, the server saw it play directly; or the owner fixed the rest untested) or `failed` (a
person said something was wrong), and `canary_by` (`owner`, `untested`, or `playback` on records an
earlier build stored). A record stored before the states were kept reads as it did: confirmed =
`passed`, unconfirmed = `waiting`. A whole-plan plan (the earlier rule, one canary per plan) still
answers *continue* (= confirm: the rest of its batch may run) and *stop* (= reject). **Stop fails
only that canary:** the record stays `done` with `canary_state: failed`, the rest of its batch — one
plan — becomes `cancelled` (kept, never deleted), no other batch is touched, and a `regression`
decision offers *Undo this fix* for that one copy (or *dismiss*: keep it). The web page answers the canary
through that decision (Activity's canary card and `#/decisions/<id>`), the CLI with `playdocarr fix confirm` /
`playdocarr fix reject`, the API with `POST /decisions/{id}/resolve` or `POST /fixes/{id}/confirm|reject`;
only an owner answers, no agent tool does. The global Stop (`DELETE /fixes/queue`) is separate:
every queued fix of every batch becomes `cancelled`, the running fix stops, and after a yes to replacing
files nothing new starts by itself until the owner continues.

A replaced original is purged only when **all** hold: the chosen time is up, every kind of fix its
job applied is confirmed on the device, this very copy was seen playing directly there, no conflict
is open, and the copy at the film's name is proven unchanged (*A replace's held original*, below) — or a person asked to delete it (*Delete
original*, below). This purge is the only deletion of a finished file the service ever performs.

*What happens to the original — Built (unreleased, 1.1)*
(`docs/decisions/2026-12-07-originals-choice-at-setup.md`). A converted copy
doubles the space, so the person chooses once per library (§3.4; the first-run wizard asks it too;
until then the library is report only): **keep both** (the `side by side` preset; nothing is ever deleted
on its own) or
**replace the original with the copy**, keeping the original for undo for a time they pick — at
once (0 days), 3 days, 14 days or any 0..36500. Replace sets one of the two replace presets (§2.13),
that many retention days, and the purge consent below. The person picks which (owner decision
2026-12-22): **per film**, recommended (`wait for one link`: a film that is not seeding is replaced at
once, one still seeding gets a copy beside it and is replaced after two quiet scans; if a reboot
renumbered either file meanwhile, both must first match their journaled SHA-256, read whole,
`docs/decisions/2026-12-23-later-replace-after-renumbering.md`), or **at once**
(`replace, keep seeding`). Beside it the screen counts the library's films that may need a fix: not
seeding, still seeding or linked elsewhere, not known. The counts are read then, by the rule a fix
follows; it says that a held original takes space too, never that no double space appears. Retention 0 means "at the first idle
moment after the copy is verified and published" (for an undone copy: after the undo); it never means
"never delete", and the web page offers it in words ("delete at once"), not as a bare 0. The choice is
`GET/PUT /api/v1/settings/originals/{root}`, `playdocarr settings originals` and the Settings → Libraries
block. Replace needs the torrent question answered no and a filesystem probe that allows it. In a build whose gate
is shut, replace answers 409 `replace_gate_closed`.

*Automatic purge by consent.* Choosing replace is the person's consent, given in advance, that the
purge runs by itself (`auto_purge`, with `auto_purge_since`; owner only, never an agent; every change
is an audit row with who and when; choosing keep both withdraws it). On a library with the consent
the fix worker runs the same purge a person would run, for that library alone, once a name is
eligible: the idle rule (one quiet check, more in a row after playback was seen), the identity
re-check before every unlink, at most 20 names a run, nothing seeding, hold-while-linked honoured,
stop at the first conflict. Each removal's journal record says "automatic, consent given <date>";
the run is kept with who `automatic`, sends the `purge` notification and leaves one audit row
(route "automatic purge"). A run that stops at a conflict opens a `purge_conflict` decision (dismiss
only, after the person looked at the file): no automatic run starts on any library until it is
dismissed. A refused or failed automatic run waits an hour before that library is tried again.
Without the consent nothing changes: a person starts every run. Undone copies' hidden names on that
library follow the same consent, and so does the held original of a replace once every rule below passes.

*The consent card — Built (unreleased, 1.1)* (`docs/decisions/2026-12-23-consent-card-and-earlier-consents.md`).
`GET /api/v1/first-fix` shows the test films the first fixes would make for a device, one per kind, against
the free space of each filesystem; `POST` (the owner in person) gives the lossless consent, accepts the
card and queues exactly those films, all or nothing. The purge consent of a library acts only once the
card is accepted. A lossless consent from before 1.1 counts as accepted for what it covered then: undone
copies, where the purge consent is from before 1.1 too, never a held original. The usual test film gives
way to the smallest one of its kind that fits; without room for any, the card cannot be accepted and says
how much is missing. The queue runs in waves that fit: a fix without room above the floor waits (`no_space`) and
the next one that has it runs. A future deletion is never counted as free space.

*A replace's held original — Built (unreleased, 1.1)*
(`docs/decisions/2026-12-18-held-original-purge-evidence.md`). Each rule only ever holds more:
anything unknown, missing or unreadable keeps the original, with the reason in the purge list. It
may go only when all of these hold:
- **The chosen time is up, counted from the exchange** (on a pool's disk from when the pool was seen to
  serve the copy). The journal records when the copy took the
  film's name (`exchanged_at`; for a replace after seeding, that later exchange, not the side-by-side
  publish). A file's own time is never used; a replace without a recorded time waits for a person,
  and an undone replace starts no clock.
- **Every kind of fix the job applied is `confirmed` now** for the fix's device and its bound player
  app, at the recipe's current revision (above: a direct play the server saw and a person's *played
  right*). No device, no bound app or a failed read counts as not confirmed.
- **This very copy was seen playing directly** on the fix's device since it took the film's name
  (*The copy's own sighting*, below; a test copy's direct sighting beside its original counts, it is
  the same file). Another copy of the same run, or the kind confirmed by another film, does not stand
  in for it, so a run without a test releases nothing before a sighting.
- **No conflict is open.** Three things are conflicts: (a) a person's *something was wrong* about
  this copy — its own test answered so, or the copy reported later — that nobody has dismissed
  (*Complaints*, below); (b) a later journal job on the film's name or the held name ended in a
  conflict or was refused, until a still later job on that file ends `done` (a refused purge of this
  original, such as "still seeding" or "not idle", is a retry, not a conflict; one that stopped at a
  conflict stays one); (c) the film's name is gone or holds anything but the copy the journal
  recorded. A copy, or a held original, that a reboot renumbered (§2.11) is not another file, so it
  is not (c) and never holds the original for good; but the service never deletes an original after a
  renumbering: it stays, with the reason "renumbered by a reboot", and a person may delete it.
- **It is not an open test.** While the film is the test of its kind and nobody answered, the original
  stays, also from a person's run and also where another film confirmed the kind. *Played right*, or
  letting the waiting films go untested, ends this rule; the kind must still be confirmed.
- **No other link.** While the held original has another name it is taken as seeding and waits,
  whatever the library's *Hold while linked* says; an unknown link count waits too.
- **The copy is proven again right before the deletion**: it is read whole and must match the full
  SHA-256 journaled when it was published (stage `recheck_copy` of the run). No recorded hash, a read
  error or another hash is a conflict and nothing is removed; playback or a stop ends the read with
  nothing removed.

**Held for good.** When a purge list is built while (c) holds and this copy has no direct play of its
own on record — an *arr upgrade or a deletion before it was ever seen playing — the fix remembers it
(`superseded_unseen_at`, never cleared; the service builds that list by itself every 30 seconds on
every library, with or without the purge consent and with fixes off, and that look removes nothing) and the service never deletes that original, even after the
exact copy is back. Only the server's recorded direct play of this very copy counts (the direct
sighting stored on its test, or the copy's own, next); a *played right* with nothing seen, or a
sighting that cannot be read, does not.

**The copy's own sighting.** While playback is watched (`PLAYDOCARR_WATCH_PLAYBACK`), the watcher also
watches every replaced copy whose original is held and which has no sighting of this kind yet,
whatever its plan's mode (untested included) and whatever its kind's state. The copy has the
original's path and often its source id, so the rule is narrower than for a test beside its original.
All of these must hold:
- the newest listing that has the film (the stored scan, or the server's own listing, read at most
  every 10 minutes) was made after the exchange and shows the copy's size, not the original's;
- the app is bound to the fix's device now (the plan's device, else the one the fix was asked from);
- the direct play meets the rule of a test: two check-ins at least 30 seconds apart, not paused,
  nothing converted;
- the playback was seen from its beginning: on a watcher pass after the exchange, at most 90 seconds
  before the playback's first sighting, the app was not on the film, and that first sighting is no
  further into the file than the time since that pass plus 15 seconds. Only the first sighting's
  position is judged. A playback first seen mid-file (resumed), with no position told, after a longer
  gap between passes, or already open when the service started records nothing, and its original
  stays held. An app last seen in the film's first 105 seconds before the exchange does not count
  either, until it was seen further in: resumed, that playback would look like a new one. Known limit:
  a playback the service never saw before the exchange (it fell between two passes, or the service
  restarted since) and paused that near the beginning can still pass;
- the file at the film's name still has the copy's size when the sighting is kept.

It is stored once on the fix (`seen_direct`) and only says that the copy was seen playing directly,
never that it played right: it asks nothing, sends nothing, confirms no kind and answers no decision.
A copy with no known device, with no recorded exchange time, or of exactly the original's size is not
watched.

**Complaints.** Every *something was wrong* about a published copy is kept on its fix (`complaints`:
device, the apps bound then, symptom, when, by whom) before anything else the report does; if it
cannot be stored, the report fails and changes nothing. An open one holds the original
(`needs_person`, naming the device and the date). Only a person dismissing that very complaint closes
it: not the kind confirmed again on any device, not an answer to the question the report opened, not
another film's test, not a later direct play. A test answered wrong before complaints were kept reads
as one open complaint (`test-<fix id>`). Dismissing is for the owner in person, audited, with no agent
tool: `POST /api/v1/fixes/{id}/complaints/{complaint}/dismiss` with an optional note, `playdocarr fixes
dismiss-complaint`, or the purge list on the web page. It ends that one hold and nothing else: it
deletes nothing, confirms nothing, is not *played right*, and never lifts *held for good*. A dismissed
complaint is not opened again; a new report makes a new one. A person cannot yet confirm one exact
copy that was not a test, so a dismissal is the only way to close a complaint.

**What the list shows.** Settings → Cleanup shows held originals as their own group, *Originals held
by a replace*, apart from the hidden copies. `state` and `reason` are still those of the first rule
that holds the original; `held` (in `GET /api/v1/purge`) adds every rule's own answer (`checks`:
`permanent`, `identity`, `complaint`, `conflict`, `time`, `kinds`, `links`, `own_sighting`,
`switch`), the open complaints with their ids, and what the person can do (`actions`: `wait`,
`test_kind`, `play_copy`, `dismiss_complaint`, `look_at_file`; none for an original held for good).

**Switched on in 1.1.** Two constants in the code, not settings (`heldOriginalPurgeOn` for the
list, `heldOriginalUnlinkOn` for the deletion itself), are on together with the replace gate (owner
2026-12-22): one that passes every rule is `eligible`, and a run deletes it, automatic or a person's. With them off,
every held original would stay in the list and out of every run.

*Delete original, later.* A film kept as both can have its original deleted where fixed films are
listed: Activity → History (*Delete original (frees X GB)*) and the file's row on the
Library screen (a link to it), plus *Delete originals of all fixed films (frees X GB)* on History. `GET /api/v1/originals`
(`playdocarr originals`) lists each kept-both film whose original may go now, with its size and a confirm
token, and the others with the reason; `POST /api/v1/fixes/{id}/delete-original` takes one film's
token, `POST /api/v1/originals` the token of the whole list (a list that changed since is refused
with nothing changed). The verified copy takes the original's name by the journaled exchange, the
original moves to its held hidden name and is purged at once (kind `released_original`) under the
purge's rules; a name the purge cannot remove now stays due and the automatic purge takes it at the
next quiet moment. Refused, in plain words, while the original has another link (seeding), while
the copy is not verified or not the published file, while its test is unanswered or failed, while
its kind has an open "something was wrong", when the original is not the file the copy was made
from, and when the library's filesystem refused the trial exchange (a mergerfs pool always does, so
it is not available there).
Held as well: a copy whose original no longer matches the one recorded at verification (device,
inode, size, time and sampled content: it changed, or the library was moved or mounted anew), and a
copy verified by an old version, which has no such record — for that one, undo the copy and fix
the film again.
One confirm says it cannot be undone. Owner only; agents get no route and no MCP tool.

*Lossy approval.* On a library that replaces originals, the per-file approval of a lossy fix says
when the original will be deleted and that the picture data the fix drops cannot come back
(`GET /api/v1/fixes/preview` field `original_note`, shown on the web page before the approve button
and by `playdocarr fix preview`). A plan's lossy decision says that the original stays next to the copy unless its
library replaces originals, where it may be deleted once its keep time is up and what the copy lost
cannot come back.

*Retention purge — Built (unreleased); live run pending* (`docs/decisions/2026-12-06-retention-purge-open-questions.md`).
What it deletes: the hidden names of a copy a person undid (§2.11) — the `.<copy name>.dpd-undone-<job>`
name a rename undo left, and the hidden `.dpd-partial` name a copy published by link keeps (the
copy's only name after a link-only undo, or its second name, deleted first) — once the library's
retention days (§3.4, 14 by default) have passed since the later of the undo's journal record and
the fix's `undone_at` (retention 0: at once), the converted file of an undone replace, the held original
of a replace under its own rules (above), and the original a person asked to delete (*Delete original*,
kind `released_original`). Who starts it: a person, after seeing the list — the web page's Settings →
Cleanup (*Delete the eligible copies now*, behind a confirm row naming the count and size), `playdocarr purge
run --plan HASH`, or `POST /api/v1/purge/runs`. A run names the list the person saw (`plan_hash` of
the list) and acts only on its eligible names; a list that changed since is refused with nothing
removed. The only run nobody starts is the automatic one on a library whose person gave the
purge consent (above), and no agent tool reaches either
(a run needs role `owner`, which agent and read tokens lack: 403 `role_forbidden`; requests
labelled as the MCP client also get 403 `agents_cannot_purge`). The list (`GET /api/v1/purge`, `playdocarr purge`) is always a dry run:
every hidden name the journal accounts for, each `eligible`, `waiting`, `needs_person`, `kept` or
`gone` with its reason; an undone fix shows `purge_at`.

How a run acts: refused while fixes are off (`PLAYDOCARR_FIX=off`) or another run is open; it waits for the
idle rule (§2.10) by answering `waiting_idle` rather than blocking, and checks it again before every
name, stopping when playback starts; never for the work window; it
skips a root with a running fix or a failed probe; then it rebuilds the list under the worker's
lock before each name and removes at most 20 names, one at a time. A name is a candidate only when
it is derived again from finished journal records and equals them byte for byte, inside a
configured root and the copy's own folder; right before the unlink the folder and the file are
opened again and their identity (device, inode, size, mtime, sampled bytes) must match the
journal — a link count never allows an unlink; after a reboot that renumbered the file only the
last name of an undone copy may still go, by the narrower gate of §2.11 (identity across reboots:
journaled token and full SHA-256 both matched on one open descriptor); every other name stays
strict, and on a mergerfs root the branch guard runs too. Every removal is journaled (op `purge`, planned →
done) and the folder synced; a different file under the name is a conflict, nothing is removed
there, and the run stops at the first one. A run interrupted before its unlink ends `refused` at the
next start with nothing removed, and the next run decides again; one interrupted after it ends
`done`. Each run is kept (time, who, names removed, bytes freed, conflict) and sends a `purge`
notification without paths.

Never purged: visible copies, originals still in the library's view (a run removes an original only
under its held name: a replace's, or one a person asked to delete), quarantine names, the hidden second
name of a copy that is still live (`kept`), a verified copy kept after a failed publish
(`needs_person`: a person decides). A held original of a replace (`held_original`) goes only by the
rules above. The converted file of an undone replace (`undone_replace`) goes once the retention period
since the undo is over (on a pool's disk: since the pool was seen to serve the original again), and
only while the film's name holds that original, or the copy of a later replace, read again right
before the removal. A file that a restart renumbered, or an undo without a recorded time, is kept.

### 2.10 When it works — idle rule *Built v0.3*, window and limits enforced for fixes *Built v0.5*
Work starts only when nothing plays on the media server, pauses the moment playback starts or the
server stops answering, and resumes after two quiet checks (60 s). Conversions add a time window,
blackout periods (backups, parity runs), a nightly limit of rewritten gigabytes and a free-space
floor. One file at a time across analysis and fixes (a fix goes first when both wait), lowest CPU
and disk priority. The nightly limit counts the files started since the window opened; a file
larger than the whole limit runs alone at the start of a window.

*A paused conversion keeps its work — Built (unreleased).* A conversion attempt that stops after its
convert finished (playback, the work window, a blackout, a shutdown) keeps the converted video
stream, and the original's timeline and digest when that read had finished, in the fix's own folder
on the scratch disk (`<scratch>/dpd-kept-<fix id>`), never in a library folder, with a manifest
written last: the original's path, device, inode, size, mtime and ctime, the recipe and its revision, every tool's
version, and the stream's SHA-256 and size. The next attempt of the same fix reuses them only when
every field matches and the stream's SHA-256, read again, still matches; otherwise the folder is
discarded and the attempt starts over. The copy is verified in full on every attempt. A stop before
the stream's SHA-256 was taken keeps nothing. The folder counts toward the free-space check and the
measured scratch peak, and is removed when the fix is published, fails for good, is refused or
cancelled, and swept at every start and before every attempt for fixes not queued or running. Kept
only where ctime can be read (Linux, macOS).

*Fewer reads of the film — Built (unreleased).* A conversion reads the original twice in full: the
convert, then one read that gives both its picture timeline and the recipe's digest (one ffmpeg
process, two outputs read together; a failed read hands out neither). The copy is read once in full
for the same pair; sample pictures are decoded at five points. The checks, digests and tolerances
are the ones the separate reads gave. The convert's own read is not shared: its Annex B stream goes
from ffmpeg to dovi_tool or hdr10plus_tool through a pipe between the two tools, which the service
does not see.

### 2.11 Queue and journal — journal *Built v0.1*, fix queue and screen *Built v0.5*, journaled publish and replay at start *Built (unreleased)*
What runs now, what waits and why ("someone is watching", "outside the window"), what finished,
what failed and why. Every change to a library name is journalled before it happens and replayed
after a crash.

*Unreleased:* every keep-both copy is published through the journal, after it is verified, under
the fix attempt's job id (`<fix id>-<attempt>`). A publish that meets a conflict fails the fix
with a reason that says nothing was overwritten and where the verified copy was left; that copy is
never discarded or attempted again by the queue. A replace that did not end cleanly is the exception: its
reason says so instead, names no copy, and says where the original
is when that is known. Notices and the question on Home say "the original is unchanged" only of a fix
that failed before putting its copy in the library had begun; of any other they point to Activity →
History, which has the reason and the files' places. At `serve` start the placements an earlier run
left unfinished are resumed in the background — the disk decides, not the journal — one log line
each, and the outcome is carried into the matching fix; the fix worker waits for this, the HTTP
server does not. With `PLAYDOCARR_FIX=off` nothing is replayed. The journal is readable through
`GET /api/v1/journal` and `playdocarr journal`; the agent tool `list_activity` shows its entries' ids,
states and codes, never a path.

*Measures, estimates and the restart limit — Built (unreleased).* Every fix attempt records the
stages it passed, in order, with their seconds (a conversion: convert, read, mux, verify, hash,
publish, with reuse first when an earlier attempt kept its conversion (§2.10);
a remux: read, remux, verify, hash, publish; an added track: read, add_audio, verify, hash, publish;
`hash` is one sequential read of the verified copy for its full SHA-256, §2.11; a failed
attempt the ones it reached), the most space it used in its scratch folder and beside the original
(read at every stage end and every 10 seconds while a tool runs), and the published copy's size.
`GET /fixes` carries them (`stages`, `peak_scratch_bytes`, `peak_library_bytes`, `copy_bytes`,
beside `seconds` and `attempts`); Activity shows the stages and the peak on the fix's detail line.
From them each server learns per recipe: over the latest 20 finished fixes of that recipe, the
median seconds per GB of the original and the largest peak as a multiple of the original. With
fewer than 3 such fixes there is no estimate. A plan item and the preview carry `estimate {seconds,
peak_bytes, from: history | none}`, and the page says "about N min" only when it comes from
history; otherwise it keeps the wording from the settings alone. The learned peak also raises the
free-space check (§3.3). A fix is not retried forever: an attempt the service died during (found
still running at the next start) counts as a crash, and after 3 crashes the fix fails with "stopped
after 3 interrupted attempts — the service stopped while it ran each time; look at the log, then
queue it again". Designed stops (playback, the work window, a blackout, a shutdown by signal the worker
finishes within its 8-second grace) are not crashes — a shutdown that outlasts the grace leaves the attempt
running, and the next start counts it as a crash — but 50 of them without a finished attempt fail the fix too, with its own reason. Either
failure is told like any other (notification, the error decision), and its retry queues the fix
again with both counts back at zero. A person's Stop is not counted: it already ends the fix.

*Kept totals — Built (unreleased).* `GET /fixes` and `GET /purge` carry `totals`: the published
copies in the library, the undone copies still under hidden names (eligible for the purge or
waiting) and the originals held under hidden names, each as a count and bytes. The purge card (Settings → Cleanup)
shows what the hidden names hold in all.

*Undo of one fix — Built (unreleased); live run pending.* `POST /api/v1/fixes/{id}/undo`, the web
page's *Undo this fix* (Activity → History, and the copy check's regression mark), `playdocarr fix undo FIX_ID`
and the agent tool `undo_fix` undo one finished side-by-side fix: its copy moves to a hidden name
beside it (`.<copy name>.dpd-undone-<job>`) at once — a rename, so it does not wait for the work
window or an idle server — the original is not touched, and the hidden copy is deleted only by a
retention purge a person starts after the library's retention days (§2.9; 14 by default). The fix then reads `undone` with `undone_at` and `undo_journal_id`. Every step is
journaled (op `undo_keep_both`) and a crash is finished at the next start. An undo is refused while
a fix runs on the same root, or while the retention purge reads this film's names whole (`busy`), and no fix
starts while an undo runs. On a root without a
no-replace rename (copy published by link) the visible name is unlinked only under the owner
exception's four checks (`docs/decisions/2026-11-22-undo-copy-on-link-only-roots.md`); otherwise
the undo is refused with nothing changed and names the file to remove by hand. There is no undo of
a whole library, for anyone. The undo of a replace exchanges the held original and the copy back (op
`undo_replace`): the original gets its name again and the copy a hidden one. It works only while
the original is held (*Built (unreleased, 1.1)*).

*Identity across reboots — Built (unreleased)* (`docs/decisions/2026-12-16-file-identity-across-reboots.md`).
A host reboot can renumber a file's device (disk enumeration order) and, on a mergerfs pool with the
default `inodecalc`, its inode, so the strict identity check (device, inode, size, mtime, sampled
bytes) would refuse every later step. The strict check stays everywhere; a narrower *rebind* is asked
only at the keep-both undo and crash recovery: the name is a regular file, every journaled field is
present, size, mtime and sampled bytes are equal, a journaled provenance token (`user.dpd.token`,
32 random bytes written to each new copy's partial and read back) is on the file, and only device
and/or inode differ. The undo by a no-replace rename may then move the copy; the link-only undo
also needs both names to pass, be one current file with at least two links each, and pass the
branch guard, before the visible name is unlinked. Recovery may recognise a publish or undo already
on disk; any unlink it resumes passes the step's own gate. Each rebind is audited on the job's
journal record (`rebinds`): a note saved before the step acts, failing closed, and one with its outcome
after; the journaled identity is never rewritten.
*Single-name purge after a drift* (the decision's conditions 4-5, owner 2026-12-16): every new copy's
full SHA-256 is read once it is complete and verified (meter stage `hash`) and journaled beside its
token (`full_hash`). The retention purge may then remove the last name of an undone copy whose
device and/or inode changed, only when the name carries the copy's own fix id (its undone or partial
name), the journal holds both the token and the full hash, and, on ONE descriptor opened read-only
without following a link: fstat is a regular file equal to the name's lstat, size, mtime and sampled
bytes are the journaled ones, the `user.dpd.token` attribute equals the journal, and a full-stream
SHA-256 equals the journal; then the branch guard passes and an lstat right before the unlink still
shows the same file. Anything else is a conflict with nothing removed. A purge with the strict check
holding also requires a journaled token to be on the file. Crash recovery never unlinks for a purge:
after a restart, a name still present is recorded `refused` and the next run passes this gate from its
first read; a name already gone (the unlink happened, its last journal write did not) is recorded
`done`. The full read stops between blocks when the service stops or playback starts: nothing is
removed, the purge is `refused` and the run waits; the worker stays responsive while it reads. Not
relaxed: records journaled before tokens or full hashes (a person removes such a name by hand; their
two-link undo still rebinds), roots without user extended attributes, any name without the fix id,
originals, replace, and any FUSE union other than mergerfs (unRAID `shfs`), where member disks cannot
be counted.
*Branch guard:* on a `fuse.mergerfs` root (filesystem type from `/proc/self/mountinfo`), before every
unlink in a library folder — purge, link-only undo, discarding the service's own unfinished partial
— the name's `user.mergerfs.allpaths` must list exactly one member path (both names of a link pair
on one member disk); anything else, or no answer, is a conflict with nothing removed, even when the
strict check holds.
*Replace on a pool's disk — Built (unreleased, 1.1)*
(`docs/decisions/2026-12-18-replace-via-member-disk.md`): an attempt resolves the film to one disk,
pins its folder there, builds the copy and exchanges on that disk, and never mixes a pool path with a
disk path in one operation. A film that does not resolve is `refused`, untouched, with the reason. The
journal record keeps the disk's names and the route; journal, purge list and fix show the library's
name with the disk (`pool_path`/`pool_name`, `disk`). The original is not purged before the pool is
seen to serve the new content.

### 2.12 Surfaces — *Built v0.1*
One HTTP API (OpenAPI at `/api/v1/openapi.yaml`) is the source of truth; the web page, the CLI
(`playdocarr`) and the agent tools are thin clients of it.

*Agent surface — Built (unreleased).* Agents get eleven tools, names frozen at v1: `status`,
`list_devices`, `diagnose`, `get_file`, `propose_plan`, `get_plan`, `approve_lossy`, `cancel_plan`,
`undo_fix`, `list_activity`, `report_symptom` (`docs/design/product-surface-v1.md` §6). Each is one
operation under `/api/v1/agent/` with role `agent`, served three ways: `POST /mcp` on the service's
own listener for network MCP clients (Model Context Protocol revision 2026-07-28 and the three
older ones, no sessions, bearer token only), the OpenAPI document `/api/v1/openapi-agent.yaml` for
OpenAPI tool clients, and `playdocarr mcp`, a stdio relay to `/mcp` for desktop clients. An agent token
reaches only that namespace (403 `agent_namespace_only` elsewhere); `/mcp` refuses owner and read
tokens and browser Origins the owner did not allow. Every answer is one projection: ids, codes,
sizes, counts and dates; titles and player names only as `untrusted_title` / `untrusted_player`;
never a path, a tag, subtitle text, a note or a media server's own sentence. An agent has fewer
rights than a person: read, propose plans (the server approves lossless items under the owner's
consent), cancel them, file a symptom; approving a lossy fix needs the owner's explicit setting;
undoing one fix is allowed while `agent_may_undo` is on (default on), and no agent tool undoes more
than one fix (`docs/decisions/2026-11-22-agent-undo.md`). No agent tool reads or writes a setting,
answers a decision or a test, dismisses a complaint, purges or deletes an original. No OAuth in v1: a cloud assistant
needs the user's own HTTPS tunnel and a bearer token.

### 2.13 New downloads and seeding — *Decided*, preset settings *Built v0.5*, replace at once or after seeding *Built (unreleased, 1.1)*, batched seeding notice *Built (unreleased, 1.1)*, "still seeding?" from qBittorrent and the *arr import record *Built (unreleased), live test pending*
Decision: `docs/decisions/2026-11-21-seeding-presets.md` (expert council, majority 2 of 3). A new
download is often still seeded by the torrent client through a hard link (a second name for the
same bytes). Each library gets one of four presets, chosen by the user at consent; nothing is
pre-selected and every library starts as `report only`:
- `report only` — the report and advice, no file is touched.
- `side by side` — the fixed copy is placed next to the original under a new name
  (a movie: `<folder> - <label>.<ext>`; an episode: `<episode file name without extension> - <label>.<ext>`,
  so it keeps its episode number); both are kept, nothing is purged.
- `replace, keep seeding` — the fixed file is built under a hidden name in the film's folder and
  exchanged with the library file in one atomic step; the original lives on under its hidden held
  name beside it (`.<name>.dpd-original-<job>`; no `.dpd/` folder — decision 2026-12-18 O8), so the
  torrent keeps seeding from unchanged bytes. The torrent's own path is never touched. Measured on
  the test bed 2026-12-17: Cleanuparr and qbit_manage see the torrent linked until the held name is
  released; Jellyfin, Emby, Plex, Radarr and Sonarr do not list the held name.
- `wait for one link` — decided film by film at its turn (owner decision 2026-12-22,
  `docs/decisions/2026-12-22-replace-per-film-by-seeding.md`): a film that is not seeding is
  exchanged at once, as by the previous preset; one that seeds, or that nothing can tell about, gets
  its copy side by side and is exchanged once two scans in a row find it no longer seeding.

On a mergerfs pool, which refuses the exchange, `replace, keep seeding` acts through the disk that
holds the film only with the owner's per-library opt-in (`member_disk_replace`, §2.11); without it the
copy goes side by side with the reason on the fix. With the opt-in, `wait for one link` exchanges a
film that is not seeding the same way. For one that still seeds the copy is written and published on
the disk that holds the original, and once seeding ends the exchange runs there (*Built (unreleased,
1.1)*). It runs only while the pool has both files on that one disk, the copy under
one name and with its token. A lasting reason (another disk, a second name, the opt-in off) stops it;
one that may pass (the disk not certain or not reachable now) is said on the fix and tried again at
the next scan. Both files stay as they are meanwhile.

The replace gate is open since 1.1 (owner 2026-12-22). What it asked for: A/A′/B in CI on real Linux; the held name
invisible to Jellyfin, Emby, Plex, Radarr and Sonarr; same-path re-probe; a force recheck verifying
every piece; *arr delete and upgrade behaving as recorded; the three held-original scenarios below.
`wait for one link` (at once, or after seeding for a film still seeding) carries the recommended mark and is
what a "replace" choice means (owner decisions 2026-11-22, item 5, and 2026-12-22). The live cleanup-tool measurement passed on
2026-12-17 (Cleanuparr and qbit_manage, both root-folder settings: linked → linked → unlinked only
once the held name is released), which `replace, keep seeding` needed. The `.dpd`-ignored setting
is gone with the `.dpd/` folder (decision 2026-12-18, O8). A file a preset cannot handle stays report-only and the report
offers `side by side` — never a silent fallback. Choosing replace is refused, with the reason, on a
library whose filesystem probe does not allow it (*Built (unreleased)*). A held original is purged
only under the rules of §2.9, never while it has another link; its time counts from the exchange (on a pool's disk from when the pool was seen to serve the copy), not
from the side-by-side publish. One superseded by an *arr upgrade before this copy's first observed
direct play is never deleted by the service, even once the same copy is back, and the purge list
says so.

The gate's three held-original scenarios (decision 2026-12-18, item 6) are tests — *Built (unreleased)*:
- an untested run purges nothing before a sighting:
  `TestGateUntestedRunPurgesNothingBeforeASighting` (`internal/fixqueue`), and through the playback
  watcher `TestGateAnUntestedCopyIsRecordedOnlyByAQualifyingSighting` (`internal/server`);
- a complaint on one device survives a confirmation on another:
  `TestGateComplaintOnOneDeviceSurvivesAConfirmationOnAnother` (`internal/fixqueue`);
- an upgrade followed by a restore keeps the original:
  `TestGateUpgradeThenRestoreKeepsTheOriginal` (`internal/fixqueue`).

They run with the purge of held originals switched on, as a release has it (§2.9).

*Built (unreleased, 1.1)* (`docs/decisions/2026-11-22-copy-then-replace-after-seeding.md`):
on `wait for one link`, while the original still seeds the fix places the copy side by side now;
each later scan asks again whether the original still seeds, and after two quiet scans in a row the verified
copy is exchanged into the original's name (the original becomes held, as above). A scan that finds it
seeding again resets the count; the person's chosen keep time (§2.9) then applies to the held original.
The user's originals choice (§2.9, §3.4) is how a library gets a replace preset; the four presets
stay settable directly on the placement route.

*Built (unreleased), live test pending* (`docs/decisions/2026-12-09-seeding-signal-from-arr-history.md`):
with qBittorrent connected ("hold while seeding", on by default) whether an original is still
seeding is answered `seeding`, `not_seeding` or `not_known` from three signals in order: the
Radarr or Sonarr import record names the torrent and qBittorrent's state decides; with no import
record, a torrent holding a file of the same name and size can only hold; otherwise the link
count, as above. A connector error falls through to the next signal and is never "not seeding".
The originals list and the plan say which signal held a file. With no connector set, nothing changes.

### 2.14 Notifications and connectors — webhook and Telegram *Built v0.4*, fix outcomes *Built v0.5*, decision buttons *Built (unreleased)*, Radarr, Sonarr and qBittorrent connectors and the *arr hint *Built (unreleased), live test pending*
Decisions: `docs/decisions/2026-11-21-connectors.md`; buttons
`docs/decisions/2026-12-08-telegram-decision-buttons.md` (supersedes rule 3 of the first). Both
channels off by default, standard library only, no cloud relay.
- **Telegram bot** — your own bot, polled from here (no inbound port). It tells you what was
  found and how file analysis went. Pairing: a one-time code made in Settings (valid ten
  minutes, a new one replaces the old), sent as `/start <code>` or through the `t.me` link;
  only paired private chats are answered.
  *Built (unreleased), F5 step 6:* every decision notice reaches each paired chat with the
  buttons of its kind, in the page's words — plan: approve (only when no lossy item waits),
  lossless only (when lossy items wait), reject; lossy: show the loss (a second message lists
  each film, what it loses and its size, then approve the loss for N films or reject; a list
  that does not fit one message offers only reject); when_now: run now or wait for the window;
  canary: played right, something was wrong (then a symptom keyboard and Back), didn't watch;
  release: tonight, now when idle, later (never approves a lossy film); wrong: test another,
  don't offer, hide this copy; regression: undo, keep; error: retry, dismiss. Purge conflicts,
  hiding every copy of a kind and a whole-kind dismiss stay link-only. A press is the owner's
  answer through the same code as `POST /decisions/{id}/resolve` (client `telegram`, one audit
  row with the chat id); approvals are bound to the plan hash the message showed, and a changed
  plan refuses the press. Each button is a stored single-use id bound to one decision, answer,
  chat and message, valid until the decision's expiry and at most 7 days; one SQLite
  transaction checks the sender, chat, button and decision and claims the button, the answer then
  runs through the resolve code, and a refused answer frees the button again. Then the keyboard is
  removed (kept when the library is busy or the answer does not fit, so another can be chosen), one outcome line is added and the press is answered with the real state. A decision
  answered anywhere else, Telegram switched off, a new bot token or a removed chat revokes its
  buttons. Messages are plain text (no parse mode); no path ever appears.
- **Webhook** — one outbound address in one of five shapes: generic JSON (versioned, optional
  HMAC signature), Discord, ntfy, Gotify, Apprise API (which reaches most other services).
- **Events:** `finding` (a report found files that will not play directly), `digest` (several
  findings at once), `job_done` and `job_failed` (file analysis and fixes), `purge` (a retention purge
  ended, started by a person or automatic: names deleted, bytes freed, conflict yes or no; never a path),
  `test` (the Settings button).
  *Built (unreleased, 1.1):* `seeding` — copies that started waiting for
  seeding to end before they replace their originals, waits that ended (the copy replaced its
  original, or will when nothing plays or its test is answered) and waits that no longer hold, as
  one batched message after a night of fixes (at most one an hour, at the latest a day after the
  oldest item); titles and the signal in words, a torrent name only with paths allowed, never why a
  replace stopped; it links the home screen and names the library's originals choice. Ticked by
  default; it concerns only libraries that replace originals film by film
  (`docs/decisions/2026-12-09-batched-seeding-notice.md`). `GET /api/v1/seeding` and `playdocarr seeding`
  list the same waits; the agent status counts them.
  *Built (unreleased), connectors:* `arr_warning` — after a fix, a later replace or an undo, the
  Radarr or Sonarr that manages the file took the copy, lost the file or names another one, or (after
  a replace or its undo) still describes the old file; always sent, like a decision; nothing is done
  about it on its own.
  *Built (unreleased), F5 step 3b:* a decision that opens sends one event, kind `decision_<kind>`
  (`decision_plan`, `decision_lossy`, `decision_when_now`, `decision_canary`,
  `decision_regression`, `decision_error`, `decision_release`, `decision_wrong`, `decision_purge_conflict` — an automatic purge stopped at a conflict), whose `id` is the decision's id (created once; a receiver can drop a repeat by it; Telegram
  delivery is at-least-once, see below) and
  whose `link` opens its page `#/decisions/<id>`. Its title names the kind and, for a fix's
  decision, the file's title — never its path, and never a failed fix's error text. Decision
  events are always sent on an enabled channel, whatever events are ticked. A webhook gets one
  only when the page's outside address is set — without it the link would not open and nothing is
  sent there; Telegram gets it either way (with buttons, and the link when the address is set).
  A report with more than one such file is one digest; single findings wait 60 s, and more than
  three in that window become one digest. A failed analysis says only that it failed — its error
  text can name local paths and stays on the Activity screen.
- Delivery runs beside the work and never blocks it: up to three tries per event with the same
  event id, then the channel's status shows the failure. On Telegram, a send Telegram accepted is
  remembered per event id and chat (its `message_id`, in memory for the life of the process), and
  a repeat of that event is not sent to that chat again. A try whose answer was lost (a timeout or
  a dropped connection) may still have been delivered, and the Bot API has no call to check: it is
  tried at most once more, so a lost answer can still mean two messages (at-least-once), never
  three. Turning a channel off stops it at once,
  including a retry in progress. Links point to the web page only when its outside address is
  set, and never carry credentials.
- Tokens never appear in logs, errors or the API: errors are reduced to codes such as
  `webhook_send: http_502` before they are shown or stored.
- **Connectors** — *Built (unreleased), live test pending*
  (`docs/decisions/2026-11-22-arr-connectors-in-v1.md`), all optional, set in Settings →
  Connections and tested before they are saved: Radarr and Sonarr instances (API key, a path map
  per instance) are asked to rescan one item after a fix, a later replace or an undo, and read
  again to confirm the file they manage and, when another file was put under its name, that their size
  and stream data describe it (`arr_warning` on a mismatch, never an automatic action);
  one qBittorrent is read only, for the seeding answer (§2.13). Nothing is ever deleted, moved,
  renamed, monitored, searched, paused or rechecked through a connector.
- **Triggers:** library scan plus active sessions, for every server. *Built (unreleased), live
  test pending*, optional and off: a Radarr/Sonarr "On Import" webhook (`POST /api/v1/hooks/arr/{instance}`,
  HTTP Basic with the instance's webhook password) as a hint that a new file arrived — one
  library re-read two minutes later and, with file analysis on, the imported file's analysis; it
  never starts work by itself and never bypasses the idle or seeding rules.

### 2.15 Onboarding and first setup — *Built v0.4*, probe in the API *Built (unreleased)*, probe on screen *Next*
Decision: `docs/decisions/2026-11-21-onboarding.md`. Players are learned from ordinary viewing,
not from a questionnaire up front.
1. Connect the media server (pick the kind; the page shows where that server keeps its key).
2. The Devices screen lists every app on every device that played something, with how files
   were delivered and, where the server says, why it transcoded.
3. Per player two questions, both skippable: "Is this yours?" and "Where does a film open — in
   this app, in another app, it varies?". Only "in this app" lets the app's own profile speak for
   the playback; a TV box that hands films to an external player is a different decoder.
4. "Problem with a film": pick a recent viewing, say what you saw (stutter, black screen, no
   sound, wrong colours). Recorded apart from what the server observed; it never changes a file
   by itself.
5. The wizard can finish before anything was watched: "a player appears here after something is
   watched".
6. Each library root shows its probe and the presets it allows, with the layouts under which
   replace is expected to work (`GET /settings/placement`: `probe`, `allowed_presets`,
   `replace_layouts`); the screen itself is the next step.
7. **Capture window** — *Built (unreleased)*, Jellyfin only. Jellyfin 12 no longer passes an app's
   device profile in its session, so the service reads the report the app itself sends (Jellyfin
   for Android TV 0.19 and later, "Report playback capabilities to server"). For a player that is yours and plays
   films in the app, a person opens a window of ten minutes, one at a time; the service reads new
   uploads from the server's log list, only while the window is open and through the API. The
   report counts for that player only after the person confirms its device model. Agents can see
   the window; they cannot open one or confirm a report. A new app version needs a new report.

## 3. Settings

Two places set things. **Environment** describes the installation (ports, mounts, paths) and is
read at start. **The web page (Settings)** keeps the rest; what is saved there wins over the
environment and takes effect without a restart (one exception: `PLAYDOCARR_FORECAST`, §3.1). Settings marked *Planned* do not exist yet; their
names and defaults are the decided design. Most saved settings can also be shown and changed with
`playdocarr settings` (owner), the rest through the API; agent tools neither read nor change settings.

### 3.1 Installation (environment only)
| Setting | Default | What it is and why this default |
|---|---|---|
| `PLAYDOCARR_LISTEN` | `127.0.0.1:8787` (image: `0.0.0.0:8787`) | Address of the web page and API. Loopback by default so nothing is exposed by accident. |
| `PLAYDOCARR_API_TOKEN` | empty | Owner token for the API and the page's sign-in. Optional: beyond loopback without it (and without an owner account), the first visit makes the owner account — a name and a password — within an hour of the start, and the service prints a one-time setup code to its log that signs in once instead. Use 24 or more random characters: a shorter one still works, but the start log and Settings → System warn about it. Ten failed sign-ins from one address within ten minutes lock that address out of the sign-in until the oldest is ten minutes old. |
| `PLAYDOCARR_ACCOUNT_SETUP` | `off` | `on` opens the first-visit set-up at this start even though an owner account or token exists, to make the account again after a forgotten password. Remove it once the account is made. |
| `PLAYDOCARR_DATA_DIR` | `data` (image: `/data`) | Database, saved settings, scratch. Holds the media-server key unencrypted: protect it. |
| `PLAYDOCARR_PROFILES_DIR` | `profiles` (image: `/profiles`) | Curated device profiles. A misspelt field fails the start rather than silently meaning "not supported". |
| `PLAYDOCARR_LIBRARY_ROOTS` | empty | The only directories the service may read (`:`-separated). Empty = file analysis and the filesystem probe are off. |
| `PLAYDOCARR_PATH_MAP` | empty | `server_prefix=local_prefix;…` when the media server sees files under other paths than this container. |
| `PLAYDOCARR_FFMPEG`, `PLAYDOCARR_FFPROBE`, `PLAYDOCARR_DOVI_TOOL`, `PLAYDOCARR_MKVMERGE`, `PLAYDOCARR_MKVPROPEDIT` | found on `PATH` (image: bundled ffmpeg and ffprobe 9.1, dovi_tool 2.3.4, mkvmerge and mkvpropedit 103.0 on debian:13-slim) | Media tools are separate programs, never linked in. |
| `PLAYDOCARR_HDR10PLUS_FIX` | `on` | `off` stops the HDR10+ → HDR10 fix (§2.7). On by default since it direct-played on a real device (2026-12-07); the profile 7 fixes do not depend on it. Any value other than `on`, `off` or empty fails the start. |
| `PLAYDOCARR_HDR10PLUS_TOOL` | `hdr10plus_tool` on `PATH` | The HDR10+ fix's tool. Optional: without it only that fix is off, and the status says so. |
| `PLAYDOCARR_REMUX_FIX` | `on` | `off` turns the container remux to MKV off (§2.7). On by default since its copy played directly on a real device. Any value other than `on`, `off` or empty fails the start. |
| `PLAYDOCARR_AUDIO_FIX` | `on` | `off` turns the added compatible audio track off (§2.7): an E-AC-3 track beside every original stream, only in a library approved for it (§3.4), which covers every film in it. On by default (owner 2026-12-12); no library is approved until a person approves it. It also stays off, and the status says so, when the ffmpeg in use has no `eac3` encoder. Any value other than `on`, `off` or empty fails the start. |
| `PLAYDOCARR_SRT_FIX` | `off` | `on` turns SRT subtitles beside the film on (§2.7): an SRT file made from the film's ASS/SSA track, written beside it, per film a person approves (the styling is lost). Off by default (owner 2026-12-15: it stays off by default after the live check). Any value other than `on`, `off` or empty fails the start. |
| `PLAYDOCARR_FORECAST` | empty (the setting in §3.3 decides) | `on` or `off` fixes whether the service asks Jellyfin's dry run; the page's switch is then read-only and names the variable. The one variable that wins over a saved setting. Any value other than `on`, `off` or empty fails the start. |
| `PLAYDOCARR_FORECAST_EVERY` | `5s` | Least time between two such questions; minimum `1s`. |
| `PLAYDOCARR_ALLOW_UNTESTED_SERVER` | `off` | `on` lets fixes run against a media-server version this release was not tested with. Off by default because a version the fixes were not checked against may list, group or scan a copy differently from what the fix and its checks expect; such a server still gets reports, file analysis and forecasts, and every fix (a new request, a plan approval, each queued fix at its start) is refused with `server_version_untested`. |
| `PLAYDOCARR_SCRATCH_DIR` | `<data dir>/scratch` | Temporary files. For conversions it must sit on the same disk as the library (*Planned* check), because the result is hard-linked into place. |
| `PLAYDOCARR_SERVER` | `http://127.0.0.1:8787` | CLI and `playdocarr mcp` only: which service to talk to. |
| `PLAYDOCARR_TELEGRAM_TOKEN` | empty | Telegram bot token for notifications, used when none is saved in Settings (§3.7). |
| `TZ` | the system's zone (image: UTC) | Time zone the fix hours and breaks are read in, e.g. `Europe/Paris`. The zone data is built into the binary; a name it does not know is logged at start and the hours fall back to UTC. Settings → Schedule & storage shows the server's time and zone next to the hours. |

### 3.2 Media server (web page or environment)
| Setting | Default | What it is and why |
|---|---|---|
| Kind — `PLAYDOCARR_MEDIA_SERVER` | `jellyfin` | `jellyfin`, `emby` or `plex`. Changing it in the page asks for that server's own key. |
| Address — `PLAYDOCARR_MEDIA_URL` | empty | Base URL. Tested with one read before saving. |
| API key or token — `PLAYDOCARR_MEDIA_TOKEN` | empty | Never returned by the API. Jellyfin/Emby: an API key from the dashboard; Plex: the account token. The older names `PLAYDOCARR_JELLYFIN_URL` and `PLAYDOCARR_JELLYFIN_API_KEY` still work for Jellyfin. |
| Watch playback — `PLAYDOCARR_WATCH_PLAYBACK` | `on` | Records how files are actually delivered to each device (tier 1 evidence) and tells the idle rule when someone watches, and records what the server saw of a test copy on its device, prompting the person once (§2.9) — it never passes a test; also records the first direct play of a replaced copy whose original is held (§2.9). `off` loses all of it. The record stays local. |

### 3.3 Work (web page)
| Setting | Default | What it is and why |
|---|---|---|
| File analysis — `PLAYDOCARR_ANALYSE` | `on` (when tools and library roots exist) | Read-only. Off = profile 7 files stay "needs file analysis". |
| Time window | `01:00–07:00` server time — *Built v0.5* | Conversions are hours of disk work; evenings are when people watch. Analysis is not bound to the window (read-only, cancels instantly). |
| Blackout periods | none — *Built v0.5* | Times the disk belongs to something else (backup, parity sync). |
| Nightly rewrite limit | 500 GB — *Built v0.5* | Bounds parity recalculation and the work at risk in one night. ~12 films of 40 GB. |
| Free-space floor | 1.75 × file size on scratch, and 50 GB left on the library disk — *Built v0.5*; raised by this server's own fixes — *Built (unreleased)* | 1.75 × is the measured peak (79 GB for a 46 GB film). Once 3 fixes of a recipe have finished, the check uses 1.1 × the largest peak they used where that is above the setting (never below it, at most 10 ×); a refusal names the factor and why. It applies where scratch and the library share a filesystem. |
| Lossless fixes | ask once — *Built v0.5*; the consent records when it was given | After the one-time consent, lossless fixes run without asking per file. |
| Lossy fixes | always ask — *Built v0.5.5*: per request, for files named one by one, never a whole report | Fixed by design (decision D8); there is no setting that makes them automatic. The fix record keeps when, what is lost, the client label and the note. |
| Added audio tracks | ask once per library — *Built (unreleased)*, on by default (`PLAYDOCARR_AUDIO_FIX=off` turns it off), the library approval off by default | The library's approval (§3.4) covers every film in it; after it an added track runs under the one-time lossless consent like a lossless fix, without asking per film (decision `2026-12-12-added-track-approved-per-library`: the fix removes nothing, and the copy is always kept beside the original). |
| SRT subtitles beside the film | always ask — *Built (unreleased)*, off by default (`PLAYDOCARR_SRT_FIX`) | A lossy fix like any other: each film needs a person's yes, and the approval keeps what is lost (the subtitles' styling). |
| Jellyfin's forecast — `forecast.enabled`, or env `PLAYDOCARR_FORECAST` | off — *Built* | Whether the service asks Jellyfin's dry run, inside the work window, how files would play on a player whose app sent its device report (§2.2). Off by default, offered with an explicit yes: the trials justify offering it, not imposing it on an unknown server (decision `2026-12-11-forecast-default-off-offered`). Applies without a restart. The environment wins when set. API: `GET`/`PUT /api/v1/settings/forecast`; `playdocarr forecast status` shows it, `playdocarr settings` does not. |
| Agent may approve lossy | off — *Built v0.5*; enforced by the server on the agent operation `approve_lossy` | An AI agent can read, plan and run lossless fixes; approving loss stays with a person unless this is on. |
| Agent may undo | on — *Built (unreleased)*; enforced by the server on the agent operation `undo_fix` | An AI agent may undo one fix at a time (the original is untouched, so a wrong undo costs a re-run); never a whole library. A person's setting: the agent tools cannot change it. |

### 3.4 Placement and retention (web page, per library)
One block per entry of `PLAYDOCARR_LIBRARY_ROOTS`; the API names a library by the first 12 hex digits of
the SHA-256 of its cleaned path.

| Setting | Default | What it is and why |
|---|---|---|
| Preset | `report only` — *Built v0.5* | `report only` / `side by side` / `replace, keep seeding` / `wait for one link` (§2.13). Picked at consent; never switched silently. |
| A torrent client seeds directly from this library's files | not answered; a replace preset is refused until it is — *Built v0.5* | Yes → only `report only` or `side by side`: the library file itself is the torrent's file. |
| Hold while linked | on — *Built v0.5* | No purge of a held original while it still has another link. The built rules for a replaced original always wait for its last other link, whatever this says (§2.9, *Built (unreleased)*). |
| Free-space floor | `0`, set at consent — *Built v0.5* | Below the floor plus 1.75 × the file plus the kept copy, a fix waits for room (`no_space`) and a smaller one runs. |
| Copy label | `direct play` — *Built v0.5* | Suffix of a side-by-side copy: `<folder> - direct play.mkv` (an episode: `<episode file name> - direct play.mkv`). No quality words, so a library manager never takes it for an upgrade. |
| Retention | 14 days — *Built v0.5*; 0 allowed *Built (unreleased)* | 0..36500 days. How long a replaced original is kept at least, counted from the exchange (on a pool's disk from when the pool was seen to serve the copy); it also needs its kind of fix confirmed on the device, a direct play of the copy itself on record, no other link and no open conflict (§2.9). Also how long an undone copy stays under its hidden name before a retention purge may delete it (§2.9, *Built (unreleased)*). 0 = delete at once: no wait, at the first idle moment after the copy is verified and published (or the undo is done). It never means "never delete"; to keep originals, choose keep both. |
| What happens to the original | report only, follows the preset — *Built (unreleased, 1.1)* | A view over the rows above, not a setting of its own (`/api/v1/settings/originals/{root}`, `playdocarr settings originals`): **keep both** = `side by side`, purge consent off; **replace** + keep days (offered: "delete at once", 3 days, 14 days; any 0..36500, where 0 is "delete at once", not "never") = the replace preset of the way picked (per film, recommended, or at once), retention = the days, purge consent on. Asked once per library at first run, changeable here. |
| Automatic purge (consent) | off — *Built (unreleased)* | On = the retention purge runs by itself on this library when a name is eligible and nothing plays, with every check of a person's run (§2.9). Turned on by choosing replace, off by choosing keep both (or `auto_purge` on the placement route); the date it was given is kept. Owner only: no agent token sets it, and every change is an audit row. |
| Replace through the pool's disk | off — *Built (unreleased, 1.1)* | For a library on a mergerfs pool that refuses the exchange: replace on the disk that holds the film (§2.11, `member_disk_replace`, with `member_disk_replace_since`; `playdocarr settings placement set --member-disk-replace on`). It turns on only where the stored filesystem check qualifies the pool (`member_disk_not_possible` otherwise) and can always be turned off; what to know first is shown beside it. Owner only (`person_only`), and every change is an audit row. |
| Add compatible audio tracks | off — *Built (unreleased)* | The owner's approval of this library for the added compatible audio track (§2.7, `add_audio_tracks`, with `add_audio_tracks_since`; `playdocarr settings placement set --add-audio-tracks on`). Off: that fix is neither offered for the library's files (the report says the library is not approved) nor queued (`library_not_approved`), whatever else is approved. On, it is the approval of every film in the library; none needs a yes of its own. It is in addition to the lossless consent, never instead. Owner only: no agent token sets it (`person_only`), and every change is an audit row. While the fix is off on this server the page shows it disabled, with the reason. |

### 3.5 Device (web page)
| Setting | Default | What it is and why |
|---|---|---|
| Device profile | first profile | Which device the report and fixes are for. Onboarding (§2.15) refines this. |

### 3.6 Players (web page, Devices)
| Setting | Default | What it is and why |
|---|---|---|
| Yours? | unasked | `mine` / `not mine`. Only your players count for verdicts and forecasts. |
| Where a film opens | unasked | `in this app` / `in another app` / `varies` / `don't know`. |
| Catalogue profile | suggested by app name when exactly one profile covers the app | A curated profile you accept for this player. |
| App's device report | none | Read in a capture window and confirmed by device model (§2.15). Without it the player is not forecast; the screen says why. `playdocarr players capture ID`, then `--confirm MODEL`. |

### 3.7 Notifications (web page) — *Built v0.4*
Saved in the settings table under the keys shown; the API is `GET`/`PUT
/api/v1/settings/notifications`. **Write-only** settings are never returned: the API reports
only `*_set: true/false`. In a `PUT`, an empty secret keeps the saved one and `clear` removes it.
| Setting — key | Default | What it is and why |
|---|---|---|
| Webhook on — `notifications.webhook.enabled` | off | Send events to one webhook. |
| Shape — `notifications.webhook.shape` | `generic` | `generic`, `discord`, `ntfy`, `gotify` or `apprise`. |
| Address — `notifications.webhook.url` | empty | http or https. **Write-only**: Discord and Apprise addresses contain a token. Loopback and LAN addresses are allowed; link-local and cloud-metadata addresses are refused. |
| Signing secret — `notifications.webhook.secret` | empty | **Write-only.** Generic shape only: HMAC-SHA256 of the body in `X-DPD-Signature: sha256=<hex>`. |
| Extra header — `notifications.webhook.header_name`, `.header_value` | empty | One custom request header, for a receiver behind an authenticating proxy. The value is **write-only**. |
| ntfy topic — `notifications.webhook.ntfy_topic` | empty | Required for ntfy. **Write-only**: on a public ntfy server the topic is the password. |
| Gotify token — `notifications.webhook.gotify_token` | empty | Required for Gotify. **Write-only.** |
| Gotify priority — `notifications.webhook.gotify_priority` | `0` (= 5) | 0–10. |
| Telegram on — `notifications.telegram.enabled` | off | Run the bot and send to paired chats, decisions with their buttons. Needs a token. Off (or a new token) cancels every button already sent. |
| Bot token — `notifications.telegram.token`, or env `PLAYDOCARR_TELEGRAM_TOKEN` | empty | Your own bot from @BotFather. **Write-only.** A saved token wins over the environment; the page shows which one is in force. |
| Paired chats | none | Added by a one-time code (`POST /api/v1/notifications/telegram/pairing-code`); listed and removed in the page (`/api/v1/notifications/telegram/chats`). A removed chat gets nothing until it pairs again, and its pending buttons stop working. |
| Events — `notifications.events` | `finding`, `job_done`, `job_failed`, `purge`, `seeding` | Which kinds are sent (JSON array). A digest follows `finding`; a test is always sent. A saved list keeps what it names: an install that saved one before `seeding` existed does not get it. |
| Page address for links — `notifications.external_base_url` | empty | How you reach this page from outside, e.g. `https://dpd.example.org`. Empty = messages carry no link, and decisions reach only Telegram (with buttons), not a webhook. Credentials are refused. |
| Full paths in messages — `notifications.include_paths` | off | Titles only by default. |
| Radarr / Sonarr instances — `connections.settings` `arr[]` | none | *Built (unreleased), live test pending.* Kind, name, address, API key (**write-only**), path map `arr_path=local_path;…`. Tested before saving. |
| Rescan after a fix or undo — `arr[].rescan_after_fix` | on | Sends one `RescanMovie`/`RescanSeries` per fix, later replace or undo, then reads the item again. |
| *arr import hint — `arr[].import_hint` | off | *Built (unreleased), live test pending.* "On Import" webhook with its own password (**write-only**, shown once); a hint, never a trigger. |
| qBittorrent — `connections.settings` `qbittorrent` | none | *Built (unreleased), live test pending.* Address; username and password, an API key (**write-only**) or none. Read only. |
| Hold while seeding — `qbittorrent.hold_while_seeding` | on | A file qBittorrent still seeds keeps its original (§2.13). |

## 4. What is deliberately not in the product
- Video re-encoding, GPU or otherwise (cannot carry Dolby Vision; known darkening after "safe" conversions).
- Load, temperature or GPU probes as triggers (no reliable source; they pause almost everything).
- Writes to the media server or the library manager — the one exception is asking Radarr or Sonarr
  to rescan an item after a fix or an undo (a switch, on by default when it is connected).
- Any cloud component or telemetry. Everything stays on the owner's machine.
