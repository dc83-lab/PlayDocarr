package tools

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary doubles as the fake media tools: tests link it under the
// names "ffmpeg" and "dovi_tool", and TestMain dispatches on the name it was
// started as. Behaviour is chosen by environment variables the child inherits.
const (
	envMode  = "PLAYDOCARR_FAKE_MODE"       // happy: mel, fel, p8; failures: see below
	envPids  = "PLAYDOCARR_FAKE_PIDS"       // directory where each fake writes its pid
	envArgs  = "PLAYDOCARR_FAKE_ARGS"       // the exact argument list a fake must receive, separated by \x1f (an environment value cannot hold NUL)
	envProbe = "PLAYDOCARR_FAKE_PROBE_JSON" // when set, the fake ffprobe prints this instead of fakeProbeJSON
)

func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case FFmpeg:
		os.Exit(fakeFFmpeg(os.Args[1:]))
	case DoviTool:
		os.Exit(fakeDoviTool(os.Args[1:]))
	case FFprobe:
		os.Exit(fakeFFprobe(os.Args[1:]))
	case MKVMerge:
		os.Exit(fakeMKVMerge(os.Args[1:]))
	case MKVPropEdit:
		os.Exit(fakeMKVPropEdit(os.Args[1:]))
	case HDR10PlusTool:
		os.Exit(fakeHDR10PlusTool(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func notePid(name string) {
	if dir := os.Getenv(envPids); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, name+".pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
}

func fakeFFmpeg(args []string) int {
	mode := os.Getenv(envMode)
	if slices.Equal(args, ffmpegVersionArgs()) {
		fmt.Println("ffmpeg version 7.1-fake Copyright (c) the fake authors")
		fmt.Println("built with a test binary")
		return 0
	}
	if slices.Equal(args, ffmpegEncodersArgs()) {
		fmt.Print(capturedEncoders)
		return 0
	}
	if slices.Contains(args, "f32le") {
		return fakeDecodeAudio(args, mode)
	}
	if slices.Contains(args, "-c:s") {
		return fakeExtractSRT(args, mode)
	}
	if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "-ch_layout:") }) { // before the remux: both map chapters
		return fakeAddAudio(args, mode)
	}
	if slices.Contains(args, "-map_chapters") { // before the length test: the Matroska list is as long as the frame hash one
		return fakeRemux(args, mode)
	}
	if slices.Contains(args, "-frames:v") { // decodes one picture; the packet lists below decode nothing
		return fakeFrameHash(args, mode)
	}
	if slices.Contains(args, "framecrc") {
		return fakeVideoRead(args, mode)
	}
	if slices.Contains(args, "framehash") {
		return fakePackets(args, mode)
	}
	if len(args) < 5 || args[4] == "" {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	in := strings.TrimPrefix(args[4], "file:")
	if !(slices.Equal(args, ffmpegExtractHEVCArgs(in)) || isAnnexBArgs(args, in)) || !filepath.IsAbs(in) {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	notePid(FFmpeg)
	f, err := os.Open(in) // read only, like the real tool with these flags
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer f.Close()
	switch mode {
	case "ffmpeg_fail", "ffmpeg_fail_dovi_ok":
		for i := range 200 { // far more than the 2 kB the caller keeps
			fmt.Fprintf(os.Stderr, "decoder line %03d: something went wrong\n", i)
		}
		fmt.Fprintln(os.Stderr, "last ffmpeg line")
		return 1
	case "hang":
		time.Sleep(time.Minute)
		return 0
	case "dovi_fail_early":
		// Writes until its reader is gone; a Go program dies of SIGPIPE.
		for {
			if _, err := os.Stdout.Write(bytes.Repeat([]byte("MEDIA"), 4096)); err != nil {
				return 1
			}
		}
	case "dovi_fail_early_epipe":
		// Like the real ffmpeg: ignores SIGPIPE and reports the write error.
		signal.Ignore(syscall.SIGPIPE)
		for {
			if _, err := os.Stdout.Write(bytes.Repeat([]byte("MEDIA"), 4096)); err != nil {
				fmt.Fprintln(os.Stderr, "av_interleaved_write_frame(): Broken pipe")
				return 1
			}
		}
	}
	if _, err := io.Copy(os.Stdout, f); err != nil {
		return 1
	}
	return 0
}

func fakeDoviTool(args []string) int {
	mode := os.Getenv(envMode)
	switch {
	case slices.Equal(args, doviToolVersionArgs()):
		fmt.Println("dovi_tool 2.3.4")
		return 0
	case len(args) == 4 && slices.Equal(args, doviExtractRPUArgs(args[3])):
		notePid(DoviTool)
		if strings.HasPrefix(mode, "dovi_fail_early") {
			fmt.Fprintln(os.Stderr, "Error: invalid HEVC stream")
			return 2
		}
		data, _ := io.ReadAll(os.Stdin) // in "hang" mode this blocks until killed
		switch mode {
		case "dovi_fail":
			fmt.Fprintln(os.Stderr, "Error: invalid HEVC stream")
			return 2
		case "ffmpeg_fail_dovi_ok":
			// writes a file and exits 0 although its input was cut short
		case "no_output":
			return 0
		}
		if !bytes.HasPrefix(data, []byte("MEDIA")) && mode != "ffmpeg_fail_dovi_ok" {
			fmt.Fprintf(os.Stderr, "stdin did not carry the media bytes: %q\n", data)
			return 3
		}
		if err := os.WriteFile(args[3], []byte(mode), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case len(args) == 7 && slices.Equal(args, doviConvertP81Args(args[6])):
		notePid(DoviTool)
		if strings.HasPrefix(mode, "dovi_fail_early") {
			fmt.Fprintln(os.Stderr, "Error: invalid HEVC stream")
			return 2
		}
		data, _ := io.ReadAll(os.Stdin)
		switch mode {
		case "dovi_fail":
			// a half-written stream, then the failure
			_ = os.WriteFile(args[6], []byte("HALF"), 0o600)
			fmt.Fprintln(os.Stderr, "Error: invalid HEVC stream")
			return 2
		case "no_output":
			return 0
		}
		if !bytes.HasPrefix(data, []byte("MEDIA")) {
			fmt.Fprintf(os.Stderr, "stdin did not carry the media bytes: %q\n", data)
			return 3
		}
		if err := os.WriteFile(args[6], append([]byte("P81:"), data...), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case len(args) == 4 && slices.Equal(args, doviInfoSummaryArgs(args[2])):
		data, err := os.ReadFile(args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		switch string(data) {
		case "mel":
			fmt.Print("Summary:\n  Frames: 1200\n  Profile: 7 (MEL)\n  DM version: 1 (CM v2.9)\n  Scene/shot count: 12\n")
		case "fel":
			fmt.Print("Summary:\n  Frames: 165921\n  Profile: 7 (FEL)\n  DM version: 1 (CM v2.9)\n  Scene/shot count: 2285\n")
		case "p8":
			fmt.Print("Summary:\n  Frames: 500\n  Profile: 8\n")
		case "info_fail":
			fmt.Fprintln(os.Stderr, "Error: cannot parse RPU file")
			return 1
		default:
			fmt.Print("nothing a parser could use\n")
		}
		return 0
	}
	fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
	return 64
}

// fakeHDR10PlusTool answers --version and "remove - -o <out>"; it honours the
// pipe failure modes dovi_tool does ("dovi_fail*" stands for the tool that
// reads the pipe), and writes "HDR10:" + its input on success.
func fakeHDR10PlusTool(args []string) int {
	mode := os.Getenv(envMode)
	switch {
	case slices.Equal(args, hdr10plusToolVersionArgs()):
		fmt.Println("hdr10plus_tool 1.7.0")
		return 0
	case len(args) == 4 && slices.Equal(args, hdr10plusRemoveArgs(args[3])):
		notePid(HDR10PlusTool)
		if strings.HasPrefix(mode, "dovi_fail_early") {
			fmt.Fprintln(os.Stderr, "Error: invalid HEVC stream")
			return 2
		}
		data, _ := io.ReadAll(os.Stdin) // in "hang" mode this blocks until killed
		switch mode {
		case "dovi_fail":
			_ = os.WriteFile(args[3], []byte("HALF"), 0o600)
			fmt.Fprintln(os.Stderr, "Error: invalid HEVC stream")
			return 2
		case "no_output":
			return 0
		}
		if !bytes.HasPrefix(data, []byte("MEDIA")) {
			fmt.Fprintf(os.Stderr, "stdin did not carry the media bytes: %q\n", data)
			return 3
		}
		if err := os.WriteFile(args[3], append([]byte("HDR10:"), data...), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
	return 64
}

// fakeProbeJSON is a profile 8.1 film with one audio and one subtitle track.
const fakeProbeJSON = `{
 "streams": [
  {"index": 0, "codec_type": "video", "codec_name": "hevc", "profile": "Main 10",
   "width": 3840, "height": 2160, "pix_fmt": "yuv420p10le", "color_transfer": "smpte2084",
   "r_frame_rate": "24000/1001", "avg_frame_rate": "24000/1001", "time_base": "1/1000", "start_pts": 0,
   "disposition": {"default": 1, "forced": 0}, "tags": {"language": "und"},
   "side_data_list": [{"side_data_type": "DOVI configuration record", "dv_version_major": 1,
    "dv_profile": 8, "dv_level": 6, "rpu_present_flag": 1, "el_present_flag": 0, "bl_present_flag": 1,
    "dv_bl_signal_compatibility_id": 1}]},
  {"index": 1, "codec_type": "audio", "codec_name": "truehd", "channels": 8, "sample_rate": "48000",
   "time_base": "1/1000", "start_pts": 0, "disposition": {"default": 1}, "tags": {"language": "eng", "title": "Main"}},
  {"index": 2, "codec_type": "subtitle", "codec_name": "hdmv_pgs_subtitle", "time_base": "1/1000",
   "disposition": {"default": 0, "forced": 1}, "tags": {"language": "eng"}}
 ],
 "chapters": [{"id": 1, "time_base": "1/1000000000", "start": 0, "end": 600000000000, "tags": {"title": "Chapter 01"}}],
 "format": {"format_name": "matroska,webm", "duration": "6.006000", "nb_streams": 3}
}`

func fakeFFprobe(args []string) int {
	mode := os.Getenv(envMode)
	if slices.Equal(args, ffprobeVersionArgs()) {
		fmt.Println("ffprobe version 8.0-fake Copyright (c) the fake authors")
		return 0
	}
	in := strings.TrimPrefix(args[len(args)-1], "file:")
	if _, err := os.Stat(in); err != nil || !filepath.IsAbs(in) {
		fmt.Fprintf(os.Stderr, "%s: No such file or directory\n", in)
		return 1
	}
	if mode == "probe_fail" {
		fmt.Fprintln(os.Stderr, "Invalid data found when processing input")
		return 1
	}
	switch {
	case slices.Equal(args, ffprobeFileArgs(in)):
		if mode == "probe_garbage" {
			fmt.Print("{not json")
			return 0
		}
		if j := os.Getenv(envProbe); j != "" {
			fmt.Print(j)
			return 0
		}
		fmt.Print(fakeProbeJSON)
		return 0
	case slices.Equal(args, ffprobeAllPacketsArgs(in)):
		notePid(FFprobe)
		if mode == "packets_garbage" {
			fmt.Println("x,0,0,42,K__")
			return 0
		}
		fmt.Println("0,0,N/A,42,K__")
		fmt.Println("1,0,0,1024,K__")
		fmt.Println("0,125,42,42,__")
		fmt.Println("1,1024,1024,1024,K__")
		return 0
	case len(args) == 9 && slices.Equal(args, ffprobePacketsArgs(in, 0)):
		notePid(FFprobe)
		switch mode {
		case "packets_garbage":
			fmt.Println("0,0,42,K__")
			fmt.Println("this is not a packet")
			return 0
		case "packets_many":
			for i := range 200000 {
				fmt.Printf("%d,%d,42,__\n", i*42, i*42)
			}
			return 0
		}
		fmt.Println("0,N/A,42,K__")
		fmt.Println("125,42,42,__")
		fmt.Println("N/A,84,42,__")
		return 0
	}
	fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
	return 64
}

func fakeMKVMerge(args []string) int {
	mode := os.Getenv(envMode)
	if slices.Equal(args, mkvmergeVersionArgs()) {
		switch mode {
		case "mkvmerge_old":
			fmt.Println("mkvmerge v74.0.0 ('You Oughta Know') 64-bit")
		case "mkvmerge_garbled":
			fmt.Println("MKVToolNix something")
		default:
			fmt.Println("mkvmerge v103.0 ('Fake Release') 64-bit")
		}
		return 0
	}
	if n := len(args); n == 8 && slices.Equal(args, mkvmergeIdentifyArgs(args[n-1])) {
		return fakeIdentify(args[n-1], mode)
	}
	if want := os.Getenv(envArgs); want == "" || !slices.Equal(args, strings.Split(want, "\x1f")) {
		fmt.Printf("Error: unexpected arguments %q\n", args)
		return 2
	}
	notePid(MKVMerge)
	out, video := args[7], args[len(args)-3]
	data, err := os.ReadFile(video)
	if err != nil {
		fmt.Println("Error:", err)
		return 2
	}
	switch mode {
	case "mux_fail":
		_ = os.WriteFile(out, []byte("HALF"), 0o600)
		fmt.Println("Error: The timestamp file contains fewer entries than frames.")
		return 2
	case "mux_warn":
		fmt.Println("Warning: 'video.hevc' track 0: the track contains less frames than the timestamp file")
	case "hang":
		time.Sleep(time.Minute)
		return 0
	}
	// Writes the claimed file in place, as O_TRUNC on the existing inode.
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		fmt.Println("Error:", err)
		return 2
	}
	defer f.Close()
	fmt.Fprintf(f, "MKV:%s", data)
	if mode == "mux_warn" {
		return 1
	}
	return 0
}

// fakeRemux accepts exactly ffmpegRemuxArgs for one of the two muxers and
// writes "REMUX:<format>:" + the input into the existing output, truncating it
// in place as ffmpeg -y does. Modes: remux_fail (half a file, exit 1),
// no_output (exit 0, nothing written), hang.
func fakeRemux(args []string, mode string) int {
	if len(args) < 18 {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	in := strings.TrimPrefix(args[4], "file:")
	out := strings.TrimPrefix(args[len(args)-1], "file:")
	muxer := ffmpegMatroskaMuxer()
	if args[16] == "mp4" {
		muxer = ffmpegMP4Muxer()
	}
	if !slices.Equal(args, ffmpegRemuxArgs(in, out, muxer)) || !filepath.IsAbs(in) || !filepath.IsAbs(out) {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	notePid(FFmpeg)
	data, err := os.ReadFile(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	switch mode {
	case "remux_fail":
		_ = os.WriteFile(out, []byte("HALF"), 0o600)
		fmt.Fprintln(os.Stderr, "Could not write header for output file #0 (incorrect codec parameters ?)")
		return 1
	case "no_output":
		return 0
	case "hang":
		time.Sleep(time.Minute)
		return 0
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer f.Close()
	fmt.Fprintf(f, "REMUX:%s:%s", args[16], data)
	fmt.Fprintln(os.Stderr, "[matroska @ 0x0] a harmless warning")
	return 0
}

// fakeAddAudio accepts exactly the argument list the test put in envArgs and
// writes "ADDAUDIO:" + the input into the existing output, in place. Modes:
// addaudio_fail (half a file, exit 1), no_output, hang.
func fakeAddAudio(args []string, mode string) int {
	if want := os.Getenv(envArgs); want == "" || !slices.Equal(args, strings.Split(want, "\x1f")) {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	in := strings.TrimPrefix(args[4], "file:")
	out := strings.TrimPrefix(args[len(args)-1], "file:")
	notePid(FFmpeg)
	data, err := os.ReadFile(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	switch mode {
	case "addaudio_fail":
		_ = os.WriteFile(out, []byte("HALF"), 0o600)
		fmt.Fprintln(os.Stderr, "Error while opening encoder - maybe incorrect parameters such as bit_rate, rate, width or height")
		return 1
	case "no_output":
		return 0
	case "hang":
		time.Sleep(time.Minute)
		return 0
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer f.Close()
	fmt.Fprintf(f, "ADDAUDIO:%s", data)
	fmt.Fprintln(os.Stderr, "[eac3 @ 0x0] a harmless warning")
	return 0
}

// fakeExtractSRT accepts exactly ffmpegExtractSRTArgs and writes one cue that
// names the source's bytes. Modes: srt_fail (half a file, then the failure),
// no_output, hang.
func fakeExtractSRT(args []string, mode string) int {
	if len(args) != 12 {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	in := strings.TrimPrefix(args[4], "file:")
	out := strings.TrimPrefix(args[11], "file:")
	stream, err := strconv.Atoi(strings.TrimPrefix(args[6], "0:"))
	if err != nil || !slices.Equal(args, ffmpegExtractSRTArgs(in, stream, out)) || !filepath.IsAbs(in) || !filepath.IsAbs(out) {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	notePid(FFmpeg)
	data, err := os.ReadFile(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	switch mode {
	case "srt_fail":
		_ = os.WriteFile(out, []byte("1\n"), 0o600)
		fmt.Fprintln(os.Stderr, "Subtitle encoding failed")
		return 1
	case "no_output":
		return 0
	case "hang":
		time.Sleep(time.Minute)
		return 0
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer f.Close()
	fmt.Fprintf(f, "1\n00:00:00,000 --> 00:00:01,000\nSRT:%d:%s\n", stream, data)
	fmt.Fprintln(os.Stderr, "[srt @ 0x0] a harmless warning")
	return 0
}

// fakeDecodeAudio accepts exactly ffmpegDecodeAudioArgs and writes the window
// asked for as float32 samples of 0.25 (the stream index tenths added, so a
// test sees which stream was read). Modes: ffmpeg_fail, decode_flood (far
// more than the window), decode_ragged (half a sample).
func fakeDecodeAudio(args []string, mode string) int {
	// rest is the argument list without the optional demuxer seek.
	seek, rest := "", args
	if len(args) == 25 && args[3] == "-ss" {
		seek, rest = args[4], slices.Concat(args[:3], args[5:])
	}
	if len(rest) != 23 {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	in := strings.TrimPrefix(rest[4], "file:")
	stream, err := strconv.Atoi(strings.TrimPrefix(rest[10], "0:"))
	layout := AudioLayout(rest[15])
	if err != nil || !slices.Equal(args, ffmpegDecodeAudioArgs(in, stream, seek, rest[6], rest[8], layout)) || layout.Channels() == 0 {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	dur, err := strconv.ParseFloat(rest[8], 64)
	if err != nil {
		return 64
	}
	switch mode {
	case "ffmpeg_fail":
		fmt.Fprintln(os.Stderr, "Stream map '0:9' matches no streams.")
		return 1
	case "decode_ragged":
		os.Stdout.Write([]byte{0, 0, 0x80, 0x3e, 0, 0})
		return 0
	case "decode_flood":
		dur *= 100
	}
	w := bufio.NewWriter(os.Stdout)
	v := math.Float32bits(0.25 + float32(stream)/10)
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], v)
	for range int(dur*DecodeRate) * layout.Channels() {
		if _, err := w.Write(b[:]); err != nil {
			return 1
		}
	}
	if err := w.Flush(); err != nil {
		return 1
	}
	return 0
}

// isAnnexBArgs reports whether args are exactly ffmpegAnnexBArgs for the
// stream and codec they name. The fake then behaves as the first-video-stream
// extraction does: the file is the stream.
func isAnnexBArgs(args []string, in string) bool {
	if len(args) != 14 {
		return false
	}
	stream, err := strconv.Atoi(strings.TrimPrefix(args[6], "0:"))
	if err != nil {
		return false
	}
	want, err := ffmpegAnnexBArgs(in, stream, args[12])
	return err == nil && slices.Equal(args, want)
}

// fakePackets accepts exactly ffmpegStreamPacketsArgs and prints framehash
// output in which every line of the input file is one packet of every mapped
// stream: its size and SHA-256 are those of the line's bytes. With
// aac_adtstoasc on an output stream a leading "ADTS:" is stripped from each
// of that stream's lines first, as the filter strips the ADTS header.
// Modes: ffmpeg_fail, hang, framehash_garbage (a malformed packet line),
// side_data (every packet carries one side data entry).
func fakePackets(args []string, mode string) int {
	if len(args) < 8 {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	in := strings.TrimPrefix(args[5], "file:")
	var streams []PacketStream
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-map" {
			n, err := strconv.Atoi(strings.TrimPrefix(args[i+1], "0:"))
			if err != nil {
				fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
				return 64
			}
			streams = append(streams, PacketStream{Index: n})
		}
	}
	for i := 0; i+1 < len(args); i++ {
		if out, ok := strings.CutPrefix(args[i], "-bsf:"); ok {
			n, err := strconv.Atoi(out)
			if err != nil || n >= len(streams) {
				fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
				return 64
			}
			streams[n].BSF = args[i+1]
		}
	}
	want, werr := ffmpegStreamPacketsArgs(in, streams)
	if werr != nil || !slices.Equal(args, want) || !filepath.IsAbs(in) {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	notePid(FFmpeg)
	data, err := os.ReadFile(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	switch mode {
	case "ffmpeg_fail":
		fmt.Fprintln(os.Stderr, "Stream map '0:9' matches no streams.")
		return 1
	case "hang":
		time.Sleep(time.Minute)
		return 0
	}
	fmt.Print("#format: frame checksums\n#version: 2\n#hash: SHA256\n")
	for o := range streams {
		fmt.Printf("#extradata %d, %31d, %x\n", o, 2, sha256.Sum256([]byte{0x12, 0x10}))
	}
	for o := range streams {
		fmt.Printf("#tb %d: 1/48000\n#media_type %d: audio\n#codec_id %d: aac\n", o, o, o)
	}
	fmt.Print("#stream#, dts, pts, duration, size, hash\n")
	if mode == "framehash_garbage" {
		fmt.Println("0,          0,          0,     1024,      371, not-a-hash")
		return 0
	}
	for i, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		for o, st := range streams {
			l := line
			if st.BSF == BSFADTSToASC {
				l = strings.TrimPrefix(l, "ADTS:")
			}
			fmt.Printf("%d, %10d, %10d, %8d, %8d, %x", o, i*1024, i*1024, 1024, len(l), sha256.Sum256([]byte(l)))
			if mode == "side_data" {
				fmt.Printf(", S=1, %8d, %x", 10, sha256.Sum256([]byte("skip")))
			}
			fmt.Println()
		}
	}
	return 0
}

// fakeFrameHash "decodes" the picture at a position: its hash is the SHA-256
// of the file's content and the position, so equal files give equal hashes.
func fakeFrameHash(args []string, mode string) int {
	if len(args) < 12 {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	in := strings.TrimPrefix(args[8], "file:")
	at := args[4]
	if args[3] == "-copyts" { // PrerollFrameHash: the picture at the second -ss
		in = strings.TrimPrefix(args[9], "file:")
		at = args[11]
		if !slices.Equal(args, ffmpegPrerollFrameHashArgs(in, args[5], args[11])) {
			fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
			return 64
		}
	} else if !slices.Equal(args, ffmpegFrameHashArgs(in, args[4])) {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	data, err := os.ReadFile(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Print("#format: frame checksums\n#version: 2\n#hash: SHA256\n#tb 0: 1/1000\n#media_type 0: video\n#stream#, dts, pts, duration, size, hash\n")
	h := sha256.Sum256(append(data, at...))
	switch mode {
	case "framehash_none":
		return 0
	case "framehash_two":
		fmt.Printf("0, 0, 0, 42, 24883200, %x\n", h)
	case "framehash_garbage":
		fmt.Println("0, 0, 0, 42, 24883200, not-a-hash")
		return 0
	}
	fmt.Printf("0, 1000, 1000, 42, 24883200, %x\n", h)
	return 0
}

// The fakes keep a file's video default duration in a "<file>.dd" side file:
// mkvpropedit writes it, identification reads it. Without one, a file the
// fake mkvmerge wrote reports the 42 ms the real one derives from
// millisecond timestamps, any other file 41.708 ms.
func fakeIdentify(path, mode string) int {
	if mode == "identify_garbled" {
		fmt.Println("{not json")
		return 0
	}
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Println("Error:", err)
		return 2
	}
	dd := "41708333"
	if strings.HasPrefix(string(data), "MKV:") {
		dd = "42000000"
	}
	if b, err := os.ReadFile(path + ".dd"); err == nil {
		dd = string(b)
	}
	if mode == "identify_colour" {
		fmt.Printf(`{"tracks":[{"id":0,"type":"video","properties":{"default_duration":%s,%s}}]}`+"\n", dd, headerColourJSON)
		return 0
	}
	fmt.Printf(`{"attachments":[{"file_name":"cover.jpg"}],"tracks":[{"id":0,"type":"video","properties":{"default_duration":%s}},{"id":1,"type":"audio","properties":{}}]}`+"\n", dd)
	return 0
}

func fakeMKVPropEdit(args []string) int {
	if slices.Equal(args, mkvpropeditVersionArgs()) {
		fmt.Println("mkvpropedit v103.0 ('Fake Release') 64-bit")
		return 0
	}
	if len(args) < 7 {
		fmt.Printf("Error: unexpected arguments %q\n", args)
		return 2
	}
	path := args[6]
	var ns int64
	if v, ok := strings.CutPrefix(args[len(args)-1], "default-duration="); ok {
		ns, _ = strconv.ParseInt(v, 10, 64)
	}
	if !slices.Equal(args, mkvpropeditDefaultDurationArgs(path, ns)) {
		fmt.Printf("Error: unexpected arguments %q\n", args)
		return 2
	}
	if os.Getenv(envMode) == "propedit_fail" {
		fmt.Fprintln(os.Stderr, "Error: The file is not a Matroska file or it could not be found.")
		return 2
	}
	if err := os.WriteFile(path+".dd", []byte(strconv.FormatInt(ns, 10)), 0o600); err != nil {
		fmt.Println("Error:", err)
		return 2
	}
	return 0
}
