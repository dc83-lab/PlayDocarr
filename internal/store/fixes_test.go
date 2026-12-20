package store

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

func TestFixesRoundTripAndQueueOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	later := fixqueue.Record{ID: "b", Batch: "x", SourceID: "s2", State: fixqueue.StateQueued, QueuedAt: t0.Add(time.Minute)}
	first := fixqueue.Record{ID: "a", Batch: "x", SourceID: "s1", State: fixqueue.StateDone, QueuedAt: t0, Canary: true,
		Result: &fix.Result{Sibling: "/lib/F/F - direct play.mkv", Report: verify.Report{Checks: []verify.Check{{Name: "x", OK: true}}}}}
	for _, r := range []fixqueue.Record{later, first} {
		if err := s.SaveFix(r); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Fixes()
	if err != nil || len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("%v %+v", err, got)
	}
	if r := got[0]; !r.Canary || r.Result == nil || r.Result.Sibling == "" || !r.QueuedAt.Equal(t0) {
		t.Fatalf("record lost fields: %+v", r)
	}
	later.State = fixqueue.StateRunning
	if err := s.SaveFix(later); err != nil {
		t.Fatal(err)
	}
	if r, ok, err := s.Fix("b"); err != nil || !ok || r.State != fixqueue.StateRunning {
		t.Fatalf("%v %v %+v", err, ok, r)
	}
	if _, ok, _ := s.Fix("nope"); ok {
		t.Fatal("found a fix never saved")
	}
}

// The original's recorded identity survives the store whole, and a record
// written before it was kept reads as having none, not as a zero one.
func TestFixKeepsTheVerifiedOriginal(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	want := fsops.Identity{Device: 1<<63 + 5, Inode: 1<<63 + 7, Size: 9, MTimeNanos: 1_700_000_000_123_456_789, Links: 1, SampleHash: "ab"}
	if err := s.SaveFix(fixqueue.Record{ID: "a", State: fixqueue.StateDone, VerifiedOriginal: &want}); err != nil {
		t.Fatal(err)
	}
	if r, ok, err := s.Fix("a"); err != nil || !ok || r.VerifiedOriginal == nil || *r.VerifiedOriginal != want {
		t.Fatalf("%v %v %+v", err, ok, r.VerifiedOriginal)
	}
	if _, err := s.db.Exec(`INSERT INTO fixes(id, batch, source_id, state, queued_ns, record) VALUES('old','b','s','done',1,'{"id":"old","state":"done"}')`); err != nil {
		t.Fatal(err)
	}
	if r, ok, err := s.Fix("old"); err != nil || !ok || r.VerifiedOriginal != nil {
		t.Fatalf("%v %v %+v", err, ok, r.VerifiedOriginal)
	}
}

// The canary state, who settled it and the plan survive the store.
func TestFixKeepsCanaryStateAndPlan(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	rec := fixqueue.Record{ID: "a", Batch: "p1", PlanID: "p1", SourceID: "s1", State: fixqueue.StateDone, Canary: true,
		CanaryState: fixqueue.CanaryFailed, CanaryBy: fixqueue.CanaryByOwner, QueuedAt: time.Unix(1, 0)}
	cancelled := fixqueue.Record{ID: "b", Batch: "p1", PlanID: "p1", SourceID: "s2", State: fixqueue.StateCancelled,
		Reason: "stopped", QueuedAt: time.Unix(2, 0)}
	for _, r := range []fixqueue.Record{rec, cancelled} {
		if err := s.SaveFix(r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Fixes()
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if g := got[0]; g.CanaryStatus() != fixqueue.CanaryFailed || g.CanaryBy != fixqueue.CanaryByOwner || g.PlanID != "p1" {
		t.Fatalf("%+v", g)
	}
	if g := got[1]; g.State != fixqueue.StateCancelled || g.Reason != "stopped" {
		t.Fatalf("%+v", g)
	}
}

// A replaced copy's own sighting survives the store; a record without one
// reads as not seen.
func TestFixKeepsTheCopysOwnSighting(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	at := time.Date(2026, 12, 18, 20, 0, 0, 123, time.UTC)
	want := fixqueue.CopySighting{DeviceID: "dev1", PlayerID: "p1", Client: "App", Player: "The App",
		SessionFrom: at, At: at.Add(time.Hour), ListedAt: at.Add(-time.Hour)}
	for _, r := range []fixqueue.Record{{ID: "a", State: fixqueue.StateDone, SeenDirect: &want}, {ID: "b", State: fixqueue.StateDone}} {
		if err := s.SaveFix(r); err != nil {
			t.Fatal(err)
		}
	}
	if r, ok, err := s.Fix("a"); err != nil || !ok || r.SeenDirect == nil || *r.SeenDirect != want {
		t.Errorf("%v %v %+v", err, ok, r.SeenDirect)
	}
	if r, ok, err := s.Fix("b"); err != nil || !ok || r.SeenDirect != nil {
		t.Errorf("%v %v %+v", err, ok, r.SeenDirect)
	}
}

// A copy's complaints survive the store, open and dismissed.
func TestFixKeepsItsComplaints(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	at := time.Date(2026, 12, 18, 20, 0, 0, 123, time.UTC)
	want := []fixqueue.Complaint{
		{ID: "c1", DeviceID: "dev1", Apps: []string{"App"}, Symptom: "stutter", From: fixqueue.ComplaintFromTest, At: at, By: "owner",
			ClosedAt: at.Add(time.Hour), ClosedBy: "owner", Closed: fixqueue.ComplaintDismissed, Note: "a loose cable"},
		{ID: "c2", DeviceID: "dev2", From: fixqueue.ComplaintFromReport, At: at},
	}
	if err := s.SaveFix(fixqueue.Record{ID: "a", State: fixqueue.StateDone, Complaints: want}); err != nil {
		t.Fatal(err)
	}
	r, ok, err := s.Fix("a")
	if err != nil || !ok || !reflect.DeepEqual(r.Complaints, want) {
		t.Fatalf("%v %v %+v", err, ok, r.Complaints)
	}
	if open := r.OpenComplaints(); len(open) != 1 || open[0].ID != "c2" {
		t.Errorf("open: %+v", open)
	}
}
