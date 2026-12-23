package fix

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/tools"
)

// meddled is a toolbox that lets a test touch the original while it is read for
// the conversion.
type meddled struct {
	*fakeTools
	meddle func()
}

func (m meddled) Mux(ctx context.Context, s tools.MuxSpec) (tools.MuxResult, error) {
	if m.meddle != nil {
		m.meddle()
	}
	return m.fakeTools.Mux(ctx, s)
}

// rewriteKeepingTime changes the first byte in place and puts the time back.
func rewriteKeepingTime(t *testing.T, p string) {
	t.Helper()
	time.Sleep(20 * time.Millisecond) // past the kernel's timestamp step
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte{'!'}, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
}

// A copy that will wait carries the SHA-256 of the original it was made from,
// when nothing touched that file from the start to the end; the fix itself never
// fails for want of it. No other job reads the original whole for it.
func TestRunHashesTheOriginalOnlyForACopyThatWaits(t *testing.T) {
	for name, c := range map[string]struct {
		ask     bool
		during  func(t *testing.T, p string)                       // while the copy is made
		reading func(t *testing.T, p string, f *os.File) io.Reader // instead of the plain read
		want    bool
		reads   int
	}{
		"waits":                         {ask: true, want: true, reads: 1},
		"any other":                     {ask: false, want: false, reads: 0},
		"changed during the conversion": {ask: true, during: rewriteKeepingTime},
		"linked during the conversion": {ask: true, during: func(t *testing.T, p string) {
			time.Sleep(20 * time.Millisecond)
			if err := os.Link(p, t.TempDir()+"/seed"); err != nil {
				t.Fatal(err)
			}
		}},
		"changed while it is hashed": {ask: true, reads: 1, reading: func(t *testing.T, p string, f *os.File) io.Reader {
			rewriteKeepingTime(t, p)
			return f
		}},
		"short read": {ask: true, reads: 1, reading: func(_ *testing.T, _ string, f *os.File) io.Reader { return io.LimitReader(f, 1) }},
		"read error": {ask: true, reads: 1, reading: func(*testing.T, string, *os.File) io.Reader {
			return io.MultiReader(strings.NewReader("x"), errReader{})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f, j := setup(t)
			j.HashOriginal = c.ask
			before := sha256Hex(t, j.Original)
			reads := 0
			prev := originalReader
			originalReader = func(f *os.File) io.Reader {
				reads++
				if c.reading != nil {
					return c.reading(t, j.Original, f)
				}
				return f
			}
			t.Cleanup(func() { originalReader = prev })
			var got Candidate
			j.BeforePublish = func(cand Candidate) error { got = cand; return nil }
			tb := meddled{fakeTools: f}
			if c.during != nil {
				tb.meddle = func() { c.during(t, j.Original) }
			}
			res, err := Run(context.Background(), tb, j)
			if err != nil || res.Sibling == "" {
				t.Fatalf("the fix did not go on: %v", err)
			}
			want := ""
			if c.want {
				want = before
			}
			if got.OriginalHash != want || reads != c.reads {
				t.Fatalf("hash %q, want %q; %d whole reads, want %d", got.OriginalHash, want, reads, c.reads)
			}
		})
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("input/output error") }

func TestRunStoppedWhileTheOriginalIsHashed(t *testing.T) {
	f, j := setup(t)
	j.HashOriginal = true
	ctx, cancel := context.WithCancel(context.Background())
	prev := originalReader
	originalReader = func(f *os.File) io.Reader { cancel(); return f }
	t.Cleanup(func() { originalReader = prev })
	j.Publish = func(string, string, string, fsops.Identity) (bool, error) { t.Error("published"); return false, nil }
	if _, err := Run(ctx, f, j); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	assertClean(t, j)
}
