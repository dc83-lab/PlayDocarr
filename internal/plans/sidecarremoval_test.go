package plans

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// Removing the subtitles of a kind when none is left in the library says that
// nothing was removed, never that subtitle files left the library; hiding the
// copies of a kind with none left says the same of copies.
func TestRemovingAKindWithNothingLeftSaysNothingWasRemoved(t *testing.T) {
	for _, c := range []struct {
		remedy, want, never string
	}{
		{fixqueue.RemedySRTSidecar, "No subtitle file of this kind was in the library to remove; nothing changed.", "Removed"},
		{fixqueue.RemedyP7MELToP81, "No copy of this kind was in the library to hide; nothing changed.", "Hid "},
	} {
		r := testRig(t)
		r.fileAs("a", 10, c.remedy)
		p := r.proposeAs(ModeUntested, owner, "a")
		if c.remedy == fixqueue.RemedySRTSidecar {
			var err error
			if p, err = r.svc.ApproveLossy(p.ID, p.PlanHash, owner, ""); err != nil {
				t.Fatal(err)
			}
		}
		rec := r.publish(p, "a")
		w, err := r.svc.ReportProblem(rec.ID, SymptomStutter, owner)
		if err != nil {
			t.Fatal(err)
		}
		// The one published file is undone before the answer: nothing of the kind is left.
		if _, _, err := r.svc.Undo(rec.ID, owner); err != nil {
			t.Fatal(err)
		}
		d := r.answer(w.ID, Answer{Resolution: ResolutionHideKind})
		if d.Answered != ResolutionHideKind || !strings.HasPrefix(d.AnswerWords, c.want) || strings.Contains(d.AnswerWords, c.never) {
			t.Errorf("%s: the recorded answer: %q (%s)", c.remedy, d.AnswerWords, d.Answered)
		}
	}
}

// A direct subtitle file that names no device, reported on the device the
// server gave (its only device), is one of that kind's files there: the
// report counts it, and removing every subtitle file of the kind removes it
// with the device's other one — never leaving the reported file behind.
func TestRemovingAKindIncludesTheFileReportedOnTheOnlyDevice(t *testing.T) {
	r := testRig(t)
	r.fixes.mu.Lock()
	r.fixes.recs = append(r.fixes.recs,
		fixqueue.Record{ID: "s1", Batch: "s1", SourceID: "a", Title: "One", Remedy: fixqueue.RemedySRTSidecar,
			State: fixqueue.StateDone, Size: 1000, CopyBytes: 30, DeviceID: "dev1"},
		fixqueue.Record{ID: "s2", Batch: "s2", SourceID: "b", Title: "Two", Remedy: fixqueue.RemedySRTSidecar,
			State: fixqueue.StateDone, Size: 2000, CopyBytes: 40})
	r.fixes.mu.Unlock()
	w, err := r.svc.ReportProblemOn("s2", SymptomStutter, "dev1", owner)
	if err != nil || w.DeviceID != "dev1" || w.Copies != 2 || w.CopyBytes != 70 {
		t.Fatalf("the report on the only device: %+v %v", w, err)
	}
	if !strings.Contains(w.Note, "2 subtitle files of it were made") {
		t.Errorf("the report's note: %q", w.Note)
	}
	d := r.answer(w.ID, Answer{Resolution: ResolutionHideKind})
	if !strings.HasPrefix(d.AnswerWords, "Removed 2 subtitle files from the library") {
		t.Errorf("the recorded answer: %q", d.AnswerWords)
	}
	recs, _ := r.svc.cfg.Fixes.Records()
	for _, x := range recs {
		if (x.ID == "s1" || x.ID == "s2") && x.State != fixqueue.StateUndone {
			t.Errorf("%s was not removed: %s", x.ID, x.State)
		}
	}
}

