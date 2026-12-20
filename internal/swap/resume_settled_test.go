package swap

import (
	"errors"
	"testing"
)

// A resumed job is closed in the journal only once settle took its end: while
// settle fails the job stays open, and the next start ends it the same way.
func TestResumeSettledClosesTheJobOnlyOnceSettled(t *testing.T) {
	full := errors.New("disk full")
	for name, c := range map[string]struct {
		strike func(l *fakeLib) // after the exchange, before the restart
		want   State
	}{
		"done":     {func(*fakeLib) {}, StateDone},
		"conflict": {func(l *fakeLib) { putOver(t, l.conv, bytesX) }, StateConflict}, // the original is gone from its temp name
	} {
		t.Run(name, func(t *testing.T) {
			l := newFakeLib(t)
			if err := standInExchange(l.conv, l.path); err != nil {
				t.Fatal(err)
			}
			c.strike(l)
			l.j.recs = append(l.j.recs, l.record(StateExchanged))
			open := func() bool { return !terminal(l.j.recs[len(l.j.recs)-1].State) }

			var ends []Record
			got, err := l.s.ResumeSettled(l.record(StateExchanged), func(r Record) error { ends = append(ends, r); return full })
			if err == nil || len(ends) != 1 || ends[0].State != c.want || got.State != c.want || !open() {
				t.Fatalf("%v, settled with %+v, journal %+v", err, ends, l.j.recs)
			}

			got, err = l.s.ResumeSettled(l.j.recs[len(l.j.recs)-1], func(r Record) error {
				if !open() {
					t.Error("the journal closed the job before settle")
				}
				ends = append(ends, r)
				return nil
			})
			if (err == nil) != (c.want == StateDone) || len(ends) != 2 || ends[1].State != c.want || got.State != c.want || open() {
				t.Fatalf("%v, settled with %+v, journal %+v", err, ends, l.j.recs)
			}

			// A closed job is not settled again.
			if _, err := l.s.ResumeSettled(got, func(Record) error { t.Error("settled a closed job"); return nil }); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A job that stays open is not settled.
func TestResumeSettledLeavesAnOpenJobAlone(t *testing.T) {
	l := newFakeLib(t)
	if err := standInExchange(l.conv, l.path); err != nil {
		t.Fatal(err)
	}
	l.s.MoveNoReplace = func(string, string) error { return errors.New("input/output error") }
	got, err := l.s.ResumeSettled(l.record(StateExchanged), func(Record) error { t.Error("settled an open job"); return nil })
	if err == nil || got.State != StateExchanged {
		t.Fatalf("%v %+v", err, got)
	}
}
