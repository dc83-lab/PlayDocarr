# v1.0 scope after the playback rig — research dossier
2026-11-29 · for docs/decisions/2026-11-29-v1-scope-after-the-rig.md · researchers: an in-session subagent (practice) and Codex (failures); the lead opened 5 of the cited URLs, none dropped. Claims are the researchers' unless marked as opened.

Research dossier (2026-11-29; researchers: subagent + codex; Gemini source finder not run — two
researchers' leads were enough and its quota is shared with the Neon seat; 5 URLs opened by the lead,
0 dropped):
Prior art: no tool found that diagnoses per device AND fixes minimally. Closest: direct_play_nice (Rust
 CLI, 2 stars, pushed 2026-11-27; --device families, --dry-run, temp-then-rename, Sonarr/Radarr hook; no
 per-file library "why" report) https://github.com/ns-mkusper/direct-play-nice · dovi_convert (311 stars,
 skips complex FEL by default, backs up originals, "development is paused")
 https://github.com/cryptochrome/dovi_convert · FileFlows "Standardize Dolby Vision" (global 8.1 rule)
 https://fileflows.com/docs/plugins/video-nodes/ffmpeg-builder/standardize-dolby-vision · Tdarr_DoVi
 flow (custom image pain) https://github.com/nichols89ben/Tdarr_DoVi_Processing. Demand: Plex request
 "scan for compatibility issues per device" 2018, no staff reply
 https://forums.plex.tv/t/feature-request-playback-device-compatibility-issue-scan-notifications/293545 ;
 Jellyfin forum 2023 "detect incompatible files for a client" — no tool named
 https://forum.jellyfin.org/t-detect-incompatible-files-codecs
Causes most reported (ranking inferred, no counts exist): DV P7 on Android/Google TV — the official app
 advertises HDR10 but not DV for P7 hybrids, open since 2026-01-03, maintainer asked for a PR
 https://github.com/jellyfin/jellyfin-androidtv/issues/5316 · TrueHD/DTS-HD to
 PCM/AAC on ATV and webOS https://github.com/jellyfin/jellyfin-androidtv/issues/5595 · DV in MKV on LG
 webOS (remux to MP4 advised) https://jellyfin.org/docs/general/clients/codec-support/ · PGS burn-in,
 darker HDR https://forum.jellyfin.org/t-pgs-subs-forcing-transcode-and-dark-videos · DV 8.1+HDR10+
 hybrids transcoded to SDR on clients that do not declare DOVIWithHDR10Plus
 https://github.com/jellyfin/jellyfin/issues/16687 · Jellyfin 10.11 strips DV or
 HDR10+ at stream time for black-screen devices https://jellyfin.org/posts/jellyfin-release-10.11.0
Option B — for: PlaybackInfo takes a DeviceProfile, honours source, audio, subtitle, bitrate
 https://github.com/jellyfin/jellyfin/blob/master/Jellyfin.Api/Controllers/MediaInfoController.cs ·
 against: forecast ≠ playback — Tizen accepted direct play then froze (jellyfin-tizen#363); a Google TV
 played direct from one screen and failed after "Next" (https://github.com/jellyfin/jellyfin-androidtv/issues/5908).
Option C/stage 3 — for: TrueHD fixed by audio-only AC-3 on Apple TV (Swiftfin#2443) · against: on a
 Shield even E-AC-3 caused Direct Stream with DV lost after a client update (same report) — audio fixes
 are client-version dependent.
*arr/trust failures seen elsewhere: Unmanic deletes the original before the converted file is in place;
 an error loses the file and the task reports success; Radarr/Sonarr then re-download
 https://github.com/Unmanic/unmanic/issues/645 (2026-10-11, open) · Radarr re-import
 loop from a changed custom-format score (Radarr#11707) · FileFlows fixed possible loss in .fftemp
 rename (26.09) · Plex fixed Optimize making files without video (PM-3938) · Tdarr: 5 intermediates of a
 15 GB file = 75 GB cache, no resume after reboot (Tdarr#1320).
Keep-both: Jellyfin groups only "<folder>" / "<folder> - <label>"; the first version is the default
 https://jellyfin.org/docs/general/server/media/movies/ ; TV-show version grouping "currently not
 supported", fix PR awaits review https://github.com/orgs/jellyfin/discussions/16063 — keep-both on
 episodes may always give duplicates. A user report: deleting a grouped duplicate removed both files.
Not found: frequency data for any cause; any adoption study; Reddit threads (none surfaced in search);
 Infuse/Roku/Tizen/Fire TV specifics in primary sources.
Reversal: roadmap order is a document; any option is undone by re-ordering. Q2 C is undone by enabling
 keep-both again.

Correction (lead, 2026-11-29): Jellyfin 12.0 (2026-09-08) added multiple versions for episodes; the episode line above is stale.
