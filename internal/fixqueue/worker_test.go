package fixqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/lane"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/seeding"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/verify"
	"github.com/dc83-lab/playdocarr/internal/work"
)

type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters map[int]waiter
	next    int
}

type waiter struct {
	at time.Time
	c  chan time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) (<-chan time.Time, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	id := c.next
	c.next++
	c.waiters[id] = waiter{c.now.Add(d), ch}
	return ch, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.waiters, id)
	}
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for id, w := range c.waiters {
		if !w.at.After(c.now) {
			w.c <- c.now
			delete(c.waiters, id)
		}
	}
}

func (c *fakeClock) Waiters() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiters)
}

type memStore struct {
	mu       sync.Mutex
	recs     map[string]Record
	failDone bool // refuse to save a done record
	failAll  bool // refuse to save any record
}

func (m *memStore) SaveFix(r Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failAll || m.failDone && r.State == StateDone {
		return errors.New("disk full")
	}
	m.recs[r.ID] = r
	return nil
}

func (m *memStore) Fix(id string) (Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recs[id]
	return r, ok, nil
}

func (m *memStore) Fixes() ([]Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Record
	for _, r := range m.recs {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].QueuedAt.Equal(out[j].QueuedAt) {
			return out[i].QueuedAt.Before(out[j].QueuedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

type rig struct {
	t        *testing.T
	clk      *fakeClock
	store    *memStore
	root     string
	scratch  string
	ws       work.Settings
	ps       placement.Settings
	playing  atomic.Bool
	readOnly atomic.Bool
	caps     fsops.Capabilities // what the fake probe answers
	probed   []string           // roots the worker asked about
	probeErr error
	lane     *lane.Lane
	mu       sync.Mutex
	jobs     []fix.Job
	run      Runner
	w        *Worker
	ids      int
	journal  Journal // nil = no journal (the fake runner never publishes)
	swapper  Swapper
	// The HDR10+ remedy's switch and tool (both off in the rig unless a test sets them).
	hdr10PlusOn, hdr10PlusTool bool
	remuxOff                   bool // the remux switch is on in the rig unless a test turns it off
	// The added audio track's switch and encoder (both on in the rig unless
	// a test turns one off).
	audioOff, audioNoEncoder bool
	srtOff                   bool // the SRT sidecar's switch is on in the rig unless a test turns it off
	// extraRoots are library roots beside root; psFor overrides ps for a
	// root. Both are set before start.
	extraRoots []string
	psFor      map[string]placement.Settings
	// psErr, when set, is what Config.Placement answers. Guarded by mu.
	psErr error
	// autoRuns are the automatic purge runs told to OnAutoPurge; autoHold
	// is what AutoPurgeHold answers. Guarded by mu.
	autoRuns []PurgeRun
	autoHold string
	// identify answers Config.Identify; nil reads the file with stat
	// (statIdentity), which works where fsops.Identify does not.
	identify func(string) (fsops.Identity, error)
	// memberLinks answers Config.MemberLinks; nil = no member disk reading.
	memberLinks func(string) (uint64, error)
	// seedFn answers Config.Seeding (the connectors); nil answers the zero
	// Answer, as production does with no qBittorrent connected. Guarded by mu.
	seedFn    func(seeding.File) seeding.Answer
	seedAsked []seeding.File
	// rescanFn answers Config.Rescan (Radarr or Sonarr); nil answers nil, as
	// production does when no *arr manages the file. rescanAsked and
	// rescanTold are what was asked and what OnRescan was told. Guarded by mu.
	rescanFn    func(RescanAsk) *ArrRescan
	rescanAsked []RescanAsk
	rescanTold  []Record
	// notices are the seeding notices told to OnSeedingNotice. Guarded by mu.
	notices []SeedingNotice
	// finished are the outcomes told to OnFinish. Guarded by mu.
	finished []Record
	// versionGate is Config.VersionGate (nil = none); set before start.
	versionGate func(context.Context) error
}

// setSeeding makes the connectors answer fn from now on.
func (r *rig) setSeeding(fn func(seeding.File) seeding.Answer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seedFn = fn
}

// statIdentity is a file's identity as stat sees it: no sampled bytes, which
// fsops.Identify reads only on Linux.
func statIdentity(p string) (fsops.Identity, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return fsops.Identity{}, err
	}
	st := fi.Sys().(*syscall.Stat_t)
	return fsops.Identity{Device: uint64(st.Dev), Inode: uint64(st.Ino), Size: fi.Size(), //nolint:unconvert
		MTimeNanos: fi.ModTime().UnixNano(), Links: uint64(st.Nlink)}, nil
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, store: &memStore{recs: map[string]Record{}}, root: t.TempDir(), scratch: t.TempDir(), lane: &lane.Lane{},
		clk: &fakeClock{now: time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC), waiters: map[int]waiter{}}}
	r.ws = work.Defaults()
	now := r.clk.now
	r.ws.LosslessConsent = work.Consent{Granted: true, At: &now}
	r.ps = placement.Defaults()
	r.ps.Preset = placement.SideBySide
	r.caps = fsops.Capabilities{MoveNoReplace: true, LinkNoReplace: true}
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		return fix.Result{Sibling: filepath.Join(filepath.Dir(j.Original), "copy.mkv"),
			Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}, nil
	}
	return r
}

func (r *rig) start() context.CancelFunc {
	r.build()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.w.Run(ctx); close(done) }()
	r.t.Cleanup(func() { cancel(); <-done; r.w.WaitRescans() })
	return cancel
}

