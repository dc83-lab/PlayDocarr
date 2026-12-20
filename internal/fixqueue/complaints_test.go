package fixqueue

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/purge"
)

// passing makes every rule but the fix record's own pass for rec's held
// original: its kinds confirmed, its copy seen playing directly.
func (r *rig) passing(rec Record) {
	r.w.cfg.KindsConfirmed = func(Record) (bool, string) { return true, "" }
	r.w.cfg.CopySeenDirect = func([]Record) (map[string]bool, error) { return map[string]bool{rec.ID: true}, nil }
}

func (r *rig) complain(id string, c Complaint) Complaint {
	r.t.Helper()
	rec, err := r.w.AddComplaint(id, c)
	if err != nil {
		r.t.Fatal(err)
	}
	return rec.Complaints[len(rec.Complaints)-1]
}

// Complaints are added open, each with its own id, and nothing else on the
// fix changes. A test answered again after a failure keeps its one complaint.
func TestAddComplaint(t *testing.T) {
	r, j, _ := purgeRig(t)
	rec, _ := r.replacedOnDisk(j, "q1", nil)
	before := r.state(rec.ID)
	one := r.complain(rec.ID, Complaint{DeviceID: "dev1", Apps: []string{"App"}, Symptom: "stutter", From: ComplaintFromReport, By: "owner",
		Closed: ComplaintDismissed, ClosedBy: "x"})
	if one.ID == "" || !one.At.Equal(r.clk.Now()) || !one.Open() || one.ClosedBy != "" || one.DeviceID != "dev1" || one.Symptom != "stutter" {
		t.Fatalf("added %+v", one)
	}
	at := time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)
	two := r.complain(rec.ID, Complaint{DeviceID: "dev1", From: ComplaintFromTest, At: at})
	if two.ID == one.ID || !two.At.Equal(at) {
		t.Fatalf("second %+v", two)
	}
	if got, err := r.w.AddComplaint(rec.ID, Complaint{DeviceID: "dev1", From: ComplaintFromTest}); err != nil || len(got.Complaints) != 2 {
		t.Errorf("the test answered again: %+v %v", got.Complaints, err)
	}
	got := r.state(rec.ID)
	if len(got.Complaints) != 2 || len(got.OpenComplaints()) != 2 {
		t.Fatalf("stored %+v", got.Complaints)
	}
	got.Complaints = nil
	if !reflect.DeepEqual(got, before) {
		t.Errorf("the record changed:\n%+v\nwas\n%+v", got, before)
	}
}

func TestAddAndDismissComplaintRefuse(t *testing.T) {
	r, j, _ := purgeRig(t)
	rec, _ := r.replacedOnDisk(j, "q2", nil)
	undone, _ := r.replacedOnDisk(j, "q3", func(x *Record) { x.State = StateUndone })
	report := Complaint{DeviceID: "dev1", From: ComplaintFromReport}
	if _, err := r.w.AddComplaint("nope", report); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown fix: %v", err)
	}
	if _, err := r.w.AddComplaint(undone.ID, report); !errors.Is(err, ErrNotPublished) {
		t.Errorf("undone fix: %v", err)
	}
	if _, err := r.w.AddComplaint(rec.ID, Complaint{DeviceID: "dev1"}); err == nil {
		t.Error("a complaint from nowhere was kept")
	}
	if _, err := r.w.DismissComplaint("nope", "c", "owner", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("dismissing on an unknown fix: %v", err)
	}
	for _, id := range []string{"c", storedTestID(rec.ID)} {
		if _, err := r.w.DismissComplaint(rec.ID, id, "owner", ""); !errors.Is(err, ErrNoComplaint) {
			t.Errorf("dismissing %s: %v", id, err)
		}
	}
	c := r.complain(rec.ID, report)
	fail := func(on bool) { r.store.mu.Lock(); r.store.failAll = on; r.store.mu.Unlock() }
	fail(true)
	if _, err := r.w.AddComplaint(rec.ID, report); !errors.Is(err, ErrStore) {
		t.Errorf("a failed save: %v", err)
	}
	if _, err := r.w.DismissComplaint(rec.ID, c.ID, "owner", ""); !errors.Is(err, ErrStore) {
		t.Errorf("a failed dismissal: %v", err)
	}
	fail(false)
	if got := r.state(rec.ID); len(got.Complaints) != 1 || !got.Complaints[0].Open() {
		t.Errorf("after the failed saves: %+v", got.Complaints)
	}
	if _, err := r.w.DismissComplaint(rec.ID, c.ID, "owner", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.w.DismissComplaint(rec.ID, c.ID, "owner", ""); !errors.Is(err, ErrComplaintClosed) {
		t.Errorf("dismissed twice: %v", err)
	}
}

