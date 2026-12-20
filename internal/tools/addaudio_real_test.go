package tools

// Real-file tests of the added-track primitives: tiny samples built with
// ffmpeg's own generators (the experimental DTS and TrueHD encoders with
// -strict -2), then AddAudio, DecodeAudio and HasEncoder on them. They skip
// when ffmpeg or ffprobe is not on PATH (or not where PLAYDOCARR_FFMPEG /
// PLAYDOCARR_FFPROBE point), and a case skips when its encoder is missing.
//
// Passing run recorded with ffmpeg 9.1 (Homebrew, macOS arm64) on 2026-12-10.

import (
	"bytes"
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func realSet(t *testing.T) *Set {
	t.Helper()
	s := Locate(os.Getenv)
	if s.FFmpegPath == "" || s.FFprobePath == "" {
		t.Skip("ffmpeg and ffprobe are needed for the real-file tests")
	}
	return s
}

// needEncoders skips the test when this ffmpeg build lacks an encoder. It
// reads the listing itself, so HasEncoder is not tested by its own skip.
func needEncoders(t *testing.T, s *Set, names ...string) {
	t.Helper()
	for _, n := range names {
		out, err := exec.Command(encoderOwner(s.FFmpegPath, n), "-hide_banner", "-encoders").Output()
		if err != nil {
			t.Fatalf("ffmpeg -encoders: %v", err)
		}
		if !bytes.Contains(out, []byte(" "+n+" ")) {
			t.Skipf("this ffmpeg has no %s encoder", n)
		}
	}
}

// ffGen runs a test-only ffmpeg command that builds a sample.
func ffGen(t *testing.T, s *Set, args ...string) {
	t.Helper()
	full := append([]string{"-nostdin", "-hide_banner", "-loglevel", "error", "-y"}, args...)
	cmd := exec.Command(sampleFFmpeg(s.FFmpegPath), full...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffmpeg %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
}

// tones is an aevalsrc input: one sine per channel at its own frequency. In
// 5.1 and 7.1 the fourth channel is the LFE, which encoders low-pass: it
// gets 60 Hz.
func tones(layout string, channels, rate int, secs float64) []string {
	exprs := make([]string, channels)
	for i := range exprs {
		f := 220 + 110*i
		if i == 3 && channels >= 6 {
			f = 60
		}
		exprs[i] = "0.3*sin(2*PI*" + itoa(f) + "*t)"
	}
	return []string{"-f", "lavfi", "-i", "aevalsrc=exprs=" + strings.Join(exprs, "|") +
		":channel_layout=" + layout + ":sample_rate=" + itoa(rate) + ":duration=" + ftoa(secs)}
}

func itoa(i int) string     { return strconv.Itoa(i) }
func ftoa(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// claim makes the empty output a job would claim next to in.
func claim(t *testing.T, in, name string) string {
	t.Helper()
	out := filepath.Join(filepath.Dir(in), name)
	if err := os.WriteFile(out, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return out
}

func realCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// sampleDTSFilm: H.264 + DTS 5.1(side) 48 kHz (default, English, titled) + an
// SRT subtitle + a font attachment + two chapters, in Matroska. Streams: 0
// video, 1 DTS, 2 subtitle, 3 attachment.
func sampleDTSFilm(t *testing.T, s *Set, dir string) string {
	needEncoders(t, s, "libx264", "dca", "srt")
	meta := filepath.Join(dir, "chapters.txt")
	srt := filepath.Join(dir, "sample.srt")
	font := filepath.Join(dir, "sample.ttf")
	for p, b := range map[string][]byte{
		meta: []byte(";FFMETADATA1\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=1500\ntitle=One\n" +
			"[CHAPTER]\nTIMEBASE=1/1000\nSTART=1500\nEND=3000\ntitle=Two\n"),
		srt:  []byte("1\n00:00:00,500 --> 00:00:01,200\nFirst line\n\n2\n00:00:01,300 --> 00:00:01,900\nSecond line\n"),
		font: bytes.Repeat([]byte("not really a font\n"), 64),
	} {
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(dir, "h264-dts-srt-att.mkv")
	args := []string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=3"}
	args = append(args, tones("5.1(side)", 6, 48000, 3)...)
	args = append(args,
		"-f", "ffmetadata", "-i", meta, "-i", srt,
		"-map", "0:v", "-map", "1:a", "-map", "3:s", "-map_chapters", "2",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p",
		"-c:a", "dca", "-strict", "-2",
		"-c:s", "srt",
		"-attach", font, "-metadata:s:t", "mimetype=application/x-truetype-font",
		"-metadata:s:a:0", "language=eng", "-metadata:s:a:0", "title=DTS 5.1",
		"-disposition:a:0", "default",
		"-f", "matroska", p)
	ffGen(t, s, args...)
	return p
}

// sampleAudioOnly: one PCM track in Matroska, for the codec-agnostic cases.
func sampleAudioOnly(t *testing.T, s *Set, dir, name, layout string, channels, rate int, secs float64) string {
	p := filepath.Join(dir, name)
	args := append(tones(layout, channels, rate, secs), "-c:a", "pcm_s24le", "-f", "matroska", p)
	ffGen(t, s, args...)
	return p
}

func TestRealAddAudioBesideDTS(t *testing.T) {
	s := realSet(t)
	needEncoders(t, s, "eac3")
	ctx := realCtx(t)
	in := sampleDTSFilm(t, s, t.TempDir())
	orig, err := s.ProbeFile(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(orig.Streams) != 4 || orig.Streams[1].CodecName != "dts" || orig.Streams[3].CodecType != "attachment" {
		t.Fatalf("sample is not what the test built: %+v", orig.Streams)
	}
	out := claim(t, in, ".copy.mkv.dpd-partial")
	_, err = s.AddAudio(ctx, AddAudioSpec{In: in, Out: out, Streams: []int{0, 1, 2, 3}, Source: 1, After: 3,
		Layout: Layout51Side, Rate: Rate48k, Bitrate: Bitrate640, Language: "eng", Title: "E-AC-3 5.1(side) (from DTS)", ClearDefault: 1})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.ProbeFile(ctx, out)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, st := range p.Streams {
		kinds = append(kinds, st.CodecType+":"+st.CodecName)
	}
	if got := strings.Join(kinds, " "); got != "video:h264 audio:dts subtitle:subrip audio:eac3 attachment:ttf" &&
		got != "video:h264 audio:dts subtitle:subrip audio:eac3 attachment:" {
		t.Fatalf("copy streams: %s", got)
	}
	dts, added := p.Streams[1], p.Streams[3]
	if dts.Disposition["default"] != 0 || dts.Tags["title"] != "DTS 5.1" || dts.Tags["language"] != "eng" {
		t.Errorf("the source copy: default %d, tags %v", dts.Disposition["default"], dts.Tags)
	}
	if added.Channels != 6 || added.ChannelLayout != "5.1(side)" || added.SampleRate != "48000" {
		t.Errorf("added track: %d channels, layout %q, rate %s", added.Channels, added.ChannelLayout, added.SampleRate)
	}
	if added.Disposition["default"] != 1 || added.Tags["language"] != "eng" || added.Tags["title"] != "E-AC-3 5.1(side) (from DTS)" {
		t.Errorf("added track: default %d, tags %v", added.Disposition["default"], added.Tags)
	}
	if len(p.Chapters) != 2 || p.Chapters[1].Tags["title"] != "Two" {
		t.Errorf("chapters: %+v", p.Chapters)
	}
	if p.Streams[4].Tags["filename"] != "sample.ttf" {
		t.Errorf("attachment: %v", p.Streams[4].Tags)
	}

	// The first-packet offset of the new track against the source's, in
	// milliseconds (Matroska's time base). Observed on ffmpeg 9.1: the DTS
	// track starts at 0 and the E-AC-3 track at -5 ms, the encoder's
	// 256-sample priming (5.33 ms at 48 kHz) stored as a negative timestamp.
	first := func(stream int) int64 {
		var pts int64
		seen := false
		err := s.Packets(ctx, out, stream, func(pk Packet) error {
			if !seen && pk.HasPTS {
				pts, seen = pk.PTS, true
			}
			return nil
		})
		if err != nil || !seen {
			t.Fatalf("packets of stream %d: %v", stream, err)
		}
		return pts
	}
	src, add := first(1), first(3)
	t.Logf("first packet: source %d ms, added track %d ms (time bases %s, %s)", src, add, dts.TimeBase, added.TimeBase)
	if d := add - src; d < -32 || d > 32 { // one E-AC-3 frame: 1536 samples, 32 ms at 48 kHz
		t.Errorf("the added track starts %d ms from the source", d)
	}

	// The new track sounds like its source: same level per channel.
	a, err := s.DecodeAudio(ctx, out, 1, time.Second, time.Second, Layout51Side)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.DecodeAudio(ctx, out, 3, time.Second, time.Second, Layout51Side)
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != len(b) || len(a) != 48000*6 {
		t.Fatalf("decoded %d and %d samples, want %d", len(a), len(b), 48000*6)
	}
	for ch := range 6 {
		ra, rb := rmsChannel(a, 6, ch), rmsChannel(b, 6, ch)
		if db := 20 * math.Log10(rb/ra); ra < 0.1 || math.Abs(db) > 1 {
			t.Errorf("channel %d: source RMS %.3f, added %.3f (%.2f dB)", ch, ra, rb, db)
		}
	}
	if b, _ := os.ReadFile(in); len(b) == 0 {
		t.Fatal("the source is gone")
	}
}

func TestRealAddAudioDownmixesAndResamples(t *testing.T) {
	s := realSet(t)
	needEncoders(t, s, "eac3", "pcm_s24le")
	ctx := realCtx(t)
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		layout   string
		channels int
		rate     int
		to       AudioLayout
		wantRate string
	}{
		"7.1 to 5.1(side)": {"7.1", 8, 48000, Layout51Side, "48000"},
		"96 kHz to 48 kHz": {"stereo", 2, 96000, LayoutStereo, "48000"},
	} {
		t.Run(name, func(t *testing.T) {
			in := sampleAudioOnly(t, s, dir, strings.ReplaceAll(name, " ", "_")+".mkv", tc.layout, tc.channels, tc.rate, 2)
			out := claim(t, in, "."+filepath.Base(in)+".dpd-partial")
			br := Bitrate640
			if tc.to == LayoutStereo {
				br = Bitrate256
			}
			if _, err := s.AddAudio(ctx, AddAudioSpec{In: in, Out: out, Streams: []int{0}, Source: 0, After: 1,
				Layout: tc.to, Rate: Rate48k, Bitrate: br, ClearDefault: -1}); err != nil {
				t.Fatal(err)
			}
			p, err := s.ProbeFile(ctx, out)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Streams) != 2 || p.Streams[0].CodecName != "pcm_s24le" || p.Streams[0].Channels != tc.channels {
				t.Fatalf("copy streams: %+v", p.Streams)
			}
			if a := p.Streams[1]; a.CodecName != "eac3" || a.ChannelLayout != string(tc.to) || a.Channels != tc.to.Channels() || a.SampleRate != tc.wantRate {
				t.Fatalf("added track: %s %q %d ch %s Hz", a.CodecName, a.ChannelLayout, a.Channels, a.SampleRate)
			}
		})
	}
}

func TestRealDecodeAudio(t *testing.T) {
	s := realSet(t)
	needEncoders(t, s, "pcm_s24le")
	ctx := realCtx(t)
	dir := t.TempDir()
	sine := sampleAudioOnly(t, s, dir, "sine.mkv", "stereo", 2, 48000, 3)
	got, err := s.DecodeAudio(ctx, sine, 0, time.Second, 500*time.Millisecond, LayoutStereo)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 24000*2 {
		t.Fatalf("%d samples, want %d", len(got), 24000*2)
	}
	if r := rmsChannel(got, 2, 0); r < 0.15 || r > 0.25 { // a 0.3 sine: RMS 0.212
		t.Fatalf("RMS %.3f", r)
	}
	// Downmixed to mono and near the end: a short window, not an error.
	got, err = s.DecodeAudio(ctx, sine, 0, 2500*time.Millisecond, time.Second, LayoutMono)
	if err != nil {
		t.Fatal(err)
	}
	// Matroska keeps timestamps to the millisecond, so the cut by timestamp
	// may start up to 1 ms (48 samples) late; 8 samples were seen with
	// ffmpeg 9.1 (2026-12-10). Never more than the file holds.
	if len(got) > 24000 || len(got) < 24000-48 {
		t.Fatalf("near the end: %d samples, want 24000 less at most 48", len(got))
	}

	silent := filepath.Join(dir, "silent.mkv")
	ffGen(t, s, "-f", "lavfi", "-i", "anullsrc=channel_layout=stereo:sample_rate=48000", "-t", "2", "-c:a", "pcm_s24le", "-f", "matroska", silent)
	got, err = s.DecodeAudio(ctx, silent, 0, 0, time.Second, LayoutStereo)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 48000*2 || rmsChannel(got, 2, 0) != 0 || rmsChannel(got, 2, 1) != 0 {
		t.Fatalf("silence: %d samples, RMS %v", len(got), rmsChannel(got, 2, 0))
	}
	if _, err := s.DecodeAudio(ctx, silent, 3, 0, time.Second, LayoutStereo); err == nil {
		t.Fatal("a stream the file does not have was decoded")
	}
}

func TestRealHasEncoder(t *testing.T) {
	s := realSet(t)
	needEncoders(t, s, "eac3")
	ctx := realCtx(t)
	if ok, err := s.HasEncoder(ctx, "eac3"); err != nil || !ok {
		t.Fatalf("eac3: %v %v", ok, err)
	}
	if ok, err := s.HasEncoder(ctx, "no_such_encoder_dpd"); err != nil || ok {
		t.Fatalf("made-up name: %v %v", ok, err)
	}
}

func rmsChannel(x []float32, channels, ch int) float64 {
	var sum float64
	n := 0
	for i := ch; i < len(x); i += channels {
		sum += float64(x[i]) * float64(x[i])
		n++
	}
	if n == 0 {
		return 0
	}
	return math.Sqrt(sum / float64(n))
}

// sampleFFmpeg is the ffmpeg that builds test samples: PLAYDOCARR_TEST_FIXTURE_FFMPEG when it is set, else the ffmpeg
// under test. The image's own ffmpeg has no x264, x265 or AV1 encoder (docs/decisions/2026-12-15-own-ffmpeg-build.md);
// those only make inputs, so a test run in the image builds its samples with another ffmpeg.
func sampleFFmpeg(ffmpeg string) string {
	if p := os.Getenv("PLAYDOCARR_TEST_FIXTURE_FFMPEG"); p != "" {
		return p
	}
	return ffmpeg
}

// encoderOwner is the ffmpeg that must have an encoder: the sample builder for the encoders that only make
// inputs, the ffmpeg under test for the rest.
func encoderOwner(ffmpeg, name string) string {
	if name == "libx264" || name == "libx265" || name == "libsvtav1" {
		return sampleFFmpeg(ffmpeg)
	}
	return ffmpeg
}
