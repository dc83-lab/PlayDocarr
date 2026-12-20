# Dolby Vision profile 7 → 8.1 on one spinning disk: time, size, timestamps

Measured 2026-11-20 on one real film, in a throwaway container (ffmpeg, mkvmerge, dovi_tool 2.3.4,
4 CPU threads allowed). The film was mounted read-only; everything was written to a scratch directory
on the same spinning disk and removed afterwards. Nothing was placed in a library.

## Input
UHD Blu-ray remux in Matroska, 46.19 GB, 165 921 frames (1 h 55 min at 24000/1001), HEVC, Dolby Vision
profile 7 with a **full enhancement layer (FEL)**, compatibility id 6; 4 audio and 9 subtitle tracks.

## Steps and time
| Step | What it does | Time |
|---|---|---|
| analyse | ffmpeg copies the video stream to dovi_tool, which extracts the dynamic metadata | 6 min 59 s |
| convert | ffmpeg → `dovi_tool -m 2 convert --discard`: base layer + metadata as profile 8.1 | 9 min 47 s |
| mux | mkvmerge: new video + every other track of the original | 19 min 12 s |

Analyse is needed once per file, to decide. Convert + mux, the conversion itself: **29 min** for 46 GB,
about 26 MB/s of input, bound by one disk reading and writing at the same time. No video is re-encoded;
CPU is not the limit.

## Result
- Output 42.52 GB (3.68 GB smaller: the enhancement layer is gone). Peak extra space while it runs:
  the intermediate video stream (36.74 GB) plus the output — **79 GB for a 46 GB film**, on the same
  filesystem as the target.
- The server-side probe of the output reads profile 8, no enhancement layer, compatibility id 1.
- Tracks: 1 video, 4 audio, 9 subtitles — the same count as the input (the cover image also survives).
- Timestamps: 165 921 video packets in both files; largest difference **1 ms**, mean 0.05 ms — the
  container's millisecond rounding. First and last timestamps are identical.

## What this decides
1. **This film is not a lossless case.** Its enhancement layer is full, so profile 8.1 drops picture
   data. The doctor reports such a file as "lossy — needs approval" and never converts it on its own.
   Whether minimal-layer (MEL) files exist in a library is found only by analysing each one (7 min each here).
2. A job must reserve about 1.75 × the file size on the target filesystem before it starts, or refuse.
3. Through a raw video stream the timestamps survive for a constant-frame-rate film. A variable-frame-rate
   source is **not** covered by this measurement and must be refused until it is measured.
4. One file at a time: the disk is the bottleneck, a second job would only make both slower.

## Not measured
Playback of the result on a device; a minimal-layer film; variable frame rate; a file whose audio or
subtitles start with an offset; how a library manager reacts to the new file.