// An open complaint holds the original although the kind is confirmed and the
// copy seen playing since; each is released only by its own dismissal.
func TestAnOpenComplaintHoldsUntilItIsDismissed(t *testing.T) {
	r, j, _ := purgeRig(t)
	withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	rec, held := r.replacedOnDisk(j, "q4", nil)
	r.passing(rec)
	r.w.cfg.DeviceName = func(id string) string { return map[string]string{"dev1": "Living room"}[id] }
	if c := heldItem(t, r.w, held); c.Reason != purge.HeldPurgeOff {
		t.Fatalf("before any complaint: %+v", c)
	}
	at := time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)
	one := r.complain(rec.ID, Complaint{DeviceID: "dev1", From: ComplaintFromReport, At: at})
	two := r.complain(rec.ID, Complaint{DeviceID: "dev2", From: ComplaintFromReport, At: at.Add(day)})
	if ok, err := r.w.RecordCopySeen(rec.ID, sightingAfter(j.get(rec.JobID()).ExchangedAt)); !ok || err != nil {
		t.Fatalf("sighting: %v %v", ok, err)
	}
	c := heldItem(t, r.w, held)
	if c.State != purge.NeedsPerson || !strings.HasPrefix(c.Reason, purge.ReportedWrong) ||
		!strings.Contains(c.Reason, "Living room on 2 December 2026") || !strings.Contains(c.Reason, "dev2 on 3 December 2026") {
		t.Fatalf("two open: %+v", c)
	}
	got, err := r.w.DismissComplaint(rec.ID, one.ID, "owner", "the cable was loose")
	if err != nil {
		t.Fatal(err)
	}
	if d := got.Complaints[0]; d.ID != one.ID || d.Open() || d.Closed != ComplaintDismissed || d.ClosedBy != "owner" ||
		d.Note != "the cable was loose" || !d.ClosedAt.Equal(r.clk.Now()) || !d.At.Equal(at) {
		t.Errorf("dismissed: %+v", d)
	}
	if c := heldItem(t, r.w, held); c.State != purge.NeedsPerson || strings.Contains(c.Reason, "Living room") || !strings.Contains(c.Reason, "dev2") {
		t.Errorf("one left: %+v", c)
	}
	if _, err := r.w.DismissComplaint(rec.ID, two.ID, "owner", ""); err != nil {
		t.Fatal(err)
	}
	if c := heldItem(t, r.w, held); c.State != purge.Kept || c.Reason != purge.HeldPurgeOff {
		t.Errorf("none left: %+v", c)
	}
}

