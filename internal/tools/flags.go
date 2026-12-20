package tools

import (
	"errors"
	"fmt"
	"strconv"
)

// Every argument list the doctor passes to a media tool lives in this file.
// Measured with ffmpeg 7.x and dovi_tool 2.3.4; proven again with ffmpeg 8.0 on a real 46 GB
// profile 7 file on 2026-11-20 (full enhancement layer found in 8 min 43 s at idle priority) (see
// docs/measurements/2026-11-20-p7-to-p81-on-a-spinning-disk.md); a flag that
// changes in a newer version is a one-line fix here.
//
// Paths are always absolute, so none can start with "-" and be read as an
// option. The media path is given to ffmpeg with the "file:" protocol prefix,
// so a name containing ":" is never taken as another protocol.

func ffmpegVersionArgs() []string { return []string{"-version"} }

func doviToolVersionArgs() []string { return []string{"--version"} }

// ffmpegExtractHEVCArgs copies the first video stream, unchanged, to stdout as
// a raw Annex B HEVC stream.
func ffmpegExtractHEVCArgs(absMediaPath string) []string {
	return []string{
		"-nostdin", "-v", "error",
		"-i", "file:" + absMediaPath,
		"-map", "0:v:0", "-c:v", "copy",
		"-bsf:v", "hevc_mp4toannexb",
		"-f", "hevc", "-",
	}
}

// doviExtractRPUArgs reads an HEVC stream on stdin and writes its Dolby Vision
// metadata (RPU) to absRPUPath.
func doviExtractRPUArgs(absRPUPath string) []string {
	return []string{"extract-rpu", "-", "-o", absRPUPath}
}

// doviInfoSummaryArgs prints the summary dovi.ParseSummary reads.
func doviInfoSummaryArgs(absRPUPath string) []string {
	return []string{"info", "-i", absRPUPath, "--summary"}
}

// doviConvertP81Args reads a profile 7 HEVC stream on stdin and writes it as
// profile 8.1 to absOutPath: the RPUs are rewritten (mode 2) and the
// enhancement layer is dropped (--discard). The base layer passes through
// untouched; internal/hevc proves that afterwards.
func doviConvertP81Args(absOutPath string) []string {
	return []string{"-m", "2", "convert", "--discard", "-", "-o", absOutPath}
}

func hdr10plusToolVersionArgs() []string { return []string{"--version"} }

// hdr10plusRemoveArgs reads an HEVC stream on stdin and writes it to
// absOutPath with every HDR10+ dynamic metadata SEI message removed. Nothing
// else in the stream is meant to change; internal/hevc proves that afterwards.
func hdr10plusRemoveArgs(absOutPath string) []string {
	return []string{"remove", "-", "-o", absOutPath}
}

func ffprobeVersionArgs() []string { return []string{"-version"} }

// ffprobeFileArgs prints every stream (with Dolby Vision configuration side
// data), the container and its chapters as JSON.
func ffprobeFileArgs(absMediaPath string) []string {
	return []string{
		"-v", "error",
		"-show_streams", "-show_format", "-show_chapters",
		"-of", "json",
		"file:" + absMediaPath,
	}
}

// videoReadFD is the descriptor ffmpegVideoReadArgs writes its packet list
// to: the first of exec.Cmd.ExtraFiles.
const videoReadFD = 3

// ffmpegVideoReadArgs reads one video stream (absolute index) of a file once
// and writes it twice, both stream copies, nothing decoded:
//
//   - to stdout, the raw Annex B HEVC stream ffmpegExtractHEVCArgs writes
//     (same filter, same muxer, same per-stream options), for a digest;
//   - to descriptor videoReadFD, one framecrc line per packet (timestamps,
//     duration, size, Adler-32, flags), for the timeline.
//
// -copyts keeps the demuxer's timestamps, as ffprobe prints them (the raw
// HEVC muxer writes none, so the first output does not see it). -copyinkf
// and -copypriorss 1 on the second output keep the packets ffmpeg would
// otherwise skip at the start of a stream copy (non-key packets before the
// first key frame, packets before the start time), so its list is every
// packet the demuxer returned, as in ffprobe's. Checked with ffmpeg 9.1 on
// x265 samples in Matroska and MPEG-TS, 2026-12-16
// (TestRealVideoPacketsDigestMatchesTheSeparateReads).
func ffmpegVideoReadArgs(absMediaPath string, stream int) ([]string, error) {
	if stream < 0 {
		return nil, fmt.Errorf("stream index %d is negative", stream)
	}
	m := "0:" + strconv.Itoa(stream)
	return []string{
		"-nostdin", "-v", "error", "-copyts",
		"-i", "file:" + absMediaPath,
		"-map", m, "-c:v", "copy", "-bsf:v", "hevc_mp4toannexb", "-f", "hevc", "-",
		"-map", m, "-c:v", "copy", "-copyinkf", "-copypriorss", "1", "-f", "framecrc", "pipe:" + strconv.Itoa(videoReadFD),
	}, nil
}

