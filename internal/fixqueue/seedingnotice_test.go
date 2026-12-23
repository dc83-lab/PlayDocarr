package fixqueue

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// The batched seeding notice (docs/decisions/2026-12-09-batched-seeding-notice.md).

// seedRig is a worker on a `wait for one link` library behind the open gate
// whose fixes each wait for release before they run.
func seedRig(t *testing.T) (*rig, chan struct{}) {
	t.Helper()
	openGate(t)
	r, _, sw := replaceRig(t, placement.WaitOneLink)
	sw.undo = func(u swap.Record) (swap.Record, error) { u.State = swap.StateDone; return u, nil }
	release := make(chan struct{})
	r.run = func(ctx context.Context, j fix.Job) (fix.Result, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return fix.Result{}, ctx.Err()
		}
		return verifiedRun(ctx, j)
	}
	r.start()
	return r, release
}

// seedingFilm is a film whose original a torrent client's second link holds;
// unlink ends its seeding.
func (r *rig) seedingFilm(name string) (Target, func()) {
	r.t.Helper()
	tg := r.film(name, 10)
	tg.NoCanary = true
	link := filepath.Join(r.scratch, "torrent-"+name+".mkv")
	if err := os.Link(tg.ServerPath, link); err != nil {
		r.t.Fatal(err)
	}
	return tg, func() { os.Remove(link) }
}

// idOf is the fix of a film.
func (r *rig) idOf(name string) string {
	r.t.Helper()
	recs, _ := r.store.Fixes()
	for _, rec := range recs {
		if rec.SourceID == "src-"+name {
			return rec.ID
		}
	}
	r.t.Fatalf("no fix of %s", name)
	return ""
}

// noticeTurn is one later-replace turn an hour after the last, then the
// notice step.
func (r *rig) noticeTurn() SeedingNotice { return r.noticeTurnOn(r.w) }

func (r *rig) noticeTurnOn(w *Worker) SeedingNotice {
	r.clk.Advance(placement.LinkScanEvery)
	w.laterReplaceTurn(context.Background())
	return w.seedingNoticeTurn()
}

func (r *rig) noticesSeen() []SeedingNotice {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]SeedingNotice(nil), r.notices...)
}

func titles(items []SeedingItem) map[string]bool {
	out := map[string]bool{}
	for _, it := range items {
		out[it.Title] = true
	}
	return out
}

func (r *rig) stateOf(name string) State { return r.state(r.idOf(name)).State }

// A night of fixes on a seeding library gives one notice after the night,
// not one per film; the end of seeding gives one more.
func TestSeedingNoticeBatchesANight(t *testing.T) {
	r, release := seedRig(t)
	a, endA := r.seedingFilm("A")
	b, endB := r.seedingFilm("B")
	c, _ := r.seedingFilm("C")
	r.enqueue(a, b, c)
	r.until("A runs", func() bool { return r.stateOf("A") == StateRunning })

	release <- struct{}{}
	r.until("A done, B runs", func() bool { return r.stateOf("A") == StateDone && r.stateOf("B") == StateRunning })
	if n := r.noticeTurn(); !n.Empty() {
		t.Fatalf("told while a fix runs: %+v", n)
	}
	if sw := r.state(r.idOf("A")).SeedingWait; sw == nil || sw.WaitSince.IsZero() || !sw.WaitNoticed.IsZero() {
		t.Fatalf("A's wait not tracked: %+v", sw)
	}

	release <- struct{}{}
	r.until("B done, C runs", func() bool { return r.stateOf("B") == StateDone && r.stateOf("C") == StateRunning })
	if n := r.noticeTurn(); !n.Empty() {
		t.Fatalf("told while a fix runs: %+v", n)
	}

	release <- struct{}{}
	r.until("C done", func() bool { return r.stateOf("C") == StateDone && r.w.Status().Running == nil })
	n := r.noticeTurn()
	if got := titles(n.Waiting); len(n.Waiting) != 3 || !got["A"] || !got["B"] || !got["C"] || len(n.Ended)+len(n.NoLongerWaiting) != 0 {
		t.Fatalf("one notice of three waits: %+v", n)
	}
	for _, it := range n.Waiting {
		if it.Since.IsZero() || it.Replaced || it.FixID == "" || it.SourceID == "" {
			t.Fatalf("item %+v", it)
		}
	}
	if seen := r.noticesSeen(); len(seen) != 1 {
		t.Fatalf("%d notices", len(seen))
	}
	if n := r.noticeTurn(); !n.Empty() {
		t.Fatalf("told twice: %+v", n)
	}

	endA()
	endB()
	if n := r.noticeTurn(); !n.Empty() { // the first quiet scan: not ended yet
		t.Fatalf("%+v", n)
	}
	n = r.noticeTurn() // the second: due, and the copies replace
	if got := titles(n.Ended); len(n.Ended) != 2 || !got["A"] || !got["B"] || len(n.Waiting)+len(n.NoLongerWaiting) != 0 {
		t.Fatalf("one notice of two ends: %+v", n)
	}
	for _, it := range n.Ended {
		if !it.Replaced || it.EndedAt.IsZero() || it.Seeding != nil {
			t.Fatalf("ended item %+v", it)
		}
	}
	for range 3 {
		r.noticeTurn()
	}
	if seen := r.noticesSeen(); len(seen) != 2 {
		t.Fatalf("%d notices: %+v", len(seen), seen)
	}
	if sw := r.state(r.idOf("C")).SeedingWait; sw.WaitNoticed.IsZero() || !sw.EndNoticed.IsZero() {
		t.Fatalf("C still waits, told once: %+v", sw)
	}
}

