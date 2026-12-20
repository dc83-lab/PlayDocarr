package verify

// Real-file test of the SRT sidecar proof: an ASS track muxed by ffmpeg into
// Matroska, converted by tools.ExtractSRT, read back by tools.ASSEvents and
// proved; then the same SRT spoiled three ways and refused. Skips when ffmpeg
// or ffprobe is not on PATH (or not where PLAYDOCARR_FFMPEG / PLAYDOCARR_FFPROBE point), or
// when this build lacks an encoder it needs.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/tools"
)

const realASS = "[Script Info]\n" +
	"ScriptType: v4.00+\n" +
	"\n" +
	"[V4+ Styles]\n" +
	"Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\n" +
	"Style: Default,Sans,20,&H00FFFFFF,&H000000FF,&H00000000,&H00000000,0,0,0,0,100,100,0,0,1,1,0,2,10,10,10,1\n" +
	"Style: Sign,Serif,16,&H0000FFFF,&H000000FF,&H00000000,&H00000000,-1,0,0,0,100,100,0,0,1,1,0,8,10,10,10,1\n" +
	"\n" +
	"[Events]\n" +
	"Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n" +
	"Dialogue: 0,0:00:00.50,0:00:01.20,Default,,0,0,0,,{\\i1}Leaning{\\i0} words\n" +
	"Dialogue: 0,0:00:01.30,0:00:02.00,Sign,,0,0,0,,{\\pos(40,30)}A sign up top\n" +
	"Dialogue: 0,0:00:02.10,0:00:02.40,Default,,0,0,0,,\n" +
	"Dialogue: 0,0:00:02.50,0:00:03.50,Default,,0,0,0,,First voice\\Nsecond line\n" +
	"Dialogue: 1,0:00:03.00,0:00:04.00,Default,,0,0,0,,{\\b1}Over{\\b0} the top\n" +
	"Dialogue: 0,0:00:04.10,0:00:04.90,Default,,0,0,0,,Привіт, café — 日本語\n"

func TestRealSRTSidecarProof(t *testing.T) {
	s := tools.Locate(os.Getenv)
	if s.FFmpegPath == "" || s.FFprobePath == "" {
		t.Skip("ffmpeg and ffprobe are needed for the real-file tests")
	}
	for _, n := range []string{"libx264", "srt", "ass"} {
		enc, err := exec.Command(encoderOwner(s.FFmpegPath, n), "-hide_banner", "-encoders").Output()
		if err != nil {
			t.Fatalf("ffmpeg -encoders: %v", err)
		}
		if !bytes.Contains(enc, []byte(" "+n+" ")) {
			t.Skipf("this ffmpeg has no %s encoder", n)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	dir := t.TempDir()
	ass := filepath.Join(dir, "sample.ass")
	if err := os.WriteFile(ass, []byte(realASS), 0o600); err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(dir, "sample.mkv")
	gen := exec.Command(sampleFFmpeg(s.FFmpegPath), "-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=5", "-i", ass,
		"-map", "0:v", "-map", "1:s", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		"-c:s", "ass", "-f", "matroska", in)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("building the sample: %v\n%s", err, out)
	}
	out := filepath.Join(dir, ".sample.und.srt.dpd-partial")
	if err := os.WriteFile(out, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExtractSRT(ctx, in, 1, out); err != nil {
		t.Fatal(err)
	}
	srt, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	events, err := s.ASSEvents(ctx, in, 1)
	if err != nil {
		t.Fatal(err)
	}

	var r Report
	SRTSidecar(&r, events, srt)
	if !r.OK() {
		t.Fatalf("ffmpeg's own conversion was refused: %+v", r.Checks)
	}
	t.Logf("proved: %+v", r.Checks)

	text := string(srt)
	for name, tc := range map[string]struct {
		spoiled, check string
	}{
		"a dropped cue": {dropCue(text, 4), CheckSRTCues},
		"a shifted cue": {strings.Replace(text, "00:00:04,100 --> 00:00:04,900", "00:00:04,180 --> 00:00:04,980", 1), CheckSRTTiming},
		"altered text":  {strings.Replace(text, "the top", "the tap", 1), CheckSRTText},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.spoiled == text {
				t.Fatal("the spoiling changed nothing: ffmpeg's output is not what the test expects")
			}
			var r Report
			SRTSidecar(&r, events, []byte(tc.spoiled))
			f := r.Failed()
			if r.OK() || len(f) != 1 || f[0].Name != tc.check {
				t.Fatalf("want only %s failed, got %+v", tc.check, r.Checks)
			}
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
