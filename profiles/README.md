# Device profiles

One JSON file per device + player combination. Licence: CC0-1.0.

A profile is a claim about what a player does, so it must say where the claim comes from (`source`)
and how strong it is (`tier`, `verified`). The doctor shows that next to every verdict it derives from
the profile. An unverified profile can produce a report; it can never authorise a lossy change.

## Shipped profiles

Generated from the profiles' own fields (`server`, `device`, `client`, `client_version`, `verified`,
`checked_on`, `source`); a test fails when it differs from the files, and
`PLAYDOCARR_UPDATE_SETUPS=1 go test ./cmd/playdocarr -run TestSetupsTablesMatchProfiles` rewrites it.

<!-- setups:begin -->
| Server | Device | App | Status | Based on |
|---|---|---|---|---|
| emby | Google TV Streamer (4K) | Emby for Android TV 2.5.05g | Tested on one device | rig playback on one Google TV Streamer 4K, 2026-12-09, five files; app version 2.5.05g with Emby Server 4.10.3 (the server's session view after 40 s); not yet confirmed by a second report |
| jellyfin | Google TV Streamer (4K) | Jellyfin for Android TV | Tested on one device | one user's playback history, 2026-11; app 0.20.1 on a Google TV Streamer 4K with Jellyfin 12.4, measured 2026-12-06 (the app's own profile report, live requests and rig playback); subtitle_burn_in from the app's own device report (0.20.1), which declares ASS and SSA only as burned into the video (Method Encode); not yet confirmed by a second report |
| jellyfin | Mecool KM2 Plus (Amlogic S905X4, Android TV 14) | Jellyfin for Android TV 0.20.1 | Tested on one device | the app's own profile report (app 0.20.1, Jellyfin 12.4) and rig playback of seven Dolby Vision profile 7 files and two profile 8.1 copies on one Mecool KM2 Plus, 2026-11-28 to 2026-11-30; subtitle_burn_in from the same report, which declares ASS and SSA only as burned into the video (Method Encode); not yet confirmed by a second report |
| plex | Google TV Streamer (4K) | Plex for Android (TV) 2026.24.0 | Tested on one device | rig playback on one Google TV Streamer 4K, 2026-12-09, five files; app version 2026.24.0 with Plex Media Server 1.43.6 (the server's session view after 40 s); not yet confirmed by a second report |
<!-- setups:end -->

All four are tested on one device and not yet verified (one report each). Two of them describe the same Jellyfin app on different boxes: the
app's name cannot tell the boxes apart, so the service suggests neither and the owner picks the device's profile. The Emby and Plex profiles list as playing only what those five
files showed. The common formats they did not show are in `not_known`; a container or codec named in neither
list counts as one the device does not play. Neither can say that DTS plays: a DTS 5.1 track played directly
but a DTS-HD MA 7.1 track was converted, and a profile has no way to tell the two apart, so `dts` stays
not known and the measurements are in `notes`.

## Fields

`verified` is `true` only when the profile's claims are confirmed by a second, independent report (another
person's device, or the same app's own device report and playback that agree); one report leaves it `false`,
and every verdict drawn from it is a forecast. `checked_on` is the date the claims were last checked; a
verified profile must name it (load refuses one without), because the knowledge expires when the app or the
device's firmware changes. Both feed the tested-setups table above and the one in the project README.

`server` is optional: the kind of media server the player's app talks to (`jellyfin`, `emby` or `plex`).
The catalogue offers such a profile only while that kind of server is connected, and suggests it for a
player only then; a profile without `server` is offered for every kind. Every shipped profile names one,
because each app is tied to its server.

`containers`, `video_codecs` and `audio_codecs` use Jellyfin's names, whatever server the player talks
to: `dts`, not Plex's `dca`; `ts` for MPEG transport streams (`.ts`, `.m2ts`), not Emby's and Plex's
`mpegts`; `hevc`, not `h265`. Every adapter translates its server's names before diagnosis
(`internal/diagnose/names.go`).

`dolby_vision_range_types` is optional: what the player does with a Dolby Vision file of any profile, by
the range type Jellyfin gives it (such as `DOVIWithEL`, `DOVIWithELHDR10Plus` or `DOVIInvalid`): `direct`,
`transcode_hdr` or `transcode_sdr`. It wins over `dolby_vision_profiles`; a range type it does not list
follows `dolby_vision_profiles`. A transcode on profile 7 gives the finding `dv_profile_7` (with its
conversion to 8.1); on any other profile it gives `dv_range_type`, report only. Fill it only from what was
measured on the device or from the player's own device report.

`refused_range_types` is optional: the range types without Dolby Vision that the player does not
direct-play, by the name Jellyfin gives them (VideoRangeType). Allowed values: `HDR10`, `HDR10Plus`,
`HLG`; Dolby Vision types belong in `dolby_vision_range_types`, and `SDR` is refused. A file of a
listed type without Dolby Vision gets the finding `hdr_range_type`: report only, except an `HDR10Plus` file on a
player that does not refuse `HDR10`, which gets the lossless action `hdr10plus_to_hdr10` (an HDR10 copy without the
HDR10+ metadata). The match is exact:
`DOVIWithHDR10Plus` (profile 8 with HDR10+ metadata) is not `HDR10Plus` and follows the Dolby Vision
fields. Fill it from the player's own device report or from playback.

`player_settings` is optional: where the player app keeps the settings to check before a file is blamed.
`refresh_rate_switching` is the app's own switch that changes the display's refresh rate to the film's (off,
24p plays at 60 Hz and judders, whatever the box is set to); `max_bitrate` is the app's maximum streaming
bitrate (a file above it is transcoded for its bitrate alone, the finding `player_bitrate_cap`). Each is the
setting's path through the app's menus as a person reads it, such as
`"Settings → Playback → Refresh rate switching"`: plain words, at most 120 characters, no control characters,
never a command. `default_max_bitrate_mbps` is that maximum as the app ships, in Mbit/s (1–1000), only when
measured. Leave out what is not known, and the whole object when nothing is; an empty object is refused.
Fill them from the app itself on a device, never from memory or another app's menus. When `max_bitrate` is
known, the `player_bitrate_cap` advice names it. No shipped profile carries it yet: no app's menu path has been
recorded.

`subtitle_burn_in` is optional: the subtitle formats, by Jellyfin's codec name, the player shows only by
burning them into the video, so turning such a track on transcodes the whole video. Allowed values: `ass`,
`ssa`. A file whose subtitle track shown by default (default or forced flag) is in one gets the finding
`subtitle_burn_in`: an SRT file made from the track beside the film (action `make_srt_sidecar`), lossy
because the styling is lost, so only with a person's approval; advice instead when the file already has an
SRT track in the same language and with the same forced flag, inside it or beside it. An SRT this service
made counts only for the track it was made from: for another track of that language and forced flag the
finding is report only until that fix is undone. A transcode the server
names `SubtitleCodecNotSupported`, observed or forecast, gives the same finding without this field. The SRT
file is then made for the track that playback had on, or the one the owner picked; the finding is report only
when another track could have caused the transcode and neither the playback nor a pick says which. Fill it from
the player's own device report: the two Jellyfin for Android TV profiles do, because app 0.20.1 declares
`ass` and `ssa` only with Method `Encode`; the Emby and Plex profiles leave it out (not measured).

Fields are validated on load (`internal/diagnose.Profile.Validate`); a file that fails is refused, not
skipped silently.