// An open card about a kind lists the files removing the whole kind would
// take out of the library: their names without folders, sorted, at most
// maxCopyNames, while Copies counts them all.
func TestAWrongCardListsTheKindsFilesByName(t *testing.T) {
	r := testRig(t)
	r.fixes.mu.Lock()
	for i := range maxCopyNames + 2 {
		id, n := fmt.Sprintf("s%02d", i), maxCopyNames+1-i
		r.fixes.recs = append(r.fixes.recs, fixqueue.Record{ID: id, Batch: id, SourceID: id, Title: id,
			Remedy: fixqueue.RemedySRTSidecar, State: fixqueue.StateDone, CopyBytes: 10, DeviceID: "dev1",
			Result: &fix.Result{Sibling: fmt.Sprintf("/media/films/Film %02d/Film %02d.en.srt", n, n)}})
	}
	r.fixes.mu.Unlock()
	w, err := r.svc.ReportProblemOn("s00", SymptomStutter, "dev1", owner)
	if err != nil {
		t.Fatal(err)
	}
	d, err := r.svc.Decision(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Copies != maxCopyNames+2 || len(d.CopyNames) != maxCopyNames {
		t.Fatalf("copies %d, names %d: %q", d.Copies, len(d.CopyNames), d.CopyNames)
	}
	if d.CopyNames[0] != "Film 00.en.srt" || d.CopyNames[maxCopyNames-1] != fmt.Sprintf("Film %02d.en.srt", maxCopyNames-1) {
		t.Errorf("the names are not the first ones sorted, without folders: %q", d.CopyNames)
	}
}

// A fix queue that cannot be read is never told as a library with nothing of
// the kind: removing every subtitle file of the kind fails and the card stays
// open for the same answer, and a report counts none it could not read.
func TestAnUnreadableFixQueueIsNotNothingInTheLibrary(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedySRTSidecar)
	p := r.proposeAs(ModeUntested, owner, "a")
	p, err := r.svc.ApproveLossy(p.ID, p.PlanHash, owner, "")
	if err != nil {
		t.Fatal(err)
	}
	rec := r.publish(p, "a")
	w, err := r.svc.ReportProblem(rec.ID, SymptomStutter, owner)
	if err != nil {
		t.Fatal(err)
	}
	r.fixes.mu.Lock()
	r.fixes.recordsErr = errors.New("disk read error")
	r.fixes.mu.Unlock()
	d, err := r.svc.ResolveWith(w.ID, Answer{Resolution: ResolutionHideKind}, owner)
	if err == nil || !strings.Contains(err.Error(), "reading the fix queue") {
		t.Fatalf("removing the kind with an unreadable fix queue: %v", err)
	}
	if strings.Contains(d.AnswerWords, "No subtitle file") || strings.Contains(d.AnswerWords, "nothing changed") {
		t.Errorf("an unreadable fix queue told as none in the library: %q", d.AnswerWords)
	}
	if got, err := r.svc.Decision(w.ID); err != nil || got.Answered != "" || got.Copies != 1 {
		t.Errorf("the card after the failure: %+v %v", got, err)
	}
	// A report while the queue cannot be read counts no subtitle file, and
	// says why (another file of the kind: the first one's card is open).
	other := rec
	other.ID = rec.ID + "-other"
	r.svc.mu.Lock()
	r.svc.problem(w.DeviceID, fix.RecipeSRTSidecar, other, SymptomStutter, owner)
	r.svc.mu.Unlock()
	r.fixes.mu.Lock()
	r.fixes.recordsErr = nil
	r.fixes.mu.Unlock()
	gs := r.open(KindWrong, "", other.ID)
	if len(gs) == 0 {
		t.Fatal("no open report")
	}
	for _, g := range gs {
		if strings.Contains(g.Note, "0 subtitle files") ||
			!strings.Contains(g.Note, "how many subtitle files of it were made could not be read") {
			t.Errorf("a report with an unreadable fix queue: %q", g.Note)
		}
	}
}

// A whole-plan plan's SRT test that was not right opens a regression card
// about subtitles: it names the kind, so every client offers to remove the
// subtitles, and its note asks that, not to undo a copy.
func TestAWholePlanSidecarNotRightAsksToRemoveTheSubtitles(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedySRTSidecar)
	p := r.proposeAs(ModeWholePlan, owner, "a")
	p, err := r.svc.ApproveLossy(p.ID, p.PlanHash, owner, "")
	if err != nil {
		t.Fatal(err)
	}
	rec := r.fixes.set(r.recOf(p, "a").ID, func(x *fixqueue.Record) {
		x.State, x.StartedAt, x.FinishedAt = fixqueue.StateDone, r.clock(), r.clock()
		x.Canary, x.CanaryState = true, fixqueue.CanaryWaiting
		x.Result = &fix.Result{Sibling: "/media/a.eng.srt"}
	})
	r.svc.FixFinished(rec)
	if _, _, err := r.svc.RejectCanary(rec.ID, owner); err != nil {
		t.Fatal(err)
	}
	gs := r.open(KindRegression, "", rec.ID)
	if len(gs) != 1 || gs[0].Recipe != string(fix.RecipeSRTSidecar) ||
		gs[0].Note != "The film was not right on the device with its new subtitles. Remove them?" {
		t.Fatalf("the regression card: %+v", gs)
	}
}
