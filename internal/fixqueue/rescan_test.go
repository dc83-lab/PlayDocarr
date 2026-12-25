package fixqueue

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/seeding"
)

// The rescan by Radarr or Sonarr after a fix, a later replace and an undo.

// setRescan makes the *arr answer fn from now on, once the rescans asked so
// far have ended (their answer was nil: nothing recorded).
func (r *rig) setRescan(fn func(RescanAsk) *ArrRescan) {
	r.w.WaitRescans()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rescanFn = fn
	r.rescanAsked, r.rescanTold = nil, nil
}

func (r *rig) rescans() ([]RescanAsk, []Record) {
	r.w.WaitRescans()
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]RescanAsk(nil), r.rescanAsked...), append([]Record(nil), r.rescanTold...)
}

func answer(state, code, managed string) func(RescanAsk) *ArrRescan {
	return func(a RescanAsk) *ArrRescan {
		return &ArrRescan{Connection: "r1", Kind: "radarr", ItemID: 7, State: state, Code: code,
			Expected: a.Path, Managed: managed, Note: "note " + code}
	}
}

// A finished fix asks once, with the original's place as the expected file
// and the copy beside it; an ok answer is recorded and told nobody.
func TestADoneFixAsksTheArrToRescanOnce(t *testing.T) {
	r := newRig(t)
	r.rescanFn = answer("ok", "", "")
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("done", func() bool { recs, _ := r.store.Fixes(); return len(recs) == 1 && recs[0].State == StateDone })
	// The record says done a moment before the *arr is asked.
	r.until("asked", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.rescanAsked) > 0 })
	asked, told := r.rescans()
	rec := r.state(r.mustOneID())
	if len(asked) != 1 {
		t.Fatalf("asked %d times: %+v", len(asked), asked)
	}
	a := asked[0]
	if a.Event != RescanAfterFix || a.FixID != rec.ID || a.Path != rec.LocalPath || a.Copy != rec.Result.Sibling || a.Title != "A" {
		t.Fatalf("ask %+v for %+v", a, rec)
	}
	if rec.ArrRescan == nil || rec.ArrRescan.State != "ok" || rec.ArrRescan.Event != RescanAfterFix ||
		!rec.ArrRescan.At.Equal(r.clk.Now()) || rec.ArrRescan.Expected != rec.LocalPath {
		t.Fatalf("recorded %+v", rec.ArrRescan)
	}
	if len(told) != 0 {
		t.Fatalf("an ok rescan was told: %d", len(told))
	}
	if rec.State != StateDone {
		t.Fatalf("the fix moved: %s", rec.State)
	}
}

// The *arr took the copy as its file: a warning on the fix and told once;
// the fix stays done, nothing else happens.
func TestAMismatchIsAWarningOnTheFixAndTold(t *testing.T) {
	r := newRig(t)
	r.rescanFn = func(a RescanAsk) *ArrRescan { return answer("mismatch", "took_copy", a.Copy)(a) }
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("done", func() bool { recs, _ := r.store.Fixes(); return len(recs) == 1 && recs[0].State == StateDone })
	_, told := r.rescans()
	rec := r.state(r.mustOneID())
	if rec.ArrRescan == nil || !rec.ArrRescan.Warning() || rec.ArrRescan.Code != "took_copy" || rec.ArrRescan.Managed != rec.Result.Sibling {
		t.Fatalf("recorded %+v", rec.ArrRescan)
	}
	if len(told) != 1 || told[0].ID != rec.ID || told[0].ArrRescan == nil || told[0].ArrRescan.Code != "took_copy" {
		t.Fatalf("told %+v", told)
	}
	if rec.State != StateDone || rec.Result == nil {
		t.Fatalf("the fix changed: %+v", rec)
	}
	if b, err := os.ReadFile(rec.LocalPath); err != nil || len(b) != 10 {
		t.Fatalf("the original changed: %d %v", len(b), err)
	}
}

