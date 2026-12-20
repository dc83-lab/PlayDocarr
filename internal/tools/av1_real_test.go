package tools

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestRealFrameHashDecodesAV1 decodes an AV1 picture on the CPU. FFmpeg's own
// av1 decoder needs hardware since 9.x, so the image links dav1d for it
// (docs/decisions/2026-12-15-own-ffmpeg-build.md); without a software decoder
// every check that samples pictures of an AV1 film would fail.
func TestRealFrameHashDecodesAV1(t *testing.T) {
	s := realSet(t)
	needEncoders(t, s, "libsvtav1")
	path := filepath.Join(t.TempDir(), "av1.mkv")
	ffGen(t, s, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=2",
		"-c:v", "libsvtav1", "-preset", "12", "-g", "25", "-pix_fmt", "yuv420p", "-f", "matroska", path)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	first, err := s.FrameHash(ctx, path, 0)
	if err != nil {
		t.Fatalf("decoding the first AV1 picture: %v", err)
	}
	later, err := s.FrameHash(ctx, path, time.Second)
	if err != nil {
		t.Fatalf("decoding an AV1 picture at 1 s: %v", err)
	}
	if first == later {
		t.Fatalf("two different pictures hash alike: %s", first)
	}
}
