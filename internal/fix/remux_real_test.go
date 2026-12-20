package fix

// Real-file tests of the remux recipe: fix.Run with RecipeRemuxToMKV on tiny
// samples ffmpeg builds inside the test, published beside the original by an
// unjournaled keep-both publisher in a temp directory. Each container in
// remuxSources is proved here; they skip (as identity_real_test.go's do) when
// ffmpeg or ffprobe is missing, and a case skips when its encoder is.

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// sampleH264AACMP4: H.264 + AAC in MP4.
func sampleH264AACMP4(t *testing.T, s *tools.Set, dir string) string {
	requireEncoders(t, s, "libx264", "aac")
	p := filepath.Join(dir, "h264-aac.mp4")
	ffmpegRun(t, s, concat(genVideo, genAudio, []string{
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-b:a", "64k",
		"-f", "mp4", p,
	})...)
	return p
}

// sampleMPEG4AC3AVI: MPEG-4 Part 2 video (ffmpeg's own encoder, present in
// every build) + AC-3 in AVI.
func sampleMPEG4AC3AVI(t *testing.T, s *tools.Set, dir string) string {
	requireEncoders(t, s, "mpeg4", "ac3")
	p := filepath.Join(dir, "mpeg4-ac3.avi")
	ffmpegRun(t, s, concat(genVideo, genAudio, []string{
		"-map", "0:v", "-map", "1:a",
		"-c:v", "mpeg4", "-q:v", "5", "-g", "25",
		"-c:a", "ac3", "-b:a", "128k",
		"-f", "avi", p,
	})...)
	return p
}

// sampleH264DataTS: H.264 in MPEG-TS with one more stream of opaque data
// (ffmpeg's data demuxer reads any file as one).
func sampleH264DataTS(t *testing.T, s *tools.Set, dir string) string {
	requireEncoders(t, s, "libx264")
	raw := filepath.Join(dir, "payload.bin")
	if err := os.WriteFile(raw, []byte(strings.Repeat("opaque payload ", 300)), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "h264-data.ts")
	ffmpegRun(t, s, concat(genVideo, []string{
		"-f", "data", "-i", raw,
		"-map", "0:v", "-map", "1",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p",
		"-c:d", "copy",
		"-f", "mpegts", p,
	})...)
	return p
}

// realRemuxJob builds the sample inside a film folder of its own and returns
// a keep-both remux job for it.
func realRemuxJob(t *testing.T, s *tools.Set, sample func(*testing.T, *tools.Set, string) string) Job {
	t.Helper()
	lib := filepath.Join(t.TempDir(), "Film (2020)")
	if err := os.Mkdir(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := sample(t, s, lib)
	fi, err := os.Stat(orig)
	if err != nil {
		t.Fatal(err)
	}
	return Job{ID: "real1", Recipe: RecipeRemuxToMKV, Original: orig, Label: "direct play", ScratchRoot: t.TempDir(),
		Reserve: 1.75, ExpectSize: fi.Size(), ExpectModTime: fi.ModTime(), Publish: keepBoth}
}

func fileSum(t *testing.T, p string) [sha256.Size]byte {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	return [sha256.Size]byte(h.Sum(nil))
}

func TestRealRemuxPublishesAVerifiedCopy(t *testing.T) {
	s := realTools(t)
	for _, tc := range []struct {
		name   string
		format string // the source's ffprobe format name, as remuxSources lists it
		sample func(*testing.T, *tools.Set, string) string
	}{
		{"h264 aac mpegts", "mpegts", sampleH264AACTS},
		{"hevc ac3 mpegts", "mpegts", sampleHEVCAC3TS},
		{"h264 aac mp4", "mov,mp4,m4a,3gp,3g2,mj2", sampleH264AACMP4},
		{"mpeg4 ac3 avi", "avi", sampleMPEG4AC3AVI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := realRemuxJob(t, s, tc.sample)
			p, err := s.ProbeFile(realCtx(t), j.Original)
			if err != nil || p.Format.FormatName != tc.format || !remuxSources[tc.format] {
				t.Fatalf("source format %q (want %q, listed %v): %v", p.Format.FormatName, tc.format, remuxSources[tc.format], err)
			}
			before := fileSum(t, j.Original)
			res, err := Run(realCtx(t), s, j)
			if err != nil {
				t.Fatalf("remux: %v\nreport: %+v", err, res.Report)
			}
			if fileSum(t, j.Original) != before {
				t.Fatal("the original's bytes changed")
			}
			want := filepath.Join(filepath.Dir(j.Original), "Film (2020) - direct play.mkv")
			if res.Sibling != want || res.Replaced {
				t.Fatalf("published as %q, want %q: %+v", res.Sibling, want, res)
			}
			if !res.Report.OK() || len(res.Report.Failed()) != 0 {
				t.Fatalf("report: %+v", res.Report)
			}
			names := map[string]int{}
			for _, c := range res.Report.Checks {
				if !c.OK {
					t.Errorf("check %s did not pass: %s", c.Name, c.Detail)
				}
				names[c.Name]++
			}
			if names[verify.CheckStreamIdentity] != len(p.Streams) || names[verify.CheckFrames] != 1 || names[verify.CheckTimeline] != 1 ||
				names[verify.CheckMatroskaLayout] != 1 {
				t.Fatalf("checks run: %v", names)
			}
			cp, err := s.ProbeFile(realCtx(t), res.Sibling)
			if err != nil || !strings.Contains(cp.Format.FormatName, "matroska") {
				t.Fatalf("the copy is %q: %v", cp.Format.FormatName, err)
			}
			if es, _ := os.ReadDir(j.ScratchRoot); len(es) != 0 {
				t.Fatalf("scratch used: %v", es)
			}
			if es, _ := os.ReadDir(filepath.Dir(j.Original)); len(es) != 2 && res.LeftoverPartial == "" {
				t.Fatalf("library folder: %v", es)
			}
		})
	}
}