// build makes the rig's worker without running it.
func (r *rig) build() {
	r.w = New(Config{
		Store: r.store, Journal: r.journal, Swapper: r.swapper,
		Run: func(ctx context.Context, j fix.Job) (fix.Result, error) {
			r.mu.Lock()
			r.jobs = append(r.jobs, j)
			run := r.run
			r.mu.Unlock()
			return run(ctx, j)
		},
		Playing: func(context.Context) ([]diagnose.Observation, error) {
			if r.playing.Load() {
				return []diagnose.Observation{{}}, nil
			}
			return nil, nil
		},
		Locate:  func(p string) (string, error) { return p, nil },
		Roots:   append([]string{r.root}, r.extraRoots...),
		Scratch: r.scratch,
		Work:    func() (work.Settings, error) { r.mu.Lock(); defer r.mu.Unlock(); return r.ws, nil },
		Placement: func(root string) (placement.Settings, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.psErr != nil {
				return placement.Settings{}, r.psErr
			}
			if ps, ok := r.psFor[root]; ok {
				return ps, nil
			}
			return r.ps, nil
		},
		OnAutoPurge: func(run PurgeRun) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.autoRuns = append(r.autoRuns, run)
		},
		AutoPurgeHold: func() string { r.mu.Lock(); defer r.mu.Unlock(); return r.autoHold },
		OnSeedingNotice: func(n SeedingNotice) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.notices = append(r.notices, n)
		},
		Lane:     r.lane,
		Writable: func(string) bool { return !r.readOnly.Load() },
		Probe: func(root string) (fsops.Capabilities, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.probed = append(r.probed, root)
			return r.caps, r.probeErr
		},
		Identify: func(p string) (fsops.Identity, error) {
			if r.identify != nil {
				return r.identify(p)
			}
			return statIdentity(p)
		},
		MemberLinks: func(p string) (uint64, error) {
			if r.memberLinks != nil {
				return r.memberLinks(p)
			}
			return 0, fsops.ErrUnsupported
		},
		Seeding: func(_ context.Context, f seeding.File) seeding.Answer {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.seedAsked = append(r.seedAsked, f)
			if r.seedFn == nil {
				return seeding.Answer{}
			}
			return r.seedFn(f)
		},
		ToolsReady:  true,
		HDR10PlusOn: r.hdr10PlusOn, HDR10PlusToolReady: r.hdr10PlusTool, RemuxOn: !r.remuxOff,
		AudioOn: !r.audioOff, AudioEncoderReady: !r.audioNoEncoder, SRTOn: !r.srtOff,
		Clock: r.clk,
		NewID: func() string {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.ids++
			return fmt.Sprintf("id%d", r.ids)
		},
	})
	r.w.cfg.Rescan = func(_ context.Context, ask RescanAsk) *ArrRescan {
		r.mu.Lock()
		fn := r.rescanFn
		if fn != nil {
			r.rescanAsked = append(r.rescanAsked, ask)
		}
		r.mu.Unlock()
		if fn == nil {
			return nil
		}
		return fn(ask)
	}
	r.w.cfg.OnRescan = func(rec Record) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.rescanTold = append(r.rescanTold, rec)
	}
	r.w.cfg.OnFinish = func(rec Record) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.finished = append(r.finished, rec)
	}
	r.w.cfg.VersionGate = r.versionGate
	if !r.w.On() {
		r.t.Fatalf("worker off: %+v", r.w.Status().Off)
	}
}

// film puts a file of n bytes in the library and returns a target for it.
func (r *rig) film(name string, n int) Target {
	dir := filepath.Join(r.root, name)
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, name+".mkv")
	if err := os.WriteFile(p, make([]byte, n), 0o644); err != nil {
		r.t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	return Target{SourceID: "src-" + name, Title: name, ServerPath: p, Remedy: RemedyP7MELToP81,
		AnalysedSize: fi.Size(), AnalysedModTime: fi.ModTime()}
}

func (r *rig) enqueue(ts ...Target) EnqueueResult {
	res, err := r.w.Enqueue(ts)
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

// until advances the clock a check at a time until cond holds.
func (r *rig) until(what string, cond func() bool) {
	r.t.Helper()
	for i := 0; i < 2000; i++ {
		if cond() {
			return
		}
		if r.clk.Waiters() > 0 {
			r.clk.Advance(analysisCheck)
		}
		time.Sleep(time.Millisecond)
	}
	r.t.Fatalf("never: %s (status %+v)", what, r.w.Status())
}

const analysisCheck = 30 * time.Second

func (r *rig) state(id string) Record {
	rec, _, _ := r.store.Fix(id)
	return rec
}

func (r *rig) waitingFor(reason string) func() bool {
	return func() bool { st := r.w.Status(); return st.Waiting != nil && st.Waiting.Reason == reason }
}

func (r *rig) jobCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.jobs)
}

func TestFixesRunAndTheBatchWaitsOnItsCanary(t *testing.T) {
	r := newRig(t)
	r.start()
	res := r.enqueue(r.film("A", 10), r.film("B", 10))
	if res.Queued != 2 || res.Batch == "" {
		t.Fatalf("%+v", res)
	}
	var first, second Record
	r.until("first copy published", func() bool {
		recs, _ := r.store.Fixes()
		first, second = recs[0], recs[1]
		return first.State == StateDone
	})
	if !first.Canary || first.Result == nil || first.Result.Sibling == "" || first.Size != 10 || first.Attempts != 1 {
		t.Fatalf("first: %+v", first)
	}
	r.until("batch waits on the canary", r.waitingFor(WaitCanary))
	if second.State != StateQueued || r.jobCount() != 1 {
		t.Fatalf("the batch did not wait: %+v jobs %d", second, r.jobCount())
	}
	// The job ran with the settings in force.
	r.mu.Lock()
	j := r.jobs[0]
	r.mu.Unlock()
	if j.ID != first.ID+"-1" || j.Recipe != fix.RecipeP7ToP81 || j.Label != placement.DefaultLabel || j.ScratchRoot != r.scratch || j.Reserve != r.ws.ScratchReserve || j.Floor != r.ws.LibraryFloorBytes {
		t.Fatalf("job %+v", j)
	}
	if _, err := r.w.Confirm(second.ID); !errors.Is(err, ErrNotCanary) {
		t.Fatalf("confirmed a queued fix: %v", err)
	}
	if _, err := r.w.Confirm(first.ID); err != nil {
		t.Fatal(err)
	}
	r.until("second copy published", func() bool { return r.state(second.ID).State == StateDone })
	if r.state(second.ID).Canary {
		t.Fatal("a second canary in one batch")
	}
	if res := r.enqueue(r.film("A", 10)); res.AlreadyFixed != 1 || res.Queued != 0 {
		t.Fatalf("a fixed file was queued again: %+v", res)
	}
}

func TestNothingRunsOutsideTheWindowOrWithoutConsent(t *testing.T) {
	r := newRig(t)
	r.clk.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("outside the window", r.waitingFor(WaitWindow))
	if st := r.w.Status(); st.Waiting.Next.IsZero() {
		t.Fatalf("no next opening: %+v", st.Waiting)
	}
	r.mu.Lock()
	r.ws.LosslessConsent = work.Consent{}
	r.ws.WindowStart, r.ws.WindowEnd = "00:00", "23:59"
	r.mu.Unlock()
	r.until("no consent", r.waitingFor(WaitConsent))
	if r.jobCount() != 0 {
		t.Fatal("ran without consent")
	}
}

func TestTheNightlyLimitHoldsTheNextFile(t *testing.T) {
	r := newRig(t)
	r.ws.NightlyLimitBytes = 15
	r.start()
	a, b := r.film("A", 10), r.film("B", 10)
	r.enqueue(a)
	r.enqueue(b) // its own batch, so no canary wait
	r.until("limit reached", r.waitingFor(WaitLimit))
	if r.jobCount() != 1 {
		t.Fatalf("jobs %d", r.jobCount())
	}
	if st := r.w.Status(); st.TonightBytes != 10 {
		t.Fatalf("tonight %d", st.TonightBytes)
	}
}

