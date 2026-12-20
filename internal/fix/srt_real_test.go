package fix

// Real-file test of the SRT sidecar fix end to end: a Matroska film with a
// default ASS track, built by ffmpeg, goes through Run with the real tools;
// the published SRT sits beside the film under its language's name and the
// film is unchanged. Skips when ffmpeg or ffprobe is not on PATH (or not
// where PLAYDOCARR_FFMPEG / PLAYDOCARR_FFPROBE point), or when this build lacks an encoder
// it needs.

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

const realSidecarASS = "[Script Info]\n" +
	"ScriptType: v4.00+\n" +
	"\n" +
	"[V4+ Styles]\n" +
	"Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\n" +
	"Style: Default,Sans,20,&H00FFFFFF,&H000000FF,&H00000000,&H00000000,0,0,0,0,100,100,0,0,1,1,0,2,10,10,10,1\n" +
	"\n" +
	"[Events]\n" +
	"Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n" +
	"Dialogue: 0,0:00:00.50,0:00:01.20,Default,,0,0,0,,{\\i1}Leaning{\\i0} words\n" +
	"Dialogue: 0,0:00:01.30,0:00:02.00,Default,,0,0,0,,{\\pos(40,30)}A sign up top\n" +
	"Dialogue: 0,0:00:02.50,0:00:03.50,Default,,0,0,0,,First voice\\Nsecond line\n" +
	"Dialogue: 1,0:00:03.00,0:00:04.00,Default,,0,0,0,,Привіт, café — 日本語\n" +
	"Dialogue: 0,0:00:04.10,0:00:04.90,Default,,0,0,0,,A long sign\n" +
	"Dialogue: 0,0:00:04.10,0:00:04.50,Default,,0,0,0,,A short line\n"

func TestRealSRTSidecarRun(t *testing.T) {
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
	work := t.TempDir()
	ass := filepath.Join(work, "sample.ass")
	if err := os.WriteFile(ass, []byte(realSidecarASS), 0o600); err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(t.TempDir(), "Sample Film (2021)")
	if err := os.Mkdir(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := filepath.Join(lib, "Sample Film (2021).mkv")
	gen := exec.Command(sampleFFmpeg(s.FFmpegPath), "-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=5", "-i", ass,
		"-map", "0:v", "-map", "1:s", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		"-c:s", "ass", "-metadata:s:s:0", "language=fre", "-disposition:s:0", "default", "-f", "matroska", orig)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("building the sample: %v\n%s", err, out)
	}
	before, err := os.ReadFile(orig)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(orig)
	if err != nil {
		t.Fatal(err)
	}
	j := Job{ID: "srt1", Recipe: RecipeSRTSidecar, Original: orig, Label: "unused", ScratchRoot: t.TempDir(), Reserve: 1.75,
		ExpectSize: fi.Size(), ExpectModTime: fi.ModTime(), Publish: keepBoth}
	res, err := Run(ctx, s, j)
	if err != nil {
		t.Fatalf("%v (report %+v)", err, res.Report)
	}
	want := filepath.Join(lib, "Sample Film (2021).fre.srt")
	if res.Sibling != want || !res.Report.OK() || len(res.Report.Checks) != 3 {
		t.Fatalf("sibling %q report %+v", res.Sibling, res.Report)
	}
	srt, err := os.ReadFile(want)
	if err != nil || !strings.Contains(string(srt), "Привіт, café — 日本語") || !strings.Contains(string(srt), "00:00:02,500 --> 00:00:03,500") {
		t.Fatalf("the sidecar: %q %v", srt, err)
	}
	if after, _ := os.ReadFile(orig); !bytes.Equal(before, after) {
		t.Fatal("the film changed")
	}
	t.Logf("proved: %+v", res.Report.Checks)
}
