package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestReportsSurviveAReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i, id := range []string{"a", "b", "c"} {
		err := s.SaveReport(ReportRow{ID: id, CreatedAt: t0.Add(time.Duration(i) * time.Hour), ProfileID: "p",
			Summary: json.RawMessage(`{"files":1}`), Body: json.RawMessage(`{"id":"` + id + `"}`)})
		if err != nil {
			t.Fatal(err)
		}
	}
	s.Close()

	s = open(t, path) // a restart: migrations must not run twice, data must be there
	defer s.Close()
	r, err := s.Report("b")
	if err != nil || string(r.Body) != `{"id":"b"}` || !r.CreatedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("%+v %v", r, err)
	}
	list, _ := s.Reports(10)
	if len(list) != 3 || list[0].ID != "c" || list[0].Body != nil {
		t.Fatalf("newest first, no bodies: %+v", list)
	}
	if _, err := s.Report("zz"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if err := s.PruneReports(1); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.Reports(10); len(list) != 1 || list[0].ID != "c" {
		t.Fatalf("prune must keep the newest: %+v", list)
	}
}

func TestJournalKeepsTheLatestRecordAndListsUnfinished(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	var _ swap.Journal = s
	now := time.Now()
	s.Save(swap.Record{JobID: "j1", Path: "/l/a.mkv", State: swap.StatePlanned, UpdatedAt: now})
	s.Save(swap.Record{JobID: "j2", Path: "/l/b.mkv", State: swap.StatePlanned, UpdatedAt: now})
	s.Save(swap.Record{JobID: "j1", Path: "/l/a.mkv", State: swap.StateExchanged, UpdatedAt: now.Add(time.Second)})
	s.Save(swap.Record{JobID: "j2", Path: "/l/b.mkv", State: swap.StateDone, UpdatedAt: now.Add(time.Second)})
	s.Save(swap.Record{JobID: "j3", Path: "/l/c.mkv", State: swap.StateConflict, UpdatedAt: now})
	s.Save(swap.Record{JobID: "j4", Op: swap.OpUndoKeepBoth, Undoes: "j9", Path: "/l/d.mkv", State: swap.StateRefused, UpdatedAt: now})
	s.Save(swap.Record{JobID: "j5", Op: swap.OpUndoReplace, Undoes: "j1", Path: "/l/a.mkv", State: swap.StatePlanned, UpdatedAt: now.Add(2 * time.Second)})
	s.Close()

	s = open(t, path)
	defer s.Close()
	un, err := s.Unfinished()
	if err != nil {
		t.Fatal(err)
	}
	if len(un) != 2 || un[0].JobID != "j1" || un[0].State != swap.StateExchanged || un[0].Path != "/l/a.mkv" {
		t.Fatalf("only the interrupted jobs, in their latest state: %+v", un)
	}
	if un[0].Op != "" || un[1].Op != swap.OpUndoReplace || un[1].Undoes != "j1" {
		t.Fatalf("op and undo target must survive the journal: %+v", un)
	}
}

// A replace's exchange time survives the journal and a reopen; a record
// without one (written before the field existed) reads back without one.
func TestJournalKeepsTheExchangeTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	ex := time.Date(2026, 12, 1, 2, 3, 4, 5, time.UTC)
	if err := errors.Join(
		s.Save(swap.Record{JobID: "j1", Op: swap.OpReplace, State: swap.StateDone, ExchangedAt: ex, UpdatedAt: ex.Add(time.Minute)}),
		s.Save(swap.Record{JobID: "j2", Op: swap.OpReplace, State: swap.StateDone, UpdatedAt: ex}),
	); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, path)
	defer s.Close()
	j1, ok, err := s.Job("j1")
	if err != nil || !ok || !j1.ExchangedAt.Equal(ex) {
		t.Fatalf("exchange time lost: %+v %v %v", j1, ok, err)
	}
	j2, ok, err := s.Job("j2")
	if err != nil || !ok || !j2.ExchangedAt.IsZero() {
		t.Fatalf("an old record gained an exchange time: %+v %v %v", j2, ok, err)
	}
	var raw string
	if err := s.db.QueryRow(`SELECT record FROM jobs WHERE job_id = 'j2'`).Scan(&raw); err != nil || strings.Contains(raw, "exchanged_at") {
		t.Fatalf("a zero exchange time is written: %s %v", raw, err)
	}
}

