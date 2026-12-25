package fixqueue

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// visibleRig is a worker that is not running, with one finished replace on a
// pool's disk per job id, each a minute younger than the one before.
func visibleRig(t *testing.T, jobs ...string) (*rig, *memJournal, *fakeSwapper, *[]string) {
	t.Helper()
	openGate(t)
	r, j, sw := replaceRig(t, placement.ReplaceKeep)
	r.build()
	var lines []string
	r.w.cfg.Logf = func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	for i, id := range jobs {
		at := r.clk.Now().Add(time.Duration(i) * time.Minute)
		j.Save(swap.Record{JobID: id, Op: swap.OpReplace, State: swap.StateDone, Path: "/disks/1/films/" + id + ".mkv", ExchangedAt: at,
			Member: &swap.MemberRoute{PoolDir: "/pool/films", Branch: "/disks/1", Visibility: swap.VisibilityPending, PendingSince: at}})
	}
	r.clk.Advance(time.Duration(len(jobs)) * time.Minute)
	return r, j, sw, &lines
}

// routeAnswer makes a ConfirmVisible answer of a change to the route.
func routeAnswer(change func(m *swap.MemberRoute)) func(context.Context, swap.Record) (swap.Record, error) {
	return func(_ context.Context, r swap.Record) (swap.Record, error) {
		m := *r.Member
		change(&m)
		r.Member = &m
		return r, nil
	}
}

func count(lines []string, part string) (n int) {
	for _, l := range lines {
		if strings.Contains(l, part) {
			n++
		}
	}
	return n
}

// A sample that differs costs no full read, so it is asked again at every idle
// look; a full read that did not confirm is not repeated for an hour, also by a
// restarted service, which knows it from the journal.
func TestWatcherSkipsFullReadOnSampleMismatch(t *testing.T) {
	r, j, sw, _ := visibleRig(t, "a-1")
	sw.confirm = routeAnswer(func(m *swap.MemberRoute) { m.VisibleNote = "the pool still reads other bytes" })
	r.w.poolVisibleTurn(context.Background())
	r.w.poolVisibleTurn(context.Background())
	if len(sw.asked) != 2 || !j.get("a-1").Member.VisibleReadAt.IsZero() {
		t.Fatalf("asked %v, %+v", sw.asked, j.get("a-1").Member)
	}
	sw.confirm = routeAnswer(func(m *swap.MemberRoute) { m.VisibleReadAt = r.clk.Now() })
	r.w.poolVisibleTurn(context.Background())
	r.build()
	r.w.poolVisibleTurn(context.Background())
	if len(sw.asked) != 3 {
		t.Fatalf("read whole again within the hour: %v", sw.asked)
	}
	r.clk.Advance(swap.VisibleReadEvery)
	r.w.poolVisibleTurn(context.Background())
	if len(sw.asked) != 4 {
		t.Fatalf("not asked after the hour: %v", sw.asked)
	}
}

func TestStatusReportsOldestPending(t *testing.T) {
	r, j, sw, lines := visibleRig(t, "a-1", "b-1")
	if r.w.Status().PoolVisibility != nil {
		t.Fatal("counted before the first look")
	}
	r.w.poolVisibleTurn(context.Background())
	v := r.w.Status().PoolVisibility
	if v == nil || v.Pending != 2 || !v.OldestSince.Equal(j.get("a-1").ExchangedAt) || v.OldestSeconds != 120 {
		t.Fatalf("%+v", v)
	}
	if !slices.Equal(sw.asked, []string{"a-1", "b-1"}) {
		t.Fatalf("not oldest first: %v", sw.asked)
	}
	// The age runs on between two looks.
	r.clk.Advance(72 * time.Second)
	if v = r.w.Status().PoolVisibility; v.OldestSeconds != 192 {
		t.Fatalf("%+v", v)
	}
	sw.confirm = routeAnswer(func(m *swap.MemberRoute) { m.Visibility, m.VisibleAt = swap.VisibilityConfirmed, r.clk.Now() })
	r.w.poolVisibleTurn(context.Background())
	if r.w.Status().PoolVisibility != nil || count(*lines, "pool visibility confirmed after 3m12s: /pool/films/a-1.mkv") != 1 {
		t.Fatalf("%+v %q", r.w.Status().PoolVisibility, *lines)
	}
}

func TestPendingPastADayIsLoggedOnce(t *testing.T) {
	r, _, sw, lines := visibleRig(t, "a-1")
	sw.confirm = routeAnswer(func(m *swap.MemberRoute) { m.VisibleNote = "a program may hold the old file open" })
	r.w.poolVisibleTurn(context.Background())
	if count(*lines, "still pending") != 0 {
		t.Fatalf("%q", *lines)
	}
	r.clk.Advance(PoolVisibleSlow)
	r.w.poolVisibleTurn(context.Background())
	r.w.poolVisibleTurn(context.Background())
	if count(*lines, "still pending after 24h1m0s: /pool/films/a-1.mkv: a program may hold") != 1 || count(*lines, "still pending") != 1 {
		t.Fatalf("%q", *lines)
	}
}