// An SRT sidecar writes a small file beside the film, so it counts that
// file's bound, not the film's size: two of them fit a limit that holds no
// copy of either film, and a copy after them still counts in full.
func TestASidecarCountsItsOwnSizeTowardTheNightlyLimit(t *testing.T) {
	if NightlyBytes(RemedySRTSidecar, 40e9) != fix.SRTMaxBytes || NightlyBytes(RemedyRemuxToMKV, 40e9) != 40e9 {
		t.Fatal("what a fix counts")
	}
	const film = fix.SRTMaxBytes * 4
	r := newRig(t)
	r.ws.NightlyLimitBytes = fix.SRTMaxBytes*2 + 10 // less than one film
	r.run = func(context.Context, fix.Job) (fix.Result, error) { return fix.Result{Sibling: "x"}, nil }
	r.start()
	for _, n := range []string{"A", "B"} { // a batch each, so no canary wait
		a := r.srtFilm(n)
		if err := os.Truncate(a.ServerPath, film); err != nil { // sparse: nothing that large is written
			t.Fatal(err)
		}
		fi, err := os.Stat(a.ServerPath)
		if err != nil {
			t.Fatal(err)
		}
		a.AnalysedSize, a.AnalysedModTime = fi.Size(), fi.ModTime()
		if res := r.enqueue(a); res.Queued != 1 {
			t.Fatalf("%+v", res)
		}
	}
	r.until("both sidecars published", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 2 && recs[0].State == StateDone && recs[1].State == StateDone
	})
	if st := r.w.Status(); st.TonightBytes != 2*fix.SRTMaxBytes {
		t.Fatalf("tonight %d", st.TonightBytes)
	}
	r.enqueue(r.film("C", 11)) // a copy: over what is left by one byte
	r.until("limit reached", r.waitingFor(WaitLimit))
	if r.jobCount() != 2 {
		t.Fatalf("jobs %d", r.jobCount())
	}
}

// A file paused by playback already counts toward tonight's bytes; its retry
// must not count it a second time, or a file over half the limit never resumes.
func TestAPausedFileResumesUnderTheLimitItAlreadyCounts(t *testing.T) {
	r := newRig(t)
	r.ws.NightlyLimitBytes = 15
	block := make(chan struct{})
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		select {
		case <-ctx.Done():
			return fix.Result{}, ctx.Err()
		case <-block:
			return fix.Result{Sibling: "x"}, nil
		}
	}
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("running", func() bool { return r.w.Status().Running != nil })
	r.playing.Store(true)
	r.until("back in the queue", func() bool {
		recs, _ := r.store.Fixes()
		return recs[0].State == StateQueued && r.w.Status().Running == nil
	})
	r.playing.Store(false)
	close(block)
	r.until("done on the second attempt", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
	if st := r.w.Status(); st.TonightBytes != 10 {
		t.Fatalf("tonight %d", st.TonightBytes)
	}
}

func TestOnlySideBySideActs(t *testing.T) {
	for _, p := range []placement.Preset{placement.ReportOnly, placement.ReplaceKeep, placement.WaitOneLink} {
		t.Run(string(p), func(t *testing.T) {
			r := newRig(t)
			r.clk.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) // closed until the test opens it
			r.start()
			r.enqueue(r.film("A", 10)) // queued under side by side
			r.mu.Lock()
			r.ps.Preset = p
			r.mu.Unlock()
			if res := r.enqueue(r.film("B", 10)); res.Queued != 0 || len(res.Refused) != 1 {
				t.Fatalf("queued under %s: %+v", p, res)
			}
			r.mu.Lock()
			r.ws.WindowStart, r.ws.WindowEnd = "00:00", "23:59"
			r.mu.Unlock()
			r.until("refused at its turn", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateRefused })
			if r.jobCount() != 0 {
				t.Fatal("ran")
			}
		})
	}
}

func TestAReadOnlyFolderIsRefusedAndAllReadOnlyRootsTurnFixesOff(t *testing.T) {
	r := newRig(t)
	r.clk.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	r.start()
	r.enqueue(r.film("A", 10))
	r.readOnly.Store(true)
	if res := r.enqueue(r.film("B", 10)); res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != RefuseReadOnly {
		t.Fatalf("read-only folder: %+v", res)
	}
	r.mu.Lock()
	r.ws.WindowStart, r.ws.WindowEnd = "00:00", "23:59"
	r.mu.Unlock()
	r.until("refused at its turn", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateRefused })
	if r.jobCount() != 0 {
		t.Fatal("ran in a read-only folder")
	}
	w := New(Config{Store: r.store, Roots: []string{r.root}, Scratch: t.TempDir(), ToolsReady: true,
		Writable: func(string) bool { return false }})
	if st := w.Status(); st.On || len(st.Off) != 1 || st.Off[0].Code != OffReadOnly {
		t.Fatalf("all roots read-only: %+v", st)
	}
	w = New(Config{Store: r.store, Roots: []string{r.root}, Scratch: t.TempDir(), ToolsReady: true, Disabled: true,
		Writable: func(string) bool { return false }})
	if st := w.Status(); len(st.Off) != 2 || st.Off[0].Code != OffDisabled || st.Off[1].Code != OffReadOnly {
		t.Fatalf("switched off and read-only: %+v", st)
	}
}

func TestAFilesystemWithoutANoOverwritePublishIsRefused(t *testing.T) {
	r := newRig(t)
	r.clk.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	r.start()
	r.enqueue(r.film("A", 10)) // queued while the probe allowed keep-both
	r.mu.Lock()
	r.caps = fsops.Capabilities{Exchange: true, ExchangeDpd: true} // an exchange is no way to publish a copy
	r.mu.Unlock()
	res := r.enqueue(r.film("B", 10))
	if res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != RefuseFilesystem || res.Refused[0].Reason == "" {
		t.Fatalf("unsupported filesystem: %+v", res)
	}
	r.mu.Lock()
	r.ws.WindowStart, r.ws.WindowEnd = "00:00", "23:59"
	r.mu.Unlock()
	r.until("refused at its turn", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateRefused })
	if r.jobCount() != 0 {
		t.Fatal("ran without a safe way to publish")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.probed) < 3 || r.probed[0] != r.root {
		t.Fatalf("the root's probe must be asked at every placement check: %v", r.probed)
	}
}

func TestLinkAloneIsEnoughForKeepBoth(t *testing.T) {
	r := newRig(t)
	r.caps = fsops.Capabilities{LinkNoReplace: true} // a union filesystem refusing renameat2 flags
	r.ws.WindowStart, r.ws.WindowEnd = "00:00", "23:59"
	r.start()
	if res := r.enqueue(r.film("A", 10)); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
	r.until("ran", func() bool { return r.jobCount() == 1 })
}

