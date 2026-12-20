package swap

// The exchange time a replace journals (Record.ExchangedAt): set once by the
// save that first says the copy is under the library name, carried unchanged
// by every later save, resume and replay. Stand-ins for the identity read and
// the exchange (published_check_test.go), so it runs on every platform.

import (
	"os"
	"testing"
	"time"
)

var exT0 = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

// ticking makes every save one second later than the one before.
func ticking(s *Swapper) {
	n := 0
	s.Now = func() time.Time { n++; return exT0.Add(time.Duration(n) * time.Second) }
}

func TestExchangeTimeIsSetOnceAtTheExchange(t *testing.T) {
	for _, job := range []string{"a1", LaterReplaceJob("a1")} {
		t.Run(job, func(t *testing.T) {
			l := newFakeLib(t)
			ticking(l.s)
			l.held, l.quar = Names(l.path, job)
			r, err := l.s.Replace(job, l.path, l.conv, l.orig, l.copyID)
			if err != nil || r.State != StateDone {
				t.Fatalf("replace: %v %+v", err, r)
			}
			if len(l.j.recs) != 3 {
				t.Fatalf("journal: %+v", l.j.recs)
			}
			planned, exchanged, done := l.j.recs[0], l.j.recs[1], l.j.recs[2]
			if !planned.ExchangedAt.IsZero() {
				t.Errorf("the planned record carries an exchange time: %v", planned.ExchangedAt)
			}
			if exchanged.State != StateExchanged || !exchanged.ExchangedAt.Equal(exchanged.UpdatedAt) {
				t.Errorf("exchanged record: %+v", exchanged)
			}
			if !done.ExchangedAt.Equal(exchanged.ExchangedAt) || !done.UpdatedAt.After(done.ExchangedAt) {
				t.Errorf("the done record moved the clock: exchanged %v, done %v (updated %v)",
					exchanged.ExchangedAt, done.ExchangedAt, done.UpdatedAt)
			}
		})
	}
}

// A restart resumes an exchanged replace whose parking did not run: the
// exchange time journaled before the restart is kept, not the resume's.
func TestExchangeTimeSurvivesResume(t *testing.T) {
	l := newFakeLib(t)
	ticking(l.s)
	if err := standInExchange(l.conv, l.path); err != nil {
		t.Fatal(err)
	}
	rec := l.record(StateExchanged)
	rec.ExchangedAt = exT0.Add(-48 * time.Hour)
	got, err := l.s.Resume(rec)
	if err != nil || got.State != StateDone {
		t.Fatalf("resume: %v %+v", err, got)
	}
	for _, r := range l.j.recs {
		if !r.ExchangedAt.Equal(rec.ExchangedAt) {
			t.Errorf("%s record: exchange time %v, want %v", r.State, r.ExchangedAt, rec.ExchangedAt)
		}
	}
	// A replay of the finished record changes nothing.
	again, err := l.s.Resume(got)
	if err != nil || !again.ExchangedAt.Equal(rec.ExchangedAt) {
		t.Errorf("replay: %v %+v", err, again)
	}
}

// The journal write after the exchange was lost: the first save that
// recognises the exchange from disk sets the time, then it is carried.
func TestExchangeTimeSetWhenTheExchangeIsRecognisedFromDisk(t *testing.T) {
	t.Run("not parked", func(t *testing.T) {
		l := newFakeLib(t)
		ticking(l.s)
		if err := standInExchange(l.conv, l.path); err != nil {
			t.Fatal(err)
		}
		got, err := l.s.Resume(l.record(StatePlanned))
		if err != nil || got.State != StateDone || len(l.j.recs) != 2 {
			t.Fatalf("resume: %v %+v %+v", err, got, l.j.recs)
		}
		if ex := l.j.recs[0]; ex.State != StateExchanged || !ex.ExchangedAt.Equal(ex.UpdatedAt) {
			t.Errorf("recovered exchange: %+v", ex)
		}
		if !got.ExchangedAt.Equal(l.j.recs[0].ExchangedAt) {
			t.Errorf("done %v, exchanged %v", got.ExchangedAt, l.j.recs[0].ExchangedAt)
		}
	})
	t.Run("parked", func(t *testing.T) {
		l := newFakeLib(t)
		ticking(l.s)
		if err := standInExchange(l.conv, l.path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(l.conv, l.held); err != nil {
			t.Fatal(err)
		}
		got, err := l.s.Resume(l.record(StatePlanned))
		if err != nil || got.State != StateDone || got.ExchangedAt.IsZero() || !got.ExchangedAt.Equal(got.UpdatedAt) {
			t.Fatalf("resume: %v %+v", err, got)
		}
	})
}

// A replace that never exchanged, and any undo, journal no exchange time.
func TestNoExchangeNoTime(t *testing.T) {
	l := newFakeLib(t)
	ticking(l.s)
	putOver(t, l.path, bytesX) // the library name changed since the plan
	if _, err := l.replace(); err == nil {
		t.Fatal("replaced over another file")
	}
	for _, r := range l.j.recs {
		if !r.ExchangedAt.IsZero() {
			t.Errorf("%s record carries an exchange time", r.State)
		}
	}
	for _, op := range []Op{OpUndoReplace, OpUndoKeepBoth, OpKeepBoth, OpPurge} {
		for _, st := range []State{StateExchanged, StateDone} {
			if exchangedNow(Record{Op: op, State: st}) {
				t.Errorf("%s in %s starts a clock", op, st)
			}
		}
	}
	for _, st := range []State{StatePlanned, StateConflict, StateRefused, StateUnlinking} {
		if exchangedNow(Record{Op: OpReplace, State: st}) {
			t.Errorf("a replace in %s starts a clock", st)
		}
	}
}
