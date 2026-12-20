package fixqueue

// An undo and a purge's read of the same film outside the worker's lock
// never interleave: the undo is refused while the read runs, and a purge
// never chooses a name while an undo runs.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

func TestUndoIsRefusedWhileAPurgeReadsItsFilm(t *testing.T) {
	r, j, sw := purgeRig(t)
	rec, held := r.replacedOnDisk(j, "u1", nil)
	undos := 0
	sw.undo = func(p swap.Record) (swap.Record, error) {
		undos++
		p.State = swap.StateDone
		return p, nil
	}
	for name, c := range map[string]purge.Candidate{
		"its held original": {Kind: swap.PurgeHeldOriginal, FixID: rec.ID, Name: held},
		"a name beside it":  {Kind: swap.PurgeUndoneCopy, FixID: "other", Name: swap.UndoneName(rec.LocalPath, "other-1")},
	} {
		r.w.mu.Lock()
		r.w.beginPurgeRead(c)
		r.w.mu.Unlock()
		_, got, err := r.w.Undo(rec.ID)
		if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "purge is reading") || got.JobID != "" || undos != 0 {
			t.Fatalf("%s: an undo during the purge's read: %v %+v (undos %d)", name, err, got, undos)
		}
		r.w.mu.Lock()
		r.w.endPurgeRead()
		r.w.mu.Unlock()
	}
	if st := r.state(rec.ID); st.State != StateDone {
		t.Fatalf("the fix changed: %s", st.State)
	}
	// Once the read has ended the undo runs.
	if _, _, err := r.w.Undo(rec.ID); err != nil || undos != 1 {
		t.Fatalf("after the read: %v (undos %d)", err, undos)
	}
}

// A purge read of a film in another folder does not hold the undo.
func TestUndoIsNotHeldByAPurgeReadElsewhere(t *testing.T) {
	r, j, sw := purgeRig(t)
	rec, _ := r.replacedOnDisk(j, "u2", nil)
	sw.undo = func(p swap.Record) (swap.Record, error) { p.State = swap.StateDone; return p, nil }
	r.w.mu.Lock()
	r.w.beginPurgeRead(purge.Candidate{Kind: swap.PurgeUndoneCopy, FixID: "x", Name: r.root + "/x/.x.mkv.dpd-undone-x-1"})
	r.w.mu.Unlock()
	if _, _, err := r.w.Undo(rec.ID); err != nil {
		t.Fatalf("undo held by another film's read: %v", err)
	}
}

// While an undo runs, the plan a purge chooses its next name from waits for
// it, and then sees the replace undone: the held original is no longer one
// the purge may take.
func TestAPurgeWaitsForAnUndoOfTheFilm(t *testing.T) {
	r, j, sw := purgeRig(t)
	rec, held := r.replacedOnDisk(j, "u3", nil)
	entered, release := make(chan struct{}), make(chan struct{})
	sw.undo = func(p swap.Record) (swap.Record, error) {
		close(entered)
		<-release
		p.State = swap.StateDone
		return p, nil
	}
	undone := make(chan error, 1)
	go func() { _, _, err := r.w.Undo(rec.ID); undone <- err }()
	<-entered
	planned := make(chan []purge.Candidate, 1)
	go func() {
		items, _ := r.w.PurgePlan()
		planned <- items
	}()
	select {
	case <-planned:
		t.Fatal("the purge planned while the undo was moving the film's names")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-undone; err != nil {
		t.Fatal(err)
	}
	for _, c := range <-planned {
		if c.Name == held && (c.State == purge.Eligible || !strings.Contains(c.Reason, "undone")) {
			t.Fatalf("after the undo: %+v", c)
		}
	}
}