// The pool side of a replace on a member disk survives the journal and a
// reopen; a record without one is written without the field.
func TestJournalKeepsTheMemberRoute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	at := time.Date(2026, 12, 18, 2, 3, 4, 5, time.UTC)
	want := swap.MemberRoute{PoolDir: "/pool/films", Branch: "/disks/1", DirID: fsops.DirIdentity{Device: 3, Inode: 4},
		PoolOriginal: fsops.Identity{Device: 5, Inode: 6, Size: 7}, Visibility: swap.VisibilityPending, PendingSince: at,
		VisibleAt: at.Add(time.Minute), VisibleNote: "a program holds the old file open", VisibleReadAt: at.Add(time.Second)}
	if err := errors.Join(
		s.Save(swap.Record{JobID: "j1", Op: swap.OpReplace, State: swap.StateDone, Member: &want, UpdatedAt: at}),
		s.Save(swap.Record{JobID: "j2", Op: swap.OpReplace, State: swap.StateDone, UpdatedAt: at}),
	); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, path)
	defer s.Close()
	if r, ok, err := s.Job("j1"); err != nil || !ok || r.Member == nil || *r.Member != want {
		t.Fatalf("%+v %v %v", r.Member, ok, err)
	}
	var raw string
	if err := s.db.QueryRow(`SELECT record FROM jobs WHERE job_id = 'j2'`).Scan(&raw); err != nil || strings.Contains(raw, "member") {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestJobsListsTheLatestFirstAndFiltersByState(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s.Save(swap.Record{JobID: "j1", Op: swap.OpKeepBoth, State: swap.StateDone, UpdatedAt: t0})
	s.Save(swap.Record{JobID: "j2", Op: swap.OpKeepBoth, State: swap.StateConflict, UpdatedAt: t0.Add(time.Minute)})
	s.Save(swap.Record{JobID: "j3", Op: swap.OpKeepBoth, State: swap.StateDone, UpdatedAt: t0.Add(2 * time.Minute)})
	all, err := s.Jobs(10, "")
	if err != nil || len(all) != 3 || all[0].JobID != "j3" || all[2].JobID != "j1" {
		t.Fatalf("newest first: %+v %v", all, err)
	}
	if two, _ := s.Jobs(2, ""); len(two) != 2 || two[1].JobID != "j2" {
		t.Fatalf("limit: %+v", two)
	}
	if done, _ := s.Jobs(10, swap.StateDone); len(done) != 2 || done[0].JobID != "j3" || done[1].JobID != "j1" {
		t.Fatalf("state filter: %+v", done)
	}
	if none, err := s.Jobs(10, swap.StatePlanned); err != nil || len(none) != 0 {
		t.Fatalf("no match: %+v %v", none, err)
	}
	if one, ok, err := s.Job("j2"); err != nil || !ok || one.State != swap.StateConflict || one.Op != swap.OpKeepBoth {
		t.Fatalf("one job: %+v %v %v", one, ok, err)
	}
	if _, ok, err := s.Job("nope"); err != nil || ok {
		t.Fatalf("unknown job: %v %v", ok, err)
	}
}

func TestANewerDatabaseIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	if from, to := s.Schema(); from != 0 || to != len(migrations) {
		t.Fatalf("a new database: schema %d → %d", from, to)
	}
	s.Close()
	// A database an older build left at schema 6.
	path = filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:6] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	db.Exec("PRAGMA user_version = 6")
	db.Close()
	s = open(t, path)
	if from, to := s.Schema(); from != 6 || to != len(migrations) {
		t.Fatalf("an upgraded database: schema %d → %d", from, to)
	}
	s.db.Exec("PRAGMA user_version = 99")
	s.Close()
	if _, err := Open(path); !errors.Is(err, ErrNewerDatabase) ||
		!strings.Contains(err.Error(), "this database was written by a newer version; run that version or restore the copy") {
		t.Fatalf("a database from a newer build must not be opened: %v", err)
	}
}