// publishOne publishes the fix of one film and returns its id.
func publishOne(r *rig, release chan struct{}, tg Target) string {
	r.t.Helper()
	r.enqueue(tg)
	name := tg.Title
	r.until(name+" runs", func() bool { return r.stateOf(name) == StateRunning })
	release <- struct{}{}
	r.until(name+" published", func() bool { return r.stateOf(name) == StateDone && r.w.Status().Running == nil })
	return r.idOf(name)
}

// A copy whose scans were quiet from the first one replaces its original
// without anything to tell.
func TestSeedingNoticeQuietFromTheStartIsNeverTold(t *testing.T) {
	r, release := seedRig(t)
	tg := r.film("A", 10)
	tg.NoCanary = true
	id := publishOne(r, release, tg)
	for range 4 {
		if n := r.noticeTurn(); !n.Empty() {
			t.Fatalf("%+v", n)
		}
	}
	rec := r.state(id)
	if !rec.Result.Replaced || rec.SeedingWait != nil || len(r.noticesSeen()) != 0 {
		t.Fatalf("%+v %+v %d", rec.Result, rec.SeedingWait, len(r.noticesSeen()))
	}
}

// A told wait whose replace stopped is told as no longer waiting; one that
// stopped before it was told, or whose fix was undone, is never told.
func TestSeedingNoticeNoLongerWaiting(t *testing.T) {
	t.Run("stopped after it was told", func(t *testing.T) {
		r, release := seedRig(t)
		tg, _ := r.seedingFilm("A")
		id := publishOne(r, release, tg)
		if n := r.noticeTurn(); len(n.Waiting) != 1 {
			t.Fatalf("%+v", n)
		}
		r.mu.Lock()
		r.ps.Preset = placement.SideBySide // the library no longer replaces
		r.mu.Unlock()
		n := r.noticeTurn()
		if len(n.NoLongerWaiting) != 1 || n.NoLongerWaiting[0].FixID != id || n.NoLongerWaiting[0].Replaced ||
			len(n.Waiting)+len(n.Ended) != 0 {
			t.Fatalf("%+v", n)
		}
		if sw := r.state(id).SeedingWait; sw.EndNoticed.IsZero() {
			t.Fatalf("%+v", sw)
		}
		if r.noticeTurn(); len(r.noticesSeen()) != 2 {
			t.Fatalf("%+v", r.noticesSeen())
		}
	})
	t.Run("stopped before it was told", func(t *testing.T) {
		r, release := seedRig(t)
		tg, _ := r.seedingFilm("A")
		id := publishOne(r, release, tg)
		r.clk.Advance(placement.LinkScanEvery)
		r.w.laterReplaceTurn(context.Background()) // the wait starts, not told
		r.mu.Lock()
		r.ps.Preset = placement.SideBySide
		r.mu.Unlock()
		if n := r.noticeTurn(); !n.Empty() {
			t.Fatalf("%+v", n)
		}
		if sw := r.state(id).SeedingWait; sw == nil || sw.EndNoticed.IsZero() || len(r.noticesSeen()) != 0 {
			t.Fatalf("not marked silently: %+v", sw)
		}
	})
	t.Run("undone", func(t *testing.T) {
		r, release := seedRig(t)
		tg, _ := r.seedingFilm("A")
		id := publishOne(r, release, tg)
		if n := r.noticeTurn(); len(n.Waiting) != 1 {
			t.Fatalf("%+v", n)
		}
		if _, _, err := r.w.Undo(id); err != nil {
			t.Fatal(err)
		}
		if n := r.noticeTurn(); !n.Empty() {
			t.Fatalf("an undone fix told: %+v", n)
		}
		if sw := r.state(id).SeedingWait; sw.EndNoticed.IsZero() {
			t.Fatalf("%+v", sw)
		}
	})
}

