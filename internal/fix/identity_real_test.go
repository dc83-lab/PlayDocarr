package fix

// Real-file tests of the stream-copy identity proof: tiny samples built with
// ffmpeg's own generators, remuxed by tools.Remux, then proved (or refused)
// by StreamIdentity. They skip when ffmpeg or ffprobe is not on PATH (or not
// where PLAYDOCARR_FFMPEG / PLAYDOCARR_FFPROBE point), and a case skips when its encoder is
// missing.
//
// Passing run recorded with ffmpeg version 9.1 (libavformat 63.16.100,
// Homebrew, macOS arm64). That run is what showed the remux rules in
// internal/verify/remux_test.go: the MPEG-TS demuxer's PES stream_id side
// data, the MP4 muxer's implied default track, and the shift to a zero start.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// realTools returns the tool set found on this machine, or skips the test.
func realTools(t *testing.T) *tools.Set {
	t.Helper()
	s := tools.Locate(os.Getenv)
	if s.FFmpegPath == "" || s.FFprobePath == "" {
		t.Skip("ffmpeg and ffprobe are needed for the real-file tests")
	}
	if testing.Verbose() {
		for _, st := range s.Available(context.Background()) {
			if st.Name == tools.FFmpeg {
				t.Logf("using %s", st.Version)
			}
		}
	}
	return s
}

