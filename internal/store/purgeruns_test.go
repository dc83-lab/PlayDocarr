package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// The schema before purge runs were kept.
const schemaBeforePurgeRuns = 9

func TestNoPurgeRunYet(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	if r, ok, err := s.LastPurgeRun(); err != nil || ok || r != (PurgeRunRow{}) {
		t.Fatalf("%+v %v %v", r, ok, err)
	}
	if runs, err := s.PurgeRuns(0); err != nil || len(runs) != 0 {
		t.Fatalf("%+v %v", runs, err)
	}
}

func TestPurgeRunsRoundTripNewestFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	t0 := time.Date(2026, 12, 6, 3, 0, 0, 123, time.FixedZone("x", 3600))
	in := []PurgeRunRow{
		{At: t0, Who: "web", Removed: 2, FreedBytes: 7 << 30},
		{At: t0.Add(time.Hour), Who: "cli", Removed: 0, Conflict: true, Stopped: "a name changed since it was planned"},
		// Same time as the one before: the later insert reads as newer.
		{At: t0.Add(time.Hour), Who: "web", Removed: 1, FreedBytes: 1},
	}
	var saved []PurgeRunRow
	for _, r := range in {
		got, err := s.SavePurgeRun(r)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID == 0 || !got.At.Equal(r.At) || got.At.Location() != time.UTC {
			t.Fatalf("%+v", got)
		}
		saved = append(saved, got)
	}
	s.Close()

	// A reopened database still has them.
	s = open(t, path)
	defer s.Close()
	runs, err := s.PurgeRuns(0)
	if err != nil || len(runs) != 3 {
		t.Fatalf("%+v %v", runs, err)
	}
	for i, want := range []PurgeRunRow{saved[2], saved[1], saved[0]} {
		if runs[i] != want {
			t.Fatalf("run %d: %+v, want %+v", i, runs[i], want)
		}
	}
	if runs[1].Conflict != true || runs[1].Stopped == "" || runs[2].FreedBytes != 7<<30 {
		t.Fatalf("%+v", runs)
	}
	if last, ok, err := s.LastPurgeRun(); err != nil || !ok || last != saved[2] {
		t.Fatalf("%+v %v %v", last, ok, err)
	}
	if two, err := s.PurgeRuns(2); err != nil || len(two) != 2 || two[0] != saved[2] || two[1] != saved[1] {
		t.Fatalf("%+v %v", two, err)
	}
}

func TestASavedPurgeRunNeedsATimeAndNonNegativeCounts(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	at := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	for _, r := range []PurgeRunRow{
		{Who: "web"},
		{At: at, Removed: -1},
		{At: at, FreedBytes: -1},
	} {
		if _, err := s.SavePurgeRun(r); err == nil {
			t.Fatalf("saved %+v", r)
		}
	}
	if runs, _ := s.PurgeRuns(0); len(runs) != 0 {
		t.Fatalf("%+v", runs)
	}
}

// The row keeps the run's counts and who started it, never its paths.
func TestPurgeRunSummaryKeepsTheCountsOnly(t *testing.T) {
	at := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	run := fixqueue.PurgeRun{At: at, Removed: 3, FreedBytes: 42, Conflict: true,
		Stopped: "the name /media/movies/A/.a.dpd-undone no longer holds the copy", StopCode: fixqueue.PurgeStopConflict,
		Acted: []fixqueue.PurgeAction{{}}}
	got := PurgeRunSummary(run, "web")
	want := PurgeRunRow{At: at, Who: "web", Removed: 3, FreedBytes: 42, Conflict: true,
		Stopped: "a name no longer held the recorded copy; nothing was removed there (see the journal)"}
	if got != want {
		t.Fatalf("%+v", got)
	}
}

// An existing database gains the table and keeps its rows.
func TestMigrationAddsPurgeRuns(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforePurgeRuns], "CREATE TABLE purge_runs") {
		t.Fatalf("migration %d is not the purge runs one", schemaBeforePurgeRuns+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:schemaBeforePurgeRuns] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaBeforePurgeRuns)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO settings(key, value) VALUES('k','v')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s := open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforePurgeRuns || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	var v string
	if err := s.db.QueryRow(`SELECT value FROM settings WHERE key='k'`).Scan(&v); err != nil || v != "v" {
		t.Fatalf("%q %v", v, err)
	}
	if _, err := s.SavePurgeRun(PurgeRunRow{At: time.Unix(1, 0), Who: "web"}); err != nil {
		t.Fatal(err)
	}
}
