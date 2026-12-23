package swap

// Recognising a journaled file whose device or inode number changed
// (docs/decisions/2026-12-16-file-identity-across-reboots.md).
//
// A host reboot may number the disks differently, and a mergerfs pool may
// compute new inode numbers, so the identity a record journaled no longer
// matches the file it describes and the strict Identity.Same refuses every
// later step. A rebind (fsops.Rebind) recognises such a file by everything
// else it journaled: size, mtime and the sampled bytes must be equal, every
// field present, and never on a union whose members cannot be counted.
//
// Where a rebind may be asked, and nowhere else:
//
//   - the keep-both undo by a no-replace move: the visible name passes a rebind
//     and is moved to its hidden name (no unlink);
//   - the keep-both undo on a root without RENAME_NOREPLACE: both names of the
//     copy pass a rebind, are one live file (device and inode) with at least
//     two names each, and the branch guard passes; then only the visible name
//     is unlinked, as without a drift;
//   - crash recovery recognising a publish or an undo already on disk. Any
//     unlink it resumes passes the step's own gate again;
//   - the retention purge of an undone copy's last name, under a name that
//     carries the copy's job, only when the journal holds the copy's
//     provenance token and full SHA-256 and both match on one open descriptor
//     (purge_drift.go, fsops.UnlinkOwnedRebound). Older records, and every
//     other single-name unlink, keep the strict check.
//
// Replace never rebinds. The one replace that takes a renumbered file, after
// seeding, does so on the whole content of both files (renumbered.go) and only
// writes its audit notes here.
//
// The journaled identity of a record is never overwritten by a rebind. Every
// rebind is audited twice, append-only, on the journal record of the step
// itself (Record.Rebinds, in the same journal as the step): the note is saved,
// durable, before the step acts on the file, and the note with its outcome
// goes with the step's next save. A note that cannot be journaled leaves the
// file not recognised. The service log gets the same notes (Swapper.Audit). An
// audit note never authorises a later step, which rebinds again.

