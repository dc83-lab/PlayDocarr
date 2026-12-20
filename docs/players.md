# Player apps: what was measured

Notes from a playback rig (an Android TV box driven over ADB, playback read back from the media server's session
and the box's own decoder log), November–December 2026, Jellyfin 12.4. Two boxes: a Mecool KM2 Plus (Amlogic S905X4,
Android TV 14) and a Google TV Streamer 4K (MT8696, Android 14), each on an HDR10-only TV (no Dolby Vision). Each note
says what was measured and on which box; anything else is not known. They decide what the doctor advises before it
calls a file the cause, and they are the starting point for a profile of each app.

## Check the player before blaming a file
- **Refresh-rate switching is off in all three apps by default.** With the box set to "match content frame rate:
  always", the official Jellyfin app, Jelly Watch and Moonfin still played 24p at 59.94 Hz (judder) until each
  app's own switch was turned on. Moonfin calls it Refresh Rate Switching (default Disabled).
- **Bitrate caps below a 4K remux.** Two of the apps shipped with a maximum streaming bitrate of 100–120 Mbit/s,
  below the peaks of a 4K remux, so the server transcoded. Raise it (Moonfin was measured at 200 Mbit/s) or choose
  unlimited before calling a file too big.

## Dolby Vision profile 7 on a TV without Dolby Vision
| App | Profile 7 (FEL or MEL) original |
|---|---|
| Moonfin 3.1 | played directly as HDR10 (the base layer), 23.976 Hz, no re-encode, on every P7 file tried: six on the Google TV Streamer, the controls and test originals on the Mecool |
| Jellyfin for Android TV 0.20.1 (official) | Google TV Streamer: the server transcoded all six P7 originals ("HDR type not supported"); three of the transcodes stalled, one fell to SDR, one was black. Mecool: it depends on the file — a FEL control was transcoded, another FEL original played directly through the box's Dolby Vision decoder |
| Jelly Watch 1.0 | Mecool: the same split as the official app (one FEL control transcoded, another FEL original played directly) |

So a Moonfin user needs no profile 7 fix; a user of the official app, above all on the Google TV Streamer, does.
The doctor's profile 8.1 copies played directly in all three apps on the Mecool and in the official app on the
Google TV Streamer.

## Other formats
- **HDR10+**: the official app on the Google TV Streamer refuses plain HDR10+ files (its own device report excludes
  `HDR10Plus`), so the server transcodes them; the doctor's HDR10 copy plays directly.
- **MPEG-TS / M2TS remuxes**: on the Mecool an M2TS original failed in all three apps (the official app transcoded
  at 0.58× real time with an extractor error, Jelly Watch and Moonfin stopped with a playback error); the doctor's
  lossless MKV copy of the same film played directly in HDR10 in the official app and in Jelly Watch.
- **Subtitles**: the official app 0.20.1 declares ASS/SSA only as burn-in (`Encode`), so turning such a track on
  makes the server transcode the video; SRT is shown by the app itself. Measured 2026-12-12 on the Mecool box with
  an embedded ASS track turned on: the official app transcoded (`SubtitleCodecNotSupported`) and burned the
  subtitles in, while Moonfin and Jelly Watch played the file directly and drew the ASS subtitles themselves;
  SRT played directly on all three. Moonfin burns embedded PGS in only when a
  transcode is already needed.
- **Frame drops**: Moonfin dropped about 5 single frames a minute on an HDR10 control file on the Google TV Streamer
  (the official app 0 on the same file and box) and about 1 a minute on the Mecool; not explained yet.

- SRT sidecar (measured 2026-12-15 on the Mecool, a 4K HEVC film with an embedded ASS track): the official app
  converted the film with the ASS track on (reason: subtitle format), and played it directly with the SRT file
  this service made from that track; Moonfin and Jelly Watch draw ASS themselves and played both directly. Font
  size tags ffmpeg carries into the SRT showed at normal size.

## Audio
- The Google TV Streamer passes Dolby Digital, Dolby Digital Plus and Atmos in DD+ to the TV; TrueHD, DTS-HD and
  DTS:X are decoded to PCM on the box.
- A TV with HDMI ARC (not eARC) passes DD, DD+ and, depending on the TV, DTS; TrueHD and DTS-HD MA reach a
  soundbar behind it as decoded PCM, often only two channels. A film whose only track is lossless then needs a
  Dolby track to keep surround: the doctor's added E-AC-3 track does that without touching the original track.
- On the Mecool, Moonfin passthrough set to "Manual" with DTS core on bitstreamed DTS; DTS-HD MA and TrueHD were
  decoded on the box.
- The added E-AC-3 track (measured 2026-12-12 on the Mecool, a DTS 5.1 film and its copy): the copy direct-played on
  all three apps, and Jellyfin named the new track as the one to play by default. Moonfin and Jelly Watch played it;
  the official app 0.20.1, started from the server's remote control on a box that decodes DTS, played the DTS track.
  Whether it does the same when started by hand, or on a device that cannot play DTS, is not measured: if it plays
  the old track, choose the E-AC-3 one in the player's audio menu.
