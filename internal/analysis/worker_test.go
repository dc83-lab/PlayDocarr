package analysis_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/dovi"
	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/lane"
	"github.com/dc83-lab/playdocarr/internal/libpath"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// fakeClock moves only when the test says so.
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

func newClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), waiters: map[int]waiter{}}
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

// fakeAnalyser answers by file name; a blocking one holds every read until
// released or cancelled.
type fakeAnalyser struct {
	mu        sync.Mutex
	calls     []string
	cancelled int
	block     bool
	release   chan struct{}
	answers   map[string]dovi.Summary
	fail      map[string]error
}

func newAnalyser() *fakeAnalyser {
	return &fakeAnalyser{release: make(chan struct{}), answers: map[string]dovi.Summary{}, fail: map[string]error{}}
}

func (f *fakeAnalyser) analyse(ctx context.Context, media, scratch string) (dovi.Summary, error) {
	f.mu.Lock()
	f.calls = append(f.calls, filepath.Base(media))
	block := f.block
	f.mu.Unlock()
	if block {
		select {
		case <-ctx.Done():
			f.mu.Lock()
			f.cancelled++
			f.mu.Unlock()
			return dovi.Summary{}, ctx.Err()
		case <-f.release:
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail[filepath.Base(media)]; err != nil {
		return dovi.Summary{}, err
	}
	if s, ok := f.answers[filepath.Base(media)]; ok {
		return s, nil
	}
	return dovi.Summary{Frames: 100, Profile: 7, Layer: dovi.LayerMEL}, nil
}

func (f *fakeAnalyser) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeAnalyser) Cancelled() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cancelled
}

// fakePlaying reports n sessions, or an error.
type fakePlaying struct {
	mu     sync.Mutex
	n      int
	err    error
	checks int
}

func (p *fakePlaying) set(n int, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n, p.err = n, err
}

func (p *fakePlaying) Checks() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.checks
}

func (p *fakePlaying) playing(context.Context) ([]diagnose.Observation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checks++
	if p.err != nil {
		return nil, p.err
	}
	return make([]diagnose.Observation, p.n), nil
}

type rig struct {
	lane    *lane.Lane
	t       *testing.T
	root    string
	db      *store.Store
	clock   *fakeClock
	an      *fakeAnalyser
	play    *fakePlaying
	w       *analysis.Worker
	cancel  context.CancelFunc
	stopped chan struct{}

	finMu    sync.Mutex
	finished []analysis.Record // what Config.OnFinish was told

	// hdr10Plus answers HDR10+ analyses: messages per file name (missing = 0).
	hdrMu     sync.Mutex
	hdr10Plus map[string]int64
	hdrCalls  []string

	// remuxRefusal and remuxErr answer remux analyses per file name (missing
	// = it can be remuxed).
	remuxMu      sync.Mutex
	remuxRefusal map[string]string
	remuxErr     map[string]error
	remuxCalls   []string

	// audioRefusal and audioErr answer audio analyses per file name (missing
	// = a track can be added).
	audioMu      sync.Mutex
	audioRefusal map[string]string
	audioErr     map[string]error
	audioCalls   []string

	// subRefusal and subErr answer subtitle analyses per file name (missing
	// = an SRT sidecar can be made).
	subMu      sync.Mutex
	subRefusal map[string]string
	subErr     map[string]error
	subCalls   []string
	subTracks  []*diagnose.SubtitleTrack // the track each call was about
}

func (r *rig) readSubtitle(_ context.Context, media string, track *diagnose.SubtitleTrack) (string, error) {
	r.subMu.Lock()
	defer r.subMu.Unlock()
	n := filepath.Base(media)
	r.subCalls = append(r.subCalls, n)
	r.subTracks = append(r.subTracks, track)
	return r.subRefusal[n], r.subErr[n]
}

