package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// assFilm is a source with video, audio, an SRT subtitle and an ASS one.
const assFilm = `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"aac"},
 {"index":2,"codec_type":"subtitle","codec_name":"subrip"},
 {"index":3,"codec_type":"subtitle","codec_name":"ass"},
 {"index":4,"codec_type":"subtitle","codec_name":"ssa"}],
 "format":{"format_name":"matroska,webm","duration":"6.0","nb_streams":5}}`

// srtFixture is a source and the empty partial a job claimed next to it.
func srtFixture(t *testing.T) (in, out string) {
	t.Helper()
	dir := t.TempDir()
	in = filepath.Join(dir, "Film: part 1.mkv")
	out = filepath.Join(dir, ".Film: part 1.eng.srt.j1.dpd-partial")
	if err := os.WriteFile(in, []byte("MEDIA bytes"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return in, out
}

func TestExtractSRTArgs(t *testing.T) {
	got := strings.Join(ffmpegExtractSRTArgs("/in.mkv", 3, "/.out.srt.dpd-partial"), " ")
	want := "-nostdin -hide_banner -y -i file:/in.mkv -map 0:3 -c:s srt -f srt file:/.out.srt.dpd-partial"
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
}

func TestExtractSRTWritesTheClaimedFile(t *testing.T) {
	for _, stream := range []int{3, 4} {
		s := fakeSet(t)
		t.Setenv(envProbe, assFilm)
		in, out := srtFixture(t)
		before, _ := os.Stat(out)
		res, err := s.ExtractSRT(context.Background(), in, stream, out)
		if err != nil {
			t.Fatalf("stream %d: %v", stream, err)
		}
		after, _ := os.Stat(out)
		want := "1\n00:00:00,000 --> 00:00:01,000\nSRT:" + itoa(stream) + ":MEDIA bytes\n"
		if b, _ := os.ReadFile(out); string(b) != want || !os.SameFile(before, after) {
			t.Fatalf("stream %d: output %q, same file %v", stream, b, os.SameFile(before, after))
		}
		if !strings.Contains(res.Messages, "harmless warning") {
			t.Fatalf("messages %q", res.Messages)
		}
		if b, _ := os.ReadFile(in); string(b) != "MEDIA bytes" {
			t.Fatal("the source changed")
		}
	}
}

func TestExtractSRTRefusesOtherStreams(t *testing.T) {
	for stream, want := range map[int]string{
		0: "stream 0 is video h264",
		1: "stream 1 is audio aac",
		2: "stream 2 is subtitle subrip",
		9: "no stream 9",
	} {
		s := fakeSet(t)
		t.Setenv(envProbe, assFilm)
		t.Setenv(envMode, "srt_fail") // were ffmpeg to run, the claim would change
		in, out := srtFixture(t)
		_, err := s.ExtractSRT(context.Background(), in, stream, out)
		if !errors.Is(err, ErrExtractSRTRefused) || !strings.Contains(err.Error(), want) {
			t.Fatalf("stream %d: got %v, want %q", stream, err, want)
		}
		if b, err := os.ReadFile(out); err != nil || len(b) != 0 {
			t.Fatalf("stream %d: the claim was touched: %q %v", stream, b, err)
		}
	}
}

func TestExtractSRTRefusesBadSpecs(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envProbe, assFilm)
	t.Setenv(envMode, "srt_fail")
	in, out := srtFixture(t)
	full := filepath.Join(filepath.Dir(out), "full.srt")
	if err := os.WriteFile(full, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(out), "link.mkv") // a second name of the claim
	if err := os.Link(out, link); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		in     string
		stream int
		out    string
		want   string
	}{
		"relative input":   {"Film.mkv", 3, out, "not a clean absolute path"},
		"unclean output":   {in, 3, filepath.Dir(out) + "/x/../" + filepath.Base(out), "not a clean absolute path"},
		"same path":        {in, 3, in, "same path"},
		"negative stream":  {in, -1, out, "negative"},
		"missing source":   {filepath.Join(filepath.Dir(in), "gone.mkv"), 3, out, "gone.mkv"},
		"unclaimed output": {in, 3, filepath.Join(filepath.Dir(out), "nothing"), "output"},
		"non-empty output": {in, 3, full, "must be the empty file"},
		"same file":        {link, 3, out, "same file"},
	} {
		if _, err := s.ExtractSRT(context.Background(), tc.in, tc.stream, tc.out); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
	if b, _ := os.ReadFile(out); len(b) != 0 {
		t.Fatalf("the claim was touched: %q", b)
	}
}

func TestExtractSRTFailureLeavesTheClaimToItsOwner(t *testing.T) {
	for _, mode := range []string{"srt_fail", "no_output"} {
		t.Run(mode, func(t *testing.T) {
			s := fakeSet(t)
			t.Setenv(envProbe, assFilm)
			t.Setenv(envMode, mode)
			in, out := srtFixture(t)
			_, err := s.ExtractSRT(context.Background(), in, 3, out)
			var te *ToolError
			if !errors.As(err, &te) || te.Tool != FFmpeg {
				t.Fatalf("want an ffmpeg tool error, got %v", err)
			}
			if mode == "srt_fail" && !strings.Contains(err.Error(), "Subtitle encoding failed") {
				t.Fatalf("stderr not kept: %v", err)
			}
			if mode == "no_output" && !strings.Contains(err.Error(), "wrote no file") {
				t.Fatalf("got %v", err)
			}
			if _, err := os.Lstat(out); err != nil {
				t.Fatalf("the primitive removed the caller's claim: %v", err)
			}
		})
	}
}

func TestExtractSRTMissingToolsAndCancel(t *testing.T) {
	in, out := srtFixture(t)
	if _, err := (*Set)(nil).ExtractSRT(context.Background(), in, 3, out); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("nil set: %v", err)
	}
	s := fakeSet(t)
	noProbe := *s
	noProbe.FFprobePath = ""
	if _, err := noProbe.ExtractSRT(context.Background(), in, 3, out); !errors.Is(err, ErrToolMissing) || !strings.Contains(err.Error(), FFprobe) {
		t.Fatalf("no ffprobe: %v", err)
	}

	t.Setenv(envProbe, assFilm)
	t.Setenv(envMode, "hang")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.ExtractSRT(ctx, in, 3, out); err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("cancel took too long")
	}
	if _, err := os.Lstat(out); err != nil {
		t.Fatalf("the primitive removed the caller's claim: %v", err)
	}
}
