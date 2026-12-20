package swap

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// poolLib is a memberLib with a pool that serves the bytes a test says, as
// fsops.PoolShowsFile would read them.
type poolLib struct {
	*memberLib
	now       time.Time
	serves    string // what a new descriptor through the pool reads
	period    time.Duration
	periodErr error
	asked     int // looks at the pool
	reads     int // full reads
	onRead    func()
}

// wholeHash stands in for a full SHA-256; the copy's is the one newMemberLib
// journals.
func wholeHash(body string) string {
	if body == bytesC {
		return "full"
	}
	return "hash of " + body
}

func newPoolLib(t *testing.T) *poolLib {
	t.Helper()
	l := &poolLib{memberLib: newMemberLib(t), now: exT0, serves: bytesA, period: 2 * time.Second}
	l.s.Now = func() time.Time { return l.now }
	l.s.poolCachePeriod = func(name string) (time.Duration, error) {
		if name != l.pool(l.path) {
			t.Errorf("asked for the settings of %s", name)
		}
		return l.period, l.periodErr
	}
	l.s.hashVisible = func(_ context.Context, path string, _ fsops.Identity) (string, error) {
		l.other = append(l.other, path)
		b, err := os.ReadFile(path)
		return wholeHash(string(b)), err
	}
	l.s.poolShows = func(ctx context.Context, pool, member string, _ fsops.Identity, full func() (string, error)) (bool, string) {
		l.asked++
		if pool != l.pool(l.path) || member != l.path {
			t.Errorf("asked about %s and %s", pool, member)
		}
		b, err := os.ReadFile(member)
		if err != nil || string(b) != l.serves {
			return false, "the pool still reads other bytes"
		}
		sum, err := full()
		if err != nil {
			return false, err.Error()
		}
		l.reads++
		if l.onRead != nil {
			l.onRead()
		}
		if ctx.Err() != nil {
			return false, "stopped"
		}
		return sum == wholeHash(l.serves), "full read differs"
	}
	return l
}

func (l *poolLib) last() Record { return l.j.recs[len(l.j.recs)-1] }

// done replaces and steps past the cache period.
func (l *poolLib) done() Record {
	l.t.Helper()
	r, err := l.replace()
	if err != nil {
		l.t.Fatal(err)
	}
	l.now = l.now.Add(time.Minute)
	return r
}

func (l *poolLib) confirm(r Record) Record {
	l.t.Helper()
	got, err := l.s.ConfirmVisible(context.Background(), r)
	if err != nil {
		l.t.Fatal(err)
	}
	return got
}

func TestConfirmVisibleKeepsPendingWhileOldBytesRead(t *testing.T) {
	l := newPoolLib(t)
	r := l.done()
	n := len(l.j.recs)
	got := l.confirm(r)
	if got.Member.Visibility != VisibilityPending || !strings.Contains(got.Member.VisibleNote, "other bytes") || !got.Member.VisibleAt.IsZero() {
		t.Fatalf("%+v", got.Member)
	}
	if !got.Member.VisibleReadAt.IsZero() || l.reads != 0 {
		t.Fatal("the file was read whole although the sample differs")
	}
	if len(l.j.recs) != n+1 || *l.last().Member != *got.Member || !got.UpdatedAt.Equal(r.UpdatedAt) || got.State != StateDone {
		t.Fatalf("journal %+v", l.last())
	}
	if r.Member.VisibleNote != "" {
		t.Fatal("the caller's record was changed")
	}
	// The same answer again is asked for, but is no news for the journal.
	if l.confirm(got); len(l.j.recs) != n+1 || l.asked != 2 {
		t.Fatalf("%d records, %d looks", len(l.j.recs), l.asked)
	}
	l.pinnedOnly()
}

func TestConfirmVisibleConfirmsAfterHandleCloses(t *testing.T) {
	l := newPoolLib(t)
	r := l.confirm(l.done())
	l.serves, l.now = bytesC, l.now.Add(3*time.Minute)
	got := l.confirm(r)
	m := got.Member
	if m.Visibility != VisibilityConfirmed || !m.VisibleAt.Equal(l.now) || m.VisibleNote != "" || !m.PendingSince.Equal(got.ExchangedAt) {
		t.Fatalf("%+v", m)
	}
	if *l.last().Member != *m || !got.UpdatedAt.Equal(r.UpdatedAt) || VisibilityOpen(got) {
		t.Fatalf("journal %+v", l.last())
	}
}

func TestConfirmVisibleWaitsOneCachePeriod(t *testing.T) {
	l := newPoolLib(t)
	r, err := l.replace()
	if err != nil {
		t.Fatal(err)
	}
	l.serves = bytesC
	l.now = r.ExchangedAt.Add(l.period - 1)
	if got := l.confirm(r); got.Member.Visibility != VisibilityPending || l.asked != 0 {
		t.Fatalf("the pool was asked within its cache period: %+v", got.Member)
	}
	l.now = r.ExchangedAt.Add(l.period)
	if got := l.confirm(r); got.Member.Visibility != VisibilityConfirmed {
		t.Fatalf("%+v", got.Member)
	}
	// Unknown settings never count as a period that passed.
	l.periodErr, l.asked = errors.New("no control file"), 0
	if got := l.confirm(r); got.Member.Visibility != VisibilityPending || !strings.Contains(got.Member.VisibleNote, "no control file") || l.asked != 0 {
		t.Fatalf("%+v", got.Member)
	}
}