func TestAProbeThatCannotAnswerQueuesNothing(t *testing.T) {
	r := newRig(t)
	r.probeErr = errors.New("cannot probe")
	r.start()
	if _, err := r.w.Enqueue([]Target{r.film("A", 10)}); err == nil {
		t.Fatal("want the error, not a guess")
	}
	if recs, _ := r.store.Fixes(); len(recs) != 0 {
		t.Fatalf("queued: %+v", recs)
	}
}

func TestPlaybackStopsTheAttemptAndARetryGetsANewJobID(t *testing.T) {
	r := newRig(t)
	block := make(chan struct{})
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		select {
		case <-ctx.Done():
			return fix.Result{}, ctx.Err()
		case <-block:
			return fix.Result{Sibling: "x"}, nil
		}
	}
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("running", func() bool { return r.w.Status().Running != nil })
	r.playing.Store(true)
	r.until("back in the queue", func() bool {
		recs, _ := r.store.Fixes()
		return recs[0].State == StateQueued && r.w.Status().Running == nil
	})
	r.playing.Store(false)
	close(block)
	r.until("done on the second attempt", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.jobs) != 2 || r.jobs[0].ID == r.jobs[1].ID {
		t.Fatalf("jobs %+v", r.jobs)
	}
}

func TestAnalysisHoldingTheDiskMakesTheFixWait(t *testing.T) {
	r := newRig(t)
	r.lane.TryAcquire("analysis", false)
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("waits for analysis", r.waitingFor(WaitOtherWork))
	if r.jobCount() != 0 {
		t.Fatal("ran beside analysis")
	}
	r.lane.Release("analysis")
	if r.lane.TryAcquire("analysis", false) {
		t.Fatal("analysis took the lane back from a waiting fix")
	}
	r.until("done", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
}

func TestOutcomesAreClassified(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want State
	}{
		"not verified": {fmt.Errorf("%w: base_layer", fix.ErrNotVerified), StateFailed},
		"unsupported":  {fmt.Errorf("%w: mp4", fix.ErrUnsupported), StateRefused},
		"taken":        {fmt.Errorf("%w: name", fix.ErrTaken), StateRefused},
		"tool failed":  {errors.New("mkvmerge: exit status 2"), StateFailed},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.run = func(context.Context, fix.Job) (fix.Result, error) {
				return fix.Result{Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: false}}}}, c.err
			}
			r.start()
			r.enqueue(r.film("A", 10))
			r.until("finished", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == c.want })
			rec, _ := r.store.Fixes()
			if rec[0].Canary || rec[0].Result == nil || (rec[0].Error == "" && rec[0].Reason == "") || rec[0].PlacementBegun {
				t.Fatalf("%+v", rec[0])
			}
		})
	}
}

func TestAnInterruptedAttemptIsQueuedAgainAndItsScratchRemoved(t *testing.T) {
	r := newRig(t)
	target := r.film("A", 10)
	partial := filepath.Join(filepath.Dir(target.ServerPath), ".A - direct play.mkv.old-1.dpd-partial")
	os.WriteFile(partial, []byte("half a copy"), 0o644)
	rec := Record{ID: "old", Batch: "b", SourceID: target.SourceID, ServerPath: target.ServerPath, Remedy: RemedyP7MELToP81,
		State: StateRunning, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now, Partial: partial,
		AnalysedSize: target.AnalysedSize, AnalysedModTime: target.AnalysedModTime}
	r.store.SaveFix(rec)
	dir, _ := fix.ScratchDir(r.scratch, rec.JobID())
	os.MkdirAll(dir, 0o700)
	r.start()
	r.until("done", func() bool { return r.state("old").State == StateDone })
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("scratch left: %v", err)
	}
	if _, err := os.Lstat(partial); !os.IsNotExist(err) {
		t.Fatalf("the interrupted attempt's partial is still there: %v", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.jobs[0].ID != "old-2" {
		t.Fatalf("retry reused a job id: %s", r.jobs[0].ID)
	}
}

// A partial the start cannot discard (the mergerfs branch guard refused, or
// it gained a second name) stays on disk, and the fix record names it with
// why: the attempt's Partial is cleared when it is queued again, so nothing
// else would.
func TestAnInterruptedAttemptsPartialThatStaysIsRecorded(t *testing.T) {
	for name, tc := range map[string]struct {
		guard bool
		want  string
	}{
		"branch guard refused": {guard: true, want: "member disk"},
		"second name":          {guard: false, want: "single name"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			target := r.film("A", 10)
			partial := filepath.Join(filepath.Dir(target.ServerPath), ".A - direct play.mkv.old-1.dpd-partial")
			os.WriteFile(partial, []byte("half a copy"), 0o644)
			if tc.guard {
				old := discardLeftover
				discardLeftover = func(p string) (bool, error) {
					return false, fmt.Errorf("%w: %s is on two member disks", fsops.ErrBranches, p)
				}
				t.Cleanup(func() { discardLeftover = old })
			} else if err := os.Link(partial, partial+".other"); err != nil {
				t.Fatal(err)
			}
			rec := Record{ID: "old", Batch: "b", SourceID: target.SourceID, ServerPath: target.ServerPath, Remedy: RemedyP7MELToP81,
				State: StateRunning, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now, Partial: partial,
				AnalysedSize: target.AnalysedSize, AnalysedModTime: target.AnalysedModTime}
			r.store.SaveFix(rec)
			r.start()
			r.until("done", func() bool { return r.state("old").State == StateDone })
			if b, err := os.ReadFile(partial); err != nil || string(b) != "half a copy" {
				t.Fatalf("the partial changed: %q %v", b, err)
			}
			got := r.state("old").LeftPartials
			if len(got) != 1 || got[0].Path != partial || !strings.Contains(got[0].Reason, tc.want) || got[0].At.IsZero() {
				t.Fatalf("left partials %+v, want %s named with a reason about %q", got, partial, tc.want)
			}
		})
	}
}

