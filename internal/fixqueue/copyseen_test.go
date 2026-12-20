package fixqueue

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// sightingAfter is a sighting whose listing and session are both after ex.
func sightingAfter(ex time.Time) CopySighting {
	return CopySighting{DeviceID: "dev1", PlayerID: "p1", Client: "App", Player: "The App",
		ListedAt: ex.Add(time.Hour), SessionFrom: ex.Add(2 * time.Hour), At: ex.Add(3 * time.Hour)}
}

func heldCopyIDs(t *testing.T, w *Worker) []string {
	t.Helper()
	hs, err := w.HeldCopies()
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, h := range hs {
		ids = append(ids, h.Fix.ID)
	}
	return ids
}

// A replaced copy's own sighting is recorded once, and nothing else on the
// fix changes: not its canary state, not ConfirmedAt. (Kinds and decisions are
// the plans service's, which the worker does not call here.)
func TestRecordCopySeenOnceAndNothingElse(t *testing.T) {
	r, j, _ := purgeRig(t)
	rec, _ := r.replacedOnDisk(j, "c1", func(x *Record) { x.Canary, x.CanaryState, x.DeviceID = true, CanaryWaiting, "dev1" })
	hs, err := r.w.HeldCopies()
	if err != nil || len(hs) != 1 {
		t.Fatalf("held copies: %+v, %v", hs, err)
	}
	ex := j.get(rec.JobID()).ExchangedAt
	if h := hs[0]; h.Fix.ID != rec.ID || !h.ExchangedAt.Equal(ex) || h.CopySize != 20 || h.OriginalSize != 30 {
		t.Fatalf("held copy: %+v", h)
	}

	before := r.state(rec.ID)
	sg := sightingAfter(ex)
	if ok, err := r.w.RecordCopySeen(rec.ID, sg); !ok || err != nil {
		t.Fatalf("got %v, %v", ok, err)
	}
	got := r.state(rec.ID)
	if got.SeenDirect == nil || *got.SeenDirect != sg {
		t.Fatalf("recorded %+v", got.SeenDirect)
	}
	got.SeenDirect = nil
	if !reflect.DeepEqual(got, before) {
		t.Errorf("the record changed:\n%+v\nwas\n%+v", got, before)
	}

	second := sg
	second.PlayerID, second.At = "p2", sg.At.Add(time.Hour)
	if ok, err := r.w.RecordCopySeen(rec.ID, second); ok || err != nil {
		t.Errorf("a second sighting: %v, %v", ok, err)
	}
	if got := r.state(rec.ID).SeenDirect; got == nil || *got != sg {
		t.Errorf("the first sighting became %+v", got)
	}
}

// Whatever does not prove a direct play of the copy after the exchange is
// refused, and the record stays as it was.
func TestRecordCopySeenRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		edit    func(*Record)
		journal func(*swap.Record)
		sight   func(sg *CopySighting, ex time.Time)
		undo    swap.State // of an undo of the replace in the journal; "" = none
		gone    bool       // the held original is not on disk
		listed  bool       // HeldCopies lists the copy
	}{
		"session from before the exchange": {listed: true, sight: func(sg *CopySighting, ex time.Time) { sg.SessionFrom = ex.Add(-time.Second) }},
		"session at the exchange":          {listed: true, sight: func(sg *CopySighting, ex time.Time) { sg.SessionFrom = ex }},
		"session start not known":          {listed: true, sight: func(sg *CopySighting, _ time.Time) { sg.SessionFrom = time.Time{} }},
		"listing from before the exchange": {listed: true, sight: func(sg *CopySighting, ex time.Time) { sg.ListedAt = ex.Add(-time.Second) }},
		"listing time not known":           {listed: true, sight: func(sg *CopySighting, _ time.Time) { sg.ListedAt = time.Time{} }},
		"check-in time not known":          {listed: true, sight: func(sg *CopySighting, _ time.Time) { sg.At = time.Time{} }},
		"superseded unseen":                {listed: true, edit: func(x *Record) { x.SupersededUnseenAt = time.Unix(1, 0) }},
		"no exchange time":                 {journal: func(p *swap.Record) { p.ExchangedAt = time.Time{} }},
		"replace not finished":             {journal: func(p *swap.Record) { p.State = swap.StateExchanged }},
		"fix undone":                       {edit: func(x *Record) { x.State = StateUndone }},
		"undone in the journal only":       {undo: swap.StateDone},
		"undo not finished":                {undo: swap.StatePlanned},
		"not a replace":                    {edit: func(x *Record) { x.Result.Replaced = false }},
		"a person asked to delete it":      {edit: func(x *Record) { x.DeleteOriginal = &DeleteOriginal{At: time.Unix(1, 0)} }},
		"original not held any more":       {gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, j, _ := purgeRig(t)
			rec, held := r.replacedOnDisk(j, "c2", c.edit)
			pub := j.get(rec.JobID())
			ex := pub.ExchangedAt
			if c.journal != nil {
				c.journal(&pub)
				j.Save(pub)
			}
			if c.undo != "" {
				j.Save(swap.Record{JobID: rec.JobID() + "-undo-x", Op: swap.OpUndoReplace, Undoes: rec.JobID(), State: c.undo})
			}
			if c.gone {
				if err := os.Remove(held); err != nil {
					t.Fatal(err)
				}
			}
			if got := len(heldCopyIDs(t, r.w)) == 1; got != c.listed {
				t.Errorf("listed %v, want %v", got, c.listed)
			}
			sg := sightingAfter(ex)
			if c.sight != nil {
				c.sight(&sg, ex)
			}
			before := r.state(rec.ID)
			if ok, err := r.w.RecordCopySeen(rec.ID, sg); ok || err != nil {
				t.Errorf("got %v, %v", ok, err)
			}
			if got := r.state(rec.ID); !reflect.DeepEqual(got, before) {
				t.Errorf("the record changed: %+v", got)
			}
		})
	}
}

