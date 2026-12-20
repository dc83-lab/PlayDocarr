package work

import (
	"errors"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the DST cases need a real zone on every test host
)

func zone(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func at(loc *time.Location, y int, mo time.Month, d, h, m int) time.Time {
	return time.Date(y, mo, d, h, m, 0, 0, loc)
}

func with(f func(*Settings)) Settings {
	s := Defaults()
	f(&s)
	return s
}

func TestDefaultsAreTheDecidedDesign(t *testing.T) {
	s := Defaults()
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.WindowStart != "01:00" || s.WindowEnd != "07:00" || len(s.Blackouts) != 0 ||
		s.NightlyLimitBytes != 500e9 || s.ScratchReserve != 1.75 || s.LibraryFloorBytes != 50e9 ||
		s.LosslessConsent.Granted || s.LosslessConsent.At != nil || s.AgentMayApproveLossy || !s.AgentMayUndo {
		t.Fatalf("defaults drifted from spec §3.3: %+v", s)
	}
}

func TestValidateNamesTheWrongField(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	many := make([]Blackout, MaxBlackouts+1)
	for i := range many {
		many[i] = Blackout{Start: "01:00", End: "02:00"}
	}
	cases := []struct {
		name, field string
		s           Settings
	}{
		{"empty window", "window", with(func(s *Settings) { s.WindowEnd = s.WindowStart })},
		{"zero window", "window", with(func(s *Settings) { s.WindowStart, s.WindowEnd = "00:00", "00:00" })},
		{"no start", "window.start", with(func(s *Settings) { s.WindowStart = "" })},
		{"one-digit hour", "window.start", with(func(s *Settings) { s.WindowStart = "1:00" })},
		{"hour 24", "window.end", with(func(s *Settings) { s.WindowEnd = "24:00" })},
		{"minute 60", "window.end", with(func(s *Settings) { s.WindowEnd = "06:60" })},
		{"seconds", "window.end", with(func(s *Settings) { s.WindowEnd = "06:00:00" })},
		{"empty blackout", "blackouts[0]", with(func(s *Settings) { s.Blackouts = []Blackout{{Start: "03:00", End: "03:00"}} })},
		{"blackout time", "blackouts[1].start", with(func(s *Settings) {
			s.Blackouts = []Blackout{{Start: "03:00", End: "04:00"}, {Start: "3am", End: "04:00"}}
		})},
		{"bad day", "blackouts[0].days", with(func(s *Settings) { s.Blackouts = []Blackout{{Days: []string{"Monday"}, Start: "03:00", End: "04:00"}} })},
		{"day twice", "blackouts[0].days", with(func(s *Settings) {
			s.Blackouts = []Blackout{{Days: []string{"sat", "sat"}, Start: "03:00", End: "04:00"}}
		})},
		{"too many", "blackouts", with(func(s *Settings) { s.Blackouts = many })},
		{"no limit", "nightly_rewrite_limit_bytes", with(func(s *Settings) { s.NightlyLimitBytes = 0 })},
		{"reserve below 1", "scratch_reserve_factor", with(func(s *Settings) { s.ScratchReserve = 0.9 })},
		{"reserve huge", "scratch_reserve_factor", with(func(s *Settings) { s.ScratchReserve = 11 })},
		{"negative floor", "library_free_floor_bytes", with(func(s *Settings) { s.LibraryFloorBytes = -1 })},
		{"consent without time", "lossless_consent.at", with(func(s *Settings) { s.LosslessConsent.Granted = true })},
		{"time without consent", "lossless_consent.at", with(func(s *Settings) { s.LosslessConsent.At = &now })},
		{"long note", "lossless_consent.note", with(func(s *Settings) { s.LosslessConsent.Note = strings.Repeat("x", MaxConsentNoteBytes+1) })},
	}
	for _, c := range cases {
		var fe *FieldError
		err := c.s.Validate()
		if !errors.As(err, &fe) || fe.Field != c.field {
			t.Errorf("%s: got %v, want an error on %s", c.name, err, c.field)
		}
		if ok, _, next := Open(now, c.s); ok || !next.IsZero() {
			t.Errorf("%s: invalid settings must never open", c.name)
		}
	}
	good := with(func(s *Settings) {
		s.LosslessConsent = Consent{Granted: true, At: &now, Note: "ok"}
		s.LibraryFloorBytes = 0
		s.Blackouts = []Blackout{{Days: []string{"sun", "mon"}, Start: "23:00", End: "01:00"}}
	})
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenFollowsTheWindowAndTheBlackouts(t *testing.T) {
	loc := zone(t)
	// 2026-01-03 is a Saturday.
	night := with(func(s *Settings) { s.WindowStart, s.WindowEnd = "22:00", "06:00" })
	blacked := with(func(s *Settings) {
		s.WindowStart, s.WindowEnd = "22:00", "06:00"
		s.Blackouts = []Blackout{{Days: []string{"sat"}, Start: "23:00", End: "02:00"}, {Start: "04:00", End: "04:30"}}
	})
	cases := []struct {
		name   string
		s      Settings
		now    time.Time
		open   bool
		next   time.Time
		reason string
	}{
		{"default, before", Defaults(), at(loc, 2026, 1, 5, 0, 30), false, at(loc, 2026, 1, 5, 1, 0), "outside the work window 01:00–07:00"},
		{"default, at start", Defaults(), at(loc, 2026, 1, 5, 1, 0), true, at(loc, 2026, 1, 5, 1, 0), ""},
		{"default, last minute", Defaults(), at(loc, 2026, 1, 5, 6, 59), true, at(loc, 2026, 1, 5, 6, 59), ""},
		{"default, at end", Defaults(), at(loc, 2026, 1, 5, 7, 0), false, at(loc, 2026, 1, 6, 1, 0), "outside"},
		{"default, with seconds", Defaults(), at(loc, 2026, 1, 5, 0, 59).Add(30 * time.Second), false, at(loc, 2026, 1, 5, 1, 0), "outside"},
		{"crossing, evening", night, at(loc, 2026, 1, 5, 23, 0), true, at(loc, 2026, 1, 5, 23, 0), ""},
		{"crossing, after midnight", night, at(loc, 2026, 1, 6, 5, 59), true, at(loc, 2026, 1, 6, 5, 59), ""},
		{"crossing, morning end", night, at(loc, 2026, 1, 6, 6, 0), false, at(loc, 2026, 1, 6, 22, 0), "outside the work window 22:00–06:00"},
		{"crossing, afternoon", night, at(loc, 2026, 1, 6, 15, 0), false, at(loc, 2026, 1, 6, 22, 0), "outside"},
		{"friday night is free", blacked, at(loc, 2026, 1, 2, 23, 30), true, at(loc, 2026, 1, 2, 23, 30), ""},
		{"saturday blackout", blacked, at(loc, 2026, 1, 3, 23, 30), false, at(loc, 2026, 1, 4, 2, 0), "inside the blackout period Sat 23:00–02:00"},
		{"its sunday morning part", blacked, at(loc, 2026, 1, 4, 1, 0), false, at(loc, 2026, 1, 4, 2, 0), "Sat 23:00–02:00"},
		{"saturday before it", blacked, at(loc, 2026, 1, 3, 22, 30), true, at(loc, 2026, 1, 3, 22, 30), ""},
		{"daily blackout", blacked, at(loc, 2026, 1, 6, 4, 10), false, at(loc, 2026, 1, 6, 4, 30), "inside the blackout period daily 04:00–04:30"},
		{"blackout outside the window", blacked, at(loc, 2026, 1, 3, 21, 0), false, at(loc, 2026, 1, 3, 22, 0), "outside"},
	}
	for _, c := range cases {
		open, reason, next := Open(c.now, c.s)
		if open != c.open || !next.Equal(c.next) || !strings.Contains(reason, c.reason) || (c.open && reason != "") {
			t.Errorf("%s: got %v %q %s, want %v %q %s", c.name, open, reason, next, c.open, c.reason, c.next)
		}
	}
}

func TestOpenUsesTheWallClockAcrossDaylightSaving(t *testing.T) {
	loc := zone(t)
	// 2026-03-29: Berlin's clocks go from 02:00 to 03:00. A window that starts
	// in the skipped hour opens at the first minute that exists.
	skip := with(func(s *Settings) { s.WindowStart, s.WindowEnd = "02:30", "05:00" })
	_, _, next := Open(at(loc, 2026, 3, 29, 1, 0), skip)
	if want := time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC); !next.Equal(want) { // 03:00 CEST
		t.Fatalf("spring forward: next %s, want %s", next.In(loc), want.In(loc))
	}
	// The default window still opens at 01:00 on the clock and closes at 07:00.
	if _, _, next = Open(at(loc, 2026, 3, 28, 22, 0), Defaults()); next.Hour() != 1 || next.Day() != 29 {
		t.Fatalf("spring forward: default window opens at %s", next)
	}
	if ok, _, _ := Open(time.Date(2026, 3, 29, 4, 59, 0, 0, time.UTC).In(loc), Defaults()); !ok { // 06:59 CEST
		t.Fatal("spring forward: 06:59 must be inside 01:00–07:00")
	}
	if ok, _, _ := Open(time.Date(2026, 3, 29, 5, 0, 0, 0, time.UTC).In(loc), Defaults()); ok { // 07:00 CEST
		t.Fatal("spring forward: 07:00 must be outside 01:00–07:00")
	}
	// 2026-10-25: 03:00 CEST becomes 02:00 CET, so 02:00–03:00 happens twice.
	// The window opens at the first 02:30 and stays open through the repeat.
	fall := with(func(s *Settings) { s.WindowStart, s.WindowEnd = "02:30", "04:00" })
	_, _, next = Open(at(loc, 2026, 10, 25, 0, 0), fall)
	if want := time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC); !next.Equal(want) { // 02:30 CEST
		t.Fatalf("fall back: next %s, want the first 02:30 (%s)", next, want)
	}
	for _, u := range []time.Time{
		time.Date(2026, 10, 25, 0, 45, 0, 0, time.UTC), // 02:45 CEST
		time.Date(2026, 10, 25, 1, 15, 0, 0, time.UTC), // 02:15 CET — the repeated hour, before 02:30 on the clock
		time.Date(2026, 10, 25, 1, 45, 0, 0, time.UTC), // 02:45 CET
	} {
		ok, _, _ := Open(u.In(loc), fall)
		if want := u.In(loc).Minute() >= 30 || u.In(loc).Hour() > 2; ok != want {
			t.Errorf("fall back: %s open=%v, want %v", u.In(loc), ok, want)
		}
	}
}