// The sample pictures of an MPEG-TS file and its Matroska copy are the same
// pictures at every sample point remuxSamplePositions can choose, in the
// first key-frame interval too (where ffmpeg's shift to zero moved the TS
// side a frame), and neighbouring points give different pictures, so the
// comparison is not vacuous.
func TestRealPrerollFrameHashMatchesAcrossContainers(t *testing.T) {
	s := realTools(t)
	orig := sampleH264AACTS(t, s, t.TempDir())
	mkv, err := remuxTo(t, s, orig, "copy.mkv", tools.ContainerMatroska)
	if err != nil {
		t.Fatal(err)
	}
	op, err := s.ProbeFile(realCtx(t), orig)
	if err != nil {
		t.Fatal(err)
	}
	var tl verify.Timeline
	collect, err := tl.Collect(op.Streams[0].TimeBase)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Packets(realCtx(t), orig, 0, collect); err != nil {
		t.Fatal(err)
	}
	rel, err := tl.Since(op.Format.StartTime)
	if err != nil {
		t.Fatal(err)
	}
	starts := slices.Sorted(slices.Values(rel.PTS))
	prev := ""
	for k := 1; k < len(starts); k += 3 { // both key-frame intervals of the 2 s sample
		at := time.Duration(starts[k] - (starts[k]-starts[k-1])/4)
		a, err := s.PrerollFrameHash(realCtx(t), orig, at)
		if err != nil {
			t.Fatalf("picture %d of the original: %v", k, err)
		}
		b, err := s.PrerollFrameHash(realCtx(t), mkv, at)
		if err != nil {
			t.Fatalf("picture %d of the copy: %v", k, err)
		}
		if a != b {
			t.Errorf("picture %d (at %v): the original and its copy differ", k, at)
		}
		if a == prev {
			t.Errorf("picture %d (at %v): the same picture as the sample before", k, at)
		}
		prev = a
	}
}

func TestRealRemuxRefusesADataStream(t *testing.T) {
	s := realTools(t)
	j := realRemuxJob(t, s, sampleH264DataTS)
	p, err := s.ProbeFile(realCtx(t), j.Original)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Streams) != 2 || p.Streams[1].CodecType != "data" {
		t.Fatalf("the sample has no data stream: %+v", p.Streams)
	}
	before := fileSum(t, j.Original)
	_, err = Run(context.Background(), s, j)
	if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "stream 1 is of type data") {
		t.Fatalf("got %v", err)
	}
	if fileSum(t, j.Original) != before {
		t.Fatal("the original's bytes changed")
	}
	if es, _ := os.ReadDir(filepath.Dir(j.Original)); len(es) != 2 { // the sample and its payload
		t.Fatalf("library folder: %v", es)
	}
}