func (r *rig) readAudio(_ context.Context, media string) (string, error) {
	r.audioMu.Lock()
	defer r.audioMu.Unlock()
	n := filepath.Base(media)
	r.audioCalls = append(r.audioCalls, n)
	return r.audioRefusal[n], r.audioErr[n]
}

func (r *rig) readRemux(_ context.Context, media string) (string, error) {
	r.remuxMu.Lock()
	defer r.remuxMu.Unlock()
	n := filepath.Base(media)
	r.remuxCalls = append(r.remuxCalls, n)
	return r.remuxRefusal[n], r.remuxErr[n]
}

func (r *rig) readHDR10Plus(_ context.Context, media string) (hevc.Digest, error) {
	r.hdrMu.Lock()
	defer r.hdrMu.Unlock()
	r.hdrCalls = append(r.hdrCalls, filepath.Base(media))
	return hevc.Digest{Units: 10, SEIMessages: 3, HDR10Plus: r.hdr10Plus[filepath.Base(media)]}, nil
}

func (r *rig) finishedIDs() []string {
	r.finMu.Lock()
	defer r.finMu.Unlock()
	var out []string
	for _, x := range r.finished {
		out = append(out, x.SourceID+":"+string(x.State))
	}
	return out
}

func newRig(t *testing.T, files ...string) *rig {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "library")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(root, f), []byte("media "+f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(filepath.Join(dir, "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	pm, err := libpath.ParsePathMap("/srv=" + root)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, root: root, db: db, clock: newClock(), an: newAnalyser(), play: &fakePlaying{}, lane: &lane.Lane{},
		hdr10Plus: map[string]int64{}, remuxRefusal: map[string]string{}, remuxErr: map[string]error{},
		audioRefusal: map[string]string{}, audioErr: map[string]error{},
		subRefusal: map[string]string{}, subErr: map[string]error{}}
	r.w = analysis.New(analysis.Config{
		Store: db, Analyse: r.an.analyse, AnalyseHDR10Plus: r.readHDR10Plus, AnalyseRemux: r.readRemux,
		AnalyseAudio: r.readAudio, AnalyseSubtitle: r.readSubtitle, Playing: r.play.playing, PathMap: pm, Roots: []string{root},
		Scratch: filepath.Join(dir, "data", "scratch"), ToolsReady: true, Clock: r.clock, Logf: t.Logf, Lane: r.lane,
		OnFinish: func(rec analysis.Record) {
			r.finMu.Lock()
			defer r.finMu.Unlock()
			r.finished = append(r.finished, rec)
		},
	})
	if !r.w.On() {
		t.Fatalf("worker is off: %+v", r.w.Status().Off)
	}
	return r
}

func (r *rig) start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.stopped = cancel, make(chan struct{})
	go func() {
		defer close(r.stopped)
		if err := r.w.Run(ctx); err != nil {
			r.t.Errorf("run: %v", err)
		}
	}()
	r.t.Cleanup(r.stop)
}

func (r *rig) stop() {
	if r.cancel == nil {
		return
	}
	r.cancel()
	<-r.stopped
	r.cancel = nil
}