// A copy that replaced its original after seeding is judged by that later
// exchange, not by its side-by-side publish.
func TestHeldCopiesReadsTheReplaceAfterSeeding(t *testing.T) {
	r, j, _ := purgeRig(t)
	rec, _ := r.replacedOnDisk(j, "c3", nil)
	job := rec.JobID()
	published := j.get(job).ExchangedAt
	film := rec.LocalPath
	later := swap.LaterReplaceJob(job)
	held, _ := swap.Names(film, later)
	if err := os.WriteFile(held, []byte("the original"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := published.Add(10 * day)
	j.Save(swap.Record{JobID: job, Op: swap.OpKeepBoth, Path: filepath.Join(filepath.Dir(film), "c3 - direct play.mkv"),
		NewFile: fsops.Identity{Device: 1, Inode: 4, Size: 20}, State: swap.StateDone, UpdatedAt: published})
	j.Save(swap.Record{JobID: later, Op: swap.OpReplace, Path: film, Retention: held,
		Original: fsops.Identity{Device: 1, Inode: 3, Size: 31}, NewFile: fsops.Identity{Device: 1, Inode: 4, Size: 21},
		State: swap.StateDone, ExchangedAt: ex, UpdatedAt: ex})

	hs, err := r.w.HeldCopies()
	if err != nil || len(hs) != 1 || !hs[0].ExchangedAt.Equal(ex) || hs[0].CopySize != 21 || hs[0].OriginalSize != 31 {
		t.Fatalf("got %+v, %v", hs, err)
	}
	if ok, err := r.w.RecordCopySeen(rec.ID, sightingAfter(published)); ok || err != nil {
		t.Errorf("a session between the publish and the exchange: %v, %v", ok, err)
	}
	if ok, err := r.w.RecordCopySeen(rec.ID, sightingAfter(ex)); !ok || err != nil {
		t.Errorf("after the exchange: %v, %v", ok, err)
	}
}

// An unknown fix records nothing; a save that fails says so and keeps nothing;
// without a journal no copy is held.
func TestRecordCopySeenFailures(t *testing.T) {
	r, j, _ := purgeRig(t)
	rec, _ := r.replacedOnDisk(j, "c4", nil)
	sg := sightingAfter(j.get(rec.JobID()).ExchangedAt)
	if ok, err := r.w.RecordCopySeen("no-such-fix", sg); ok || err != nil {
		t.Errorf("unknown fix: %v, %v", ok, err)
	}
	r.store.mu.Lock()
	r.store.failAll = true
	r.store.mu.Unlock()
	if ok, err := r.w.RecordCopySeen(rec.ID, sg); ok || !errors.Is(err, ErrStore) {
		t.Errorf("failed save: %v, %v", ok, err)
	}
	if r.state(rec.ID).SeenDirect != nil {
		t.Error("a failed save left a sighting")
	}
	r.w.cfg.Journal = nil
	if hs, err := r.w.HeldCopies(); err != nil || len(hs) != 0 {
		t.Errorf("no journal: %+v, %v", hs, err)
	}
	if ok, err := r.w.RecordCopySeen(rec.ID, sg); ok || err == nil {
		t.Errorf("no journal: %v, %v", ok, err)
	}
}
