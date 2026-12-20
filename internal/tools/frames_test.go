package tools

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestFrameHash(t *testing.T) {
	s := fakeSet(t)
	dir := t.TempDir()
	a, b, c := filepath.Join(dir, "a.mkv"), filepath.Join(dir, "b.mkv"), filepath.Join(dir, "c.mkv")
	os.WriteFile(a, []byte("same pictures"), 0o600)
	os.WriteFile(b, []byte("same pictures"), 0o600)
	os.WriteFile(c, []byte("other pictures"), 0o600)
	ctx := context.Background()
	ha, err := s.FrameHash(ctx, a, 90*time.Second)
	if err != nil || len(ha) != 64 {
		t.Fatalf("%q %v", ha, err)
	}
	hb, _ := s.FrameHash(ctx, b, 90*time.Second)
	hc, _ := s.FrameHash(ctx, c, 90*time.Second)
	hLater, _ := s.FrameHash(ctx, a, 91*time.Second)
	if ha != hb || ha == hc || ha == hLater {
		t.Fatalf("hashes %s %s %s %s", ha, hb, hc, hLater)
	}
	for _, mode := range []string{"framehash_none", "framehash_two", "framehash_garbage"} {
		t.Setenv(envMode, mode)
		if h, err := s.FrameHash(ctx, a, time.Second); err == nil {
			t.Errorf("%s: accepted %q", mode, h)
		}
	}
	t.Setenv(envMode, "")
	if _, err := s.FrameHash(ctx, "a.mkv", 0); err == nil {
		t.Error("relative path accepted")
	}
	if _, err := s.FrameHash(ctx, a, -time.Second); err == nil {
		t.Error("negative position accepted")
	}
}

func TestPrerollFrameHash(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envProbe, `{"streams":[],"format":{"format_name":"mpegts","start_time":"1.400000"}}`)
	dir := t.TempDir()
	a, b, c := filepath.Join(dir, "a.ts"), filepath.Join(dir, "b.mkv"), filepath.Join(dir, "c.mkv")
	os.WriteFile(a, []byte("same pictures"), 0o600)
	os.WriteFile(b, []byte("same pictures"), 0o600)
	os.WriteFile(c, []byte("other pictures"), 0o600)
	ctx := context.Background()
	for _, at := range []time.Duration{0, 1500 * time.Millisecond, FramePreroll, 90 * time.Second} {
		ha, err := s.PrerollFrameHash(ctx, a, at)
		if err != nil || len(ha) != 64 {
			t.Fatalf("at %v: %q %v", at, ha, err)
		}
		hb, _ := s.PrerollFrameHash(ctx, b, at)
		hc, _ := s.PrerollFrameHash(ctx, c, at)
		hLater, _ := s.PrerollFrameHash(ctx, a, at+time.Second)
		if ha != hb || ha == hc || ha == hLater {
			t.Fatalf("at %v: hashes %s %s %s %s", at, ha, hb, hc, hLater)
		}
	}
	for _, mode := range []string{"framehash_none", "framehash_two", "framehash_garbage"} {
		t.Setenv(envMode, mode)
		if h, err := s.PrerollFrameHash(ctx, a, time.Second); err == nil {
			t.Errorf("%s: accepted %q", mode, h)
		}
	}
	t.Setenv(envMode, "")
	if _, err := s.PrerollFrameHash(ctx, "a.ts", 0); err == nil {
		t.Error("relative path accepted")
	}
	if _, err := s.PrerollFrameHash(ctx, a, -time.Second); err == nil {
		t.Error("negative position accepted")
	}
	if _, err := (&Set{}).PrerollFrameHash(ctx, a, 0); err == nil {
		t.Error("ran without ffmpeg")
	}
	// Without a readable start time there is nothing to measure from.
	for _, start := range []string{`""`, `"N/A"`} {
		t.Setenv(envProbe, `{"streams":[],"format":{"format_name":"mpegts","start_time":`+start+`}}`)
		if h, err := s.PrerollFrameHash(ctx, a, time.Second); err == nil {
			t.Errorf("start time %s: accepted %q", start, h)
		}
	}
}

// The demuxer seeks FramePreroll before the picture, never before the start
// (ffmpeg adds the start time to it); the decoder walks to start + at on the
// file's own timestamps.
func TestPrerollFrameHashArgs(t *testing.T) {
	for _, tc := range []struct {
		start       float64
		at          time.Duration
		seek, until string
	}{
		{0, 0, "0.000000", "0.000000"},
		{1.4, 1500 * time.Millisecond, "0.000000", "2.900000"},
		{1.4, FramePreroll, "0.000000", "31.400000"},
		{0, 95*time.Second + 250*time.Millisecond, "65.250000", "95.250000"},
		{-0.021, 2 * time.Second, "0.000000", "1.979000"},
	} {
		if seek, until := preroll(tc.start, tc.at); seek != tc.seek || until != tc.until {
			t.Errorf("start %v at %v: %s %s, want %s %s", tc.start, tc.at, seek, until, tc.seek, tc.until)
		}
	}
	args := ffmpegPrerollFrameHashArgs("/m/a.ts", "1.000000", "2.000000")
	if args[3] != "-copyts" || args[4] != "-ss" || args[5] != "1.000000" || args[8] != "-i" || args[10] != "-ss" || args[11] != "2.000000" {
		t.Fatalf("not -copyts, the demuxer seek an input option and the walk an output option: %q", args)
	}
	// The decoder's thread cap is an input option, so it reaches the decoder.
	for _, a := range [][]string{args, ffmpegFrameHashArgs("/m/a.ts", "2.000000")} {
		if i := slices.Index(a, "-threads"); i < 0 || a[i+1] != frameDecodeThreads || i > slices.Index(a, "-i") {
			t.Fatalf("decoder threads not capped before the input: %q", a)
		}
	}
}