// ffprobePacketsArgs prints one CSV line per packet of one stream, in file
// order: pts,dts,duration,flags (in the stream's time base; "N/A" if absent).
// ffprobe 8.0 prints the fields in that order whatever order they are asked
// in; checked 2026-11-21 on an x265 Matroska file ("0,N/A,41,K__"; Matroska
// stores no DTS for the first packets).
func ffprobePacketsArgs(absMediaPath string, streamIndex int) []string {
	return []string{
		"-v", "error",
		"-select_streams", strconv.Itoa(streamIndex),
		"-show_entries", "packet=pts,dts,duration,flags",
		"-of", "csv=p=0",
		"file:" + absMediaPath,
	}
}

// ffprobeAllPacketsArgs lists every packet of every stream, each line led by
// its stream index (ffprobe prints the fields in its own order:
// stream_index,pts,dts,duration,flags).
func ffprobeAllPacketsArgs(absMediaPath string) []string {
	return []string{
		"-v", "error",
		"-show_entries", "packet=stream_index,pts,dts,duration,flags",
		"-of", "csv=p=0",
		"file:" + absMediaPath,
	}
}

func mkvmergeVersionArgs() []string { return []string{"--version"} }

// mkvmergeMuxArgs writes out from the converted raw HEVC stream (track 0 of
// the first input, with the original's per-picture timestamps and the
// original video track's language, name and default flag, and the colour
// description and HDR10 static metadata in colour, if any) followed by every
// non-video track, the chapters, attachments, tags and title of the original.
// --quiet drops progress lines, warnings and errors still print (to be
// confirmed on the first real run); --flush-on-close makes the copy durable
// before verification reads it. Every path is absolute, so none can start
// with '-' or '@' (an mkvmerge option file).
func mkvmergeMuxArgs(m muxArgs) []string {
	args := append(mkvUTF8(), "--quiet", "--flush-on-close", "--output", m.out, "--timestamps", "0:"+m.timestamps)
	if m.language != "" {
		args = append(args, "--language", "0:"+m.language)
	}
	if m.name != "" {
		args = append(args, "--track-name", "0:"+m.name)
	}
	flag := "0"
	if m.isDefault {
		flag = "1"
	}
	args = append(args, "--default-track-flag", "0:"+flag)
	args = append(args, m.colour.args("0")...)
	return append(args, m.video, "--no-video", m.original)
}

type muxArgs struct {
	out, timestamps, video, original string
	language, name                   string
	isDefault                        bool
	colour                           HDRStatic // the original video track's, for track 0 only
}

// mkvUTF8 makes MKVToolNix read its arguments and write its output as UTF-8
// whatever the locale. Under the C locale of a minimal container it took both
// from the locale, and mkvmerge --identify stopped its JSON at the first
// non-ASCII character of a track name, still exiting 0; a track name or path
// given on the command line would be read the same wrong way.
func mkvUTF8() []string {
	return []string{"--command-line-charset", "UTF-8", "--output-charset", "UTF-8"}
}

// mkvmergeIdentifyArgs prints what mkvmerge knows about a file as JSON,
// including each track's default duration in nanoseconds.
func mkvmergeIdentifyArgs(absMediaPath string) []string {
	return append(mkvUTF8(), "--identify", "--identification-format", "json", absMediaPath)
}

func mkvpropeditVersionArgs() []string { return []string{"--version"} }

