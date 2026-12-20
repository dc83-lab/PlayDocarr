package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/tools"
)

// Without ffprobe there is no remux reader, so remux analyses are refused.
func TestRemuxReaderNeedsFFprobe(t *testing.T) {
	if remuxReader(nil) != nil || remuxReader(&tools.Set{}) != nil {
		t.Fatal("a remux reader without ffprobe")
	}
}

// With ffprobe the reader answers with the fix's own source rule: an MPEG-TS
// file can be remuxed, a Matroska file has nothing to remux, and a file that
// is not media is a probe error, not a refusal.
func TestRemuxReaderAnswersWithTheFixRule(t *testing.T) {
	ts := tools.Locate(os.Getenv)
	if ts.FFmpegPath == "" || ts.FFprobePath == "" {
		t.Skip("ffmpeg and ffprobe are needed")
	}
	dir := t.TempDir()
	gen := func(name, format string) string {
		p := filepath.Join(dir, name)
		cmd := exec.Command(ts.FFmpegPath, "-nostdin", "-hide_banner", "-loglevel", "error", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25:duration=1",
			"-c:v", "mpeg2video", "-f", format, p)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("ffmpeg: %v\n%s", err, stderr.String())
		}
		return p
	}
	read := remuxReader(ts)
	ctx := context.Background()
	if got, err := read(ctx, gen("a.ts", "mpegts")); err != nil || got != "" {
		t.Fatalf("MPEG-TS: %q %v", got, err)
	}
	if got, err := read(ctx, gen("a.mkv", "matroska")); err != nil || got != "already Matroska: nothing to remux" {
		t.Fatalf("Matroska: %q %v", got, err)
	}
	junk := filepath.Join(dir, "junk.ts")
	if err := os.WriteFile(junk, []byte("not media"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := read(ctx, junk); err == nil {
		t.Fatalf("a file that is not media must be a probe error, got refusal %q", got)
	}
}
