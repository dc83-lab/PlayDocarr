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

// remuxFixture is a source file and the empty output a job claimed next to it.
func remuxFixture(t *testing.T, c Container) RemuxSpec {
	t.Helper()
	dir := t.TempDir()
	r := RemuxSpec{In: filepath.Join(dir, "Film: part 1.ts"), Out: filepath.Join(dir, ".Film.mkv.j1.dpd-partial"), Container: c}
	if err := os.WriteFile(r.In, []byte("MEDIA bytes"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.Out, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return r
}

// mp4Safe is a source MP4 can carry: video, audio, a mov_text subtitle.
const mp4Safe = `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"aac"},
 {"index":2,"codec_type":"subtitle","codec_name":"mov_text"}],
 "format":{"format_name":"mpegts","duration":"6.0","nb_streams":3}}`

func TestRemuxArgs(t *testing.T) {
	got := strings.Join(ffmpegRemuxArgs("/in.ts", "/out.mkv", ffmpegMatroskaMuxer()), " ")
	want := "-nostdin -hide_banner -y -i file:/in.ts -map 0 -c copy -map_metadata 0 -map_chapters 0 -disposition:0 +0 -f matroska file:/out.mkv"
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	got = strings.Join(ffmpegRemuxArgs("/in.mkv", "/out.mp4", ffmpegMP4Muxer()), " ")
	want = "-nostdin -hide_banner -y -i file:/in.mkv -map 0 -c copy -map_metadata 0 -map_chapters 0 -disposition:0 +0 -f mp4 -movflags +faststart file:/out.mp4"
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
}

func TestRemuxWritesTheClaimedFile(t *testing.T) {
	for _, c := range []Container{ContainerMatroska, ContainerMP4} {
		t.Run(string(c), func(t *testing.T) {
			s := fakeSet(t)
			t.Setenv(envProbe, mp4Safe)
			r := remuxFixture(t, c)
			before, _ := os.Stat(r.Out)
			res, err := s.Remux(context.Background(), r)
			if err != nil {
				t.Fatal(err)
			}
			after, _ := os.Stat(r.Out)
			if b, _ := os.ReadFile(r.Out); string(b) != "REMUX:"+string(c)+":MEDIA bytes" || !os.SameFile(before, after) {
				t.Fatalf("output %q, same file %v", b, os.SameFile(before, after))
			}
			if !strings.Contains(res.Messages, "harmless warning") {
				t.Fatalf("messages %q", res.Messages)
			}
			if b, _ := os.ReadFile(r.In); string(b) != "MEDIA bytes" {
				t.Fatal("the source changed")
			}
		})
	}
}

// A failed remux leaves the claimed output to the caller that claimed it,
// which discards it by its own rule (fix.Claim.Discard): the primitive
// removes no file.
func TestRemuxFailureLeavesTheClaimToItsOwner(t *testing.T) {
	for _, mode := range []string{"remux_fail", "no_output"} {
		t.Run(mode, func(t *testing.T) {
			s := fakeSet(t)
			t.Setenv(envMode, mode)
			r := remuxFixture(t, ContainerMatroska)
			_, err := s.Remux(context.Background(), r)
			var te *ToolError
			if !errors.As(err, &te) || te.Tool != FFmpeg {
				t.Fatalf("want an ffmpeg tool error, got %v", err)
			}
			if mode == "remux_fail" && !strings.Contains(err.Error(), "Could not write header") {
				t.Fatalf("stderr not kept: %v", err)
			}
			if mode == "no_output" && !strings.Contains(err.Error(), "wrote no file") {
				t.Fatalf("got %v", err)
			}
			if _, err := os.Lstat(r.Out); err != nil {
				t.Fatalf("the primitive removed the caller's claim: %v", err)
			}
			if b, _ := os.ReadFile(r.In); string(b) != "MEDIA bytes" {
				t.Fatal("the source changed")
			}
		})
	}
}

func TestRemuxMissingTools(t *testing.T) {
	var nilSet *Set
	if _, err := nilSet.Remux(context.Background(), remuxFixture(t, ContainerMatroska)); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("nil set: %v", err)
	}
	s := fakeSet(t)
	s.FFmpegPath = ""
	r := remuxFixture(t, ContainerMatroska)
	if _, err := s.Remux(context.Background(), r); !errors.Is(err, ErrToolMissing) || !strings.Contains(err.Error(), FFmpeg) {
		t.Fatalf("no ffmpeg: %v", err)
	}
	if _, err := os.Lstat(r.Out); err != nil {
		t.Fatal("a refusal before the spec was checked removed the output")
	}
	s = fakeSet(t)
	s.FFprobePath = ""
	if _, err := s.Remux(context.Background(), remuxFixture(t, ContainerMP4)); !errors.Is(err, ErrToolMissing) || !strings.Contains(err.Error(), FFprobe) {
		t.Fatalf("MP4 without ffprobe: %v", err)
	}
}

func TestRemuxMP4Refusals(t *testing.T) {
	for name, tc := range map[string]struct{ json, want string }{
		"attachment": {`{"streams":[{"index":0,"codec_type":"video","codec_name":"h264"},
			{"index":3,"codec_type":"attachment","codec_name":"ttf"}],"format":{"format_name":"matroska,webm"}}`,
			"stream 3 is an attachment (ttf)"},
		"srt": {`{"streams":[{"index":0,"codec_type":"video","codec_name":"h264"},
			{"index":2,"codec_type":"subtitle","codec_name":"subrip"}],"format":{"format_name":"matroska,webm"}}`,
			"stream 2 is a subrip subtitle"},
		"ass": {`{"streams":[{"index":4,"codec_type":"subtitle","codec_name":"ass"}],"format":{"format_name":"matroska,webm"}}`,
			"stream 4 is a ass subtitle"},
		"dolby vision": {"", "stream 0 carries a Dolby Vision configuration record"}, // the default fake probe
		"pgs": {`{"streams":[{"index":0,"codec_type":"video","codec_name":"hevc"},
			{"index":2,"codec_type":"subtitle","codec_name":"hdmv_pgs_subtitle"}],"format":{"format_name":"matroska,webm"}}`,
			"stream 2 is a hdmv_pgs_subtitle subtitle"},
		"unnamed codec": {`{"streams":[{"index":1,"codec_type":"subtitle"}],"format":{"format_name":"matroska,webm"}}`,
			"stream 1 is a unknown codec subtitle"},
	} {
		t.Run(name, func(t *testing.T) {
			s := fakeSet(t)
			if tc.json != "" {
				t.Setenv(envProbe, tc.json)
			}
			pids := t.TempDir()
			t.Setenv(envPids, pids)
			r := remuxFixture(t, ContainerMP4)
			_, err := s.Remux(context.Background(), r)
			if !errors.Is(err, ErrRemuxRefused) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if _, err := os.Stat(filepath.Join(pids, FFmpeg+".pid")); err == nil {
				t.Fatal("ffmpeg ran although the remux was refused")
			}
			if _, err := os.Lstat(r.Out); err != nil {
				t.Fatalf("the primitive removed the caller's claim: %v", err)
			}
		})
	}
	// Matroska carries all of these: no probe, no refusal.
	s := fakeSet(t)
	if _, err := s.Remux(context.Background(), remuxFixture(t, ContainerMatroska)); err != nil {
		t.Fatalf("Matroska refused: %v", err)
	}
}

func TestRemuxRefusesBadSpecs(t *testing.T) {
	s := fakeSet(t)
	for name, edit := range map[string]func(*RemuxSpec){
		"relative output":   func(r *RemuxSpec) { r.Out = "out.mkv" },
		"relative input":    func(r *RemuxSpec) { r.In = "in.ts" },
		"unclean path":      func(r *RemuxSpec) { r.In = filepath.Dir(r.In) + "/../x/in.ts" },
		"unknown container": func(r *RemuxSpec) { r.Container = "avi" },
		"empty container":   func(r *RemuxSpec) { r.Container = "" },
		"missing input":     func(r *RemuxSpec) { r.In = filepath.Join(filepath.Dir(r.In), "nope.ts") },
		"output not empty":  func(r *RemuxSpec) { os.WriteFile(r.Out, []byte("published copy"), 0o600) },
		"output missing":    func(r *RemuxSpec) { os.Remove(r.Out) },
		"same path":         func(r *RemuxSpec) { r.In = r.Out },
		"output is a dir":   func(r *RemuxSpec) { os.Remove(r.Out); os.Mkdir(r.Out, 0o700) },
	} {
		r := remuxFixture(t, ContainerMatroska)
		edit(&r)
		before, _ := os.ReadFile(r.Out)
		if _, err := s.Remux(context.Background(), r); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if name == "output not empty" {
			if after, _ := os.ReadFile(r.Out); string(after) != string(before) {
				t.Errorf("%s: a file that was not the claim was touched", name)
			}
		}
	}
}

func TestRemuxCancel(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "hang")
	r := remuxFixture(t, ContainerMatroska)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.Remux(ctx, r); err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("cancel took too long")
	}
	if _, err := os.Lstat(r.Out); err != nil {
		t.Fatalf("the primitive removed the caller's claim: %v", err)
	}
}