// A partial an interrupted attempt wrote on a pool's disk is discarded only
// the member way, never by the plain route, whose guard sees no pool there.
func TestAnInterruptedMemberAttemptsPartialGoesTheMemberWay(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused %v", refused), func(t *testing.T) {
			r := newRig(t)
			target := r.film("A", 10)
			partial := filepath.Join(filepath.Dir(target.ServerPath), ".A.mkv.old-1.dpd-partial")
			want := fix.MemberPartial{Path: partial, Pool: "/pool/films/A/.A.mkv.old-1.dpd-partial", Dir: fsops.DirIdentity{Device: 1, Inode: 2}}
			oldPlain, oldMember := discardLeftover, discardMemberLeftover
			t.Cleanup(func() { discardLeftover, discardMemberLeftover = oldPlain, oldMember })
			discardLeftover = func(p string) (bool, error) { t.Errorf("plain discard of %s", p); return false, nil }
			var asked []fix.MemberPartial
			discardMemberLeftover = func(p fix.MemberPartial) (bool, error) {
				asked = append(asked, p)
				if refused {
					return false, &fix.PartialLeftError{Path: p.Path, Err: fsops.ErrMismatch}
				}
				return true, nil
			}
			r.store.SaveFix(Record{ID: "old", Batch: "b", SourceID: target.SourceID, ServerPath: target.ServerPath, Remedy: RemedyP7MELToP81,
				State: StateRunning, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now, Partial: partial, MemberPartial: &want,
				AnalysedSize: target.AnalysedSize, AnalysedModTime: target.AnalysedModTime})
			r.start()
			r.until("done", func() bool { return r.state("old").State == StateDone })
			got := r.state("old")
			if len(asked) != 1 || asked[0] != want || got.MemberPartial != nil {
				t.Fatalf("asked %+v, the record keeps %+v", asked, got.MemberPartial)
			}
			if refused != (len(got.LeftPartials) == 1) || refused && got.LeftPartials[0].Path != partial {
				t.Fatalf("left partials %+v", got.LeftPartials)
			}
		})
	}
}

// An attempt that ends with its partial kept by the branch guard (fix.Run's
// discard refused) names it on the record, whether the attempt failed
// (record) or was stopped and queued again (settle).
func TestAnEndedAttemptsPartialThatStaysIsRecorded(t *testing.T) {
	for _, how := range []string{"failed", "stopped by playback"} {
		t.Run(how, func(t *testing.T) {
			r := newRig(t)
			var partial string
			leave := func(j fix.Job, err error) error {
				partial = filepath.Join(filepath.Dir(j.Original), ".A.mkv."+j.ID+".dpd-partial")
				if werr := os.WriteFile(partial, []byte("half a copy"), 0o644); werr != nil {
					t.Error(werr)
				}
				refusal := &fsops.BranchError{Name: partial, Reason: "mergerfs reports it on 2 member disks"}
				return errors.Join(err, &fix.PartialLeftError{Path: partial, Err: refusal})
			}
			want := StateFailed
			if how == "failed" {
				r.run = func(_ context.Context, j fix.Job) (fix.Result, error) {
					return fix.Result{}, leave(j, errors.New("mkvmerge: exit status 2"))
				}
			} else {
				want = StateQueued
				r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
					<-ctx.Done()
					return fix.Result{}, leave(j, ctx.Err())
				}
			}
			r.start()
			r.enqueue(r.film("A", 10))
			if how != "failed" {
				r.until("running", func() bool { return r.w.Status().Running != nil })
				r.playing.Store(true)
			}
			r.until("ended", func() bool {
				recs, _ := r.store.Fixes()
				return recs[0].State == want && r.w.Status().Running == nil
			})
			recs, _ := r.store.Fixes()
			got := recs[0].LeftPartials
			if len(got) != 1 || got[0].Path != partial || !strings.Contains(got[0].Reason, "member disk") || got[0].At.IsZero() {
				t.Fatalf("left partials %+v, want %s with the branch guard's reason", got, partial)
			}
			if how != "failed" && recs[0].Partial != "" {
				t.Fatalf("the queued attempt's partial is still set: %s", recs[0].Partial)
			}
		})
	}
}

// A discard refusal for a partial that is gone after all names nothing.
func TestAnEndedAttemptsVanishedPartialIsNotRecorded(t *testing.T) {
	r := newRig(t)
	r.run = func(_ context.Context, j fix.Job) (fix.Result, error) {
		gone := filepath.Join(filepath.Dir(j.Original), ".gone.dpd-partial")
		return fix.Result{}, errors.Join(errors.New("mkvmerge: exit status 2"),
			&fix.PartialLeftError{Path: gone, Err: fix.ErrClaimChanged})
	}
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("failed", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateFailed })
	if recs, _ := r.store.Fixes(); len(recs[0].LeftPartials) != 0 {
		t.Fatalf("a partial that is gone was recorded: %+v", recs[0].LeftPartials)
	}
}

// The reason of a partial the branch guard kept tells a pool that could not
// say where the name lives from one that said more than one member disk; both
// warn that removing it through the pool reaches every member disk.
func TestLeftPartialReasonTellsUncountedFromCounted(t *testing.T) {
	uncounted := &fsops.BranchError{Name: "/pool/.p", Reason: "mergerfs did not say which member disks hold it (no data)", Uncounted: true}
	counted := &fsops.BranchError{Name: "/pool/.p", Reason: "mergerfs reports it on 2 member disks"}
	u, c := leftPartialReason(fmt.Errorf("discard: %w", uncounted)), leftPartialReason(counted)
	if !strings.Contains(u, "could not be counted") || strings.Contains(u, "another disk's file") {
		t.Fatalf("uncounted reason: %q", u)
	}
	if !strings.Contains(c, "not on exactly one member disk") || strings.Contains(c, "could not be counted") {
		t.Fatalf("counted reason: %q", c)
	}
	for _, r := range []string{u, c} {
		if !strings.Contains(r, "through the pool would remove that name on every member disk") {
			t.Fatalf("no warning about the pool: %q", r)
		}
	}
}

// The report's media kind is kept on the record and decides the copy's name:
// an episode copy keeps the episode's own name, and the attempt's partial is
// named after that copy.
func TestAnEpisodeCopyKeepsTheEpisodeName(t *testing.T) {
	r := newRig(t)
	dir := filepath.Join(r.root, "A Show", "Season 01")
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "A Show - S01E01 - Pilot.mkv")
	os.WriteFile(p, make([]byte, 10), 0o644)
	fi, _ := os.Stat(p)
	partials := make(chan string, 1)
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		recs, _ := r.store.Fixes()
		partials <- recs[0].Partial
		sib, err := fix.SiblingPath(j.Original, j.Kind, j.Label, ".mkv")
		return fix.Result{Sibling: sib, Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}, err
	}
	r.start()
	r.enqueue(Target{SourceID: "ep", Title: "A Show — Pilot", Kind: diagnose.KindEpisode, ServerPath: p,
		Remedy: RemedyP7MELToP81, AnalysedSize: fi.Size(), AnalysedModTime: fi.ModTime()})
	only := func() Record { recs, _ := r.store.Fixes(); return recs[0] }
	r.until("done", func() bool { return only().State == StateDone })
	rec := only()
	want := filepath.Join(dir, "A Show - S01E01 - Pilot - "+placement.DefaultLabel+".mkv")
	if rec.Kind != diagnose.KindEpisode || rec.Result == nil || rec.Result.Sibling != want {
		t.Fatalf("record %+v, want copy %q", rec, want)
	}
	r.mu.Lock()
	j := r.jobs[0]
	r.mu.Unlock()
	if j.Kind != diagnose.KindEpisode {
		t.Fatalf("job kind %q", j.Kind)
	}
	if got, _ := fix.PartialPath(want, j.ID); <-partials != got {
		t.Fatalf("the running record's partial is not named after the episode copy (%s)", got)
	}
}