// A failed rescan is a code on the fix; the fix stays done and nothing is
// told. A nil answer (no *arr manages the file, or its switch is off)
// records nothing.
func TestAFailedOrUnaskedRescanLeavesTheFixDone(t *testing.T) {
	r := newRig(t)
	r.rescanFn = answer("failed", "unreachable", "")
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("done", func() bool { recs, _ := r.store.Fixes(); return len(recs) == 1 && recs[0].State == StateDone })
	_, told := r.rescans()
	rec := r.state(r.mustOneID())
	if rec.State != StateDone || rec.ArrRescan == nil || rec.ArrRescan.State != "failed" || rec.ArrRescan.Code != "unreachable" || len(told) != 0 {
		t.Fatalf("%+v told %d", rec.ArrRescan, len(told))
	}

	r.setRescan(func(RescanAsk) *ArrRescan { return nil })
	r.enqueue(r.film("B", 10))
	r.until("B done", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 2 && recs[1].State == StateDone
	})
	asked, _ := r.rescans()
	recs, _ := r.store.Fixes()
	if len(asked) != 1 || recs[1].ArrRescan != nil {
		t.Fatalf("asked %d, recorded %+v", len(asked), recs[1].ArrRescan)
	}
}

// The rescan is off the fix worker's path: an *arr that does not answer
// holds no fix back.
func TestASlowArrHoldsNoFixBack(t *testing.T) {
	r := newRig(t)
	release := make(chan struct{})
	r.rescanFn = func(a RescanAsk) *ArrRescan { <-release; return answer("ok", "", "")(a) }
	r.start()
	defer close(release)
	a, b := r.film("A", 10), r.film("B", 10)
	a.NoCanary, b.NoCanary = true, true
	r.enqueue(a, b)
	r.until("both done", func() bool {
		recs, _ := r.store.Fixes()
		return len(recs) == 2 && recs[0].State == StateDone && recs[1].State == StateDone
	})
	r.mu.Lock()
	n := len(r.rescanAsked)
	r.mu.Unlock()
	if n != 2 {
		t.Fatalf("asked %d", n)
	}
}

// An undo asks again, with the original's place and no copy in view, and
// the copy's former path: an *arr that took the copy knows the item by it.
func TestAnUndoAsksTheArrToRescan(t *testing.T) {
	r, _, done := publishedRig(t, hideOnDisk)
	r.setRescan(answer("ok", "", ""))
	if _, _, err := r.w.Undo(done.ID); err != nil {
		t.Fatal(err)
	}
	asked, _ := r.rescans()
	if len(asked) != 1 || asked[0].Event != RescanAfterUndo || asked[0].Path != done.LocalPath || asked[0].Copy != "" ||
		asked[0].FormerCopy == "" || asked[0].FormerCopy != done.Result.Sibling {
		t.Fatalf("asked %+v", asked)
	}
	rec := r.state(done.ID)
	if rec.State != StateUndone || rec.ArrRescan == nil || rec.ArrRescan.Event != RescanAfterUndo {
		t.Fatalf("%s %+v", rec.State, rec.ArrRescan)
	}
}

// The fix's rescan answers after the undo's: the undo's answer stays stored,
// and the late mismatch is neither stored nor told.
func TestALateFixRescanNeverHidesTheUndosAnswer(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	defer free()
	r, _, done := publishedRigRescan(t, hideOnDisk, func(a RescanAsk) *ArrRescan {
		if a.Event == RescanAfterFix {
			<-release
			return answer("mismatch", "took_copy", a.Copy)(a)
		}
		return answer("ok", "", "")(a)
	})
	r.until("the fix's rescan asked", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.rescanAsked) == 1
	})
	r.clk.Advance(time.Minute)
	undoAsked := r.clk.Now()
	if _, _, err := r.w.Undo(done.ID); err != nil {
		t.Fatal(err)
	}
	r.until("the undo's answer", func() bool {
		a := r.state(done.ID).ArrRescan
		return a != nil && a.Event == RescanAfterUndo
	})
	free()
	asked, told := r.rescans()
	rec := r.state(done.ID)
	if len(asked) != 2 || asked[0].Event != RescanAfterFix || asked[0].AskedAt.IsZero() ||
		!asked[0].AskedAt.Before(undoAsked) || !asked[1].AskedAt.Equal(undoAsked) {
		t.Fatalf("asked %+v", asked)
	}
	if rec.ArrRescan == nil || rec.ArrRescan.Event != RescanAfterUndo || rec.ArrRescan.State != "ok" ||
		!rec.ArrRescan.AskedAt.Equal(undoAsked) {
		t.Fatalf("stored %+v", rec.ArrRescan)
	}
	if len(told) != 0 {
		t.Fatalf("the late mismatch was told: %+v", told)
	}
}

