package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/hevc"
)

// annexB is a tiny Annex B stream: VPS, an RPU, an IDR slice. The fake
// ffmpeg copies the file to stdout, so the file is the stream.
func annexB(t *testing.T, name string, units ...[]byte) string {
	t.Helper()
	var b []byte
	for _, u := range units {
		b = append(b, 0, 0, 0, 1)
		b = append(b, u...)
	}
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o400); err != nil {
		t.Fatal(err)
	}
	return p
}

var (
	unitVPS = []byte{32 << 1, 1, 0xAA}
	unitIDR = []byte{19 << 1, 1, 0x11, 0x22}
	unitRPU = []byte{hevc.TypeRPU << 1, 1, 0x07}
)

func TestBaseLayerDigestIgnoresTheVisionLayer(t *testing.T) {
	s := fakeSet(t)
	a, err := s.BaseLayerDigest(context.Background(), annexB(t, "orig.mkv", unitVPS, unitRPU, unitIDR))
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.BaseLayerDigest(context.Background(), annexB(t, "copy.mkv", unitVPS, unitIDR))
	if err != nil {
		t.Fatal(err)
	}
	if !a.Equal(b) || a.Units != 2 || a.RPUs != 1 {
		t.Fatalf("digests: %+v %+v", a, b)
	}
}

func TestBaseLayerDigestRefusesAFailedRead(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "ffmpeg_fail")
	_, err := s.BaseLayerDigest(context.Background(), annexB(t, "orig.mkv", unitVPS, unitIDR))
	var te *ToolError
	if !errors.As(err, &te) || te.Tool != FFmpeg {
		t.Fatalf("got %v", err)
	}
}

func TestBaseLayerDigestRefusesWhatIsNotAnnexB(t *testing.T) {
	s := fakeSet(t)
	media, _ := fixture(t, "film.mkv") // "MEDIA bytes"
	if _, err := s.BaseLayerDigest(context.Background(), media); !errors.Is(err, hevc.ErrNotAnnexB) {
		t.Fatalf("got %v", err)
	}
}

func TestBaseLayerDigestCancels(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "hang")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := s.BaseLayerDigest(ctx, annexB(t, "orig.mkv", unitVPS))
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
}

func TestBaseLayerDigestWithoutTheTool(t *testing.T) {
	if _, err := (&Set{}).BaseLayerDigest(context.Background(), "x"); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("got %v", err)
	}
}

// unitHDR10Plus is a prefix SEI unit carrying one HDR10+ message (T.35 B5 /
// 003C / 0001 / application 4) and the RBSP trailing bits.
var unitHDR10Plus = []byte{hevc.TypeSEIPrefix << 1, 1, 0x04, 0x07, 0xB5, 0x00, 0x3C, 0x00, 0x01, 0x04, 0x01, 0x80}

func TestHDR10PlusDigestIgnoresOnlyHDR10Plus(t *testing.T) {
	s := fakeSet(t)
	a, err := s.HDR10PlusDigest(context.Background(), annexB(t, "orig.mkv", unitVPS, unitHDR10Plus, unitIDR))
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.HDR10PlusDigest(context.Background(), annexB(t, "copy.mkv", unitVPS, unitIDR))
	if err != nil {
		t.Fatal(err)
	}
	if !a.Equal(b) || a.HDR10Plus != 1 || b.HDR10Plus != 0 {
		t.Fatalf("digests: %+v %+v", a, b)
	}
	// Unlike the base-layer digest, it sees a dropped Dolby Vision RPU.
	c, err := s.HDR10PlusDigest(context.Background(), annexB(t, "rpu.mkv", unitVPS, unitRPU, unitIDR))
	if err != nil {
		t.Fatal(err)
	}
	if c.Equal(b) {
		t.Fatal("an RPU left the picture-stream digest unchanged")
	}
}

func TestHDR10PlusDigestRefusesAFailedRead(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "ffmpeg_fail")
	_, err := s.HDR10PlusDigest(context.Background(), annexB(t, "orig.mkv", unitVPS, unitIDR))
	var te *ToolError
	if !errors.As(err, &te) || te.Tool != FFmpeg {
		t.Fatalf("got %v", err)
	}
	if _, err := (&Set{}).HDR10PlusDigest(context.Background(), "x"); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("without ffmpeg: %v", err)
	}
}