// A record stored before kinds were kept has no kind: its attempt resumes
// under the movie form of the name, the one it started with.
func TestAPreChangeRecordResumesUnderTheOldName(t *testing.T) {
	r := newRig(t)
	dir := filepath.Join(r.root, "A Show", "Season 01")
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "A Show - S01E01.mkv")
	os.WriteFile(p, make([]byte, 10), 0o644)
	fi, _ := os.Stat(p)
	oldPartial := filepath.Join(dir, ".Season 01 - "+placement.DefaultLabel+".mkv.old-1.dpd-partial")
	var rec Record
	stored := fmt.Sprintf(`{"id":"old","batch":"b","source_id":"ep","server_path":%q,"remedy":%q,"state":%q,"attempts":1,"partial":%q,"analysed_size":%d}`,
		p, RemedyP7MELToP81, StateRunning, oldPartial, fi.Size())
	if err := json.Unmarshal([]byte(stored), &rec); err != nil {
		t.Fatal(err)
	}
	rec.AnalysedModTime, rec.QueuedAt, rec.StartedAt = fi.ModTime(), r.clk.now, r.clk.now
	r.store.SaveFix(rec)
	partials := make(chan string, 1)
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		cur, _, _ := r.store.Fix("old")
		partials <- cur.Partial
		sib, err := fix.SiblingPath(j.Original, j.Kind, j.Label, ".mkv")
		return fix.Result{Sibling: sib, Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}, err
	}
	r.start()
	r.until("done", func() bool { return r.state("old").State == StateDone })
	want := filepath.Join(dir, "Season 01 - "+placement.DefaultLabel+".mkv")
	if got := r.state("old"); got.Kind != "" || got.Result == nil || got.Result.Sibling != want {
		t.Fatalf("record %+v, want copy %q", got, want)
	}
	if got, _ := fix.PartialPath(want, "old-2"); <-partials != got {
		t.Fatalf("the resumed attempt's partial is not in the old form (%s)", got)
	}
}

func TestARestartRecordsACopyPublishedBeforeTheCrash(t *testing.T) {
	r := newRig(t)
	a, b := r.film("A", 10), r.film("B", 10)
	sibling := filepath.Join(filepath.Dir(a.ServerPath), "A - direct play.mkv")
	os.WriteFile(sibling, []byte("the verified copy"), 0o644)
	fi, _ := os.Stat(sibling)
	st := fi.Sys().(*syscall.Stat_t)
	cand := &fix.Candidate{Sibling: sibling, Partial: sibling + ".gone", Dev: uint64(st.Dev), Ino: uint64(st.Ino), //nolint:unconvert
		Report: verify.Report{Checks: []verify.Check{{Name: "base_layer", OK: true}}}}
	r.store.SaveFix(Record{ID: "a", Batch: "b", SourceID: a.SourceID, ServerPath: a.ServerPath, Remedy: RemedyP7MELToP81,
		State: StateRunning, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now, Candidate: cand,
		AnalysedSize: a.AnalysedSize, AnalysedModTime: a.AnalysedModTime})
	r.store.SaveFix(Record{ID: "b", Batch: "b", SourceID: b.SourceID, ServerPath: b.ServerPath, Remedy: RemedyP7MELToP81,
		State: StateQueued, QueuedAt: r.clk.now.Add(time.Second), AnalysedSize: b.AnalysedSize, AnalysedModTime: b.AnalysedModTime})
	r.start()
	r.until("recorded as done", func() bool { return r.state("a").State == StateDone })
	got := r.state("a")
	if !got.Canary || got.Result == nil || got.Result.Sibling != sibling || got.Candidate != nil {
		t.Fatalf("recovered record: %+v", got)
	}
	r.until("the batch waits on its canary", func() bool { st := r.w.Status(); return st.Waiting != nil && st.Waiting.Reason == WaitCanary })
	if r.jobCount() != 0 {
		t.Fatal("the rest of the batch ran without the canary's confirmation")
	}
}

func TestAPublishThatRacesAStopIsRecordedAsDone(t *testing.T) {
	r := newRig(t)
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		<-ctx.Done() // the publish completes as the stop arrives
		return fix.Result{Sibling: filepath.Join(filepath.Dir(j.Original), "copy.mkv")}, nil
	}
	r.start()
	r.enqueue(r.film("A", 10), r.film("B", 10))
	r.until("running", func() bool { return r.w.Status().Running != nil })
	r.playing.Store(true)
	r.until("settled", func() bool { return r.w.Status().Running == nil && r.state("id2").State != StateRunning })
	if got := r.state("id2"); got.State != StateDone || !got.Canary {
		t.Fatalf("a published copy was not recorded: %+v", got)
	}
	r.playing.Store(false)
	r.until("the batch waits on its canary", func() bool { st := r.w.Status(); return st.Waiting != nil && st.Waiting.Reason == WaitCanary })
	if r.jobCount() != 1 {
		t.Fatalf("jobs: %d", r.jobCount())
	}
}

func TestAFileReplacedSinceAnalysisIsRefused(t *testing.T) {
	r := newRig(t)
	r.clk.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	r.start()
	a := r.film("A", 10)
	r.enqueue(a)
	os.WriteFile(a.ServerPath, make([]byte, 20), 0o644) // an upgrade under the same name
	r.mu.Lock()
	r.ws.WindowStart, r.ws.WindowEnd = "00:00", "23:59"
	r.mu.Unlock()
	r.until("refused", func() bool { return r.state("id2").State == StateRefused })
	if r.jobCount() != 0 {
		t.Fatal("converted a file analysis never read")
	}
}

func TestALostDoneHoldsTheQueueUntilItIsSaved(t *testing.T) {
	r := newRig(t)
	r.store.failDone = true
	r.start()
	r.enqueue(r.film("A", 10))
	r.enqueue(r.film("B", 10)) // another batch: it would run at once
	r.until("waiting on the store", func() bool { st := r.w.Status(); return st.Waiting != nil && st.Waiting.Reason == WaitStore })
	if r.jobCount() != 1 {
		t.Fatalf("the queue moved on: %d jobs", r.jobCount())
	}
	r.store.mu.Lock()
	r.store.failDone = false
	r.store.mu.Unlock()
	r.until("saved", func() bool { return r.state("id2").State == StateDone })
}