// A dismissal releases its own hold and no other: an unconfirmed kind, a copy
// never seen and a copy superseded unseen hold as before, and it confirms
// nothing on the record.
func TestADismissalReleasesNothingElse(t *testing.T) {
	r, j, _ := purgeRig(t)
	withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	rec, held := r.replacedOnDisk(j, "q5", func(x *Record) { x.Canary, x.CanaryState = true, CanaryFailed })
	before := r.state(rec.ID)
	c := r.complain(rec.ID, Complaint{DeviceID: "dev1", From: ComplaintFromTest})
	if _, err := r.w.DismissComplaint(rec.ID, c.ID, "owner", ""); err != nil {
		t.Fatal(err)
	}
	got := r.state(rec.ID)
	got.Complaints = nil
	if !reflect.DeepEqual(got, before) {
		t.Errorf("the record changed:\n%+v\nwas\n%+v", got, before)
	}
	if c := heldItem(t, r.w, held); c.State != purge.Kept || !strings.HasPrefix(c.Reason, purge.KindsNotRead) {
		t.Errorf("kinds not confirmed: %+v", c)
	}
	r.w.cfg.KindsConfirmed = func(Record) (bool, string) { return true, "" }
	if c := heldItem(t, r.w, held); c.State != purge.Kept || !strings.HasPrefix(c.Reason, purge.NotSeenSinceReplace) {
		t.Errorf("never seen: %+v", c)
	}

	gone, goneHeld := r.replacedOnDisk(j, "q6", func(x *Record) { x.SupersededUnseenAt = time.Unix(1, 0) })
	r.passing(gone)
	c = r.complain(gone.ID, Complaint{DeviceID: "dev1", From: ComplaintFromReport})
	if _, err := r.w.DismissComplaint(gone.ID, c.ID, "owner", ""); err != nil {
		t.Fatal(err)
	}
	if at := r.state(gone.ID).SupersededUnseenAt; !at.Equal(time.Unix(1, 0)) {
		t.Errorf("the mark moved to %v", at)
	}
	if c := heldItem(t, r.w, goneHeld); c.State != purge.Kept || c.Reason != purge.SupersededUnseen {
		t.Errorf("a permanent hold: %+v", c)
	}
}

// A test answered "something was wrong" before complaints were kept reads as
// one open complaint on its plan's device, and is dismissed like any other;
// dismissing another complaint leaves it open.
func TestAFailedTestStoredWithoutAComplaint(t *testing.T) {
	r, j, _ := purgeRig(t)
	withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	rec, held := r.replacedOnDisk(j, "q7", func(x *Record) { x.PlanID, x.Canary, x.CanaryState = "p1", true, CanaryFailed })
	r.passing(rec)
	r.w.cfg.FixDevice = func(x Record) string { return map[string]string{"p1": "dev1"}[x.PlanID] }
	r.w.cfg.DeviceName = func(id string) string { return map[string]string{"dev1": "Living room"}[id] }
	id := "test-" + rec.ID
	open := r.state(rec.ID).OpenComplaints()
	if len(open) != 1 || open[0].ID != id || open[0].From != ComplaintFromTest {
		t.Fatalf("read as %+v", open)
	}
	if c := heldItem(t, r.w, held); c.State != purge.NeedsPerson || !strings.Contains(c.Reason, "Living room") {
		t.Fatalf("held: %+v", c)
	}

	other := r.complain(rec.ID, Complaint{DeviceID: "dev2", From: ComplaintFromReport})
	if _, err := r.w.DismissComplaint(rec.ID, other.ID, "owner", ""); err != nil {
		t.Fatal(err)
	}
	if got := r.state(rec.ID); len(got.Complaints) != 1 || len(got.OpenComplaints()) != 1 || got.OpenComplaints()[0].ID != id {
		t.Fatalf("the other dismissed: stored %+v, open %+v", got.Complaints, got.OpenComplaints())
	}
	if _, err := r.w.DismissComplaint(rec.ID, id, "owner", "fine now"); err != nil {
		t.Fatal(err)
	}
	got := r.state(rec.ID)
	i := slices.IndexFunc(got.Complaints, func(c Complaint) bool { return c.ID == id })
	if i < 0 || len(got.Complaints) != 2 || got.Complaints[i].Open() || got.Complaints[i].DeviceID != "dev1" || len(got.OpenComplaints()) != 0 {
		t.Fatalf("dismissed: %+v", got.Complaints)
	}
	if got.CanaryStatus() != CanaryFailed {
		t.Errorf("the test's answer became %s", got.CanaryStatus())
	}
	if c := heldItem(t, r.w, held); c.State != purge.Kept || c.Reason != purge.HeldPurgeOff {
		t.Errorf("released: %+v", c)
	}
	if _, err := r.w.DismissComplaint(rec.ID, id, "owner", ""); !errors.Is(err, ErrComplaintClosed) {
		t.Errorf("dismissed twice: %v", err)
	}
}
