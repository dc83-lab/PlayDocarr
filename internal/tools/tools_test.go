package tools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/dovi"
)

// fakeSet links the test binary as "ffmpeg" and "dovi_tool" in a temp dir
// and locates them the way production does, through the environment.
func fakeSet(t *testing.T) *Set {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for _, n := range []string{FFmpeg, DoviTool, FFprobe, MKVMerge, MKVPropEdit, HDR10PlusTool} {
		if err := os.Symlink(self, filepath.Join(bin, n)); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{EnvFFmpeg: filepath.Join(bin, FFmpeg), EnvDoviTool: filepath.Join(bin, DoviTool),
		EnvFFprobe: filepath.Join(bin, FFprobe), EnvMKVMerge: filepath.Join(bin, MKVMerge),
		EnvMKVPropEdit: filepath.Join(bin, MKVPropEdit), EnvHDR10PlusTool: filepath.Join(bin, HDR10PlusTool)}
	s := Locate(func(k string) string { return env[k] })
	if !s.Ready() {
		t.Fatalf("fake tools not found: %+v", s)
	}
	return s
}

// fixture makes a media file and an empty scratch directory.
func fixture(t *testing.T, name string) (media, scratch string) {
	t.Helper()
	root := t.TempDir()
	media = filepath.Join(root, name)
	if err := os.WriteFile(media, []byte("MEDIA bytes"), 0o400); err != nil {
		t.Fatal(err)
	}
	scratch = filepath.Join(root, "scratch")
	if err := os.Mkdir(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	return media, scratch
}

func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Fatalf("scratch directory not empty: %v", ents)
	}
}

func TestAnalyseHappyPath(t *testing.T) {
	s := fakeSet(t)
	cases := []struct {
		mode    string
		profile int
		layer   dovi.Layer
		loss    string
	}{
		{"mel", 7, dovi.LayerMEL, dovi.LossNone},
		{"fel", 7, dovi.LayerFEL, dovi.LossPicture},
		{"p8", 8, dovi.LayerNone, dovi.LossUnknown},
	}
	for _, c := range cases {
		t.Run(c.mode, func(t *testing.T) {
			t.Setenv(envMode, c.mode)
			media, scratch := fixture(t, "film.mkv")
			sum, err := s.AnalyseDV(context.Background(), media, scratch)
			if err != nil {
				t.Fatal(err)
			}
			if sum.Profile != c.profile || sum.Layer != c.layer || sum.Frames <= 0 {
				t.Fatalf("summary %+v", sum)
			}
			if loss, _ := sum.P7ToP81Loss(); loss != c.loss {
				t.Fatalf("loss %s, want %s", loss, c.loss)
			}
			assertEmpty(t, scratch)
			if b, err := os.ReadFile(media); err != nil || string(b) != "MEDIA bytes" {
				t.Fatalf("media file changed: %q %v", b, err)
			}
		})
	}
}

func TestAwkwardPaths(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "mel")
	for _, name := range []string{"a film with spaces.mkv", `it's "quoted".mkv`, "-leading-dash.mkv", "colon:name.mkv", "$(touch pwned).mkv"} {
		media, scratch := fixture(t, name)
		if _, err := s.AnalyseDV(context.Background(), media, scratch); err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		assertEmpty(t, scratch)
	}
	// A relative path starting with a dash, from inside its directory.
	media, scratch := fixture(t, "-dash.mkv")
	t.Chdir(filepath.Dir(media))
	if _, err := s.AnalyseDV(context.Background(), "-dash.mkv", scratch); err != nil {
		t.Fatalf("relative dash path: %v", err)
	}
	if _, err := os.Stat("pwned"); err == nil {
		t.Fatal("a file name was run by a shell")
	}
}

func TestFFmpegFails(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "ffmpeg_fail")
	media, scratch := fixture(t, "film.mkv")
	// dovi_tool also fails (its input is cut short) and is often reaped
	// first; the cause must still be ffmpeg, every time.
	var te *ToolError
	for i := range 25 {
		_, err := s.AnalyseDV(context.Background(), media, scratch)
		if !errors.As(err, &te) || te.Tool != FFmpeg {
			t.Fatalf("run %d: want an ffmpeg error first, got %v", i, err)
		}
	}
	if len(te.Stderr) > stderrLimit || !strings.HasSuffix(te.Stderr, "last ffmpeg line") {
		t.Fatalf("stderr not the bounded tail: %d bytes, ends %q", len(te.Stderr), te.Stderr[max(0, len(te.Stderr)-40):])
	}
	if !strings.HasPrefix(te.Stderr, "decoder line") {
		t.Fatalf("tail does not start on a whole line: %q", te.Stderr[:40])
	}
	assertEmpty(t, scratch)
}