func TestBlackoutsCoveringTheWindowNeverOpen(t *testing.T) {
	s := with(func(s *Settings) { s.Blackouts = []Blackout{{Start: "00:30", End: "08:00"}} })
	open, reason, next := Open(time.Date(2026, 1, 5, 2, 0, 0, 0, time.UTC), s)
	if open || !next.IsZero() || !strings.Contains(reason, "cover the whole window") {
		t.Fatalf("got %v %q %s", open, reason, next)
	}
	// Every day but one blacked out: it waits for that day.
	week := with(func(s *Settings) {
		s.Blackouts = []Blackout{{Days: []string{"mon", "tue", "wed", "thu", "fri", "sat"}, Start: "00:00", End: "12:00"}}
	})
	_, _, next = Open(time.Date(2026, 1, 5, 2, 0, 0, 0, time.UTC), week) // a Monday
	if want := time.Date(2026, 1, 11, 1, 0, 0, 0, time.UTC); !next.Equal(want) {
		t.Fatalf("next %s, want Sunday %s", next, want)
	}
}

func TestNormalizeOrdersDaysAndFillsLists(t *testing.T) {
	s := Settings{Blackouts: []Blackout{{Days: []string{"sun", "mon"}, Start: "01:00", End: "02:00"}, {Start: "03:00", End: "04:00"}}}.Normalize()
	if got := strings.Join(s.Blackouts[0].Days, ","); got != "mon,sun" {
		t.Fatalf("days %s", got)
	}
	if s.Blackouts[1].Days == nil {
		t.Fatal("daily must be an empty list, not null")
	}
	typo := with(func(s *Settings) {
		s.Blackouts = []Blackout{{Days: []string{"sat", "someday"}, Start: "01:00", End: "02:00"}}
	})
	if err := typo.Normalize().Validate(); err == nil || !strings.Contains(err.Error(), "days") {
		t.Fatal("a misspelt day must survive Normalize so that Validate refuses it")
	}
	if (Settings{}).Normalize().Blackouts == nil {
		t.Fatal("no blackouts must be an empty list, not null")
	}
}

