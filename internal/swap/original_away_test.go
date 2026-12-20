package swap

// Where a replace that ended in conflict left its original, in the journal's
// own fields: every ending that left it, or may have left it, away from the
// library name says so, and no other ending does. On the stand-ins of
// published_check_test.go, so it runs on every platform.

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// away asserts what the record and the journal's last entry say about the
// original's place.
func (l *fakeLib) away(r Record, at string, unsure bool) {
	l.t.Helper()
	for who, got := range map[string]Record{"record": r, "journal": l.j.recs[len(l.j.recs)-1]} {
		if got.State != StateConflict || got.OriginalAt != at || got.OriginalUnsure != unsure || OriginalAway(got) != (at != "" || unsure) {
			l.t.Fatalf("%s: %s, original at %q, unsure %v (%q); want %q, %v", who, got.State, got.OriginalAt, got.OriginalUnsure, got.Note, at, unsure)
		}
	}
}

func TestAReplaceSaysWhereItLeftTheOriginal(t *testing.T) {
	for name, tc := range map[string]struct {
		strike func(l *fakeLib)
		at     func(l *fakeLib) string // nil = under the library name, or not moved by this job
		unsure bool
	}{
		"nothing renamed, the copy changed": {strike: func(l *fakeLib) { putOver(l.t, l.conv, bytesX) }},
		"nothing renamed, the film changed": {strike: func(l *fakeLib) { putOver(l.t, l.path, bytesX) }},
		"reversed": {strike: func(l *fakeLib) {
			l.s.Hooks.BeforeExchange = func() { putOver(l.t, l.conv, bytesX) }
		}},
		"reversal failed": {strike: func(l *fakeLib) {
			l.s.Hooks.BeforeExchange = func() { putOver(l.t, l.conv, bytesX) }
			calls := 0
			l.s.exchangeNames = func(a, b string) error {
				if calls++; calls > 1 {
					return syscall.EIO
				}
				return standInExchange(a, b)
			}
		}, at: func(l *fakeLib) string { return l.conv }, unsure: true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newFakeLib(t)
			tc.strike(l)
			r, err := l.replace()
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("%v %+v", err, r)
			}
			at := ""
			if tc.at != nil {
				at = tc.at(l)
			}
			l.away(r, at, tc.unsure)
		})
	}
}

func TestResumeSaysWhereTheOriginalIs(t *testing.T) {
	exchanged := func(l *fakeLib) {
		if err := standInExchange(l.conv, l.path); err != nil {
			l.t.Fatal(err)
		}
	}
	parked := func(l *fakeLib) {
		exchanged(l)
		if err := standInMove(l.conv, l.held); err != nil {
			l.t.Fatal(err)
		}
	}
	remove := func(l *fakeLib, p string) {
		if err := os.Remove(p); err != nil {
			l.t.Fatal(err)
		}
	}
	nowhere := func(*fakeLib) string { return "" }
	temp := func(l *fakeLib) string { return l.conv }
	held := func(l *fakeLib) string { return l.held }
	for name, tc := range map[string]struct {
		state  State
		disk   func(l *fakeLib)
		at     func(l *fakeLib) string
		unsure bool
	}{
		"under the temp name, imported over": {StateExchanged, func(l *fakeLib) { exchanged(l); putOver(l.t, l.path, bytesX) }, temp, false},
		"under the temp name, unconfirmed":   {StatePlanned, func(l *fakeLib) { exchanged(l); putOver(l.t, l.path, bytesX) }, temp, false},
		"under the temp name, film gone":     {StateExchanged, func(l *fakeLib) { exchanged(l); remove(l, l.path) }, temp, false},
		"held, imported over":                {StateExchanged, func(l *fakeLib) { parked(l); putOver(l.t, l.path, bytesX) }, held, false},
		"held, film gone":                    {StateExchanged, func(l *fakeLib) { parked(l); remove(l, l.path) }, held, false},
		"held, the copy moved back since": {StateExchanged, func(l *fakeLib) {
			parked(l)
			if err := os.Rename(l.path, l.conv); err != nil {
				l.t.Fatal(err)
			}
			putOver(l.t, l.path, bytesX)
		}, held, false},
		"held name unreadable, imported over": {StateExchanged, func(l *fakeLib) {
			parked(l)
			putOver(l.t, l.path, bytesX)
			l.unreadable(l.held)
		}, held, true},
		"held name unreadable, the copy published": {StateExchanged, func(l *fakeLib) { parked(l); l.unreadable(l.held) }, held, true},
		"held name empty, the copy published":      {StateExchanged, func(l *fakeLib) { parked(l); remove(l, l.held) }, nowhere, true},
		"temp name unreadable, imported over": {StateExchanged, func(l *fakeLib) {
			exchanged(l)
			putOver(l.t, l.path, bytesX)
			l.unreadable(l.conv)
		}, temp, true},
		"nothing recognised": {StateExchanged, func(l *fakeLib) {
			putOver(l.t, l.path, "B upgrade")
			putOver(l.t, l.conv, bytesX)
		}, nowhere, true},
		// The original was seen under the library name: an ordinary conflict.
		"never moved, another file at the temp name": {StatePlanned, func(l *fakeLib) { putOver(l.t, l.conv, bytesX) }, nowhere, false},
		"never moved, the copy gone":                 {StatePlanned, func(l *fakeLib) { remove(l, l.conv) }, nowhere, false},
		"never moved, the copy unreadable":           {StatePlanned, func(l *fakeLib) { l.unreadable(l.conv) }, nowhere, false},
		// The copy is still under the temp name: the exchange never ran.
		"replaced by another program before the exchange": {StatePlanned, func(l *fakeLib) { putOver(l.t, l.path, bytesX) }, nowhere, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newFakeLib(t)
			tc.disk(l)
			r, err := l.s.Resume(l.record(tc.state))
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("%v %+v", err, r)
			}
			l.away(r, tc.at(l), tc.unsure)
		})
	}
}

// An end that could not be saved leaves its place in the record; the next start
// looks again, and a job it finishes carries none.
func TestResumeForgetsAnEarlierPlace(t *testing.T) {
	l := newFakeLib(t)
	rec := l.record(StatePlanned)
	rec.OriginalAt, rec.OriginalUnsure = filepath.Join(l.dir, "elsewhere"), true
	r, err := l.s.Resume(rec)
	if err != nil || r.State != StateDone || r.OriginalAt != "" || r.OriginalUnsure || OriginalAway(r) {
		t.Fatalf("%v %+v", err, r)
	}
}
