# HDR10+ to HDR10 copy joins v1 (2026-12-06)

Decision: the owner, 2026-12-06 22:33 — a fix that writes an HDR10 copy of an HDR10+ file joins the
v1 scope (release plan row E9).

Why: on the Google TV Streamer the official Jellyfin app excludes `HDR10Plus`, so plain HDR10+ files
transcode there (`docs/measurements/2026-12-06-streamer-gate-5.md`), and in the evening rerun one
such transcode stalled (server at 0.59x). A copy without the dynamic metadata should direct-play as
HDR10.

Conditions:
- Built behind tests first. It is enabled only after the stall is reproduced on the rig and the
  copy is shown to direct-play there; until then it stays off.
- Whether the video stream can be kept bit-for-bit (dropping only the HDR10+ metadata) is a claim
  to measure, not assumed. If it needs a re-encode, the fix is lossy and runs only by per-batch
  approval, like every other lossy fix.
- Keep-both only, like the profile 7 copy; the original is never touched.
- New media tool approved by the owner 2026-12-06 22:42: `hdr10plus_tool` (same author as
  `dovi_tool`; its `remove` command drops the HDR10+ SEI messages from an HEVC bitstream without a
  re-encode). Shipped in the image as a separate executable, never linked or vendored; licence
  checked before it is added. Invoked only through a tested Go primitive.

Update 2026-12-06 23:10: a rerun on the rig did not repeat the stall — both HDR10+ films transcoded in real time,
with 8–9 short freezes a minute against 2 on a direct-play control. The case for the fix stands on the transcode it
removes (server work, more freezes), not on the stall. The enable condition becomes: the copy direct-plays with
HDR10 on the rig's official app and passes every copy check. To be told to the owner in the morning report, since
it differs from "enabled after the stall repeats".
Update 2026-12-07 03:00: condition met on v0.8.0 — gate and live copy 9/9 checks; on the rig's official app the copy
direct-played with HDR10 (11/11 polls), the original transcoded and stalled (1 frame in 63 s); undone with the product's undo.
Update 2026-12-07 (owner approved): on by default from the next release; `PLAYDOCARR_HDR10PLUS_FIX=off` turns it off. Nothing is written until a library is side by side and the lossless consent is given.
