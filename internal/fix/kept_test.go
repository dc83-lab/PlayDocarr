package fix

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// keptSetup is setup with the job keeping its conversion under the fix id
// "fix1", and a hook that tells when the converted stream's sum is ready.
func keptSetup(t *testing.T) (*fakeTools, Job, <-chan struct{}) {
	t.Helper()
	f, j := setup(t)
	j.Keep = "fix1"
	hashed := make(chan struct{}, 8)
	prev := hashConverted
	hashConverted = func(ctx context.Context, p string) (string, int64, error) {
		defer func() { hashed <- struct{}{} }()
		return hashFile(ctx, p)
	}
	t.Cleanup(func() { hashConverted = prev })
	return f, j, hashed
}

func keptDir(t *testing.T, j Job) string {
	t.Helper()
	d, err := KeptDir(j.ScratchRoot, j.Keep)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// stopAtMux runs one attempt of j that stops (as for playback) when its mux
// starts, once the converted stream's sum is ready.
func stopAtMux(t *testing.T, f *fakeTools, j Job, hashed <-chan struct{}) Result {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onMux = func() {
		<-hashed
		cancel()
	}
	f.muxErr = context.Canceled // mkvmerge killed by the stop
	defer func() { f.onMux, f.muxErr = nil, nil }()
	res, err := Run(ctx, f, j)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped attempt: %v", err)
	}
	return res
}

// assertNothingKept: the scratch root is empty (no kept folder, no job
// folder) and the original untouched.
func assertNothingKept(t *testing.T, j Job) {
	t.Helper()
	assertClean(t, j)
}

func TestStoppedConversionIsKeptAndReused(t *testing.T) {
	f, j, hashed := keptSetup(t)
	j.ID = "fix1-1"
	stopAtMux(t, f, j, hashed)
	dir := keptDir(t, j)
	if es, _ := os.ReadDir(j.ScratchRoot); len(es) != 1 || es[0].Name() != filepath.Base(dir) {
		t.Fatalf("scratch after the stop: %v", es)
	}
	if b, err := os.ReadFile(filepath.Join(dir, keptStreamName)); err != nil || string(b) != "P81" {
		t.Fatalf("kept stream: %q %v", b, err)
	}
	m, ok := readKeptManifest(dir)
	if !ok || m.Original != j.Original || m.Recipe != RecipeP7ToP81 || m.Timeline == nil || m.Digest == nil ||
		m.StreamSize != 3 || m.Stamp.Size != j.ExpectSize || m.Tools[tools.DoviTool] != "dovi_tool 2.3.4" {
		t.Fatalf("manifest: %+v", m)
	}
	if names := libraryNames(t, j); len(names) != 1 {
		t.Fatalf("library after the stop: %v", names)
	}

	// The next attempt converts nothing and reads the original's timeline
	// and digest from the kept folder; the copy is still verified in full.
	j.ID = "fix1-2"
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	if f.converts != 1 || f.origPairedReads != 1 || f.copyPairedReads != 1 || !res.Report.OK() || len(res.Report.Checks) != 9 {
		t.Fatalf("converts %d, original reads %d, copy reads %d, report %+v", f.converts, f.origPairedReads, f.copyPairedReads, res.Report)
	}
	if f.muxed.Video != filepath.Join(dir, keptStreamName) {
		t.Fatalf("muxed from %s", f.muxed.Video)
	}
	if got := stageNames(res.Stages); !slices.Equal(got, []string{StageReuse, StageMux, StageVerify, StageHash, StagePublish}) {
		t.Fatalf("stages %v", got)
	}
	if res.PeakScratchBytes < 3 {
		t.Fatalf("the kept stream is not counted as scratch: %d", res.PeakScratchBytes)
	}
	// Published: the kept folder is gone with the job's own.
	assertNothingKept(t, j)
}

func TestStopDuringTheOriginalsReadKeepsTheStreamAlone(t *testing.T) {
	f, j, hashed := keptSetup(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.onOrigRead = func() {
		<-hashed
		cancel()
	}
	f.origPairedErr = context.Canceled
	if _, err := Run(ctx, f, j); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped attempt: %v", err)
	}
	m, ok := readKeptManifest(keptDir(t, j))
	if !ok || m.Timeline != nil || m.Digest != nil || m.StreamSize != 3 {
		t.Fatalf("manifest: %+v", m)
	}
	// The next attempt reads the original again but does not convert.
	f.onOrigRead, f.origPairedErr = nil, nil
	j.ID = "a2"
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	if f.converts != 1 || f.origPairedReads != 2 {
		t.Fatalf("converts %d, original reads %d", f.converts, f.origPairedReads)
	}
	if got := stageNames(res.Stages); !slices.Equal(got, []string{StageReuse, StageRead, StageMux, StageVerify, StageHash, StagePublish}) {
		t.Fatalf("stages %v", got)
	}
	assertNothingKept(t, j)
}