func (r *rig) enqueue(names ...string) analysis.EnqueueResult {
	r.t.Helper()
	var ts []analysis.Target
	for _, n := range names {
		ts = append(ts, analysis.Target{SourceID: n, Title: "title " + n, ServerPath: "/srv/" + n})
	}
	res, err := r.w.Enqueue(ts)
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

func (r *rig) record(id string) analysis.Record {
	r.t.Helper()
	rec, ok, err := r.db.Analysis(id)
	if err != nil || !ok {
		r.t.Fatalf("no record %s: %v", id, err)
	}
	return rec
}

// eventually polls cond with short real sleeps (never one over 100 ms).
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (r *rig) waitState(id string, s analysis.State) analysis.Record {
	r.t.Helper()
	var rec analysis.Record
	eventually(r.t, id+" to be "+string(s), func() bool {
		var ok bool
		rec, ok, _ = r.db.Analysis(id)
		return ok && rec.State == s
	})
	return rec
}

// tick waits until the worker is waiting on the clock, moves it on by one
// check interval, and waits for the check of what is playing that follows.
func (r *rig) tick() {
	r.t.Helper()
	eventually(r.t, "the worker to wait on the clock", func() bool { return r.clock.Waiters() > 0 })
	before := r.play.Checks()
	r.clock.Advance(analysis.DefaultCheckEvery)
	eventually(r.t, "the check after the tick", func() bool { return r.play.Checks() > before })
}

// A subtitle analysis is about the track its target names: the reader is asked
// about that one, the answer is kept with it, and only a file asked about
// another track is read again.
func TestASubtitleAnalysisIsAboutItsTrack(t *testing.T) {
	r := newRig(t, "a.mkv")
	r.start()
	ask := func(track *diagnose.SubtitleTrack) analysis.EnqueueResult {
		t.Helper()
		res, err := r.w.Enqueue([]analysis.Target{{SourceID: "a", ServerPath: "/srv/a.mkv", Kind: diagnose.AnalysisSubtitle, SubtitleTrack: track}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	second, third := &diagnose.SubtitleTrack{Index: 2, Language: "eng"}, &diagnose.SubtitleTrack{Index: 3, Language: "eng"}
	for i, track := range []*diagnose.SubtitleTrack{nil, second, third} {
		if res := ask(track); res.Queued != 1 {
			t.Fatalf("%d: %+v", i, res)
		}
		if rec := r.waitState("a", analysis.StateDone); !diagnose.SameTrack(rec.SubtitleTrack, track) {
			t.Fatalf("%d: kept %+v", i, rec.SubtitleTrack)
		}
		if res := ask(track); res.Queued != 0 || res.AlreadyAnalysed != 1 {
			t.Fatalf("%d, again: %+v", i, res)
		}
	}
	r.subMu.Lock()
	defer r.subMu.Unlock()
	if len(r.subTracks) != 3 || r.subTracks[0] != nil || !diagnose.SameTrack(r.subTracks[1], second) || !diagnose.SameTrack(r.subTracks[2], third) {
		t.Fatalf("asked about %+v", r.subTracks)
	}
}

// An analysis of another kind is not about a track: its answer is used again
// whatever track is named, also one stored with a track by an earlier build.
func TestOnlyASubtitleAnalysisDependsOnTheTrack(t *testing.T) {
	r := newRig(t, "a.mkv")
	r.start()
	for i, track := range []*diagnose.SubtitleTrack{{Index: 2, Language: "eng"}, {Index: 3, Language: "eng"}, nil} {
		res, err := r.w.Enqueue([]analysis.Target{{SourceID: "a", ServerPath: "/srv/a.mkv", Kind: diagnose.AnalysisDVProfile7, SubtitleTrack: track}})
		if err != nil {
			t.Fatal(err)
		}
		if want := (i == 0); (res.Queued == 1) != want || (res.AlreadyAnalysed == 1) == want {
			t.Fatalf("%d: %+v", i, res)
		}
		r.waitState("a", analysis.StateDone)
	}
}

func TestOldestQueuedFileGoesFirstAndResultsAreClassified(t *testing.T) {
	r := newRig(t, "a.mkv", "b.mkv", "c.mkv")
	r.an.answers["b.mkv"] = dovi.Summary{Frames: 5, Profile: 7, Layer: dovi.LayerFEL}
	r.an.answers["c.mkv"] = dovi.Summary{Frames: 5, Profile: 8}
	for _, n := range []string{"c.mkv", "a.mkv", "b.mkv"} {
		if res := r.enqueue(n); res.Queued != 1 {
			t.Fatalf("%+v", res)
		}
		r.clock.Advance(time.Second)
	}
	r.start()
	r.waitState("b.mkv", analysis.StateDone)
	if got := r.an.Calls(); len(got) != 3 || got[0] != "c.mkv" || got[1] != "a.mkv" || got[2] != "b.mkv" {
		t.Fatalf("order: %v", got)
	}
	a, b, c := r.record("a.mkv"), r.record("b.mkv"), r.record("c.mkv")
	if a.Loss != dovi.LossNone || b.Loss != dovi.LossPicture || c.Loss != dovi.LossUnknown {
		t.Fatalf("classes: %s %s %s", a.Loss, b.Loss, c.Loss)
	}
	if a.Summary == nil || a.Summary.Layer != dovi.LayerMEL || a.Reason == "" || a.StartedAt.IsZero() || a.FinishedAt.IsZero() {
		t.Fatalf("%+v", a)
	}
	fi, _ := os.Stat(filepath.Join(r.root, "a.mkv"))
	if a.Size != fi.Size() || !a.ModTime.Equal(fi.ModTime()) || a.LocalPath == "" {
		t.Fatalf("the file as it was read must be recorded: %+v", a)
	}
	if st := r.w.Status(); !st.On || st.Running != nil || st.Waiting != nil {
		t.Fatalf("idle: %+v", st)
	}
}

func TestAJobLeftRunningByADeadProcessIsReadAgain(t *testing.T) {
	r := newRig(t, "a.mkv")
	local := filepath.Join(r.root, "a.mkv")
	if err := r.db.SaveAnalysis(analysis.Record{SourceID: "a.mkv", ServerPath: "/srv/a.mkv", LocalPath: local,
		State: analysis.StateRunning, QueuedAt: r.clock.Now(), StartedAt: r.clock.Now()}); err != nil {
		t.Fatal(err)
	}
	r.start()
	r.waitState("a.mkv", analysis.StateDone)
	if got := r.an.Calls(); len(got) != 1 {
		t.Fatalf("%v", got)
	}
}

func TestPlaybackCancelsTheReadAndWaitsForSixtyQuietSeconds(t *testing.T) {
	r := newRig(t, "a.mkv")
	r.an.block = true
	r.enqueue("a.mkv")
	r.start()
	running := r.waitState("a.mkv", analysis.StateRunning)
	if st := r.w.Status(); st.Running == nil || st.Running.SourceID != "a.mkv" || !st.Running.Since.Equal(running.StartedAt) {
		t.Fatalf("%+v", st)
	}

	r.tick() // 30 s in, still quiet: keeps reading
	eventually(t, "the second check", func() bool { return r.play.Checks() == 2 })
	if r.an.Cancelled() != 0 {
		t.Fatal("cancelled while nothing played")
	}

	r.play.set(1, nil)
	r.tick() // someone starts watching
	r.waitState("a.mkv", analysis.StateQueued)
	if r.an.Cancelled() != 1 {
		t.Fatal("the read was not cancelled")
	}
	eventually(t, "status to say why", func() bool {
		st := r.w.Status()
		return st.Running == nil && st.Waiting != nil && st.Waiting.Reason == analysis.WaitPlayback
	})
	rec := r.record("a.mkv")
	if !rec.StartedAt.IsZero() || rec.Error != "" {
		t.Fatalf("a re-queued job carries no half result: %+v", rec)
	}

	r.play.set(0, nil)
	r.tick() // first quiet check: not yet
	eventually(t, "the quiet check", func() bool {
		st := r.w.Status()
		return st.Waiting != nil && st.Waiting.Reason == analysis.WaitQuiet
	})
	if n := len(r.an.Calls()); n != 1 {
		t.Fatalf("started after one quiet check: %d calls", n)
	}
	r.tick() // second quiet check, 60 s after the playback: go
	eventually(t, "the restart", func() bool { return len(r.an.Calls()) == 2 })
	close(r.an.release)
	r.waitState("a.mkv", analysis.StateDone)
}

func TestPlaybackAtStartKeepsTheQueueWaiting(t *testing.T) {
	r := newRig(t, "a.mkv")
	r.play.set(2, nil)
	r.enqueue("a.mkv")
	r.start()
	eventually(t, "the worker to wait", func() bool {
		st := r.w.Status()
		return st.Waiting != nil && st.Waiting.Reason == analysis.WaitPlayback
	})
	r.tick()
	r.tick()
	if n := len(r.an.Calls()); n != 0 {
		t.Fatalf("read during playback: %d", n)
	}
	r.play.set(0, nil)
	r.tick()
	r.tick()
	r.waitState("a.mkv", analysis.StateDone)
}

func TestAMediaServerThatCannotBeAskedCountsAsPlaying(t *testing.T) {
	r := newRig(t, "a.mkv")
	r.play.set(0, errors.New("connection refused"))
	r.enqueue("a.mkv")
	r.start()
	eventually(t, "the worker to wait", func() bool {
		st := r.w.Status()
		return st.Waiting != nil && st.Waiting.Reason == analysis.WaitUnreachable
	})
	r.tick()
	if n := len(r.an.Calls()); n != 0 {
		t.Fatalf("worked blind: %d", n)
	}
	r.play.set(0, nil)
	r.tick()
	if n := len(r.an.Calls()); n != 0 {
		t.Fatalf("started after one quiet check: %d", n)
	}
	r.tick()
	r.waitState("a.mkv", analysis.StateDone)
}

func TestLosingTheMediaServerMidReadCancelsIt(t *testing.T) {
	r := newRig(t, "a.mkv")
	r.an.block = true
	r.enqueue("a.mkv")
	r.start()
	r.waitState("a.mkv", analysis.StateRunning)
	r.play.set(0, errors.New("timeout"))
	r.tick()
	r.waitState("a.mkv", analysis.StateQueued)
	if r.an.Cancelled() != 1 {
		t.Fatal("not cancelled")
	}
}

func TestAChangedFileIsAnalysedAgain(t *testing.T) {
	r := newRig(t, "a.mkv")
	r.start()
	if res := r.enqueue("a.mkv"); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
	r.waitState("a.mkv", analysis.StateDone)
	if _, ok, _ := r.w.Result("a.mkv"); !ok {
		t.Fatal("a fresh result must be valid")
	}
	if res := r.enqueue("a.mkv"); res.Queued != 0 || res.AlreadyAnalysed != 1 {
		t.Fatalf("unchanged file queued again: %+v", res)
	}

	local := filepath.Join(r.root, "a.mkv")
	f, err := os.OpenFile(local, os.O_APPEND|os.O_WRONLY, 0) // test fixture, not a library
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("more")
	f.Close()
	fi, _ := os.Stat(local)
	if err := os.Chtimes(local, fi.ModTime(), r.record("a.mkv").ModTime); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.w.Result("a.mkv"); ok {
		t.Fatal("a result for a file of another size must not be valid")
	}
	if res := r.enqueue("a.mkv"); res.Queued != 1 {
		t.Fatalf("size changed: %+v", res)
	}
	// Nothing played since the last start: one quiet check is enough.
	eventually(t, "the second read", func() bool { return len(r.an.Calls()) == 2 })
	r.waitState("a.mkv", analysis.StateDone)

	later := r.record("a.mkv").ModTime.Add(time.Hour)
	if err := os.Chtimes(local, later, later); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.w.Result("a.mkv"); ok {
		t.Fatal("a result for a file with another modification time must not be valid")
	}
	if res := r.enqueue("a.mkv"); res.Queued != 1 {
		t.Fatalf("time changed: %+v", res)
	}
	eventually(t, "the third read", func() bool { return len(r.an.Calls()) == 3 })
}

func TestAFileTheRulesRefuseIsNeverRead(t *testing.T) {
	r := newRig(t, "a.mkv")
	outside := filepath.Join(t.TempDir(), "x.mkv")
	os.WriteFile(outside, []byte("x"), 0o644)
	res, err := r.w.Enqueue([]analysis.Target{
		{SourceID: "out", ServerPath: outside},
		{SourceID: "gone", ServerPath: "/srv/gone.mkv"},
		{SourceID: "dots", ServerPath: "/srv/../a.mkv"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Queued != 0 || len(res.Refused) != 3 {
		t.Fatalf("%+v", res)
	}
	codes := map[string]string{}
	for _, rf := range res.Refused {
		codes[rf.SourceID] = rf.Code
	}
	if codes["out"] != libpath.CodeNotUnderRoot || codes["gone"] != libpath.CodeNotFound || codes["dots"] != libpath.CodeNotUnderRoot {
		t.Fatalf("%v", codes)
	}
	if rec := r.record("out"); rec.State != analysis.StateRefused || rec.Reason == "" {
		t.Fatalf("%+v", rec)
	}
}

func TestAFileThatVanishesBeforeItsTurnIsRefused(t *testing.T) {
	r := newRig(t, "a.mkv")
	r.enqueue("a.mkv")
	os.Remove(filepath.Join(r.root, "a.mkv"))
	r.start()
	rec := r.waitState("a.mkv", analysis.StateRefused)
	if rec.Reason == "" || len(r.an.Calls()) != 0 {
		t.Fatalf("%+v %v", rec, r.an.Calls())
	}
}

func TestAFailedReadIsRecordedAndTheNextOneRuns(t *testing.T) {
	r := newRig(t, "a.mkv", "b.mkv")
	r.an.fail["a.mkv"] = errors.New("ffmpeg: exit status 1: invalid data")
	r.enqueue("a.mkv")
	r.clock.Advance(time.Second)
	r.enqueue("b.mkv")
	r.start()
	rec := r.waitState("a.mkv", analysis.StateFailed)
	if rec.Error == "" || rec.Summary != nil {
		t.Fatalf("%+v", rec)
	}
	r.waitState("b.mkv", analysis.StateDone)
	// A failed file can be queued again.
	if res := r.enqueue("a.mkv"); res.Queued != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestStopEmptiesTheQueueCancelsTheReadAndKeepsResults(t *testing.T) {
	r := newRig(t, "a.mkv", "b.mkv", "c.mkv")
	r.enqueue("a.mkv")
	r.start()
	r.waitState("a.mkv", analysis.StateDone)
	r.an.mu.Lock()
	r.an.block = true
	r.an.mu.Unlock()
	r.enqueue("b.mkv")
	r.clock.Advance(time.Second)
	r.enqueue("c.mkv")
	r.waitState("b.mkv", analysis.StateRunning)
	if res := r.enqueue("b.mkv", "c.mkv"); res.AlreadyQueued != 2 || res.Queued != 0 {
		t.Fatalf("%+v", res)
	}
	n, err := r.w.Stop()
	if err != nil || n != 1 {
		t.Fatalf("stop: %d %v", n, err)
	}
	eventually(t, "the running job to go", func() bool {
		_, ok, _ := r.db.Analysis("b.mkv")
		return !ok && r.w.Status().Running == nil
	})
	if r.an.Cancelled() != 1 {
		t.Fatal("not cancelled")
	}
	list, _ := r.db.Analyses()
	if len(list) != 1 || list[0].SourceID != "a.mkv" || list[0].State != analysis.StateDone {
		t.Fatalf("results kept, queue gone: %+v", list)
	}
}

// OnFinish hears of done and failed reads only: not a read that Stop dropped,
// and not one put back in the queue at shutdown.
func TestOnFinishHearsOfDoneAndFailedReadsOnly(t *testing.T) {
	r := newRig(t, "a.mkv", "b.mkv", "c.mkv")
	r.an.fail["a.mkv"] = errors.New("ffmpeg: exit status 1")
	r.enqueue("a.mkv")
	r.clock.Advance(time.Second)
	r.enqueue("b.mkv")
	r.start()
	r.waitState("b.mkv", analysis.StateDone)
	eventually(t, "both outcomes reported", func() bool { return len(r.finishedIDs()) == 2 })
	if got := r.finishedIDs(); got[0] != "a.mkv:failed" || got[1] != "b.mkv:done" {
		t.Fatalf("%v", got)
	}
	r.an.mu.Lock()
	r.an.block = true
	r.an.mu.Unlock()
	r.enqueue("c.mkv")
	r.waitState("c.mkv", analysis.StateRunning)
	if _, err := r.w.Stop(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the dropped job to go", func() bool { return r.w.Status().Running == nil })
	r.stop()
	if got := r.finishedIDs(); len(got) != 2 {
		t.Fatalf("a dropped read was reported: %v", got)
	}
}

func TestShutdownPutsTheRunningFileBack(t *testing.T) {
	r := newRig(t, "a.mkv")
	r.an.block = true
	r.enqueue("a.mkv")
	r.start()
	r.waitState("a.mkv", analysis.StateRunning)
	r.stop()
	if rec := r.record("a.mkv"); rec.State != analysis.StateQueued {
		t.Fatalf("%+v", rec)
	}
}

func TestOffReasons(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "library")
	os.MkdirAll(root, 0o755)
	base := analysis.Config{Roots: []string{root}, Scratch: filepath.Join(dir, "scratch"), ToolsReady: true}
	codes := func(c analysis.Config) []string {
		var out []string
		for _, o := range analysis.New(c).Status().Off {
			if o.Reason == "" {
				t.Fatalf("a reason without a sentence: %+v", o)
			}
			out = append(out, o.Code)
		}
		return out
	}
	eq := func(got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("got %v, want %v", got, want)
			}
		}
	}
	eq(codes(base))

	c := base
	c.Disabled = true
	c.Scratch = filepath.Join(dir, "never-made")
	eq(codes(c), analysis.OffDisabled)
	if _, err := os.Stat(c.Scratch); !os.IsNotExist(err) {
		t.Fatal("a disabled worker must not create its scratch directory")
	}

	c = base
	c.ToolsReady = false
	eq(codes(c), analysis.OffNoTools)

	c = base
	c.Roots = []string{"", "relative"}
	eq(codes(c), analysis.OffNoRoots)

	c = base
	c.Scratch = filepath.Join(root, "scratch")
	eq(codes(c), analysis.OffScratch)

	c = base
	c.Disabled, c.ToolsReady, c.Roots = true, false, nil
	eq(codes(c), analysis.OffDisabled, analysis.OffNoTools, analysis.OffNoRoots)

	// An off worker returns at once and never asks what is playing.
	c = base
	c.ToolsReady = false
	asked := false
	c.Playing = func(context.Context) ([]diagnose.Observation, error) { asked = true; return nil, nil }
	w := analysis.New(c)
	if err := w.Run(context.Background()); err != nil || asked || w.Status().On {
		t.Fatalf("%v %v %+v", err, asked, w.Status())
	}
}

func TestAFixHoldingTheDiskKeepsTheQueueWaiting(t *testing.T) {
	r := newRig(t, "a.mkv")
	r.lane.TryAcquire("fix", true)
	r.enqueue("a.mkv")
	r.start()
	eventually(t, "the worker to wait", func() bool {
		st := r.w.Status()
		return st.Waiting != nil && st.Waiting.Reason == analysis.WaitOtherWork
	})
	r.tick()
	if n := len(r.an.Calls()); n != 0 {
		t.Fatalf("read beside a fix: %d", n)
	}
	r.lane.Release("fix")
	r.tick()
	r.waitState("a.mkv", analysis.StateDone)
	eventually(t, "the lane to be given back", func() bool { return r.lane.Holder() == "" })
}
