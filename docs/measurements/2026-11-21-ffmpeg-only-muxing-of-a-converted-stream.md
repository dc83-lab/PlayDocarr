# Can ffmpeg alone put a converted Dolby Vision stream back into a container?

Measured 2026-11-21 in throwaway containers, with the ffmpeg 8.0 and dovi_tool 2.3.4 binaries of the
service's own image (linux/amd64 under emulation). No media from any library was used.

## Input
A synthetic 6 s HEVC Main 10 stream (640×360, 24000/1001, 144 frames, x265 with B-frames), with
profile 8.1 RPUs from `dovi_tool generate` injected by `dovi_tool inject-rpu`. This is the shape of
the stream the conversion step (`dovi_tool -m 2 convert --discard`) produces: raw Annex B HEVC with
RPU NAL units and no container timestamps.

## Results
| Attempt | Result |
|---|---|
| `ffmpeg -i dv81.hevc -c copy out.mkv` | **fails**: `[matroska] Can't write packet with unknown timestamp`, exit −22; a broken file is left behind |
| same with `-fflags +genpts -r 24000/1001` before `-i` | **fails** the same way |
| `ffmpeg … -c copy out.mp4` (also with `-strict unofficial`) | muxes, but the stream carries **no Dolby Vision configuration record**: `ffmpeg -i` lists no DOVI side data |
| `-bsf:v dovi_rpu` | only strips or compresses metadata (`-strip`, `-compression`); it cannot convert profile 7 to 8.1 |

## What this decides
Muxing the converted stream with ffmpeg alone does not work for Matroska and yields an MP4 that a
player would not recognise as Dolby Vision. The measured route (2026-11-20) keeps mkvmerge for the
mux step, which reads the RPUs and writes the configuration record (the server probe of that output
read profile 8, compatibility id 1).

## Not measured
A newer ffmpeg than 8.0; MP4 output through other muxers; mkvmerge on this synthetic stream (the
mirrors refused the download during this run: `tls: bad record MAC`, three times).