func TestEnqueueRefusesUnknownRemediesAndRepeats(t *testing.T) {
	r := newRig(t)
	r.clk.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) // closed: nothing starts
	r.start()
	a := r.film("A", 10)
	bad := a
	bad.Remedy, bad.SourceID = "transcode_everything", "other"
	res := r.enqueue(a, a, bad, Target{Title: "no id", Remedy: RemedyP7MELToP81})
	if res.Queued != 1 || res.AlreadyQueued != 1 || len(res.Refused) != 2 {
		t.Fatalf("%+v", res)
	}
	if n, err := r.w.Stop(); err != nil || n != 1 {
		t.Fatalf("stop: %d %v", n, err)
	}
	// Stop cancels and keeps the record; nothing is queued any more.
	recs, _ := r.store.Fixes()
	if len(recs) != 1 || recs[0].State != StateCancelled || recs[0].Reason == "" || recs[0].FinishedAt.IsZero() {
		t.Fatalf("queue not cancelled: %+v", recs)
	}
	if rec, queued := next(recs); rec != nil || queued {
		t.Fatalf("a cancelled fix is still picked: %+v %v", rec, queued)
	}
	// A cancelled file may be queued again later.
	if res := r.enqueue(a); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestOffWithoutToolsOrRoots(t *testing.T) {
	w := New(Config{Store: &memStore{recs: map[string]Record{}}, Scratch: t.TempDir()})
	if w.On() || len(w.Status().Off) != 2 {
		t.Fatalf("%+v", w.Status())
	}
	if err := w.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestRootOfMatchesARootThroughASymlink(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "library")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	resolved, _ := filepath.EvalSymlinks(real)
	other := t.TempDir()
	for _, c := range []struct {
		local string
		want  string
		ok    bool
	}{
		{filepath.Join(resolved, "Film", "Film.mkv"), link, true},
		{filepath.Join(link, "Film", "Film.mkv"), link, true},
		{filepath.Join(other, "x.mkv"), "", false},
		{resolved, "", false},
	} {
		got, ok := rootOf(c.local, []string{link})
		if got != c.want || ok != c.ok {
			t.Errorf("rootOf(%s) = %q %v, want %q %v", c.local, got, ok, c.want, c.ok)
		}
	}
}

func TestALossyFixRunsOnlyWithAnApproval(t *testing.T) {
	r := newRig(t)
	r.clk.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) // closed while queueing
	r.start()
	none := r.film("A", 10)
	none.Remedy = RemedyP7FELToP81
	partial := r.film("B", 10)
	partial.Remedy, partial.Approval = RemedyP7FELToP81, &Approval{At: r.clk.now} // no loss named
	ok := r.film("C", 10)
	ok.Remedy, ok.Approval = RemedyP7FELToP81, &Approval{At: r.clk.now, Loss: "full enhancement layer", Client: "web"}
	res := r.enqueue(none, partial, ok)
	if res.Queued != 1 || len(res.Refused) != 2 || res.Refused[0].Code != RefuseNotApproved || res.Refused[1].Code != RefuseNotApproved {
		t.Fatalf("%+v", res)
	}
	// A lossy record that reached the store without an approval never runs.
	r.store.SaveFix(Record{ID: "planted", Batch: "b0", SourceID: "src-D", ServerPath: r.film("D", 10).ServerPath,
		Remedy: RemedyP7FELToP81, State: StateQueued, QueuedAt: r.clk.now.Add(-time.Hour)})
	r.mu.Lock()
	r.ws.WindowStart, r.ws.WindowEnd = "00:00", "23:59"
	r.mu.Unlock()
	r.until("planted refused", func() bool { return r.state("planted").State == StateRefused })
	recs, _ := r.store.Fixes()
	var c Record
	for _, x := range recs {
		if x.SourceID == "src-C" {
			c = x
		}
	}
	r.until("approved copy published", func() bool { return r.state(c.ID).State == StateDone })
	if got := r.state(c.ID); got.Approval == nil || got.Approval.Client != "web" || r.jobCount() != 1 {
		t.Fatalf("approved record %+v, jobs %d", got, r.jobCount())
	}
}

// Revmux round 01: a plan cancelled while its fix runs lets that fix finish,
// but an interruption (playback, a restart) cancels it instead of queueing it
// again.
func TestACancelledPlansRunningFixIsNotQueuedAgain(t *testing.T) {
	r := newRig(t)
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		<-ctx.Done()
		return fix.Result{}, ctx.Err()
	}
	r.start()
	if _, err := r.w.EnqueuePlan("p1", false, []Target{r.film("A", 10)}); err != nil {
		t.Fatal(err)
	}
	r.until("running", func() bool { return r.w.Status().Running != nil })
	if n, err := r.w.CancelBatch("p1"); err != nil || n != 0 {
		t.Fatalf("cancel: %d %v", n, err)
	}
	if recs, _ := r.store.Fixes(); recs[0].State != StateRunning || recs[0].CancelRequested == "" {
		t.Fatalf("the running fix must keep running, marked: %+v", recs[0])
	}
	r.playing.Store(true)
	r.until("cancelled, not queued", func() bool {
		recs, _ := r.store.Fixes()
		return recs[0].State == StateCancelled && r.w.Status().Running == nil
	})
	r.playing.Store(false)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.jobs) != 1 {
		t.Fatalf("a cancelled plan's fix started again: %d jobs", len(r.jobs))
	}
}

// CancelQueuedFixes cancels only what is still queued: a named fix that has
// started is left running and unmarked, and the count says it was not in
// time (a test swapped for another film just as it started keeps its place).
func TestCancelQueuedFixesLeavesAStartedFixAlone(t *testing.T) {
	r := newRig(t)
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		<-ctx.Done()
		return fix.Result{}, ctx.Err()
	}
	r.start()
	res, err := r.w.EnqueueBatch("p1", "p1/kind-a", false, []Target{r.film("A", 10), r.film("B", 10)})
	if err != nil {
		t.Fatal(err)
	}
	a, b := res.FixIDs["src-A"], res.FixIDs["src-B"]
	r.until("running", func() bool { return r.w.Status().Running != nil })
	if n, err := r.w.CancelQueuedFixes([]string{a}, "swapped"); err != nil || n != 0 {
		t.Fatalf("cancel a started fix: %d %v", n, err)
	}
	if x := r.state(a); x.State != StateRunning || x.CancelRequested != "" {
		t.Fatalf("the started fix: %+v", x)
	}
	if n, err := r.w.CancelQueuedFixes([]string{a, b}, "swapped"); err != nil || n != 1 {
		t.Fatalf("cancel a queued fix: %d %v", n, err)
	}
	if x := r.state(b); x.State != StateCancelled || x.Reason != "swapped" {
		t.Fatalf("the queued fix: %+v", x)
	}
	if n, err := r.w.CancelQueuedFixes(nil, "swapped"); err != nil || n != 0 {
		t.Fatalf("cancel none: %d %v", n, err)
	}
}

