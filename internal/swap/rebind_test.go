package swap

// Platform-independent parts of the rebind (rebind.go): the audit it needs,
// and the paths that never rebind (a single-name purge, a replace). The
// keep-both undo and its recovery after a drift run on a real Linux
// filesystem (undo_rebind_linux_test.go).

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

var renumberedCopy = fsops.Identity{Device: 2049, Inode: 7, Size: 4 << 20, MTimeNanos: 1_700_000_000_000_000_001, Links: 2, SampleHash: "s"}

// drifted is renumberedCopy after a reboot that renumbered its device.
func drifted() fsops.Identity {
	d := renumberedCopy
	d.Device = 2065
	return d
}

type auditLog struct{ notes []RebindNote }

func (a *auditLog) write(n RebindNote) error { a.notes = append(a.notes, n); return nil }

// countingRebind passes every rebind with the drifted identity and counts.
func countingRebind(n *int) func(fsops.Identity, string) (fsops.Identity, bool, string) {
	return func(fsops.Identity, string) (fsops.Identity, bool, string) {
		*n++
		return drifted(), true, ""
	}
}

// brokenJournal refuses every save.
type brokenJournal struct{ saves int }

func (j *brokenJournal) Save(Record) error { j.saves++; return errors.New("disk full") }

func TestRebindNeedsAnAudit(t *testing.T) {
	calls := 0
	s := &Swapper{Journal: &purgeJournal{}, rebindName: countingRebind(&calls)}
	if _, ok, why, err := s.rebind(&Record{JobID: "u1"}, stepUndoMove, "/lib/a.mkv", renumberedCopy); ok || err != nil || !strings.Contains(why, "no audit") {
		t.Fatalf("a rebind without an audit sink passed: %q", why)
	}
	if calls != 0 {
		t.Fatal("the file was read although no rebind could be audited")
	}

	s.Audit = func(RebindNote) error { return errors.New("disk full") }
	if _, ok, why, err := s.rebind(&Record{JobID: "u1"}, stepUndoMove, "/lib/a.mkv", renumberedCopy); ok || err != nil || !strings.Contains(why, "could not be audited") {
		t.Fatalf("a rebind whose note failed passed: %q", why)
	}
}

// The note is durable in the job's own journal record before the rebind
// answers; a journal that cannot take it leaves the file not recognised.
func TestRebindJournalsTheNoteBeforeTheStep(t *testing.T) {
	calls := 0
	a := &auditLog{}
	j := &purgeJournal{}
	s := &Swapper{Journal: j, rebindName: countingRebind(&calls), Audit: a.write}
	r := Record{JobID: "u1", Op: OpUndoKeepBoth, State: StatePlanned, Note: "n"}
	n, ok, _, err := s.rebind(&r, stepUndoMove, "/lib/a.mkv", renumberedCopy)
	if !ok || err != nil || len(j.recs) != 1 {
		t.Fatalf("ok %v, %d saves", ok, len(j.recs))
	}
	saved := j.recs[0]
	if saved.State != StatePlanned || saved.Note != "n" || !saved.UpdatedAt.IsZero() {
		t.Fatalf("the note save changed the record: %+v", saved)
	}
	if len(saved.Rebinds) != 1 || saved.Rebinds[0].Outcome != "" || saved.Rebinds[0].Live != drifted() ||
		saved.Rebinds[0].Journaled != renumberedCopy || saved.Rebinds[0].At.IsZero() || len(r.Rebinds) != 1 {
		t.Fatalf("journaled notes %+v, record notes %+v", saved.Rebinds, r.Rebinds)
	}
	s.auditOutcome(&r, []RebindNote{n}, "moved")
	if len(j.recs) != 1 {
		t.Fatal("the outcome was saved on its own; it goes with the step's next save")
	}
	if err := s.save(&r, StateExchanged, ""); err != nil {
		t.Fatal(err)
	}
	if got := j.recs[1].Rebinds; len(got) != 2 || got[0].Outcome != "" || got[1].Outcome != "moved" || got[1].Path != "/lib/a.mkv" {
		t.Fatalf("notes after the step: %+v", got)
	}

	fj := &brokenJournal{}
	s.Journal = fj
	r = Record{JobID: "u2", State: StatePlanned}
	// A journal that cannot take the note is a store failure, no answer
	// about the file: an error, not a refusal.
	if _, ok, why, err := s.rebind(&r, stepUndoMove, "/lib/a.mkv", renumberedCopy); ok || err == nil || why != "" || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("a rebind whose note could not be journaled: ok %v, why %q, err %v", ok, why, err)
	}
	if fj.saves != 1 || len(r.Rebinds) != 0 {
		t.Fatalf("saves %d, notes left on the record %+v", fj.saves, r.Rebinds)
	}
	if last := a.notes[len(a.notes)-1]; !strings.Contains(last.Outcome, "not recognised") {
		t.Fatalf("the log does not say the rebind was dropped: %+v", last)
	}
}

