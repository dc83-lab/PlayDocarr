package plans

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

func (r *rig) complaints(p Plan, src string) []fixqueue.Complaint {
	r.t.Helper()
	return r.recOf(p, src).OpenComplaints()
}

// A test answered "something was wrong" keeps an open complaint on that copy,
// with the plan's device and the apps bound then. It survives the wrong
// question answered, the kind confirmed on another device, and the kind
// confirmed on the same device by another film's test.
func TestATestAnsweredWrongKeepsAComplaintOpen(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	r.svc.cfg.BoundClients = func(id string) ([]string, error) {
		return map[string][]string{"dev1": {"App"}, "dev2": {"App"}}[id], nil
	}
	r.answer(r.question(rec.ID).ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: SymptomStutter})
	open := r.complaints(p, "a")
	if len(open) != 1 {
		t.Fatalf("complaints: %+v", open)
	}
	c := open[0]
	if c.DeviceID != "dev1" || !slices.Equal(c.Apps, []string{"App"}) || c.Symptom != SymptomStutter ||
		c.From != fixqueue.ComplaintFromTest || c.By != owner.TokenName || !c.At.Equal(r.clock()) {
		t.Errorf("complaint: %+v", c)
	}
	still := func(when string) {
		t.Helper()
		if got := r.complaints(p, "a"); len(got) != 1 || !reflect.DeepEqual(got[0], c) {
			t.Errorf("%s: %+v", when, got)
		}
	}

	if _, err := r.svc.SetKind(owner, KindChange{DeviceID: "dev2", Recipe: fix.RecipeP7ToP81, State: KindConfirmed, How: HowSeenDirect}); err != nil {
		t.Fatal(err)
	}
	still("the kind confirmed on another device")

	r.answer(r.open(KindWrong, p.ID, rec.ID)[0].ID, Answer{Resolution: ResolutionTestAnother})
	still("the question answered")
	p, err := r.svc.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	next := ""
	for _, it := range p.Items {
		if it.Test && it.Recipe == string(fix.RecipeP7ToP81) && it.FixID != rec.ID {
			next = it.SourceID
		}
	}
	if next == "" {
		t.Fatalf("no other test: %+v", p.Items)
	}
	other := r.publish(p, next)
	r.seenDirect(other)
	r.answer(r.question(other.ID).ID, Answer{Resolution: ResolutionPlayedRight})
	if st := r.status("dev1", fix.RecipeP7ToP81); st.State != KindConfirmed {
		t.Fatalf("the kind is %s", st.State)
	}
	still("the kind confirmed on this device by another film")
	if got := r.complaints(p, next); len(got) != 0 {
		t.Errorf("the other film has %+v", got)
	}
}

// No answer to the wrong question closes the copy's complaint, and each later
// report of the copy is a complaint of its own.
func TestAReportKeepsAComplaintWhateverTheAnswer(t *testing.T) {
	r := testRig(t)
	r.fixes.mu.Lock()
	r.fixes.recs = append(r.fixes.recs, fixqueue.Record{ID: "d1", Batch: "d1", SourceID: "s1", Title: "One",
		Remedy: fixqueue.RemedyP7MELToP81, State: fixqueue.StateDone, Size: 100, DeviceID: "dev1"})
	r.fixes.mu.Unlock()
	for i, res := range []string{ResolutionDismiss, ResolutionDontOffer} {
		w, err := r.svc.ReportProblem("d1", SymptomNoSound, owner)
		if err != nil {
			t.Fatal(err)
		}
		r.answer(w.ID, Answer{Resolution: res})
		rec, _ := r.svc.fixRecord("d1")
		open := rec.OpenComplaints()
		if len(open) != i+1 || open[i].From != fixqueue.ComplaintFromReport || open[i].DeviceID != "dev1" ||
			open[i].Symptom != SymptomNoSound {
			t.Fatalf("after %s: %+v", res, open)
		}
	}
}

// A report whose complaint cannot be kept fails and changes nothing: not the
// copy's test, its question, the plan or what the device remembers.
func TestAReportWhoseComplaintFailsChangesNothing(t *testing.T) {
	broken := errors.New("database is locked")
	t.Run("a test", func(t *testing.T) {
		r, p, rec := twoKindPlan(t)
		before, _ := r.svc.Get(p.ID)
		fixes, _ := r.fixes.Records()
		r.fixes.complaintErr = broken
		q := r.question(rec.ID)
		if _, err := r.svc.ResolveWith(q.ID, Answer{Resolution: ResolutionSomethingWrong, Symptom: SymptomStutter}, owner); !errors.Is(err, broken) {
			t.Errorf("answer: %v", err)
		}
		if _, err := r.svc.ReportProblem(rec.ID, SymptomStutter, owner); !errors.Is(err, broken) {
			t.Errorf("report: %v", err)
		}
		if _, _, err := r.svc.RejectCanary(rec.ID, owner); !errors.Is(err, broken) {
			t.Errorf("reject: %v", err)
		}
		if got, _ := r.fixes.Records(); !reflect.DeepEqual(got, fixes) {
			t.Errorf("the fixes changed: %+v", got)
		}
		if got, _ := r.svc.Get(p.ID); !reflect.DeepEqual(got, before) {
			t.Errorf("the plan changed: %+v", got)
		}
		if got := r.question(rec.ID); !reflect.DeepEqual(got, q) {
			t.Errorf("the question changed: %+v", got)
		}
		if got := r.open(KindWrong, "", ""); len(got) != 0 {
			t.Errorf("a question opened: %+v", got)
		}
	})
	t.Run("a published copy", func(t *testing.T) {
		r := testRig(t)
		r.fixes.recs = append(r.fixes.recs, fixqueue.Record{ID: "d1", SourceID: "s1", Remedy: fixqueue.RemedyP7MELToP81,
			State: fixqueue.StateDone, DeviceID: "dev1"})
		if _, err := r.svc.SetKind(owner, KindChange{DeviceID: "dev1", Recipe: fix.RecipeP7ToP81, State: KindConfirmed, How: HowSeenDirect}); err != nil {
			t.Fatal(err)
		}
		r.fixes.complaintErr = broken
		if _, err := r.svc.ReportProblem("d1", SymptomStutter, owner); !errors.Is(err, broken) {
			t.Errorf("report: %v", err)
		}
		if st := r.status("dev1", fix.RecipeP7ToP81); st.State != KindConfirmed {
			t.Errorf("the kind became %s", st.State)
		}
		if got := r.open(KindWrong, "", ""); len(got) != 0 {
			t.Errorf("a question opened: %+v", got)
		}
	})
}

// A test somebody answered already takes no complaint.
func TestAnAnsweredTestTakesNoSecondComplaint(t *testing.T) {
	r, p, rec := twoKindPlan(t)
	if _, _, err := r.svc.RejectCanary(rec.ID, owner); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.svc.RejectCanary(rec.ID, owner); !errors.Is(err, fixqueue.ErrNotCanary) {
		t.Errorf("rejected twice: %v", err)
	}
	if got := r.complaints(p, "a"); len(got) != 1 {
		t.Errorf("complaints: %+v", got)
	}
	if _, _, err := r.svc.RejectCanary("nope", owner); !errors.Is(err, fixqueue.ErrNotFound) {
		t.Errorf("unknown fix: %v", err)
	}
}