// mkvpropeditDefaultDurationArgs rewrites the default duration of the first
// video track in place: set to ns when ns > 0, removed when ns is 0. The
// header field alone changes; mkvpropedit never rewrites frames. mkvmerge
// derives the field from the most frequent gap in a timestamps file, which
// for millisecond-rounded timestamps is 42 ms, not 41.708 (23.81 fps instead
// of 23.976): players that read it to pick a display rate stumble.
func mkvpropeditDefaultDurationArgs(absMediaPath string, ns int64) []string {
	args := append(mkvUTF8(), "--quiet", "--flush-on-close", absMediaPath, "--edit", "track:v1")
	if ns > 0 {
		return append(args, "--set", "default-duration="+strconv.FormatInt(ns, 10))
	}
	return append(args, "--delete", "default-duration")
}

// ffmpegRemuxArgs copies every stream of absIn, unchanged, into absOut in
// another container: all streams (-map 0), no codec run (-c copy), with the
// source's global and per-stream metadata and its chapters. muxer is the
// container's fixed muxer list (Container.muxerArgs). -y lets ffmpeg open the
// empty file the caller claimed; it truncates that file in place (same
// inode), it never replaces the path. -nostdin keeps ffmpeg from reading the
// service's stdin as key presses.
//
// Each stream keeps the original's disposition flags (default, forced, …).
// Given no -disposition option at all, ffmpeg marks the first stream of
// every kind that has two or more streams and none marked default as
// default (fftools/ffmpeg_mux_init.c, set_dispositions): a film whose
// subtitles are all off by default would get one switched on. Any
// -disposition option turns that off; "+0" on the first stream adds no flag
// (flags given with a leading "+" are or-ed onto the copied value), so every
// stream keeps the flags it had. Measured with ffmpeg 9.1: an MPEG-TS source
// with two pictures and two audio tracks, none default, came out in
// Matroska with streams 0 and 2 default without it, none with it. MP4 still
// enables the first track of each kind in its own muxer (movenc.c,
// enable_tracks); verify.RemuxTracks allows exactly that.
func ffmpegRemuxArgs(absIn, absOut string, muxer []string) []string {
	args := []string{
		"-nostdin", "-hide_banner", "-y",
		"-i", "file:" + absIn,
		"-map", "0", "-c", "copy",
		"-map_metadata", "0", "-map_chapters", "0",
		"-disposition:0", "+0",
	}
	args = append(args, muxer...)
	return append(args, "file:"+absOut)
}

// ffmpegMatroskaMuxer writes Matroska.
func ffmpegMatroskaMuxer() []string { return []string{"-f", "matroska"} }

// ffmpegMP4Muxer writes MP4 with the index (moov) at the front, so a player
// can start before it has read the whole file. +faststart rewrites the same
// output file in place after the first pass; it never renames anything.
func ffmpegMP4Muxer() []string { return []string{"-f", "mp4", "-movflags", "+faststart"} }

// annexBFormats maps a video codec to the bitstream filter that turns its
// packets into Annex B and ffmpeg's raw muxer for it. Only codecs listed here
// can be read as Annex B; anything else is refused.
var annexBFormats = map[string]struct{ bsf, format string }{
	"h264": {"h264_mp4toannexb", "h264"},
	"hevc": {"hevc_mp4toannexb", "hevc"},
}

// ffmpegAnnexBArgs copies one video stream (absolute stream index), unchanged,
// to stdout as a raw Annex B stream. The filter rewrites length-prefixed
// packets (Matroska, MP4) into start-code framing and writes the stream's
// parameter sets in front of key frames; on a stream that is Annex B already
// (MPEG-TS) it passes the packets through.
func ffmpegAnnexBArgs(absMediaPath string, stream int, codec string) ([]string, error) {
	f, ok := annexBFormats[codec]
	if !ok {
		return nil, fmt.Errorf("no Annex B reader for codec %q", codec)
	}
	if stream < 0 {
		return nil, fmt.Errorf("stream index %d is negative", stream)
	}
	return []string{
		"-nostdin", "-v", "error",
		"-i", "file:" + absMediaPath,
		"-map", "0:" + strconv.Itoa(stream), "-c", "copy",
		"-bsf:v", f.bsf,
		"-f", f.format, "-",
	}, nil
}

// Bitstream filters StreamPackets may run on a stream before hashing its
// packets. The list is fixed here; a name never comes from data.
const (
	BSFNone      = ""              // packets as stored
	BSFADTSToASC = "aac_adtstoasc" // AAC: strip the ADTS header MPEG-TS carries on every packet
	// BSFPGSFrameMerge: Blu-ray PGS subtitles. MPEG-TS carries each segment
	// of a display set (composition, window, palette, object, end) as its
	// own packet; ffmpeg's Matroska muxer joins one display set into one
	// block. Run on the original, this filter gives the packets the copy
	// should hold (measured with ffmpeg 9.1: byte for byte the copy's).
	BSFPGSFrameMerge = "pgs_frame_merge"
)