// Answers in the order asked both store, the newer last.
func TestRescanAnswersInOrderBothStore(t *testing.T) {
	r, _, done := publishedRigRescan(t, hideOnDisk, answer("ok", "", ""))
	r.until("the fix's answer", func() bool { return r.state(done.ID).ArrRescan != nil })
	first := r.state(done.ID).ArrRescan
	if first.Event != RescanAfterFix || first.AskedAt.IsZero() {
		t.Fatalf("after the fix: %+v", first)
	}
	r.clk.Advance(time.Minute)
	undoAsked := r.clk.Now()
	if _, _, err := r.w.Undo(done.ID); err != nil {
		t.Fatal(err)
	}
	r.w.WaitRescans()
	a := r.state(done.ID).ArrRescan
	if a == nil || a.Event != RescanAfterUndo || !a.AskedAt.Equal(undoAsked) || !first.AskedAt.Before(a.AskedAt) {
		t.Fatalf("after the undo: %+v", a)
	}
	b, err := json.Marshal(a)
	if err != nil || !strings.Contains(string(b), `"asked_at":`) {
		t.Fatalf("json %s %v", b, err)
	}
}

// An answer stored before asked_at existed yields to any new answer, even
// one asked before it was stored.
func TestARescanWithoutAskedAtYieldsToANewAnswer(t *testing.T) {
	r, _, done := publishedRig(t, hideOnDisk)
	rec := r.state(done.ID)
	rec.ArrRescan = &ArrRescan{Event: RescanAfterUndo, At: r.clk.Now(), Connection: "r1", Kind: "radarr", State: "ok"}
	if err := r.store.SaveFix(rec); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(rec.ArrRescan); strings.Contains(string(b), "asked_at") {
		t.Fatalf("a zero asked_at is written: %s", b)
	}
	ask := RescanAsk{FixID: done.ID, Event: RescanAfterFix, Path: done.LocalPath, AskedAt: r.clk.Now().Add(-time.Hour)}
	r.w.recordRescan(ask, *answer("failed", "unreachable", "")(ask))
	a := r.state(done.ID).ArrRescan
	if a == nil || a.Event != RescanAfterFix || a.Code != "unreachable" || !a.AskedAt.Equal(ask.AskedAt) {
		t.Fatalf("stored %+v", a)
	}
}

// A copy that later took its original's place asks once, the original's
// path holding the copy now.
func TestALaterReplaceAsksTheArrToRescan(t *testing.T) {
	r, id, turn, _ := laterRig(t)
	os.Remove(filepath.Join(r.scratch, "torrent-A.mkv")) // seeding ended: one link
	r.setRescan(answer("mismatch", "lost_file", ""))
	r.setSeeding(func(seeding.File) seeding.Answer { return seeding.Answer{} })
	turn()
	if asked, _ := r.rescans(); len(asked) != 0 {
		t.Fatalf("asked before the replace: %+v", asked)
	}
	if got := turn(); len(got) != 1 || got[0] != id {
		t.Fatalf("not replaced: %v", got)
	}
	asked, told := r.rescans()
	rec := r.state(id)
	if len(asked) != 1 || asked[0].Event != RescanAfterReplace || asked[0].Path != rec.LocalPath || asked[0].Copy != "" {
		t.Fatalf("asked %+v", asked)
	}
	if rec.ArrRescan == nil || rec.ArrRescan.Code != "lost_file" || len(told) != 1 || !rec.Result.Replaced {
		t.Fatalf("%+v told %d", rec.ArrRescan, len(told))
	}
	// A later turn finds nothing waiting: no second ask.
	turn()
	if asked, _ := r.rescans(); len(asked) != 1 {
		t.Fatalf("asked again: %+v", asked)
	}
}
