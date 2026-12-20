package fixqueue

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// heldReads stands in for the disk read of a held original's film: what a
// test sets is what every plan reads, until it sets something else.
type heldReads struct {
	mu   sync.Mutex
	read purge.HeldRead
}

func (h *heldReads) set(v purge.HeldRead) { h.mu.Lock(); defer h.mu.Unlock(); h.read = v }

func withHeldReads(t *testing.T, v purge.HeldRead) *heldReads {
	t.Helper()
	h := &heldReads{read: v}
	was := readHeld
	readHeld = func(swap.Record) purge.HeldRead { h.mu.Lock(); defer h.mu.Unlock(); return h.read }
	t.Cleanup(func() { readHeld = was })
	return h
}

// replacedOnDisk is a fix whose copy replaced its original: the copy under
// the film's name, the original under its held name, the fix done and the
// journal's finished replace with its exchange time. It returns the record
// and the held name.
func (r *rig) replacedOnDisk(j *memJournal, id string, edit func(*Record)) (Record, string) {
	r.t.Helper()
	dir := filepath.Join(r.root, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	film := filepath.Join(dir, id+".mkv")
	job := id + "-1"
	held, _ := swap.Names(film, job)
	for p, body := range map[string]string{film: "the copy " + id, held: "the original " + id} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
	now := r.clk.Now()
	rec := Record{ID: id, Batch: "b-" + id, SourceID: "src-" + id, ServerPath: film, LocalPath: film,
		Remedy: RemedyP7MELToP81, State: StateDone, Attempts: 1, QueuedAt: now,
		Result: &fix.Result{Sibling: film, Replaced: true, HeldOriginal: held}}
	if edit != nil {
		edit(&rec)
	}
	if err := r.store.SaveFix(rec); err != nil {
		r.t.Fatal(err)
	}
	j.Save(swap.Record{JobID: job, Op: swap.OpReplace, Path: film, Retention: held,
		Original: fsops.Identity{Device: 1, Inode: 3, Size: 30}, NewFile: fsops.Identity{Device: 1, Inode: 4, Size: 20},
		State: swap.StateDone, ExchangedAt: now.Add(-400 * day), UpdatedAt: now})
	return rec, held
}

func heldItem(t *testing.T, w *Worker, held string) purge.Candidate {
	t.Helper()
	items, err := w.PurgePlan()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range items {
		if c.Name == held {
			return c
		}
	}
	t.Fatalf("%s not listed in %+v", held, items)
	return purge.Candidate{}
}

// The first plan that finds the film's name holding another file while the
// copy was never seen playing records it on the fix, once; the original is
// then kept for good, also after the exact copy is back.
func TestPurgePlanRecordsACopySupersededUnseen(t *testing.T) {
	r, j, _ := purgeRig(t)
	reads := withHeldReads(t, purge.HeldRead{Visible: purge.VisibleNotCopy, Why: "the film's library name holds another file", Links: 1})
	rec, held := r.replacedOnDisk(j, "s1", nil)
	marked := r.clk.Now()

	c := heldItem(t, r.w, held)
	if c.State != purge.Kept || !strings.HasPrefix(c.Reason, purge.SupersededUnseen) || c.MarkSupersededUnseen {
		t.Fatalf("got %+v", c)
	}
	if got := r.state(rec.ID).SupersededUnseenAt; !got.Equal(marked) {
		t.Fatalf("superseded at %v, want %v", got, marked)
	}

	r.clk.Advance(day)
	reads.set(purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	r.w.cfg.KindsConfirmed = func(Record) (bool, string) { return true, "" }
	if c := heldItem(t, r.w, held); c.State != purge.Kept || c.Reason != purge.SupersededUnseen {
		t.Errorf("after the copy came back: %+v", c)
	}
	if got := r.state(rec.ID).SupersededUnseenAt; !got.Equal(marked) {
		t.Errorf("the mark moved to %v", got)
	}
	if !present(t, held) {
		t.Error("the held original is gone")
	}
}

// A copy the server recorded playing directly is not marked: a person
// decides.
func TestPurgePlanDoesNotMarkACopySeenPlaying(t *testing.T) {
	r, j, _ := purgeRig(t)
	withHeldReads(t, purge.HeldRead{Visible: purge.VisibleNotCopy, Why: "the film's library name is gone", Links: 1})
	rec, held := r.replacedOnDisk(j, "s2", nil)
	r.w.cfg.CopySeenDirect = func(recs []Record) (map[string]bool, error) { return map[string]bool{rec.ID: true}, nil }
	if c := heldItem(t, r.w, held); c.State != purge.NeedsPerson || !strings.Contains(c.Reason, "is gone") {
		t.Errorf("got %+v", c)
	}
	if got := r.state(rec.ID).SupersededUnseenAt; !got.IsZero() {
		t.Errorf("marked at %v", got)
	}
}

// Config.KindsConfirmed is asked about the replaced fix, and its answer is
// the reason the original stays; without it nothing is confirmed. A failed
// test holds it for a person.
func TestPurgePlanReadsTheKindsOfAReplacedFix(t *testing.T) {
	r, j, _ := purgeRig(t)
	withHeldReads(t, purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
	rec, held := r.replacedOnDisk(j, "k1", nil)

	if c := heldItem(t, r.w, held); c.State != purge.Kept || !strings.HasPrefix(c.Reason, purge.KindsNotRead) {
		t.Errorf("no kinds source: %+v", c)
	}
	var mu sync.Mutex
	var asked []string
	r.w.cfg.KindsConfirmed = func(got Record) (bool, string) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, got.ID)
		return false, "the fix's kind is not tested on the device"
	}
	if c := heldItem(t, r.w, held); c.State != purge.Kept || !strings.HasPrefix(c.Reason, "the fix's kind is not tested") {
		t.Errorf("not confirmed: %+v", c)
	}
	mu.Lock()
	if len(asked) == 0 || asked[0] != rec.ID {
		t.Errorf("asked about %v", asked)
	}
	mu.Unlock()
	r.w.cfg.KindsConfirmed = func(Record) (bool, string) { return true, "" }
	if c := heldItem(t, r.w, held); c.State != purge.Kept || !strings.HasPrefix(c.Reason, purge.NotSeenSinceReplace) {
		t.Errorf("confirmed, its own copy never seen: %+v", c)
	}
	r.w.cfg.CopySeenDirect = func([]Record) (map[string]bool, error) { return map[string]bool{rec.ID: true}, nil }
	if c := heldItem(t, r.w, held); c.State != purge.Kept || c.Reason != purge.HeldPurgeOff {
		t.Errorf("every rule passes, the switch keeps it: %+v", c)
	}

	failed := r.state(rec.ID)
	failed.Canary, failed.CanaryState = true, CanaryFailed
	r.store.SaveFix(failed)
	if c := heldItem(t, r.w, held); c.State != purge.NeedsPerson || !strings.HasPrefix(c.Reason, purge.ReportedWrong) {
		t.Errorf("a failed test: %+v", c)
	}
}

// "Played right" alone is not a sighting: a test passed on a person's answer
// (a direct-queue or whole-plan test) with no recorded direct play of the
// copy is still marked when the film was replaced, and so is one whose
// sighting cannot be read.
func TestPurgePlanMarksACopyConfirmedWithoutASighting(t *testing.T) {
	for name, seen := range map[string]func([]Record) (map[string]bool, error){
		"no source":   nil,
		"not seen":    func([]Record) (map[string]bool, error) { return map[string]bool{}, nil },
		"read failed": func([]Record) (map[string]bool, error) { return nil, errors.New("database is locked") },
	} {
		t.Run(name, func(t *testing.T) {
			r, j, _ := purgeRig(t)
			withHeldReads(t, purge.HeldRead{Visible: purge.VisibleNotCopy, Why: "the film's library name holds another file", Links: 1})
			rec, held := r.replacedOnDisk(j, "s3", func(rec *Record) {
				rec.Canary, rec.CanaryState, rec.CanaryBy, rec.ConfirmedAt = true, CanaryPassed, CanaryByOwner, r.clk.Now()
			})
			r.w.cfg.CopySeenDirect = seen
			if c := heldItem(t, r.w, held); c.State != purge.Kept || !strings.HasPrefix(c.Reason, purge.SupersededUnseen) {
				t.Errorf("got %+v", c)
			}
			if got := r.state(rec.ID).SupersededUnseenAt; got.IsZero() {
				t.Error("not marked")
			}
		})
	}
}

// A sighting on the fix record counts though the answer about sightings is
// older than the record or could not be read: the copy was seen, so it is
// never marked superseded unseen.
func TestPurgePlanReadsTheSightingOnTheRecordItself(t *testing.T) {
	for name, seen := range map[string]func([]Record) (map[string]bool, error){
		"stale answer": func([]Record) (map[string]bool, error) { return map[string]bool{}, nil },
		"read failed":  func([]Record) (map[string]bool, error) { return nil, errors.New("database is locked") },
	} {
		t.Run(name, func(t *testing.T) {
			r, j, _ := purgeRig(t)
			withHeldReads(t, purge.HeldRead{Visible: purge.VisibleNotCopy, Why: "the film's library name holds another file", Links: 1})
			rec, held := r.replacedOnDisk(j, "s4", func(rec *Record) { rec.SeenDirect = &CopySighting{At: r.clk.Now()} })
			r.w.cfg.CopySeenDirect = seen
			heldItem(t, r.w, held)
			if got := r.state(rec.ID).SupersededUnseenAt; !got.IsZero() {
				t.Errorf("marked at %v", got)
			}
		})
	}
}

// The automatic purge's look records a copy superseded unseen on every turn,
// on a library without the purge consent and with fixes switched off: it
// reads and records, and removes nothing. The mark then holds the original
// although the exact copy comes back before anyone opens the list.
func TestTheAutomaticLookRecordsASupersededCopyWithoutConsent(t *testing.T) {
	for name, off := range map[string]bool{"no consent": false, "fixes off": true} {
		t.Run(name, func(t *testing.T) {
			r, j, sw := purgeRig(t)
			reads := withHeldReads(t, purge.HeldRead{Visible: purge.VisibleNotCopy, Why: "the film's library name holds another file", Links: 1})
			rec, held := r.replacedOnDisk(j, "n1", nil)
			r.w.cfg.Disabled = off
			if runs := r.turn(); len(runs) != 0 {
				t.Fatalf("a run: %+v", runs)
			}
			if got := r.state(rec.ID).SupersededUnseenAt; got.IsZero() {
				t.Fatal("the turn did not record the copy superseded unseen")
			}
			reads.set(purge.HeldRead{Visible: purge.VisibleCopy, Links: 1})
			if c := heldItem(t, r.w, held); c.State != purge.Kept || c.Reason != purge.SupersededUnseen {
				t.Errorf("after the copy came back: %+v", c)
			}
			if !present(t, held) || len(sw.purges()) != 0 {
				t.Error("the look acted on a name")
			}
		})
	}
}

// With fixes switched off, RunAutoPurge keeps looking every CheckEvery until
// its context ends, and each look records a copy superseded unseen: one
// found on the first look, and another found only on a later one.
func TestRunAutoPurgeWithFixesOffKeepsRecording(t *testing.T) {
	r, j, sw := purgeRig(t)
	var mu sync.Mutex
	state := map[string]purge.VisibleState{}
	was := readHeld
	readHeld = func(pub swap.Record) purge.HeldRead {
		mu.Lock()
		defer mu.Unlock()
		return purge.HeldRead{Visible: state[pub.JobID], Why: "the film's library name holds another file", Links: 1}
	}
	t.Cleanup(func() { readHeld = was })
	a, _ := r.replacedOnDisk(j, "fa", nil)
	b, _ := r.replacedOnDisk(j, "fb", nil)
	mu.Lock()
	state[a.JobID()], state[b.JobID()] = purge.VisibleNotCopy, purge.VisibleCopy
	mu.Unlock()
	r.w.cfg.Disabled = true

	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { r.w.RunAutoPurge(ctx); close(ended) }()
	r.until("the first look marked fa", func() bool { return !r.state(a.ID).SupersededUnseenAt.IsZero() })
	select {
	case <-ended:
		t.Fatal("RunAutoPurge returned with fixes off before its context ended")
	default:
	}
	mu.Lock()
	state[b.JobID()] = purge.VisibleNotCopy
	mu.Unlock()
	r.until("a later look marked fb", func() bool { return !r.state(b.ID).SupersededUnseenAt.IsZero() })
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("RunAutoPurge did not end with its context")
	}
	if len(sw.purges()) != 0 {
		t.Fatal("a look with fixes off acted on a name")
	}
}