// packetFilters is the set of allowed filters.
var packetFilters = map[string]bool{BSFADTSToASC: true, BSFPGSFrameMerge: true}

// PacketStream names one stream to hash: its absolute index in the file and
// the bitstream filter to run on it first (BSFNone or one on the fixed list).
type PacketStream struct {
	Index int
	BSF   string
}

// ffmpegStreamPacketsArgs copies the given streams (absolute stream indexes,
// in this order, none twice),
// unchanged apart from each one's allowed bitstream filter, into ffmpeg's
// framehash muxer: one line per packet with its output stream number (the
// position in streams), its size and the SHA-256 of its bytes. One read of
// the file serves every stream. -copyts keeps every timestamp as the
// demuxer reads it, as ffprobe prints it: without it ffmpeg moves them by
// the earliest start among the streams mapped here (not the file's start;
// measured with ffmpeg 9.1 on MPEG-TS), which a timeline taken from these
// packets could not undo.
func ffmpegStreamPacketsArgs(absMediaPath string, streams []PacketStream) ([]string, error) {
	if len(streams) == 0 {
		return nil, errors.New("no stream to read")
	}
	args := []string{"-nostdin", "-v", "error", "-copyts", "-i", "file:" + absMediaPath}
	seen := map[int]bool{}
	for _, st := range streams {
		if st.Index < 0 {
			return nil, fmt.Errorf("stream index %d is negative", st.Index)
		}
		if seen[st.Index] {
			return nil, fmt.Errorf("stream %d named twice", st.Index)
		}
		seen[st.Index] = true
		args = append(args, "-map", "0:"+strconv.Itoa(st.Index))
	}
	args = append(args, "-c", "copy")
	for i, st := range streams {
		if st.BSF == BSFNone {
			continue
		}
		if !packetFilters[st.BSF] {
			return nil, fmt.Errorf("bitstream filter %q is not on the allowed list", st.BSF)
		}
		// The specifier is the output stream's number: the filter runs on
		// that stream alone.
		args = append(args, "-bsf:"+strconv.Itoa(i), st.BSF)
	}
	return append(args, "-f", "framehash", "-hash", "sha256", "-"), nil
}

// ffmpegFrameHashArgs decodes the one picture of the first video stream
// shown at the given position (seconds, accurate seek: decoding starts at
// the key frame before it) and prints the SHA-256 of its decoded pixels.
// ffmpeg decodes the base layer only (it skips RPU and enhancement-layer
// units), so a lossless 7 → 8.1 copy yields the same hashes as its original.
func ffmpegFrameHashArgs(absMediaPath, seconds string) []string {
	return []string{
		"-nostdin", "-v", "error",
		"-ss", seconds,
		"-threads", frameDecodeThreads,
		"-i", "file:" + absMediaPath,
		"-map", "0:v:0", "-frames:v", "1",
		"-f", "framehash", "-hash", "sha256", "-",
	}
}

// frameDecodeThreads caps the decoder threads of a sample picture. Left to
// itself ffmpeg starts up to 16 frame threads on a many-core host, whatever
// the container's CPU quota, each holding pictures of its own: one 4K HEVC
// 10-bit sample peaked at 544-569 MiB that way and at 175 MiB with two
// threads (measured 2026-12-10 in a 1 GiB, 2-CPU container on a 36-thread
// host), with the same picture hash. One picture needs no more.
const frameDecodeThreads = "2"

// ffmpegPrerollFrameHashArgs is ffmpegFrameHashArgs in two steps, with the
// file's own timestamps kept (-copyts): the demuxer seeks to `seek` seconds
// from the file's start (input option), then the decoder walks forward to
// the first picture whose timestamp is at least `until` seconds (output
// option, on the kept timestamps) and hashes it.
func ffmpegPrerollFrameHashArgs(absMediaPath, seek, until string) []string {
	return []string{
		"-nostdin", "-v", "error", "-copyts",
		"-ss", seek,
		"-threads", frameDecodeThreads,
		"-i", "file:" + absMediaPath,
		"-ss", until,
		"-map", "0:v:0", "-frames:v", "1",
		"-f", "framehash", "-hash", "sha256", "-",
	}
}
