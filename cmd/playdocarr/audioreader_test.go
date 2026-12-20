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

// Without ffprobe there is no audio reader, so audio analyses are refused.
func TestAudioReaderNeedsFFprobe(t *testing.T) {
	if audioReader(nil) != nil || audioReader(&tools.Set{}) != nil {
		t.Fatal("an audio reader without ffprobe")
	}
}

// With ffprobe the reader answers with the fix's own source rule: a Matroska
// file with a DTS track can take a track, one with AAC only cannot, and a
// file that is not media is a probe error, not a refusal.
func TestAudioReaderAnswersWithTheFixRule(t *testing.T) {
	ts := tools.Locate(os.Getenv)
	if ts.FFmpegPath == "" || ts.FFprobePath == "" {
		t.Skip("ffmpeg and ffprobe are needed")
	}
	if ok, err := ts.HasEncoder(context.Background(), "dca"); err != nil || !ok {
		t.Skipf("the dca encoder is needed: %v", err)
	}
	dir := t.TempDir()
	gen := func(name, codec string) string {
		p := filepath.Join(dir, name)
		cmd := exec.Command(ts.FFmpegPath, "-nostdin", "-hide_banner", "-loglevel", "error", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25:duration=2",
			"-f", "lavfi", "-i", "anoisesrc=sample_rate=48000:duration=2,aformat=channel_layouts=stereo",
			"-map", "0:v", "-map", "1:a", "-c:v", "mpeg4", "-c:a", codec, "-strict", "-2",
			"-metadata:s:a:0", "language=eng", "-disposition:a:0", "default", "-f", "matroska", p)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("ffmpeg: %v\n%s", err, stderr.String())
		}
		return p
	}
	read := audioReader(ts)
	ctx := context.Background()
	if got, err := read(ctx, gen("dts.mkv", "dca")); err != nil || got != "" {
		t.Fatalf("DTS in Matroska: %q %v", got, err)
	}
	if got, err := read(ctx, gen("aac.mkv", "aac")); err != nil || got != "aac: adding a track from it is not proved in this version" {
		t.Fatalf("AAC in Matroska: %q %v", got, err)
	}
	junk := filepath.Join(dir, "junk.mkv")
	if err := os.WriteFile(junk, []byte("not media"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := read(ctx, junk); err == nil {
		t.Fatalf("a file that is not media must be a probe error, got refusal %q", got)
	}
}