func TestRebindAuditsBeforeAndAfter(t *testing.T) {
	calls := 0
	a := &auditLog{}
	s := &Swapper{Journal: &purgeJournal{}, rebindName: countingRebind(&calls), Audit: a.write}
	r := Record{JobID: "u1"}
	n, ok, _, _ := s.rebind(&r, stepUndoMove, "/lib/a.mkv", renumberedCopy)
	if !ok || len(a.notes) != 1 || a.notes[0].Outcome != "" {
		t.Fatalf("the note before the step: %+v", a.notes)
	}
	if n.Journaled != renumberedCopy || n.Live != drifted() || n.Path != "/lib/a.mkv" || n.JobID != "u1" || n.Step != stepUndoMove {
		t.Fatalf("note: %+v", n)
	}
	s.auditOutcome(&r, []RebindNote{n}, "moved")
	if len(a.notes) != 2 || a.notes[1].Outcome != "moved" || a.notes[1].Journaled != renumberedCopy {
		t.Fatalf("the outcome note: %+v", a.notes)
	}
	if len(r.Rebinds) != 2 || r.Rebinds[1].Outcome != "moved" {
		t.Fatalf("the record's notes: %+v", r.Rebinds)
	}
	if !strings.Contains(renumbered(n), "device number changed") {
		t.Fatalf("note text: %q", renumbered(n))
	}
}

func TestRecognisePublishedJournalsOnTheKeepBoth(t *testing.T) {
	calls := 0
	a := &auditLog{}
	j := &purgeJournal{}
	s := &Swapper{Journal: j, rebindName: countingRebind(&calls), Audit: a.write}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	done := Record{JobID: "j1", Op: OpKeepBoth, State: StateDone, NewFile: renumberedCopy, UpdatedAt: at}
	finish, ok, _, err := s.RecognisePublished(done, "/lib/a.mkv")
	if !ok || err != nil || finish == nil || len(a.notes) != 1 || len(j.recs) != 1 {
		t.Fatalf("ok %v, notes %+v, saves %d", ok, a.notes, len(j.recs))
	}
	if r := j.recs[0]; r.State != StateDone || !r.UpdatedAt.Equal(at) || len(r.Rebinds) != 1 || r.Rebinds[0].Outcome != "" ||
		r.Rebinds[0].Step != stepRecoverPublish {
		t.Fatalf("the note before the step: %+v", r)
	}
	if err := finish("recorded"); err != nil {
		t.Fatal(err)
	}
	if len(a.notes) != 2 || a.notes[1].Outcome != "recorded" || a.notes[1].Step != stepRecoverPublish {
		t.Fatalf("notes %+v", a.notes)
	}
	if r := j.recs[1]; r.State != StateDone || !r.UpdatedAt.Equal(at) || len(r.Rebinds) != 2 || r.Rebinds[1].Outcome != "recorded" {
		t.Fatalf("the outcome note: %+v", r)
	}
	s.rebindName = func(fsops.Identity, string) (fsops.Identity, bool, string) {
		return fsops.Identity{}, false, "size differs"
	}
	if _, ok, why, err := s.RecognisePublished(done, "/lib/a.mkv"); ok || err != nil || why != "size differs" {
		t.Fatalf("a refused rebind passed: %q", why)
	}
	s.rebindName = countingRebind(&calls)
	s.Journal = &brokenJournal{}
	if _, ok, _, err := s.RecognisePublished(done, "/lib/a.mkv"); ok || err == nil {
		t.Fatalf("a rebind whose note could not be journaled: ok %v, err %v", ok, err)
	}
	open := done
	open.State = StatePlanned
	if _, ok, _, _ := s.RecognisePublished(open, "/lib/a.mkv"); ok {
		t.Fatal("an unfinished keep-both was recognised as published")
	}
}

// A single-name purge after a drift of a legacy record (no provenance token,
// no full hash) is refused as before: the purge never rebinds it, whatever a
// rebind would answer.
func TestSingleNamePurgeAfterADriftIsRefused(t *testing.T) {
	dir := t.TempDir()
	hidden := filepath.Join(dir, ".Film (2020).mkv.dpd-undone-j1")
	calls, unlinks := 0, 0
	j := &purgeJournal{}
	s := &Swapper{Journal: j, Audit: (&auditLog{}).write, rebindName: countingRebind(&calls),
		identify: func(string) (fsops.Identity, error) { d := drifted(); d.Links = 1; return d, nil },
		unlinkOwned: func(string, string, fsops.Identity, fsops.DirIdentity, string, string, fsops.Identity) (fsops.Identity, error) {
			unlinks++
			return fsops.Identity{}, nil
		}}
	r, err := s.Purge("p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: renumberedCopy})
	if !errors.Is(err, ErrConflict) || r.State != StateConflict {
		t.Fatalf("want a conflict, got %v / %s", err, r.State)
	}
	if calls != 0 || unlinks != 0 {
		t.Fatalf("rebinds %d, unlinks %d; want none", calls, unlinks)
	}
}

// A replace never rebinds: a library file renumbered since the plan is not
// the verified original.
func TestReplaceStaysStrictAfterADrift(t *testing.T) {
	_, path, conv, orig, copyID := replaceDir(t)
	calls, exchanges := 0, 0
	moved := orig
	moved.Device++
	s := &Swapper{Journal: &purgeJournal{}, Audit: (&auditLog{}).write, rebindName: countingRebind(&calls),
		identify: func(p string) (fsops.Identity, error) {
			if p == path {
				return moved, nil
			}
			return copyID, nil
		},
		exchangeNames: func(string, string) error { exchanges++; return nil }}
	r, err := s.Replace("j1", path, conv, orig, copyID)
	if !errors.Is(err, ErrConflict) || !strings.HasPrefix(r.Note, OriginalNotVerified) {
		t.Fatalf("want the original-not-verified conflict, got %v / %q", err, r.Note)
	}
	if calls != 0 || exchanges != 0 {
		t.Fatalf("rebinds %d, exchanges %d; want none", calls, exchanges)
	}
}