// oldDatabase writes a database an older build left at schema v, with one
// copy_probe row, and returns its path. Its handle is
// closed, so the rows are checkpointed into the main file: the copy test
// proves the copy carries the data, not that VACUUM INTO reads the WAL.
func oldDatabase(t *testing.T, dir string, v int) string {
	t.Helper()
	path := filepath.Join(dir, "dpd.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, m := range migrations[:v] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	// One row the copy must carry: a table no migration knows, so it stays.
	if _, err := db.Exec("CREATE TABLE copy_probe(x TEXT); INSERT INTO copy_probe VALUES ('kept')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", v)); err != nil {
		t.Fatal(err)
	}
	return path
}

// Before a migration, Open copies the database as it was to
// dpd.db.before-v<N> (N = the schema it upgrades from), and keeps the newest
// two such copies. The copy opens at its own schema with its rows; a new
// database and one already current make no copy.
func TestOpenCopiesTheDatabaseBeforeItUpgrades(t *testing.T) {
	dir := t.TempDir()
	fresh := open(t, filepath.Join(dir, "new.db"))
	if fresh.BeforeUpgrade() != "" {
		t.Fatalf("a new database was copied: %s", fresh.BeforeUpgrade())
	}
	fresh.Close()

	dir = t.TempDir()
	path := oldDatabase(t, dir, 6)
	// Copies of older upgrades, and a left-over partial copy.
	for _, n := range []string{"2", "4", "5.tmp"} {
		if err := os.WriteFile(path+".before-v"+n, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := open(t, path)
	want := path + ".before-v6"
	if s.BeforeUpgrade() != want {
		t.Fatalf("copy %q, want %q", s.BeforeUpgrade(), want)
	}
	if fi, err := os.Stat(want); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("copy: %v %v", fi, err)
	}
	got, _ := filepath.Glob(filepath.Join(dir, "dpd.db.before-v*"))
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join([]string{path + ".before-v4", path + ".before-v5.tmp", path + ".before-v6"}, ",") {
		t.Fatalf("copies kept: %v", got)
	}
	// The copy is the database at schema 6, opened read-only by a plain driver.
	cp, err := sql.Open("sqlite", "file:"+want+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	var v int
	if err := cp.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != 6 {
		t.Fatalf("copy at schema %d: %v", v, err)
	}
	var x string
	if err := cp.QueryRow("SELECT x FROM copy_probe").Scan(&x); err != nil || x != "kept" {
		t.Fatalf("the copy lacks the database's row: %q %v", x, err)
	}
	cp.Close()
	s.Close()

	// Opened again at the current schema: no new copy.
	s = open(t, path)
	if s.BeforeUpgrade() != "" {
		t.Fatalf("a current database was copied: %s", s.BeforeUpgrade())
	}
	s.Close()
}

// A copy of the same schema left by a start whose upgrade failed is
// replaced by a fresh one, not kept stale and not refused.
func TestOpenReplacesAStaleCopyOfTheSameSchema(t *testing.T) {
	dir := t.TempDir()
	path := oldDatabase(t, dir, 6)
	if err := os.WriteFile(path+".before-v6", []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := open(t, path)
	defer s.Close()
	b, err := os.ReadFile(path + ".before-v6")
	if err != nil || string(b) == "stale" || !strings.HasPrefix(string(b), "SQLite format 3") {
		t.Fatalf("copy not refreshed: %v %.20q", err, b)
	}
}

// An older database restored next to copies of newer upgrades keeps the
// copy its own upgrade makes, though the two newer ones outrank it.
func TestTheCopyJustMadeIsNeverPruned(t *testing.T) {
	dir := t.TempDir()
	path := oldDatabase(t, dir, 6)
	for _, n := range []string{"7", "8"} {
		if err := os.WriteFile(path+".before-v"+n, []byte("newer"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := open(t, path)
	defer s.Close()
	if _, err := os.Stat(s.BeforeUpgrade()); err != nil || s.BeforeUpgrade() != path+".before-v6" {
		t.Fatalf("the copy just made: %q %v", s.BeforeUpgrade(), err)
	}
}

func TestObservationsAreCountedNotDuplicated(t *testing.T) {
	p := filepath.Join(t.TempDir(), "o.db")
	s := open(t, p)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	o := diagnose.Observation{DeviceID: "d", Client: "App", ClientVersion: "1", ItemID: "i", SourceID: "s", Method: "Transcode", LastSeen: at}
	for i := 0; i < 3; i++ {
		o.LastSeen = at.Add(time.Duration(i) * time.Minute)
		if err := s.SaveObservation(o); err != nil {
			t.Fatal(err)
		}
	}
	o.Method = "DirectPlay"
	if err := s.SaveObservation(o); err != nil {
		t.Fatal(err)
	}
	s.Close()
	got, err := open(t, p).Observations()
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %+v", err, got)
	}
	if !got[0].LastSeen.Equal(at.Add(2 * time.Minute)) {
		t.Fatalf("last seen did not move: %+v", got[0])
	}
}

func TestSettingsRoundTripAndSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := s.Setting("a"); err != nil || v != "" {
		t.Fatalf("unset = %q, %v", v, err)
	}
	if err := s.SetSettings(map[string]string{"a": "1", "b": "2"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSettings(map[string]string{"a": "3"}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, _ := s.Setting("a")
	b, _ := s.Setting("b")
	if a != "3" || b != "2" {
		t.Fatalf("after reopen a=%q b=%q", a, b)
	}
}

// The subtitle track a playback had on is stored with it. While the selection
// is not known (Plex), the next playback's replaces it.
func TestObservationKeepsTheSubtitleTrackThatWasOn(t *testing.T) {
	p := filepath.Join(t.TempDir(), "db.sqlite")
	on := 3
	o := diagnose.Observation{DeviceID: "d", Client: "App", ClientVersion: "1", ItemID: "i", SourceID: "s",
		Method: "Transcode", LastSeen: time.Unix(1700000000, 0).UTC(), SubtitleIndex: &on}
	s := open(t, p)
	if err := s.SaveObservation(o); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, p)
	defer s.Close()
	got, err := s.Observations()
	if err != nil || len(got) != 1 || got[0].SubtitleIndex == nil || *got[0].SubtitleIndex != 3 {
		t.Fatalf("%v %+v", err, got)
	}
	o.SubtitleIndex = nil
	if err := s.SaveObservation(o); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Observations(); len(got) != 1 || got[0].SubtitleIndex != nil {
		t.Fatalf("no track named: %+v", got)
	}
}

// The user an observation was made under survives the store, so a forecast can
// ask as them, but the observation as the API shows it does not carry it.
func TestObservationKeepsItsUserOutOfSight(t *testing.T) {
	p := filepath.Join(t.TempDir(), "db.sqlite")
	o := diagnose.Observation{DeviceID: "d", UserID: "u1", Client: "App", ClientVersion: "1", ItemID: "i", SourceID: "s",
		Method: "DirectPlay", LastSeen: time.Unix(1700000000, 0).UTC()}
	s := open(t, p)
	if err := s.SaveObservation(o); err != nil {
		t.Fatal(err)
	}
	s.Close()
	got, err := open(t, p).Observations()
	if err != nil || len(got) != 1 || got[0].UserID != "u1" {
		t.Fatalf("%v %+v", err, got)
	}
	if b, _ := json.Marshal(got[0]); strings.Contains(string(b), "u1") {
		t.Fatalf("the user is shown: %s", b)
	}
}