import (
	"errors"
	"fmt"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// RebindNote is one audit note of a rebind.
type RebindNote struct {
	JobID string `json:"job_id"`
	// Step is what the renumbered file was recognised for.
	Step string `json:"step"`
	Path string `json:"path"`
	// Journaled is the identity the record holds; Live the one read now.
	Journaled fsops.Identity `json:"journaled"`
	Live      fsops.Identity `json:"live"`
	// Outcome is empty in the note written before the step, and says what
	// happened in the note written after it.
	Outcome string `json:"outcome,omitempty"`
	// At is when the note was written.
	At time.Time `json:"at"`
}

// Steps a rebind is asked for.
const (
	stepUndoMove       = "undo of a keep-both: move the visible name to its hidden name"
	stepUndoLinkOnly   = "undo of a keep-both on a root without a no-replace rename: check both names of the copy"
	stepUndoUnlink     = "undo of a keep-both on a root without a no-replace rename: unlink the visible name"
	stepRecoverUndo    = "crash recovery: recognise an undo of a keep-both already on disk"
	stepRecoverPublish = "crash recovery: recognise a published keep-both"
)

// rebind asks whether path holds journaled renumbered, for step of the job
// whose record r is. On a pass the note is logged (Audit), appended to
// r.Rebinds and r is saved, durable, in its current state, before the caller
// acts on the file; the caller writes the outcome (auditOutcome) before its
// next save. Without an audit sink, or when the note cannot be logged,
// nothing is recognised and r is left as it was.
//
// A journal that cannot take the note is no answer about the file: err is
// then set (wrapping the journal's error), nothing is recognised, r is left
// as it was, and the caller returns err without saving anything or touching a
// file, as for any failed journal write.
func (s *Swapper) rebind(r *Record, step, path string, journaled fsops.Identity) (RebindNote, bool, string, error) {
	if s.Audit == nil {
		return RebindNote{}, false, "no audit journal is set, so a renumbered file is not recognised", nil
	}
	if r.Member != nil {
		return RebindNote{}, false, onlyStrictOnMember, nil
	}
	f := fsops.Rebind
	if s.rebindName != nil {
		f = s.rebindName
	}
	live, ok, why := f(journaled, path)
	if !ok {
		return RebindNote{}, false, why, nil
	}
	n := RebindNote{JobID: r.JobID, Step: step, Path: path, Journaled: journaled, Live: live, At: s.now()}
	if err := s.Audit(n); err != nil {
		return RebindNote{}, false, "the rebind could not be audited (" + err.Error() + ")", nil
	}
	if err := s.journalNotes(r, n); err != nil {
		n.Outcome, n.At = "not recognised: the note could not be journaled ("+err.Error()+")", s.now()
		_ = s.Audit(n)
		return RebindNote{}, false, "", fmt.Errorf("swap: job %s: journaling a rebind note: %w", r.JobID, err)
	}
	return n, true, "", nil
}

// journalNotes appends notes to r.Rebinds and saves r, durable on return, with
// its state, note and time unchanged: a note is no step. On a failed save
// r.Rebinds is left as it was.
func (s *Swapper) journalNotes(r *Record, notes ...RebindNote) error {
	if s.Journal == nil {
		return errors.New("no journal is set")
	}
	prev := r.Rebinds
	r.Rebinds = append(prev[:len(prev):len(prev)], notes...)
	if err := s.Journal.Save(*r); err != nil {
		r.Rebinds = prev
		return err
	}
	return nil
}

// RecognisePublished is crash recovery's rebind for a caller that keeps its
// own account of a finished keep-both (internal/fixqueue): whether path holds
// the copy the done keep-both record published, with only its device and/or
// inode number changed. The audit note goes on that record (saved with its
// state and time unchanged) before the pass is returned, and the caller calls
// finish with the outcome once its own step is done; finish saves the record
// again with the outcome note. It never moves anything.
//
// err is set, and nothing recognised, when the journal could not take the
// note (a store failure, not an answer about the file).
func (s *Swapper) RecognisePublished(done Record, path string) (finish func(outcome string) error, ok bool, why string, err error) {
	if done.Op != OpKeepBoth || done.State != StateDone {
		return nil, false, "the journal does not hold a finished keep-both", nil
	}
	n, ok, why, err := s.rebind(&done, stepRecoverPublish, path, done.NewFile)
	if err != nil || !ok {
		return nil, false, why, err
	}
	return func(outcome string) error {
		notes := s.outcomeNotes([]RebindNote{n}, outcome)
		return s.journalNotes(&done, notes...)
	}, true, "", nil
}

// auditOutcome writes the outcome note of every rebind a step made: to the
// service log at once, and appended to r.Rebinds, which the caller's next save
// of r makes durable.
func (s *Swapper) auditOutcome(r *Record, notes []RebindNote, outcome string) {
	out := s.outcomeNotes(notes, outcome)
	if len(out) == 0 {
		return
	}
	r.Rebinds = append(r.Rebinds[:len(r.Rebinds):len(r.Rebinds)], out...)
}

// outcomeNotes are notes with their outcome, each written to the service log.
func (s *Swapper) outcomeNotes(notes []RebindNote, outcome string) []RebindNote {
	if s.Audit == nil || len(notes) == 0 {
		return nil
	}
	out := make([]RebindNote, 0, len(notes))
	for _, n := range notes {
		n.Outcome, n.At = outcome, s.now()
		_ = s.Audit(n)
		out = append(out, n)
	}
	return out
}

func (s *Swapper) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// because is why a rebind refused, for a note that already says the strict
// check failed: "" when no rebind could be asked (no audit sink).
func because(s *Swapper, why string) string {
	if s.Audit == nil || why == "" {
		return ""
	}
	return " (not recognised as renumbered: " + why + ")"
}

// renumbered is the part of a note that says a rebind recognised the file.
func renumbered(n RebindNote) string {
	return n.Path + " holds the journaled file with its " + fsops.RebindDrift(n.Journaled, n.Live) +
		" number changed (size, mtime and sampled bytes equal)"
}
