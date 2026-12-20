package fix

// Real-file tests of the one read of a video stream (readVideo over
// Toolbox.VideoPacketsDigest), which gives the original's and the copy's
// timeline and digest: on the HEVC samples this package builds, the timeline
// and both recipes' digests equal what the separate reads (Packets,
// BaseLayerDigest, HDR10PlusDigest) give. Skip without ffmpeg, ffprobe or
// libx265.
//
// Passing run recorded with ffmpeg 9.1 (Homebrew, macOS arm64) on 2026-12-16.

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// separateDigests are the reads the one read replaced, per recipe.
var separateDigests = map[Recipe]func(*tools.Set, context.Context, string) (hevc.Digest, error){
	RecipeP7ToP81:          (*tools.Set).BaseLayerDigest,
	RecipeHDR10PlusToHDR10: (*tools.Set).HDR10PlusDigest,
}

// sampleHEVCMKVOriginal: what a conversion starts from — HEVC with B
// pictures first in Matroska, then AC-3, then a cover image (a second video
// stream ffprobe marks attached_pic, after the picture track).
func sampleHEVCMKVOriginal(t *testing.T, s *tools.Set, dir string) string {
	requireEncoders(t, s, "libx265", "ac3", "mjpeg")
	cover := filepath.Join(dir, "cover.jpg")
	ffmpegRun(t, s, "-f", "lavfi", "-i", "testsrc2=size=64x64:rate=1:duration=1", "-frames:v", "1", "-c:v", "mjpeg", cover)
	p := filepath.Join(dir, "hevc-ac3-cover.mkv")
	ffmpegRun(t, s, concat(genVideo, genAudio, []string{
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "keyint=25:log-level=error", "-pix_fmt", "yuv420p",
		"-c:a", "ac3", "-b:a", "128k",
		"-attach", cover, "-metadata:s:t", "mimetype=image/jpeg", "-metadata:s:t", "filename=cover.jpg",
		"-f", "matroska", p,
	})...)
	return p
}

func TestRealOriginalReadMatchesTheSeparateReads(t *testing.T) {
	s := realTools(t)
	p := sampleHEVCMKVOriginal(t, s, t.TempDir())
	probe, err := s.ProbeFile(realCtx(t), p)
	if err != nil {
		t.Fatal(err)
	}
	// The stream a conversion reads is the one convertible chooses.
	v, _, err := convertible(probe, func(tools.Stream) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	covers := 0
	for _, st := range probe.Streams {
		if st.CodecType == "video" && st.AttachedPicture() {
			covers++
		}
	}
	if covers != 1 {
		t.Fatalf("%d cover images in the sample: it does not test what it should", covers)
	}
	assertOneReadMatches(t, s, p, v, true)
}

func TestRealCopyReadMatchesTheSeparateReads(t *testing.T) {
	s := realTools(t)
	p := sampleHEVCAC3TS(t, s, t.TempDir())
	probe, err := s.ProbeFile(realCtx(t), p)
	if err != nil {
		t.Fatal(err)
	}
	v := probe.Streams[0]
	if v.CodecName != "hevc" {
		t.Fatalf("stream 0 is %s", v.CodecName)
	}
	assertOneReadMatches(t, s, p, v, true)
}

// assertOneReadMatches compares readVideo with the separate reads for both
// conversion recipes. reorder: the sample has B pictures in a container that
// stores presentation times out of file order, which the timeline must keep.
func assertOneReadMatches(t *testing.T, s *tools.Set, p string, v tools.Stream, reorder bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var want verify.Timeline
	collect, err := want.Collect(v.TimeBase)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Packets(ctx, p, v.Index, collect); err != nil {
		t.Fatal(err)
	}
	if len(want.PTS) < 40 {
		t.Fatalf("%d pictures in the sample", len(want.PTS))
	}
	if reorder && slices.IsSorted(want.PTS) {
		t.Fatal("presentation times in file order: the sample does not test reordering")
	}
	for _, name := range []Recipe{RecipeP7ToP81, RecipeHDR10PlusToHDR10} {
		rc := recipes[name]
		old, err := separateDigests[name](s, ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		got, d, err := readVideo(ctx, s, rc, p, v)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: timeline %d pictures (missing %d, end %d), separate read %d (missing %d, end %d)",
				name, len(got.PTS), got.Missing, got.End, len(want.PTS), want.Missing, want.End)
		}
		if !reflect.DeepEqual(d, old) || reflect.DeepEqual(d, hevc.Digest{}) {
			t.Errorf("%s: digest %+v, separate read %+v", name, d, old)
		}
	}
}