// A new worker on the same store tells nothing it was told before, and
// what it tells it tells once.
func TestSeedingNoticeRestartSendsNothingTwice(t *testing.T) {
	r, release := seedRig(t)
	a, endA := r.seedingFilm("A")
	publishOne(r, release, a)
	if n := r.noticeTurn(); len(n.Waiting) != 1 {
		t.Fatalf("%+v", n)
	}
	b, _ := r.seedingFilm("B")
	publishOne(r, release, b)
	endA()

	cfg := r.w.cfg
	w := New(cfg) // the restart: the last-sent time is gone, the marks stay
	// B's wait starts and A's first quiet scan: only B is news.
	if n := r.noticeTurnOn(w); len(n.Waiting) != 1 || n.Waiting[0].Title != "B" || len(n.Ended) != 0 {
		t.Fatalf("after the restart: %+v", n)
	}
	n := r.noticeTurnOn(w)
	if len(n.Ended) != 1 || n.Ended[0].Title != "A" || len(n.Waiting) != 0 {
		t.Fatalf("A's end: %+v", n)
	}
	again := New(cfg)
	if n := again.seedingNoticeTurn(); !n.Empty() {
		t.Fatalf("told twice across a restart: %+v", n)
	}
	if seen := r.noticesSeen(); len(seen) != 3 {
		t.Fatalf("%d notices", len(seen))
	}
}

// While the queue waits for something short (playback), the notice waits
// for the queue until its oldest item is a day old; while it waits for
// something that lasts hours (a test answer), the notice goes at once.
func TestSeedingNoticeWhileTheQueueWaits(t *testing.T) {
	t.Run("short wait: the 24-hour rule", func(t *testing.T) {
		r, release := seedRig(t)
		a, _ := r.seedingFilm("A")
		publishOne(r, release, a)
		r.mu.Lock()
		r.ws.WindowStart, r.ws.WindowEnd = "00:00", "23:59" // the window never shuts on the queue
		r.mu.Unlock()
		r.playing.Store(true)
		b := r.film("B", 10)
		b.NoCanary = true
		r.enqueue(b)
		r.until("the queue waits for playback", r.waitingFor(analysis.WaitPlayback))

		first := r.noticeTurn() // the wait starts
		since := r.state(r.idOf("A")).SeedingWait.WaitSince
		if !first.Empty() {
			t.Fatalf("told while a fix is queued: %+v", first)
		}
		for r.clk.Now().Add(placement.LinkScanEvery).Sub(since) < seedingNoticeMaxAge {
			if n := r.noticeTurn(); !n.Empty() {
				t.Fatalf("told after %v: %+v", r.clk.Now().Sub(since), n)
			}
		}
		if n := r.noticeTurn(); len(n.Waiting) != 1 || r.clk.Now().Sub(since) != seedingNoticeMaxAge {
			t.Fatalf("not told after a day: %+v", n)
		}
		if r.stateOf("B") != StateQueued {
			t.Fatalf("the queue moved: %+v", r.w.Status())
		}
	})
	t.Run("waiting on a test answer", func(t *testing.T) {
		r, release := seedRig(t)
		a, _ := r.seedingFilm("A")
		b, _ := r.seedingFilm("B")
		a.NoCanary, b.NoCanary = false, false // one batch: A is its test copy
		r.enqueue(a, b)
		r.until("A runs", func() bool { return r.stateOf("A") == StateRunning })
		release <- struct{}{}
		r.until("the batch waits on A's test", r.waitingFor(WaitCanary))
		n := r.noticeTurn()
		if len(n.Waiting) != 1 || n.Waiting[0].Title != "A" {
			t.Fatalf("%+v", n)
		}
	})
}

