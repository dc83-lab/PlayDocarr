//go:build linux || darwin

package tools

import (
	"context"
	"os/exec"
	"testing"
)

// The fake ffmpeg in "hang" mode sleeps; start it the way the primitive does
// and read its nice value from outside.
func TestChildRunsAtLowestPriority(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "hang")
	media, _ := fixture(t, "film.mkv")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, s.FFmpegPath, ffmpegExtractHEVCArgs(media)...)
	if err := startLowPriority(cmd); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	nice, err := niceOf(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if nice != lowestNice {
		t.Fatalf("child nice %d, want %d", nice, lowestNice)
	}
	if self, err := niceOf(0); err == nil && self == lowestNice {
		t.Fatal("the service itself was lowered, not only the child")
	}
}
