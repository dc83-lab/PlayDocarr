# Measurement: a forecast from the app's own device report matches observed playback

Date: 2026-11-30 · Server: Jellyfin 12.4.0 · Client: Jellyfin for Android TV 0.20.1 on an Amlogic
S905X4 Android TV 14 box · Evidence: one "Report playback capabilities to server" upload, then
`POST /Items/{id}/PlaybackInfo` with that report's profile for ten files, compared with the same
app's observed playback of the same files on the same box (rig runs of 2026-11-28/29).

## The report
- Menu path in 0.20.1: Settings › Playback › Advanced playback preferences › Troubleshooting ›
  **"Report playback capabilities to server"** (the decision record called it "Report device profile").
- Jellyfin stored it as `upload_Jellyfin for Android TV_0.20.1_<UTC yyyyMMddHHmmss>_<guid>.log`,
  47,342 bytes, listed by `GET /System/Logs` within 3 s of the press.
- Shape as the decision expected: front matter (`type: media_capabilities_report`), a "Generated
  device profile" block with `- Server compatibility: 12.4` and a fenced `json` profile. The device
  items (brand, model, manufacturer, SOC) sit under a `### Device information` heading near the end.
- Another app's upload was already in the folder (846 bytes, a different client); the log folder
  holds uploads of other kinds, so a report is recognised by its body only.

## The forecast
| file range type (count) | forecast | observed in the app |
|---|---|---|
| HDR10 control (1) | direct play | direct play |
| DOVIWithELHDR10Plus (3) | direct play | direct play |
| DOVIWithHDR10Plus, profile 8.1 keep-both copies (2) | direct play | direct play |
| DOVIWithEL (4) | transcode | transcode (one started direct and fell back at ~10 s) |

10 of 10 agree on the play method. The profile's HEVC codec condition is
`VideoRangeType NotEquals DOVIInvalid|DOVIWithEL` — that one line is the whole profile 7 story.

For the transcodes, `MediaSource.TranscodeReasons` was empty; the reasons and the target are in the
`TranscodingUrl` query: `VideoCodec=hevc,h264`, `hevc-rangetype=…HDR10…`,
`TranscodeReasons=AudioCodecNotSupported,VideoRangeTypeNotSupported`. HEVC first with HDR10 in the
allowed range types = the transcode keeps HDR10, which is what the app showed (HEVC, HDR10).

Jellyfin's log showed one `MediaInfoHelper: User policy` line per call and no metadata refresh.

## Consequences for the forecast code (to apply at harvest)
1. "Permissive" must look at `Type: Video` direct-play entries only: this report has an `Audio`
   entry with empty Container and VideoCodec, which is normal, not "accepts everything".
2. Device items are found anywhere in the document (here under `### Device information`).
3. Transcode reasons and the HDR outcome come from the `TranscodingUrl` query
   (`TranscodeReasons`, first `VideoCodec`, `<codec>-rangetype`), not from `MediaSource.TranscodeReasons`.
4. The UI calls the button by the app's own label: "Report playback capabilities to server".

Not measured: other app versions; gate 5(a) (report profile equals the live PlaybackInfo body),
which needs the lab capture proxy; Jelly Watch and Moonfin, which have no report button.