// No notice handler: the waits are still marked told.
func TestSeedingNoticeWithoutAHandlerStillMarks(t *testing.T) {
	r, release := seedRig(t)
	a, _ := r.seedingFilm("A")
	id := publishOne(r, release, a)
	r.w.cfg.OnSeedingNotice = nil
	if n := r.noticeTurn(); len(n.Waiting) != 1 {
		t.Fatalf("%+v", n)
	}
	if sw := r.state(id).SeedingWait; sw.WaitNoticed.IsZero() || len(r.noticesSeen()) != 0 {
		t.Fatalf("%+v", sw)
	}
}

// Behind the shut gate nothing is tracked and nothing is told.
func TestSeedingNoticeNeedsTheGate(t *testing.T) {
	shutGate(t)
	r := newRig(t)
	j := newMemJournal()
	r.journal, r.swapper = j, &fakeSwapper{j: j}
	r.start()
	past := r.clk.Now().Add(-48 * time.Hour)
	r.store.SaveFix(Record{ID: "a", State: StateDone, Attempts: 1, Result: &fix.Result{Sibling: "/x"},
		LaterReplace: &LaterReplace{}})
	r.store.SaveFix(Record{ID: "b", State: StateDone, Attempts: 1, Result: &fix.Result{Sibling: "/y"},
		LaterReplace: &LaterReplace{}, SeedingWait: &SeedingWait{WaitSince: past}})
	r.clk.Advance(placement.LinkScanEvery)
	r.w.laterReplaceTurn(context.Background())
	if n := r.w.seedingNoticeTurn(); !n.Empty() || len(r.noticesSeen()) != 0 {
		t.Fatalf("told behind the shut gate: %+v", n)
	}
	if sw := r.state("a").SeedingWait; sw != nil {
		t.Fatalf("tracked behind the shut gate: %+v", sw)
	}
	if sw := r.state("b").SeedingWait; !sw.WaitNoticed.IsZero() {
		t.Fatalf("marked behind the shut gate: %+v", sw)
	}
}

// relink gives a film's original its torrent client's second link again:
// seeding resumed.
func (r *rig) relink(tg Target) {
	r.t.Helper()
	if err := os.Link(tg.ServerPath, filepath.Join(r.scratch, "torrent-"+tg.Title+".mkv")); err != nil {
		r.t.Fatal(err)
	}
}

// scan is one later-replace turn an hour after the last, without the notice
// step.
func (r *rig) scan() {
	r.clk.Advance(placement.LinkScanEvery)
	r.w.laterReplaceTurn(context.Background())
}

// Seeding that resumes while the due replace is still held back (here by
// playback) undoes the end: an end nobody was told of is cleared, and after
// an end that was told a new wait starts and is told again.
func TestSeedingNoticeSeedingResumes(t *testing.T) {
	t.Run("end not told yet", func(t *testing.T) {
		r, release := seedRig(t)
		tg, end := r.seedingFilm("A")
		id := publishOne(r, release, tg)
		if n := r.noticeTurn(); len(n.Waiting) != 1 {
			t.Fatalf("%+v", n)
		}
		r.playing.Store(true)
		end()
		r.scan()
		r.scan() // due, held back by playback
		if sw := r.state(id).SeedingWait; sw.EndedAt.IsZero() || r.state(id).LaterReplace == nil {
			t.Fatalf("not due and held: %+v", sw)
		}
		r.relink(tg)
		r.scan()
		sw := r.state(id).SeedingWait
		if !sw.EndedAt.IsZero() || sw.WaitNoticed.IsZero() || !sw.EndNoticed.IsZero() {
			t.Fatalf("the end stays: %+v", sw)
		}
		if n := r.w.seedingNoticeTurn(); !n.Empty() {
			t.Fatalf("told again while the told wait goes on: %+v", n)
		}
	})
	t.Run("end told", func(t *testing.T) {
		r, release := seedRig(t)
		tg, end := r.seedingFilm("A")
		id := publishOne(r, release, tg)
		if n := r.noticeTurn(); len(n.Waiting) != 1 {
			t.Fatalf("%+v", n)
		}
		r.playing.Store(true)
		end()
		r.noticeTurn()
		if n := r.noticeTurn(); len(n.Ended) != 1 || n.Ended[0].Replaced { // due, held back by playback
			t.Fatalf("the end: %+v", n)
		}
		r.relink(tg)
		n := r.noticeTurn()
		if len(n.Waiting) != 1 || n.Waiting[0].FixID != id || len(n.Ended)+len(n.NoLongerWaiting) != 0 {
			t.Fatalf("the new wait: %+v", n)
		}
		if sw := r.state(id).SeedingWait; sw.WaitSince != r.clk.Now() || !sw.EndedAt.IsZero() || !sw.EndNoticed.IsZero() {
			t.Fatalf("%+v", sw)
		}
	})
}

