# Forecasting, pooled filesystems, non-video causes and *arr behaviour — research for the v1.0 roadmap
2026-11-21 · researchers: two Claude subagents + Codex · checker re-opened the 13 load-bearing sources: 13 confirmed, 0 wrong.
Feeds the expert council on the v1.0 roadmap (record in `docs/decisions/`, same date).

## Forecast for unplayed files (Q1)
- Live sessions carry causes: Jellyfin TranscodingInfo.TranscodeReasons (28-value flags: container, video/audio/subtitle codec, profile, range, bitrate…) https://github.com/jellyfin/jellyfin/blob/master/MediaBrowser.Model/Session/TranscodeReason.cs ; Emby similar (27 values) https://betadev.emby.media/reference/pluginapi/MediaBrowser.Model.Session.TranscodeReason.html ; Plex only video/audio/subtitle decision (transcode/copy/burn), no reason code (Tautulli parser pmsconnect.py).
- History after install: core Jellyfin/Emby/Plex keep none. Jellyfin Playback Reporting plugin stores PlaybackMethod string only, no reasons (ActivityRepository.cs). Emby Playback Reporting plugin (faush01) stores TranscodeReasons + RemoteAddress (admin SQL API). Tautulli stores per-stream decisions + lan/wan, no reasons; starts empty.
- Confounders: Jellyfin folds every bitrate cap (remote limit, client quality) into ContainerBitrateExceedsLimit (StreamBuilder.cs 717-739); remote vs LAN only via RemoteEndPoint / Plex location.
- Forecast without history: POST /Items/{id}/PlaybackInfo accepts a DeviceProfile (Jellyfin MediaInfoController.cs:116); reasons surface in TranscodingUrl (&TranscodeReasons=). Plex /video/:/transcode/universal/decision returns decision codes/texts (docs.rs plex-api; untested by us).

## Replace on different filesystems (Q2)
- EXCHANGE+NOREPLACE: ext4, XFS 4.0+, btrfs (EXCHANGE 4.7+), tmpfs, overlayfs, OpenZFS 2.2.0+ (commit dbf6108). EINVAL on mergerfs (vendored libfuse rename2 → ENOSYS → kernel EINVAL), NFS v3/v4 (fs/nfs/dir.c `if (flags) return -EINVAL`), OpenZFS 2.1.x, CIFS EXCHANGE (NOREPLACE ok). Unraid shfs and Synology DSM: not found → must probe. Separate Docker bind mounts of one disk → EXDEV.
- mergerfs FAQ: using branches directly is "generally fine"; a path may exist on several branches (search policy ff shows the first); a rename through the pool removes targets on other branches and unlink failures "fail silently" (rename_and_link.md). Branch path via xattr user.mergerfs.fullpath (one researcher, not re-checked).
- Unraid docs: "Never copy or move files directly between a user share and a disk share"; files live on a single drive; mover relocates on schedule. 6.12+ exclusive shares bypass FUSE.

## Non-video causes (Q3)
- Jellyfin: remux < direct stream (audio transcode) < transcode; "Burning in subtitles is the most intensive method" (jellyfin.org codec-support). Samsung: DTS only on pre-2018 models (samsung.com). LG webOS 5/6: DTS in .mkv only, no TrueHD. Some Android TV sticks transcode video for a TrueHD track (Plex forum 849354). PGS needs transcoding on many clients, but jellyfin-web added client-side PGS rendering (PR #5688, 2024). Plex may pick the track with most channels despite default flags.
- No frequency statistics found for which cause dominates.

## *arr and cleaners
- Radarr/*arr (affects any replace): rescan re-reads mediainfo only when size differs (DiskScanService.cs); custom formats scored from SceneName/OriginalFilePath/RelativePath, not mediainfo → keeping the filename avoids re-grab loops. qbit_manage/Cleanuparr treat st_nlink==1 as unlinked.

## Testing against real Emby and Plex
- Emby free tier: web app full playback and software transcoding; hardware transcoding and webhooks need Emby Premiere (emby.media feature matrix; Nvidia Shield and WD NAS get hardware transcoding without it). That the REST API works without Premiere is inferred, not documented.
- Plex (official pms-docker README): `PLEX_CLAIM` binds the server to a plex.tv account ("If not provided, server will not be automatically logged in"); claim tokens expire within minutes. `ALLOWED_NETWORKS` allows access without authorisation; whether browser playback works on an unclaimed server was not verified.
- Plex terms (2025-10-30) cover personal media management on storage the user owns: test with own media and a dedicated test account.
- A headless Chromium lacks proprietary codecs, so scripted browser sessions are a weak stand-in for a real client.

## Not found
- frequency of causes; Unraid shfs renameat2 behaviour; Synology flag support; whether an unclaimed Plex instance gives a usable browser session.

## Checker nuances
- Emby Playback Reporting: the INSERT lists RemoteAddress but not TranscodeReasons; that column is written elsewhere in the plugin.
- Radarr custom-format scoring also uses stored Quality, Languages, ReleaseGroup, Edition, Size, IndexerFlags and Filename; no MediaInfo field.
- Cleanuparr: with an ignored root directory the link count is `st_nlink - linksInIgnoredDir`, which also reads 0 when the only other link sits in the ignored root.
- The mergerfs `user.mergerfs.fullpath` xattr came from one researcher and was not re-checked.