func TestConfirmVisibleNeverClearsVisibleAt(t *testing.T) {
	l := newPoolLib(t)
	r := l.done()
	l.serves = bytesC
	r = l.confirm(r)
	at, n := r.Member.VisibleAt, len(l.j.recs)
	l.serves, l.now = bytesX, l.now.Add(48*time.Hour)
	if got := l.confirm(r); got.Member.Visibility != VisibilityConfirmed || !got.Member.VisibleAt.Equal(at) || len(l.j.recs) != n {
		t.Fatalf("%+v", got.Member)
	}
	if got, err := l.s.Resume(r); err != nil || !got.Member.VisibleAt.Equal(at) {
		t.Fatalf("%v %+v", err, got.Member)
	}
	// The undo starts a wait of its own; the replace keeps its answer.
	u, err := l.s.UndoReplace("u1", r)
	if err != nil || u.Member.Visibility != VisibilityPending || !u.Member.VisibleAt.IsZero() || !r.Member.VisibleAt.Equal(at) {
		t.Fatalf("%v %+v", err, u.Member)
	}
}

// After an undo the pool must show the original, whose full hash no journal
// holds: it is read on the disk, through the pinned folder.
func TestConfirmVisibleAfterAnUndo(t *testing.T) {
	l := newPoolLib(t)
	r := l.done()
	l.serves = bytesC // the pool caught up with the copy, and a player opened it
	u, err := l.s.UndoReplace("u1", r)
	if err != nil {
		t.Fatal(err)
	}
	l.now = l.now.Add(time.Minute)
	if u = l.confirm(u); u.Member.Visibility != VisibilityPending || l.reads != 0 {
		t.Fatalf("%+v", u.Member)
	}
	l.serves = bytesA
	if u = l.confirm(u); u.Member.Visibility != VisibilityConfirmed || l.reads != 1 {
		t.Fatalf("%+v", u.Member)
	}
	l.pinnedOnly()
}

func TestConfirmVisibleReadsWholeAtMostOnceAnHour(t *testing.T) {
	l := newPoolLib(t)
	r := l.done()
	l.serves = bytesC
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l.onRead = cancel // playback starts during the read
	got, err := l.s.ConfirmVisible(ctx, r)
	if !errors.Is(err, context.Canceled) || got.Member.Visibility != VisibilityPending || got.Member.VisibleNote != "" {
		t.Fatalf("%v %+v", err, got.Member)
	}
	// The start of the read is in the journal, so a restart keeps the hour too.
	again := l.last()
	if !again.Member.VisibleReadAt.Equal(l.now) {
		t.Fatalf("%+v", again.Member)
	}
	l.onRead, l.now = nil, l.now.Add(VisibleReadEvery-1)
	if got := l.confirm(again); l.asked != 1 || got.Member.Visibility != VisibilityPending {
		t.Fatalf("%d looks, %+v", l.asked, got.Member)
	}
	l.now = l.now.Add(1)
	if got := l.confirm(again); got.Member.Visibility != VisibilityConfirmed {
		t.Fatalf("%+v", got.Member)
	}
}

// Whatever is not certain on the disk keeps the wait, without asking the pool.
func TestConfirmVisibleHoldsWhenTheDiskIsNotCertain(t *testing.T) {
	for name, spoil := range map[string]func(l *poolLib){
		"gone":   func(l *poolLib) { os.Remove(l.path) },
		"folder": func(l *poolLib) { l.pinErr = &fsops.MismatchError{Name: l.dir, Reason: "another folder"} },
	} {
		l := newPoolLib(t)
		r := l.done()
		l.serves = bytesC
		spoil(l)
		if got := l.confirm(r); got.Member.Visibility != VisibilityPending || got.Member.VisibleNote == "" || l.asked != 0 {
			t.Errorf("%s: %+v, %d looks", name, got.Member, l.asked)
		}
	}
	// Another file at the name ends the wait for good, unconfirmed.
	up := newPoolLib(t)
	r := up.done()
	up.serves = bytesC
	putOver(t, up.path, bytesX)
	got := up.confirm(r)
	if got.Member.Visibility != VisibilitySuperseded || got.Member.VisibleNote == "" || up.asked != 0 ||
		VisibilityOpen(got) || !ServedSince(got).IsZero() || up.last().Member.Visibility != VisibilitySuperseded {
		t.Errorf("another file: %+v, %d looks", got.Member, up.asked)
	}
	// Nothing but a finished job with an open wait is asked about.
	l := newPoolLib(t)
	plain, open := l.fakeLib.record(StateDone), l.record(StateExchanged)
	startVisibility(&open, exT0)
	for _, r := range []Record{plain, open, l.record(StateDone)} {
		if l.confirm(r); l.asked != 0 || len(l.j.recs) != 0 {
			t.Fatalf("asked about %+v", r)
		}
	}
}