// A rejected test copy never replaces its original: its wait stops at the
// next scan, while seeding still goes on, and the notice says it no longer
// waits, at the time it stopped.
func TestSeedingNoticeFailedTestStopsTheWait(t *testing.T) {
	r, release := seedRig(t)
	a, _ := r.seedingFilm("A")
	b, _ := r.seedingFilm("B")
	a.NoCanary, b.NoCanary = false, false // one batch: A is its test copy
	r.enqueue(a, b)
	r.until("A runs", func() bool { return r.stateOf("A") == StateRunning })
	release <- struct{}{}
	r.until("the batch waits on A's test", r.waitingFor(WaitCanary))
	id := r.idOf("A")
	if n := r.noticeTurn(); len(n.Waiting) != 1 || n.Waiting[0].FixID != id {
		t.Fatalf("%+v", n)
	}
	if _, _, err := r.w.Reject(id); err != nil {
		t.Fatal(err)
	}
	n := r.noticeTurn()
	if len(n.NoLongerWaiting) != 1 || n.NoLongerWaiting[0].FixID != id || len(n.Waiting)+len(n.Ended) != 0 {
		t.Fatalf("%+v", n)
	}
	lr := r.state(id).LaterReplace
	if lr == nil || !strings.Contains(lr.Stopped, "the test of this copy did not pass") || !lr.StoppedAt.Equal(r.clk.Now()) {
		t.Fatalf("%+v", lr)
	}
}

// A replace whose outcome reaches the fix only through the journal (the
// process stopped, or the save failed, after the exchange) still ends the
// wait, at the journal's time, so the notice tells it replaced its original.
func TestSeedingWaitEndsWithAJournaledReplace(t *testing.T) {
	since := time.Date(2026, 3, 1, 1, 0, 0, 0, time.UTC)
	rec := Record{ID: "a", State: StateDone, Result: &fix.Result{Sibling: "/lib/a.dpd.mkv"},
		LaterReplace: &LaterReplace{Links: 1, LastScan: since.Add(time.Hour)},
		SeedingWait:  &SeedingWait{WaitSince: since, WaitNoticed: since}}
	at := since.Add(3 * time.Hour)
	applyLaterReplace(&rec, swap.Record{State: swap.StateDone, Path: "/lib/a.mkv", UpdatedAt: at}, nil)
	if !rec.Result.Replaced || !rec.SeedingWait.EndedAt.Equal(at) || seedingPendingOf(rec) != seedingEnded {
		t.Fatalf("%+v %+v %v", rec.Result, rec.SeedingWait, seedingPendingOf(rec))
	}
	// A wait the scan already ended keeps its end.
	ended := since.Add(2 * time.Hour)
	rec = Record{ID: "b", State: StateDone, Result: &fix.Result{Sibling: "/lib/b.dpd.mkv"}, LaterReplace: &LaterReplace{},
		SeedingWait: &SeedingWait{WaitSince: since, EndedAt: ended}}
	applyLaterReplace(&rec, swap.Record{State: swap.StateDone, Path: "/lib/b.mkv", UpdatedAt: at}, nil)
	if !rec.SeedingWait.EndedAt.Equal(ended) {
		t.Fatalf("%+v", rec.SeedingWait)
	}
}