func TestDoviToolFailsFirst(t *testing.T) {
	s := fakeSet(t)
	for _, mode := range []string{"dovi_fail_early", "dovi_fail_early_epipe"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv(envMode, mode)
			media, scratch := fixture(t, "film.mkv")
			for i := range 10 {
				_, err := s.AnalyseDV(context.Background(), media, scratch)
				var te *ToolError
				if !errors.As(err, &te) || te.Tool != DoviTool {
					t.Fatalf("run %d: want the dovi_tool error first, got %v", i, err)
				}
			}
			assertEmpty(t, scratch)
		})
	}
}

func TestFFmpegFailsAlthoughMetadataWasWritten(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "ffmpeg_fail_dovi_ok")
	media, scratch := fixture(t, "film.mkv")
	if _, err := s.AnalyseDV(context.Background(), media, scratch); err == nil {
		t.Fatal("a failed ffmpeg must fail the analysis even when dovi_tool wrote a file")
	}
	assertEmpty(t, scratch)
}

func TestDoviToolFails(t *testing.T) {
	s := fakeSet(t)
	for _, mode := range []string{"dovi_fail", "info_fail", "no_output"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv(envMode, mode)
			media, scratch := fixture(t, "film.mkv")
			_, err := s.AnalyseDV(context.Background(), media, scratch)
			var te *ToolError
			if !errors.As(err, &te) || te.Tool != DoviTool {
				t.Fatalf("want a dovi_tool error, got %v", err)
			}
			if mode != "no_output" && te.Stderr == "" {
				t.Fatalf("stderr missing from %v", err)
			}
			assertEmpty(t, scratch)
		})
	}
}

func TestSummaryUnreadable(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "garbage")
	media, scratch := fixture(t, "film.mkv")
	_, err := s.AnalyseDV(context.Background(), media, scratch)
	if err == nil || !strings.Contains(err.Error(), "summary unreadable") {
		t.Fatalf("want an unreadable-summary error, got %v", err)
	}
	assertEmpty(t, scratch)
}

func TestCancelledMidRun(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "hang")
	pids := t.TempDir()
	t.Setenv(envPids, pids)
	media, scratch := fixture(t, "film.mkv")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		_, err := s.AnalyseDV(ctx, media, scratch)
		errc <- err
	}()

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
		t.Fatal("AnalyseDV did not return after cancellation")
	}
	for _, pid := range running {
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("child %d still exists after cancellation (%v)", pid, err)
		}
	}
	assertEmpty(t, scratch)
}

func TestRefusesWhatIsNotARegularFile(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "mel")
	media, scratch := fixture(t, "film.mkv")
	for _, p := range []string{filepath.Dir(media), filepath.Join(filepath.Dir(media), "missing.mkv"), ""} {
		if _, err := s.AnalyseDV(context.Background(), p, scratch); err == nil {
			t.Fatalf("accepted %q", p)
		}
	}
	if _, err := s.AnalyseDV(context.Background(), media, filepath.Join(scratch, "nope")); err == nil {
		t.Fatal("accepted a missing scratch directory")
	}
	assertEmpty(t, scratch)
}

func TestMissingToolIsAStateNotACrash(t *testing.T) {
	env := map[string]string{EnvFFmpeg: "dpd-no-such-ffmpeg", EnvDoviTool: "/nonexistent/dovi_tool",
		EnvFFprobe: "/nonexistent/ffprobe", EnvMKVMerge: "/nonexistent/mkvmerge", EnvMKVPropEdit: "/nonexistent/mkvpropedit",
		EnvHDR10PlusTool: "/nonexistent/hdr10plus_tool"}
	s := Locate(func(k string) string { return env[k] })
	if s.Ready() {
		t.Fatal("missing tools reported ready")
	}
	for _, st := range s.Available(context.Background()) {
		if st.Found || st.Path != "" || st.Error == "" {
			t.Fatalf("%+v", st)
		}
	}
	media, scratch := fixture(t, "film.mkv")
	if _, err := s.AnalyseDV(context.Background(), media, scratch); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("want ErrToolMissing, got %v", err)
	}
	var nilSet *Set
	if _, err := nilSet.AnalyseDV(context.Background(), media, scratch); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("nil set: %v", err)
	}
}

