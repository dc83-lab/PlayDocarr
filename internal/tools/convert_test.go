package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestConvertHappyPath(t *testing.T) {
	s := fakeSet(t)
	media, scratch := fixture(t, "a film: part 1.mkv")
	out := filepath.Join(scratch, "dpd-0001.p81.hevc")
	if err := s.ConvertToP81(context.Background(), media, out); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "P81:MEDIA bytes" {
		t.Fatalf("output %q", got)
	}
	if m, _ := filepath.Match(ConvertedGlob, filepath.Base(out)); !m {
		t.Fatal("the name the worker uses does not match the cleanup pattern")
	}
	if b, _ := os.ReadFile(media); string(b) != "MEDIA bytes" {
		t.Fatal("the original changed")
	}
}

func TestConvertRefusesAnExistingOutput(t *testing.T) {
	s := fakeSet(t)
	media, scratch := fixture(t, "film.mkv")
	out := filepath.Join(scratch, "taken.hevc")
	if err := os.WriteFile(out, []byte("someone else's"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := s.ConvertToP81(context.Background(), media, out)
	if !errors.Is(err, ErrOutputExists) {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(out); string(b) != "someone else's" {
		t.Fatal("an existing file was touched")
	}
}

func TestConvertFailureLeavesNothing(t *testing.T) {
	for _, mode := range []string{"dovi_fail", "no_output", "ffmpeg_fail", "dovi_fail_early", "dovi_fail_early_epipe"} {
		t.Run(mode, func(t *testing.T) {
			s := fakeSet(t)
			t.Setenv(envMode, mode)
			media, scratch := fixture(t, "film.mkv")
			err := s.ConvertToP81(context.Background(), media, filepath.Join(scratch, "out.hevc"))
			var te *ToolError
			if !errors.As(err, &te) {
				t.Fatalf("want a tool error, got %v", err)
			}
			if mode == "ffmpeg_fail" && te.Tool != FFmpeg {
				t.Fatalf("cause named %s, want ffmpeg", te.Tool)
			}
			if mode == "dovi_fail_early" && te.Tool != DoviTool {
				t.Fatalf("cause named %s, want dovi_tool", te.Tool)
			}
			assertEmpty(t, scratch)
		})
	}
}

func TestConvertCancelled(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "hang")
	pids := t.TempDir()
	t.Setenv(envPids, pids)
	media, scratch := fixture(t, "film.mkv")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- s.ConvertToP81(ctx, media, filepath.Join(scratch, "out.hevc")) }()

	var running []int
	deadline := time.Now().Add(20 * time.Second)
	for len(running) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("fake tools did not start")
		}
		running = running[:0]
		for _, n := range []string{FFmpeg, DoviTool} {
			if b, err := os.ReadFile(filepath.Join(pids, n+".pid")); err == nil {
				if pid, err := strconv.Atoi(string(b)); err == nil {
					running = append(running, pid)
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want a cancellation error, got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("ConvertToP81 did not return after cancellation")
	}
	for _, pid := range running {
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("child %d still exists after cancellation (%v)", pid, err)
		}
	}
	assertEmpty(t, scratch)
}