// A reused attempt stopped again keeps the same outputs, and the read it
// finished this time is added.
func TestReusedAttemptStoppedAgainStaysKept(t *testing.T) {
	f, j, hashed := keptSetup(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.onOrigRead = func() {
		<-hashed
		cancel()
	}
	f.origPairedErr = context.Canceled
	if _, err := Run(ctx, f, j); !errors.Is(err, context.Canceled) {
		t.Fatalf("first stop: %v", err)
	}
	f.onOrigRead, f.origPairedErr = nil, nil
	j.ID = "a2"
	ctx, cancel = context.WithCancel(context.Background())
	f.onMux = cancel // nothing to hash: the stream was kept already
	f.muxErr = context.Canceled
	if _, err := Run(ctx, f, j); !errors.Is(err, context.Canceled) {
		t.Fatalf("second stop: %v", err)
	}
	m, ok := readKeptManifest(keptDir(t, j))
	if !ok || m.Timeline == nil || m.Digest == nil || m.StreamSize != 3 {
		t.Fatalf("manifest after the second stop: %+v", m)
	}
	f.onMux, f.muxErr = nil, nil
	j.ID = "a3"
	if _, err := Run(context.Background(), f, j); err != nil {
		t.Fatal(err)
	}
	if f.converts != 1 || f.origPairedReads != 2 {
		t.Fatalf("converts %d, original reads %d", f.converts, f.origPairedReads)
	}
	assertNothingKept(t, j)
}

// Anything that differs from the manifest discards the kept outputs: the
// next attempt converts and reads again, and nothing stays behind.
func TestKeptConversionIsNotReusedWhenAnythingChanged(t *testing.T) {
	cases := map[string]func(t *testing.T, f *fakeTools, j *Job){
		"mtime": func(t *testing.T, f *fakeTools, j *Job) {
			later := j.ExpectModTime.Add(time.Hour)
			if err := os.Chtimes(j.Original, later, later); err != nil {
				t.Fatal(err)
			}
			j.ExpectModTime = later
		},
		"size": func(t *testing.T, f *fakeTools, j *Job) {
			// A file put in its place under the same name, same mtime.
			if err := os.WriteFile(j.Original, []byte("original film, longer"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(j.Original, j.ExpectModTime, j.ExpectModTime); err != nil {
				t.Fatal(err)
			}
			j.ExpectSize = int64(len("original film, longer"))
		},
		"tool version": func(t *testing.T, f *fakeTools, j *Job) {
			f.versions[tools.DoviTool] = "dovi_tool 2.4.0"
		},
		"tool added": func(t *testing.T, f *fakeTools, j *Job) {
			f.versions[tools.HDR10PlusTool] = "hdr10plus_tool 1.7.0"
		},
		"stream altered": func(t *testing.T, f *fakeTools, j *Job) {
			if err := os.WriteFile(filepath.Join(keptDir(t, *j), keptStreamName), []byte("P82"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"stream gone": func(t *testing.T, f *fakeTools, j *Job) {
			if err := os.Remove(filepath.Join(keptDir(t, *j), keptStreamName)); err != nil {
				t.Fatal(err)
			}
		},
		"manifest broken": func(t *testing.T, f *fakeTools, j *Job) {
			if err := os.WriteFile(filepath.Join(keptDir(t, *j), keptManifestName), []byte(`{"format":1,`), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"manifest gone": func(t *testing.T, f *fakeTools, j *Job) {
			if err := os.Remove(filepath.Join(keptDir(t, *j), keptManifestName)); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f, j, hashed := keptSetup(t)
			stopAtMux(t, f, j, hashed)
			change(t, f, &j)
			j.ID = "a2"
			res, err := Run(context.Background(), f, j)
			if err != nil {
				t.Fatal(err)
			}
			if f.converts != 2 || f.origPairedReads != 2 {
				t.Fatalf("converts %d, original reads %d", f.converts, f.origPairedReads)
			}
			if f.muxed.Video == filepath.Join(keptDir(t, j), keptStreamName) {
				t.Fatal("muxed from the discarded stream")
			}
			if got := stageNames(res.Stages); !slices.Contains(got, StageConvert) {
				t.Fatalf("stages %v", got)
			}
			if es, _ := os.ReadDir(j.ScratchRoot); len(es) != 0 {
				t.Fatalf("scratch left: %v", es)
			}
		})
	}
}

// Every end but a stop removes the kept outputs: a copy that fails its
// checks, a tool error, a stop before the convert finished, and a job that
// keeps nothing never makes the folder.
func TestKeptConversionIsRemovedOnEveryOtherEnd(t *testing.T) {
	t.Run("verification failed after a reuse", func(t *testing.T) {
		f, j, hashed := keptSetup(t)
		stopAtMux(t, f, j, hashed)
		f.framesDiffer = true
		j.ID = "a2"
		if _, err := Run(context.Background(), f, j); !errors.Is(err, ErrNotVerified) {
			t.Fatalf("got %v", err)
		}
		assertNothingKept(t, j)
	})
	t.Run("mux failed", func(t *testing.T) {
		f, j, _ := keptSetup(t)
		f.muxErr = errors.New("mkvmerge: exit 2")
		if _, err := Run(context.Background(), f, j); err == nil {
			t.Fatal("no error")
		}
		assertNothingKept(t, j)
	})
	t.Run("stopped before the convert finished", func(t *testing.T) {
		f, j, _ := keptSetup(t)
		ctx, cancel := context.WithCancel(context.Background())
		f.convertHook = func() error {
			cancel()
			return context.Canceled
		}
		if _, err := Run(ctx, f, j); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
		assertNothingKept(t, j)
	})
	t.Run("stopped before the sum was ready", func(t *testing.T) {
		f, j, _ := keptSetup(t)
		// The sum takes until the stop: a stream without one is not kept.
		hashConverted = func(ctx context.Context, _ string) (string, int64, error) {
			<-ctx.Done()
			return "", 0, ctx.Err()
		}
		ctx, cancel := context.WithCancel(context.Background())
		f.onMux = cancel
		f.muxErr = context.Canceled
		if _, err := Run(ctx, f, j); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
		assertNothingKept(t, j)
	})
	t.Run("the original changed during the attempt", func(t *testing.T) {
		f, j, hashed := keptSetup(t)
		ctx, cancel := context.WithCancel(context.Background())
		f.onMux = func() {
			<-hashed
			later := j.ExpectModTime.Add(time.Hour)
			if err := os.Chtimes(j.Original, later, later); err != nil {
				t.Error(err)
			}
			cancel()
		}
		f.muxErr = context.Canceled
		if _, err := Run(ctx, f, j); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
		if es, _ := os.ReadDir(j.ScratchRoot); len(es) != 0 {
			t.Fatalf("scratch left: %v", es)
		}
	})
	t.Run("a job that keeps nothing", func(t *testing.T) {
		f, j, hashed := keptSetup(t)
		j.Keep = ""
		ctx, cancel := context.WithCancel(context.Background())
		f.onMux = cancel
		f.muxErr = context.Canceled
		if _, err := Run(ctx, f, j); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
		select {
		case <-hashed:
			t.Fatal("a job that keeps nothing hashed its stream")
		default:
		}
		assertNothingKept(t, j)
	})
	t.Run("tool versions unreadable", func(t *testing.T) {
		f, j, hashed := keptSetup(t)
		stopAtMux(t, f, j, hashed)
		f.versionsErr = errors.New("dovi_tool does not run")
		j.ID = "a2"
		ctx, cancel := context.WithCancel(context.Background())
		f.onMux = cancel
		f.muxErr = context.Canceled
		if _, err := Run(ctx, f, j); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
		if f.converts != 2 {
			t.Fatalf("converts %d", f.converts)
		}
		assertNothingKept(t, j)
	})
}

// A manifest kept by another recipe, or one missing a field, is not reused.
func TestKeptManifestMustMatchEveryField(t *testing.T) {
	start := keptManifest{Format: keptFormat, Original: "/lib/Film/Film.mkv", Recipe: RecipeP7ToP81,
		RecipeRevision: RecipeRevision(RecipeP7ToP81), Stamp: originalStamp{Device: 1, Inode: 2, Size: 3, MTimeNanos: 4, CTimeNanos: 5}, Tools: map[string]string{"ffmpeg": "8"}}
	k := &keeper{start: start}
	good := start
	good.StreamSHA256, good.StreamSize = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", 10
	if !k.matches(&good) {
		t.Fatal("a matching manifest is refused")
	}
	for name, change := range map[string]func(m *keptManifest){
		"recipe":      func(m *keptManifest) { m.Recipe = RecipeHDR10PlusToHDR10 },
		"revision":    func(m *keptManifest) { m.RecipeRevision++ },
		"no revision": func(m *keptManifest) { m.RecipeRevision = 0 },
		"original":    func(m *keptManifest) { m.Original = "/lib/Film/Other.mkv" },
		"device":      func(m *keptManifest) { m.Stamp.Device++ },
		"inode":       func(m *keptManifest) { m.Stamp.Inode++ },
		"ctime":       func(m *keptManifest) { m.Stamp.CTimeNanos++ },
		"format":      func(m *keptManifest) { m.Format++ },
		"tool gone":   func(m *keptManifest) { m.Tools = map[string]string{} },
		"no sum":      func(m *keptManifest) { m.StreamSHA256 = "" },
		"empty":       func(m *keptManifest) { m.StreamSize = 0 },
		"half a read": func(m *keptManifest) { m.Timeline = &verify.Timeline{} },
	} {
		m := good
		m.Tools = maps.Clone(good.Tools)
		change(&m)
		if k.matches(&m) {
			t.Errorf("%s: reused", name)
		}
	}
}

func TestKeptDirNamesTheFix(t *testing.T) {
	if d, err := KeptDir("/scratch", "0a1b2c3d4e5f"); err != nil || d != "/scratch/dpd-kept-0a1b2c3d4e5f" {
		t.Fatalf("%s %v", d, err)
	}
	if _, err := KeptDir("/scratch", "../x"); !errors.Is(err, ErrBadName) {
		t.Fatalf("got %v", err)
	}
}