func TestARestartCancelsAnInterruptedFixOfACancelledPlan(t *testing.T) {
	r := newRig(t)
	target := r.film("A", 10)
	rec := Record{ID: "old", Batch: "p1", PlanID: "p1", SourceID: target.SourceID, ServerPath: target.ServerPath,
		Remedy: RemedyP7MELToP81, State: StateRunning, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now,
		AnalysedSize: target.AnalysedSize, AnalysedModTime: target.AnalysedModTime, CancelRequested: "its plan was cancelled"}
	r.store.SaveFix(rec)
	r.start()
	r.until("cancelled", func() bool { return r.state("old").State == StateCancelled })
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.jobs) != 0 {
		t.Fatalf("started again after the restart: %+v", r.jobs)
	}
}

// A database error during the start-up recovery does not stop the queue for
// good: no fix starts, the status says why, and the recovery is tried again
// until it passes; then the interrupted attempt runs.
func TestAStoreErrorAtStartIsRetried(t *testing.T) {
	r := newRig(t)
	target := r.film("A", 10)
	rec := Record{ID: "old", Batch: "b", SourceID: target.SourceID, ServerPath: target.ServerPath, Remedy: RemedyP7MELToP81,
		State: StateRunning, Attempts: 1, QueuedAt: r.clk.now, StartedAt: r.clk.now,
		AnalysedSize: target.AnalysedSize, AnalysedModTime: target.AnalysedModTime}
	r.store.SaveFix(rec)
	r.store.mu.Lock()
	r.store.failAll = true
	r.store.mu.Unlock()
	r.start()
	r.until("waiting on the recovery", func() bool {
		st := r.w.Status()
		return st.Waiting != nil && st.Waiting.Reason == WaitStartRecovery && strings.Contains(st.Waiting.Detail, "disk full")
	})
	if got := r.state("old").State; got != StateRunning {
		t.Fatalf("the record changed while the store failed: %s", got)
	}
	r.store.mu.Lock()
	r.store.failAll = false
	r.store.mu.Unlock()
	r.until("done after the store recovered", func() bool { return r.state("old").State == StateDone })
}

// A journal that cannot be read at start is read again: the replay is not
// skipped for the life of the process, and no fix starts before it ran.
func TestAJournalReadErrorAtStartIsRetried(t *testing.T) {
	r := newRig(t)
	j := newMemJournal()
	j.failUnfinished = 2
	r.journal = j
	r.swapper = &fakeSwapper{j: j, resume: func(p swap.Record) (swap.Record, error) { return p, nil }}
	r.start()
	r.until("waiting on the recovery", func() bool {
		st := r.w.Status()
		return st.Waiting != nil && st.Waiting.Reason == WaitStartRecovery && strings.Contains(st.Waiting.Detail, "database is locked")
	})
	r.enqueue(r.film("A", 10))
	r.until("A done after the journal could be read", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 1 && recs[0].State == StateDone
	})
	j.mu.Lock()
	left := j.failUnfinished
	j.mu.Unlock()
	if left != 0 {
		t.Fatalf("the journal was read %d times too few", left)
	}
}

// A replay whose placements were settled on disk but whose fixes could not be
// saved runs again once the store recovers: the job is not left open while
// fixes start.
func TestAReplayWhoseEndCouldNotBeSavedRunsAgain(t *testing.T) {
	r := newRig(t)
	j := newMemJournal()
	interruptedPublish(t, r, j)
	sw := &fakeSwapper{j: j, resume: func(p swap.Record) (swap.Record, error) {
		os.Rename(p.Converted, p.Path)
		p.State = swap.StateDone
		return p, nil
	}}
	r.journal, r.swapper = j, sw
	r.store.mu.Lock()
	r.store.failAll = true
	r.store.mu.Unlock()
	r.start()
	r.until("waiting on the recovery", func() bool {
		st := r.w.Status()
		return st.Waiting != nil && st.Waiting.Reason == WaitStartRecovery && strings.Contains(st.Waiting.Detail, "settled but not saved")
	})
	if open, _ := j.Unfinished(); len(open) != 1 {
		t.Fatalf("the job closed although its fix was not saved: %d open", len(open))
	}
	r.store.mu.Lock()
	r.store.failAll = false
	r.store.mu.Unlock()
	r.until("done", func() bool { return r.state("a").State == StateDone })
	if open, _ := j.Unfinished(); len(open) != 0 {
		t.Fatalf("%d journal jobs still open", len(open))
	}
	sw.mu.Lock()
	n := len(sw.resumed)
	sw.mu.Unlock()
	if n < 2 {
		t.Fatalf("the replay ran %d time(s); it should run again after the failed save", n)
	}
	if r.jobCount() != 0 {
		t.Fatal("the attempt ran again")
	}
}

// replayRunsAgainAfterAJournalWrite: the journal's write fails once during the
// start-up replay (of the state resume returns first); the replay reports it,
// the queue waits, and the next try settles the job without a new attempt.
func replayRunsAgainAfterAJournalWrite(t *testing.T, first swap.State) {
	r := newRig(t)
	j := newMemJournal()
	interruptedPublish(t, r, j)
	calls := 0
	sw := &fakeSwapper{j: j, resume: func(p swap.Record) (swap.Record, error) {
		calls++
		if calls == 1 && first != swap.StateDone {
			p.State = first
			return p, nil
		}
		os.Rename(p.Converted, p.Path)
		p.State = swap.StateDone
		return p, nil
	}}
	r.journal, r.swapper = j, sw
	j.mu.Lock()
	j.failSave = 1
	j.mu.Unlock()
	r.start()
	// The fix may read done after the first try; the journal closes only on the second.
	r.until("the journal job closed", func() bool { open, _ := j.Unfinished(); return len(open) == 0 })
	r.until("done", func() bool { return r.state("a").State == StateDone })
	if n := len(sw.resumes()); n < 2 {
		t.Fatalf("the replay ran %d time(s); it should run again after the failed journal write", n)
	}
	if r.jobCount() != 0 {
		t.Fatal("the attempt ran again")
	}
}

func TestAReplayWhoseJournalEndWasNotWrittenRunsAgain(t *testing.T) {
	replayRunsAgainAfterAJournalWrite(t, swap.StateDone)
}

func TestAReplayWhoseJournalWriteFailedMidwayRunsAgain(t *testing.T) {
	replayRunsAgainAfterAJournalWrite(t, swap.StateExchanged)
}
