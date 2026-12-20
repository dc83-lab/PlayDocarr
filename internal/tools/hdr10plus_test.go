package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRemoveHDR10PlusHappyPath(t *testing.T) {
	s := fakeSet(t)
	media, scratch := fixture(t, "a film: part 1.mkv")
	out := filepath.Join(scratch, "dpd-0001.hdr10.hevc")
	if err := s.RemoveHDR10Plus(context.Background(), media, out); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "HDR10:MEDIA bytes" {
		t.Fatalf("output %q", got)
	}
	if m, _ := filepath.Match(HDR10Glob, filepath.Base(out)); !m {
		t.Fatal("the name the worker uses does not match the cleanup pattern")
	}
	if b, _ := os.ReadFile(media); string(b) != "MEDIA bytes" {
		t.Fatal("the original changed")
	}
}

func TestRemoveHDR10PlusArgs(t *testing.T) {
	got := strings.Join(hdr10plusRemoveArgs("/scratch/out.hevc"), " ")
	if got != "remove - -o /scratch/out.hevc" {
		t.Fatalf("%q", got)
	}
}

func TestRemoveHDR10PlusRefusesAnExistingOutput(t *testing.T) {
	s := fakeSet(t)
	media, scratch := fixture(t, "film.mkv")
	out := filepath.Join(scratch, "taken.hevc")
	if err := os.WriteFile(out, []byte("someone else's"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveHDR10Plus(context.Background(), media, out); !errors.Is(err, ErrOutputExists) {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(out); string(b) != "someone else's" {
		t.Fatal("an existing file was touched")
	}
}

func TestRemoveHDR10PlusFailureLeavesNothing(t *testing.T) {
	for _, mode := range []string{"dovi_fail", "no_output", "ffmpeg_fail", "dovi_fail_early", "dovi_fail_early_epipe"} {
		t.Run(mode, func(t *testing.T) {
			s := fakeSet(t)
			t.Setenv(envMode, mode)
			media, scratch := fixture(t, "film.mkv")
			err := s.RemoveHDR10Plus(context.Background(), media, filepath.Join(scratch, "out.hevc"))
			var te *ToolError
			if !errors.As(err, &te) {
				t.Fatalf("want a tool error, got %v", err)
			}
			switch mode {
			case "ffmpeg_fail":
				if te.Tool != FFmpeg {
					t.Fatalf("cause named %s, want ffmpeg", te.Tool)
				}
			case "dovi_fail", "no_output", "dovi_fail_early":
				if te.Tool != HDR10PlusTool {
					t.Fatalf("cause named %s, want hdr10plus_tool", te.Tool)
				}
			}
			if mode == "no_output" && !strings.Contains(te.Error(), "wrote no stream") {
				t.Fatalf("a clean exit without output: %v", te)
			}
			assertEmpty(t, scratch)
		})
	}
}

func TestRemoveHDR10PlusMissingTool(t *testing.T) {
	s := fakeSet(t)
	s.HDR10PlusToolPath = ""
	media, scratch := fixture(t, "film.mkv")
	err := s.RemoveHDR10Plus(context.Background(), media, filepath.Join(scratch, "out.hevc"))
	if !errors.Is(err, ErrToolMissing) || !strings.Contains(err.Error(), HDR10PlusTool) {
		t.Fatalf("want hdr10plus_tool missing, got %v", err)
	}
	assertEmpty(t, scratch)
	var nilSet *Set
	if err := nilSet.RemoveHDR10Plus(context.Background(), media, filepath.Join(scratch, "out.hevc")); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("nil set: %v", err)
	}
	s.FFmpegPath = ""
	if err := s.RemoveHDR10Plus(context.Background(), media, filepath.Join(scratch, "out.hevc")); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("no ffmpeg: %v", err)
	}
	assertEmpty(t, scratch)
}

// hdr10plus_tool is optional: its absence disables the HDR10+ fix alone.
func TestHDR10PlusToolIsOptional(t *testing.T) {
	s := fakeSet(t)
	got := map[string]Status{}
	for _, st := range s.Available(context.Background()) {
		got[st.Name] = st
	}
	if st := got[HDR10PlusTool]; !st.Found || st.Version != "hdr10plus_tool 1.7.0" || st.Path == "" {
		t.Fatalf("%+v", st)
	}
	if !s.HDR10PlusReady() {
		t.Fatal("HDR10+ fix not ready with every tool found")
	}

	env := map[string]string{EnvFFmpeg: s.FFmpegPath, EnvDoviTool: s.DoviToolPath, EnvFFprobe: s.FFprobePath,
		EnvMKVMerge: s.MKVMergePath, EnvMKVPropEdit: s.MKVPropEditPath, EnvHDR10PlusTool: "/nonexistent/hdr10plus_tool"}
	without := Locate(func(k string) string { return env[k] })
	if !without.Ready() || !without.FixReady() {
		t.Fatal("a missing hdr10plus_tool must not disable analysis or the other fixes")
	}
	if without.HDR10PlusReady() {
		t.Fatal("HDR10+ fix ready without hdr10plus_tool")
	}
	for _, st := range without.Available(context.Background()) {
		if st.Name != HDR10PlusTool {
			continue
		}
		if st.Found || !strings.Contains(st.Error, EnvHDR10PlusTool) {
			t.Fatalf("%+v", st)
		}
	}
	s.MKVMergePath = ""
	if s.HDR10PlusReady() {
		t.Fatal("HDR10+ fix ready without mkvmerge")
	}
	var nilSet *Set
	if nilSet.HDR10PlusReady() {
		t.Fatal("nil set ready")
	}
}

func TestRemoveHDR10PlusCancelled(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "hang")
	pids := t.TempDir()
	t.Setenv(envPids, pids)
	media, scratch := fixture(t, "film.mkv")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- s.RemoveHDR10Plus(ctx, media, filepath.Join(scratch, "out.hevc")) }()

	var running []int
	deadline := time.Now().Add(20 * time.Second)
	for len(running) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("fake tools did not start")
		}
		running = running[:0]
		for _, n := range []string{FFmpeg, HDR10PlusTool} {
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
		t.Fatal("RemoveHDR10Plus did not return after cancellation")
	}
	for _, pid := range running {
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("child %d still exists after cancellation (%v)", pid, err)
		}
	}
	assertEmpty(t, scratch)
}