func TestOpenedAtIsTheStartOfTonightsWindow(t *testing.T) {
	s := Defaults() // 01:00–07:00
	if got := OpenedAt(at(time.UTC, 2026, 1, 2, 3, 17), s); !got.Equal(at(time.UTC, 2026, 1, 2, 1, 0)) {
		t.Fatalf("got %v", got)
	}
	if got := OpenedAt(at(time.UTC, 2026, 1, 2, 12, 0), s); !got.IsZero() {
		t.Fatalf("outside the window: %v", got)
	}
	s.WindowStart, s.WindowEnd = "22:00", "06:00" // crosses midnight
	if got := OpenedAt(at(time.UTC, 2026, 1, 2, 2, 30), s); !got.Equal(at(time.UTC, 2026, 1, 1, 22, 0)) {
		t.Fatalf("crossing midnight: %v", got)
	}
	s.WindowStart = "25:00"
	if got := OpenedAt(at(time.UTC, 2026, 1, 2, 2, 30), s); !got.IsZero() {
		t.Fatalf("invalid settings: %v", got)
	}
}

// A blackout holds outside the work window too, and ends at its end.
func TestInBlackoutOutsideTheWindow(t *testing.T) {
	s := Defaults() // the window is 01:00–07:00
	s.Blackouts = []Blackout{{Start: "11:00", End: "13:00"}}
	noon := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	in, why, next := InBlackout(noon, s)
	if !in || why == "" || !next.Equal(time.Date(2026, 1, 1, 13, 0, 0, 0, time.UTC)) {
		t.Fatalf("noon: %v %q %v", in, why, next)
	}
	if in, _, _ := InBlackout(noon.Add(2*time.Hour), s); in {
		t.Fatal("14:00 is in no blackout")
	}
}
