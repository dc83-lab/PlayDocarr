# What "every stream carried bit-identical" means for the stream-copy mux (E1), and which tool remuxes
2026-12-07 · tier 1 · playdocarr / release plan E1 (roadmap 2026-11-21 §3a)
Options: A strict packet hash (ffmpeg streamhash) · B per-codec normalised elementary-stream digest · C decoded-output hash (framemd5)
Council: tier 1 (Claude + codex (gpt-6.2-sol, effort high)) · headless, role decision
Votes: Claude B (A refuses the common TS/M2TS→MKV remux, whose framing changes; C costs hours of decode per 4K film) · codex NEW = B made stricter (B over VCL only would miss lost SEI or parameter sets)
Decision: B as codex sharpened it. Per stream pair, matched one to one: SHA-256 over every coded unit in order —
all NAL units including non-VCL (SEI, parameter sets, AUD), their headers and payloads — after removing only
container framing (Annex B start codes or length prefixes; ADTS headers). Codec configuration moved between the
container and the stream (e.g. SPS/PPS into avcC/hvcC) counts as equal only when its content is equal. When the
framing is unchanged, packets are compared exactly, boundaries included, for any codec. A changed framing with no
tested normaliser for that codec = refused. Separately: the set of streams, timeline, duration, track metadata,
chapters and attachment bytes (existing checks). Tool: ffmpeg (`-map 0 -c copy`) writes the remux (MKV and MP4);
mkvmerge stays for the Dolby Vision conversion.
Risk kept in view: a normaliser that strips more than framing could pass a copy that lost codec data — every
normaliser is tested on real samples of its codec, both directions.
Reversal: E1 is unreleased; changing the hash domain is a code change before E2 ships, no user data affected.
Update 2026-12-07, at the harvest (revmux round 01 and real-file tests), tier 0 — what the build allows and why:
- H.264/HEVC are always compared by the unit digest, also when the framing is unchanged: muxers rebuild avcC/hvcC,
  and packet count and timing are covered by the timeline check.
- Out of MPEG-TS the PES stream_id ffmpeg attaches to each packet is ignored (PES header, no place in the target).
- MP4's implied default flag on the first track of a kind is not a difference (movenc enables one track per kind).
- Timelines are measured from each file's own start (a remux starts at zero; MPEG-TS rarely does), for video, audio
  and subtitles alike, within 1 ms; the MP4 muxer's chapter text track is not a stream, its chapters are compared.
- Refused: AAC whose ADTS headers change configuration mid-stream; a Dolby Vision stream into MP4; any copy whose
  container lost or changed the Dolby Vision or HDR10 records; AAC/AC-3 from Matroska into MP4 when the encoder
  delay changes (ffmpeg 9.1 trims 1008/240 samples instead of 1024/256; ffmpeg 8.0, the image's, keeps them — proved).
Update 2026-12-10, tier 0 (a test-bed M2TS copy refused): PGS out of MPEG-TS into Matroska is joined by pgs_frame_merge,
as the Matroska muxer joins it (real film 315 segments → 78 blocks both sides; synthetic changed palette and 200 ms shift
refused), its timeline from the joined packets; the remux passes a no-op disposition so ffmpeg keeps each default flag.