// An undone replace waits no more; its undo does, unless it ended in conflict.
func TestUndoTakesOverTheWait(t *testing.T) {
	r, j, sw, _ := visibleRig(t, "a-1")
	undo := j.get("a-1")
	undo.JobID, undo.Op, undo.Undoes = "a-1-undo", swap.OpUndoReplace, "a-1"
	j.Save(undo)
	r.w.poolVisibleTurn(context.Background())
	if !slices.Equal(sw.asked, []string{"a-1-undo"}) || r.w.Status().PoolVisibility.Pending != 1 {
		t.Fatalf("asked %v", sw.asked)
	}
	undo.State = swap.StateConflict
	j.Save(undo)
	sw.asked = nil
	r.w.poolVisibleTurn(context.Background())
	if !slices.Equal(sw.asked, []string{"a-1"}) {
		t.Fatalf("asked %v", sw.asked)
	}
}

func TestWatcherWaitsForAnIdleServiceAndAFreeDisk(t *testing.T) {
	r, _, sw, _ := visibleRig(t, "a-1")
	turn := func(want int, when string) {
		t.Helper()
		r.w.poolVisibleTurn(context.Background())
		if len(sw.asked) != want {
			t.Fatalf("%s: asked %d times, want %d", when, len(sw.asked), want)
		}
	}
	r.lane.TryAcquire("analysis", false)
	turn(0, "file analysis reads")
	r.lane.TryAcquire(LaneName, true)
	r.lane.Release("analysis")
	turn(0, "a fix waits for the disk")
	r.lane.Unwant(LaneName)
	r.playing.Store(true)
	turn(0, "something plays")
	r.playing.Store(false)
	for i := 1; i < r.w.cfg.QuietTurns; i++ {
		turn(0, "just after playback")
	}
	turn(1, "quiet again")
	if r.lane.Holder() != "" {
		t.Fatal("the lane was not given back")
	}
	sw.confirm = func(ctx context.Context, rec swap.Record) (swap.Record, error) {
		if r.lane.Holder() != visibleLane {
			t.Error("read without the lane")
		}
		r.playing.Store(true)
		for ctx.Err() == nil { // a long read, until playback stops it
			r.clk.Advance(analysisCheck)
			time.Sleep(time.Millisecond)
		}
		return rec, ctx.Err()
	}
	turn(2, "playback during the read")
	if !r.w.visSawBusy || r.lane.Holder() != "" {
		t.Fatal("the stop by playback was not kept")
	}
}

func TestRunPoolVisibleNeedsTheGate(t *testing.T) {
	r, _, sw, _ := visibleRig(t, "a-1")
	shutGate(t)
	r.w.RunPoolVisible(context.Background()) // returns at once
	if len(sw.asked) != 0 {
		t.Fatal("asked behind a shut gate")
	}
	openGate(t)
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { r.w.RunPoolVisible(ctx); close(ended) }()
	r.until("a look", func() bool { sw.mu.Lock(); defer sw.mu.Unlock(); return len(sw.asked) > 1 })
	cancel()
	<-ended
}

// The next fix stays back until the watcher has looked once at the film replaced
// last: a look that waits for a whole fix holds the question about the film too.
func TestNextFixWaitsForTheFirstLook(t *testing.T) {
	r, j, sw, _ := visibleRig(t, "a-1")
	r.enqueue(r.film("next.mkv", 10))
	ready := func() bool {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(50*time.Millisecond, cancel) // ends the wait of a fix that stays back
		_, _, _, _, ok := r.w.ready(ctx)
		if ok {
			r.lane.Release(LaneName)
		}
		return ok
	}
	if ready() {
		t.Fatal("the next fix started before the look")
	}
	if !r.waitingFor(WaitOtherWork)() {
		t.Fatalf("%+v", r.w.Status().Waiting)
	}
	sw.confirm = routeAnswer(func(m *swap.MemberRoute) { m.VisibleNote = "a program may hold the old file open" })
	r.w.poolVisibleTurn(context.Background())
	if len(sw.asked) != 1 {
		t.Fatalf("the waiting fix kept the watcher from its look: %v", sw.asked)
	}
	if rec := j.get("a-1"); rec.Member.VisibleNote == "" {
		rec.Member.VisibleNote = "a program may hold the old file open"
		j.Save(rec)
	}
	if !ready() {
		t.Fatal("one look did not end the wait")
	}
}

func TestNextFixWaitsTenMinutesAtMost(t *testing.T) {
	r, _, _, _ := visibleRig(t, "a-1")
	if !r.w.visibleFirst() {
		t.Fatal("does not wait for a file nobody looked at")
	}
	r.clk.Advance(visibleFirstFor)
	if r.w.visibleFirst() {
		t.Fatal("the queue stands still for a look that does not come")
	}
}
