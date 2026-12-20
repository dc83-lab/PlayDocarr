# Gate 5 on a Google TV Streamer 4K: the app's report is its live profile, forecasts match playback

Date 2026-12-06. Release gate 5 of `docs/decisions/2026-11-29-v1-scope-after-the-rig.md` and item 5
of `docs/decisions/2026-11-30-device-profile-source-on-jellyfin-12.md`.

## Setup
- Google TV Streamer 4K (MediaTek MT8696, Android 14), HDMI to an HDR10/HLG TV without Dolby Vision;
  box settings: match content frame rate on, HDR conversion off.
- Jellyfin 12.4. Players: the official Jellyfin for Android TV app 0.20.1 and Moonfin 3.1.1, each with
  refresh-rate switching on and a 200 Mbit/s cap.
- The playback rig (owner's private test bed) starts each item at 10:00, polls the server session for
  60 s and reads the box's decoder, HDR signal and frame drops. A lab-only reverse proxy in front of
  the server recorded every PlaybackInfo request the official app sent and its "Report device
  profile" upload; tokens were never recorded.
- Items: an HDR10 control, a DV profile 7 control, six DV profile 7 originals (MEL and FEL) and two
  keep-both copies made by this service (profile 8.1, HDR10+ metadata kept).

## Results
1. **The report is the live profile (5a): PASS.** All 31 live PlaybackInfo requests in the run carried a
   DeviceProfile byte-identical (canonical JSON) to the one in the app's report upload.
2. **Forecast matches the observed route (5b): 10 of 10.** A PlaybackInfo dry run with the report
   profile, in the body shape `internal/jellyfin/forecast.go` sends, gave the route the app then took
   for every item. 0 metadata refreshes in the server log over the calls.
3. **Original transcodes, copy direct-plays with HDR (release gate).** Both P7 originals transcode
   (`VideoRangeTypeNotSupported`); both copies direct-play on the HEVC decoder with the TV in HDR, in
   the official app and in Moonfin.
4. **Smoothness.** The MEL copy played with at most one dropped frame per minute. The FEL copy dropped
   single frames (41 ms) at 5.8 and 9.5 per minute in two official-app runs, against 0 for the
   controls; the same film's original dropped at a similar rate when transcoded (5.5 per minute) and
   when Moonfin direct-played it (5.1 per minute). Inference, not proven: the drops follow that film
   at that position, not the copy.
5. **The transcode of P7 originals is unreliable on this app.** Three of six originals first reported
   direct play for 5–16 s, then restarted as a transcode that stalled (0.17–0.69 of real time); one fell
   to an H.264 SDR transcode, one to a black screen. The server had already answered "no direct play"
   for each, so the brief direct play is the app's own attempt; cause not investigated.
6. **HDR10+ without Dolby Vision transcodes on this app.** The report's HEVC codec profile excludes
   `DOVIInvalid|DOVIWithEL|DOVIWithELHDR10Plus|HDR10Plus`; an Amlogic box with the same app version
   excluded only the first two. The forecast for nine plain HDR10+ films: transcode, all nine.
   Profile 8 with HDR10+ metadata (`DOVIWithHDR10Plus`) is not excluded and plays directly.
7. **Moonfin direct-plays every DV P7 original as its HDR10 base layer on this box**, with frame drops
   around 5 per minute on the controls too (the official app: 0). A Moonfin user needs no P7 fix.

## What changed in the product
- `profiles/google-tv-streamer-4k.jellyfin-androidtv.json`: `match_clients` gains
  "Jellyfin for Android TV" (the client name Jellyfin 12 reports; the old name matched no session),
  P7 range types `transcode_hdr`, TrueHD known to play, notes on HDR10+ and the SDR fallback.
- Open: a rules-engine verdict for plain HDR10+, a Moonfin profile.

## Not measured
- Picture quality (the rig's screen capture is no colour measure). DTS on this box. HDR10+ playback
  itself on the rig (forecast only; a rig batch is queued). Other app versions.