func TestAvailableReportsVersions(t *testing.T) {
	s := fakeSet(t)
	got := map[string]Status{}
	for _, st := range s.Available(context.Background()) {
		got[st.Name] = st
	}
	if st := got[FFmpeg]; !st.Found || st.Version != "ffmpeg version 7.1-fake Copyright (c) the fake authors" || st.Path == "" {
		t.Fatalf("%+v", st)
	}
	if st := got[DoviTool]; !st.Found || st.Version != "dovi_tool 2.3.4" {
		t.Fatalf("%+v", st)
	}
	if st := got[FFprobe]; !st.Found || st.Version != "ffprobe version 8.0-fake Copyright (c) the fake authors" {
		t.Fatalf("%+v", st)
	}
	if st := got[MKVMerge]; !st.Found || st.Version != "mkvmerge v103.0 ('Fake Release') 64-bit" {
		t.Fatalf("%+v", st)
	}
	if st := got[MKVPropEdit]; !st.Found || st.Version != "mkvpropedit v103.0 ('Fake Release') 64-bit" {
		t.Fatalf("%+v", st)
	}
	if !s.FixReady() {
		t.Fatal("fix tools not ready")
	}
	s.MKVPropEditPath = ""
	if s.FixReady() {
		t.Fatal("fix ready without mkvpropedit")
	}
}

func TestToolVersionsNamesEveryFoundTool(t *testing.T) {
	s := fakeSet(t)
	got, err := s.ToolVersions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 || got[FFmpeg] != "ffmpeg version 7.1-fake Copyright (c) the fake authors" || got[DoviTool] != "dovi_tool 2.3.4" {
		t.Fatalf("%v", got)
	}
	// A tool that was not found is left out; one that was found but does
	// not run is an error, never an empty version.
	s.HDR10PlusToolPath = ""
	if got, err := s.ToolVersions(context.Background()); err != nil || len(got) != 5 || got[HDR10PlusTool] != "" {
		t.Fatalf("%v %v", got, err)
	}
	s.DoviToolPath = filepath.Join(t.TempDir(), "dovi_tool-gone")
	if got, err := s.ToolVersions(context.Background()); err == nil || got != nil {
		t.Fatalf("a tool that does not run: %v %v", got, err)
	}
	var nilSet *Set
	if _, err := nilSet.ToolVersions(context.Background()); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("nil set: %v", err)
	}
}

func TestDefaultsAreLookedUpOnPath(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for _, n := range []string{FFmpeg, DoviTool} {
		if err := os.Symlink(self, filepath.Join(bin, n)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	s := Locate(func(string) string { return "" })
	if s.FFmpegPath != filepath.Join(bin, FFmpeg) || s.DoviToolPath != filepath.Join(bin, DoviTool) {
		t.Fatalf("%+v", s)
	}
}

func TestTailKeepsWholeLastLines(t *testing.T) {
	tb := newTail()
	if _, err := tb.Write([]byte(strings.Repeat("x", 3000) + "\nend\n")); err != nil {
		t.Fatal(err)
	}
	if got := tb.String(); got != "end" {
		t.Fatalf("%q", got)
	}
	small := newTail()
	_, _ = small.Write([]byte("one\ntwo\n"))
	if small.String() != "one\ntwo" {
		t.Fatalf("%q", small.String())
	}
}

func TestScratchNamesMatchTheCleanupPattern(t *testing.T) {
	name, err := randomName()
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := filepath.Match(ScratchGlob, name+".rpu.bin"); !ok {
		t.Fatalf("%s does not match %s: the start-up cleanup would miss it", name, ScratchGlob)
	}
}

// A cancelled ffmpeg (we stop it once dovi_tool failed) may still exit with
// a status of its own; dovi_tool stays the cause either way.
func TestPipeErrorBlamesDoviToolWhenFFmpegWasCancelled(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 1")
	_ = cmd.Run()
	ff := pipeResult{tool: FFmpeg, err: context.Canceled, tail: newTail()}
	dv := pipeResult{tool: DoviTool, err: errors.New("exit status 2"), tail: newTail()}
	var te *ToolError
	if err := pipeError(ff, dv, cmd.ProcessState); !errors.As(err, &te) || te.Tool != DoviTool {
		t.Fatalf("want dovi_tool first, got %v", err)
	}
	ff.err = errors.New("exit status 1")
	if err := pipeError(ff, dv, cmd.ProcessState); !errors.As(err, &te) || te.Tool != FFmpeg {
		t.Fatalf("an ffmpeg that failed on its own is the cause, got %v", err)
	}
}