// requireEncoders skips the test when this ffmpeg build lacks an encoder.
func requireEncoders(t *testing.T, s *tools.Set, names ...string) {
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

// ffmpegRun runs a test-only ffmpeg command that builds or damages a sample.
func ffmpegRun(t *testing.T, s *tools.Set, args ...string) {
	t.Helper()
	full := append([]string{"-nostdin", "-hide_banner", "-loglevel", "error", "-y"}, args...)
	cmd := exec.Command(sampleFFmpeg(s.FFmpegPath), full...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("ffmpeg %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
}

// Generator inputs: two seconds of picture and tone, small and fast.
var (
	genVideo = []string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=2"}
	genAudio = []string{"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=2"}
)

func concat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// sampleH264AACTS: H.264 + AAC in MPEG-TS (ADTS-framed AAC, Annex B video
// with in-band parameter sets).
func sampleH264AACTS(t *testing.T, s *tools.Set, dir string) string {
	requireEncoders(t, s, "libx264", "aac")
	p := filepath.Join(dir, "h264-aac.ts")
	ffmpegRun(t, s, concat(genVideo, genAudio, []string{
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-b:a", "64k",
		"-f", "mpegts", p,
	})...)
	return p
}

// sampleHEVCAC3TS: HEVC + AC-3 in MPEG-TS.
func sampleHEVCAC3TS(t *testing.T, s *tools.Set, dir string) string {
	requireEncoders(t, s, "libx265", "ac3")
	p := filepath.Join(dir, "hevc-ac3.ts")
	ffmpegRun(t, s, concat(genVideo, genAudio, []string{
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "keyint=25:log-level=error", "-pix_fmt", "yuv420p",
		"-c:a", "ac3", "-b:a", "128k",
		"-f", "mpegts", p,
	})...)
	return p
}

// sampleMKV: H.264 + AAC + an SRT subtitle + one attachment in Matroska.
func sampleMKV(t *testing.T, s *tools.Set, dir string) string {
	requireEncoders(t, s, "libx264", "aac", "srt")
	srt := filepath.Join(dir, "sample.srt")
	if err := os.WriteFile(srt, []byte("1\n00:00:00,500 --> 00:00:01,200\nFirst line\n\n2\n00:00:01,300 --> 00:00:01,900\nSecond line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	font := filepath.Join(dir, "sample.ttf")
	if err := os.WriteFile(font, bytes.Repeat([]byte("not really a font\n"), 64), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "h264-aac-srt-att.mkv")
	ffmpegRun(t, s, concat(genVideo, genAudio, []string{
		"-i", srt,
		"-map", "0:v", "-map", "1:a", "-map", "2:s",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-b:a", "64k",
		"-c:s", "srt",
		"-attach", font, "-metadata:s:t", "mimetype=application/x-truetype-font",
		"-f", "matroska", p,
	})...)
	return p
}

// sampleMKVChapters: H.264 in Matroska with two chapters. In MP4 ffmpeg
// writes the chapters as one more (text) track. No audio: an encoder delay
// stored by Matroska may not survive the move to MP4 unchanged (see
// TestRealStreamIdentityAudioDelayFromMatroskaToMP4).
func sampleMKVChapters(t *testing.T, s *tools.Set, dir string) string {
	requireEncoders(t, s, "libx264")
	meta := filepath.Join(dir, "chapters.txt")
	if err := os.WriteFile(meta, []byte(";FFMETADATA1\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=1000\ntitle=One\n"+
		"[CHAPTER]\nTIMEBASE=1/1000\nSTART=1000\nEND=2000\ntitle=Two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "h264-chapters.mkv")
	ffmpegRun(t, s, concat(genVideo, []string{
		"-f", "ffmetadata", "-i", meta,
		"-map", "0:v", "-map_chapters", "1",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p",
		"-f", "matroska", p,
	})...)
	return p
}

// remuxTo claims an empty out file next to in and remuxes into it.
func remuxTo(t *testing.T, s *tools.Set, in, name string, c tools.Container) (string, error) {
	t.Helper()
	out := filepath.Join(filepath.Dir(in), name)
	if err := os.WriteFile(out, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := s.Remux(realCtx(t), tools.RemuxSpec{In: in, Out: out, Container: c})
	return out, err
}

func realCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func identityReport(t *testing.T, s *tools.Set, orig, conv string) verify.Report {
	t.Helper()
	r, err := StreamIdentity(realCtx(t), s, orig, conv)
	if err != nil {
		t.Fatalf("StreamIdentity(%s, %s): %v", filepath.Base(orig), filepath.Base(conv), err)
	}
	return r
}

func mustProve(t *testing.T, s *tools.Set, orig, conv string) {
	t.Helper()
	r := identityReport(t, s, orig, conv)
	if !r.OK() {
		t.Fatalf("%s → %s not proved identical: %+v", filepath.Base(orig), filepath.Base(conv), r.Failed())
	}
	streams := 0
	for _, c := range r.Checks {
		if c.Name == verify.CheckStreamIdentity {
			streams++
		}
	}
	if streams == 0 {
		t.Fatalf("no per-stream check ran: %+v", r.Checks)
	}
}

// mustRefuse wants the report to fail, with a failed check of the named kind
// whose detail contains want.
func mustRefuse(t *testing.T, s *tools.Set, orig, conv, check, want string) {
	t.Helper()
	r := identityReport(t, s, orig, conv)
	if r.OK() {
		t.Fatalf("%s → %s passed; want refused: %+v", filepath.Base(orig), filepath.Base(conv), r.Checks)
	}
	for _, c := range r.Failed() {
		if c.Name == check && strings.Contains(c.Detail, want) {
			return
		}
	}
	t.Fatalf("%s → %s: no failed %s check mentioning %q: %+v", filepath.Base(orig), filepath.Base(conv), check, want, r.Failed())
}

func TestRealStreamIdentityRemux(t *testing.T) {
	s := realTools(t)
	cases := []struct {
		name   string
		sample func(*testing.T, *tools.Set, string) string
		mp4    bool // MP4 can carry every stream by copy
	}{
		{"h264 aac mpegts", sampleH264AACTS, true},
		{"hevc ac3 mpegts", sampleHEVCAC3TS, true},
		{"h264 aac srt attachment matroska", sampleMKV, false},
		{"h264 chapters matroska", sampleMKVChapters, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			orig := tc.sample(t, s, dir)

			mkv, err := remuxTo(t, s, orig, "copy.mkv", tools.ContainerMatroska)
			if err != nil {
				t.Fatalf("remux to Matroska: %v", err)
			}
			mustProve(t, s, orig, mkv)

			mp4, err := remuxTo(t, s, orig, "copy.mp4", tools.ContainerMP4)
			if !tc.mp4 {
				if !errors.Is(err, tools.ErrRemuxRefused) {
					t.Fatalf("remux to MP4: %v, want ErrRemuxRefused", err)
				}
				// Refused before ffmpeg ran: the claim is the caller's to
				// discard, untouched and still empty.
				if fi, serr := os.Lstat(mp4); serr != nil || fi.Size() != 0 {
					t.Fatalf("refused MP4 out file: %v %v", fi, serr)
				}
				return
			}
			if err != nil {
				t.Fatalf("remux to MP4: %v", err)
			}
			mustProve(t, s, orig, mp4)
		})
	}
}

func TestRealStreamIdentityRefusesChangedCopies(t *testing.T) {
	s := realTools(t)
	dir := t.TempDir()
	orig := sampleH264AACTS(t, s, dir)

	t.Run("re-encoded with another quantiser", func(t *testing.T) {
		bad := filepath.Join(dir, "requantised.mkv")
		ffmpegRun(t, s, "-i", orig, "-map", "0",
			"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-qp", "40", "-c:a", "copy",
			"-f", "matroska", bad)
		mustRefuse(t, s, orig, bad, verify.CheckStreamIdentity, "stream 0 (video h264): coded units differ")
	})

	t.Run("audio stream dropped", func(t *testing.T) {
		bad := filepath.Join(dir, "no-audio.mkv")
		ffmpegRun(t, s, "-i", orig, "-map", "0:v", "-c", "copy", "-f", "matroska", bad)
		mustRefuse(t, s, orig, bad, verify.CheckStreamIdentity, "2 streams in the original, 1 in the copy")
	})

	t.Run("audio shifted by 200 ms", func(t *testing.T) {
		bad := filepath.Join(dir, "audio-late.mkv")
		ffmpegRun(t, s, "-i", orig, "-itsoffset", "0.2", "-i", orig, "-map", "0:v", "-map", "1:a",
			"-c", "copy", "-f", "matroska", bad)
		mustRefuse(t, s, orig, bad, verify.CheckStreamTimeline, "stream 1 (audio aac)")
	})

	t.Run("SEI stripped", func(t *testing.T) {
		bad := filepath.Join(dir, "no-sei.mkv")
		ffmpegRun(t, s, "-i", orig, "-map", "0", "-c", "copy",
			"-bsf:v", "filter_units=remove_types=6", "-f", "matroska", bad)
		mustRefuse(t, s, orig, bad, verify.CheckStreamIdentity, "stream 0 (video h264): coded units differ")
	})
}

// An AAC stream whose ADTS headers change configuration mid-way (stereo,
// then 5.1, as at a broadcast programme boundary) cannot be proved: the
// ADTS normaliser keeps only the first frame's configuration.
func TestRealStreamIdentityRefusesAnAACConfigurationChange(t *testing.T) {
	s := realTools(t)
	requireEncoders(t, s, "aac")
	dir := t.TempDir()
	seg := func(name string, channels string) string {
		p := filepath.Join(dir, name)
		ffmpegRun(t, s, concat(genAudio, []string{"-ac", channels, "-c:a", "aac", "-b:a", "96k", "-f", "adts", p})...)
		return p
	}
	stereo, surround := seg("a.aac", "2"), seg("b.aac", "6")
	raw := filepath.Join(dir, "joined.aac")
	a, err := os.ReadFile(stereo)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(surround)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(raw, append(a, b...), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := filepath.Join(dir, "joined.ts")
	ffmpegRun(t, s, "-i", raw, "-c", "copy", "-f", "mpegts", orig)
	cfg, err := s.ADTSConfigs(realCtx(t), orig, 0)
	if err != nil || len(cfg) != 2 {
		t.Fatalf("ADTS configurations of the joined stream: %+v %v", cfg, err)
	}
	mkv, err := remuxTo(t, s, orig, "copy.mkv", tools.ContainerMatroska)
	if err != nil {
		t.Fatalf("remux to Matroska: %v", err)
	}
	mustRefuse(t, s, orig, mkv, verify.CheckStreamIdentity, "2 AAC configurations")
}

// Matroska stores an audio encoder's delay in milliseconds (CodecDelay). With
// ffmpeg 9.1 (2026-12-07) AAC's 1024 priming samples read back as 21 ms and
// the MP4 copy trims 1008 samples, AC-3's 256 → 240: packet bytes equal, the
// audio that plays is not, and the first packet's skip-samples side data
// shows it. With ffmpeg 8.0 (the image's) both sides carry the same value.
// So the test holds the check to the evidence, whichever ffmpeg runs: it
// proves the copy exactly when the two first packets' side data are equal,
// and otherwise refuses it naming the stream.
func TestRealStreamIdentityAudioDelayFromMatroskaToMP4(t *testing.T) {
	s := realTools(t)
	for _, codec := range []string{"aac", "ac3"} {
		t.Run(codec, func(t *testing.T) {
			requireEncoders(t, s, "libx264", codec)
			dir := t.TempDir()
			orig := filepath.Join(dir, "h264-"+codec+".mkv")
			ffmpegRun(t, s, concat(genVideo, genAudio, []string{
				"-map", "0:v", "-map", "1:a",
				"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p",
				"-c:a", codec, "-f", "matroska", orig,
			})...)
			mp4, err := remuxTo(t, s, orig, "copy.mp4", tools.ContainerMP4)
			if err != nil {
				t.Fatalf("remux to MP4: %v", err)
			}
			a, err := s.StreamPackets(realCtx(t), orig, 1, tools.BSFNone)
			if err != nil {
				t.Fatal(err)
			}
			b, err := s.StreamPackets(realCtx(t), mp4, 1, tools.BSFNone)
			if err != nil {
				t.Fatal(err)
			}
			if len(a.Packets) == 0 || len(b.Packets) == 0 {
				t.Fatal("no audio packets")
			}
			if slices.Equal(a.Packets[0].SideData, b.Packets[0].SideData) {
				t.Logf("this ffmpeg carries the %s encoder delay unchanged", codec)
				mustProve(t, s, orig, mp4)
				return
			}
			t.Logf("this ffmpeg changes the %s encoder delay", codec)
			mustRefuse(t, s, orig, mp4, verify.CheckStreamIdentity, "stream 1 (audio "+codec+"): no tested normaliser for "+codec+" from matroska")
		})
	}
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
