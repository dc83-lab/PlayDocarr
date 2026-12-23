package swap

// Journaled keep-both placement, and the undo of both publications.
//
// An undo never deletes data. It puts the original back under the library
// name (a replace) or takes the sibling out of view (a keep-both) by giving
// the converted file a hidden name in the same folder; removing that file
// later is the retention purge's job. The one unlink is the link-only
// exception: on a root without a no-replace rename, the visible name of the
// service's own copy goes while its hidden second name keeps the data
// (UndoKeepBoth). Like the publications, every undo step is journaled first
// and checked by identity after, and a file another program put under a name
// meanwhile is never moved away for good.

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// ErrNoReplaceUnavailable means the filesystem cannot rename without the
// risk of overwriting a name (no RENAME_NOREPLACE, as on union filesystems
// that only support link). The step was refused and nothing moved.
var ErrNoReplaceUnavailable = errors.New("swap: this filesystem cannot rename without overwrite protection; refused, nothing moved")

// ErrNotUndoable means the record handed to an undo is not a finished
// publication of the kind that undo reverses. Nothing was journaled.
var ErrNotUndoable = errors.New("swap: not a finished publication of this kind")

// UndoneName is the hidden name an undo gives the converted file of job
// jobID, in the same folder as path.
func UndoneName(path, jobID string) string {
	dir, base := filepath.Split(path)
	suffix := ".dpd-undone-" + jobID
	if max := maxNameBytes - 1 - len(suffix); len(base) > max && max > 0 {
		base = base[:max]
		for len(base) > 0 && !utf8.ValidString(base) {
			base = base[:len(base)-1]
		}
	}
	return filepath.Join(dir, "."+base+suffix)
}

// maxNameBytes is the longest file name the common Linux filesystems take.
const maxNameBytes = 255

// PublishSibling is the journaled keep-both placement: converted, verified by
// the caller and sitting beside sibling, takes the free name sibling through
// a no-replace move or, where the filesystem refuses flagged renames, link(2).
// The journal goes planned → done; the published file's identity is recorded
// so that an undo can recognise it. On the link route NewFile is the identity
// read under the sibling name after the link: where a filesystem gives the
// linked name its own inode, that identity is journaled in a second planned
// write before done, and a sibling that differs in anything but the inode
// ends in conflict with nothing moved. fullHash is the complete copy's
// SHA-256 as the caller read it after its verification (fix.Run), journaled
// as NewFile.FullHash and kept through that re-read; "" journals none.
func (s *Swapper) PublishSibling(jobID, converted, sibling, fullHash string) (Record, error) {
	return s.publishSibling(jobID, converted, sibling, fullHash, nil)
}

func (s *Swapper) publishSibling(jobID, converted, sibling, fullHash string, from *fsops.Identity) (Record, error) {
	if filepath.Dir(converted) != filepath.Dir(sibling) {
		return Record{}, fmt.Errorf("swap: sibling must be in the same directory")
	}
	newID, err := s.identifyName(converted)
	if err != nil {
		return Record{}, fmt.Errorf("swap: converted file: %w", err)
	}
	newID.FullHash = fullHash
	r := Record{JobID: jobID, Op: OpKeepBoth, Path: sibling, Converted: converted, NewFile: newID, MadeFrom: from}
	if err := s.save(&r, StatePlanned, ""); err != nil {
		return r, err
	}
	return s.advanceKeepBoth(r)
}

func (s *Swapper) advanceKeepBoth(r Record) (Record, error) {
	atSib, errSib := s.identifyName(r.Path)
	atTemp, errTemp := s.identifyName(r.Converted)
	tempIsNew := errTemp == nil && atTemp.Same(r.NewFile)

	switch {
	case errSib == nil && atSib.Same(r.NewFile):
		// Published; only the final journal write was lost.
		note := "recovered from disk"
		if tempIsNew {
			note += "; the temp name is a second name of the published file: " + r.Converted
		}
		return r, s.save(&r, StateDone, note)

	case errors.Is(errSib, fs.ErrNotExist) && tempIsNew:
		leftover, err := keepBoth(s.move, s.link, r.Converted, r.Path)
		if errors.Is(err, fsops.ErrExists) {
			note := "another file took the sibling name before the publish; converted file left at " + r.Converted
			_ = s.save(&r, StateConflict, note)
			return r, fmt.Errorf("%w: %s", ErrConflict, note)
		}
		if err != nil {
			_ = s.save(&r, StatePlanned, "publish failed, converted file left at its temp name: "+err.Error())
			return r, fmt.Errorf("swap: publishing the sibling: %w", err)
		}
		if !leftover {
			return r, s.save(&r, StateDone, s.adoptPoolIdentity(&r, r.Path, r.NewFile))
		}
		if err := s.adoptLinkedIdentity(&r); err != nil {
			return r, err
		}
		return r, s.save(&r, StateDone, "published by link; the temp name is a second name of the published file: "+r.Converted)

	case errSib == nil && (errors.Is(errTemp, fs.ErrNotExist) || errTemp == nil):
		// Published, and a reboot renumbered the copy since: recognised by
		// everything else the journal holds, while the temp name is gone (a
		// publish by move) or is a second name of that very file (by link). A
		// temp name that still holds a separate copy means nothing was
		// published. Nothing is moved or removed.
		n, ok, why, err := s.rebind(&r, stepRecoverPublish, r.Path, r.NewFile)
		if err != nil {
			return r, err
		}
		if ok && errTemp == nil && !atTemp.Same(n.Live) {
			ok, why = false, "the temp name "+r.Converted+" is not a second name of it"
			s.auditOutcome(&r, []RebindNote{n}, "not recognised: "+why+"; nothing moved")
		}
		if !ok {
			note := "the sibling name holds a different file; nothing was touched" + because(s, why)
			_ = s.save(&r, StateConflict, note)
			return r, fmt.Errorf("%w: %s", ErrConflict, note)
		}
		note := "recovered from disk; " + renumbered(n)
		if errTemp == nil {
			note += "; the temp name is a second name of the published file: " + r.Converted
		}
		s.auditOutcome(&r, []RebindNote{n}, "recognised: the publish is recorded as done with this note; nothing moved")
		return r, s.save(&r, StateDone, note)

	case errSib == nil:
		note := "the sibling name holds a different file; nothing was touched"
		_ = s.save(&r, StateConflict, note)
		return r, fmt.Errorf("%w: %s", ErrConflict, note)

	default:
		_ = s.save(&r, StateConflict, "the converted file is not where the plan left it; nothing was touched")
		return r, ErrConflict
	}
}

// adoptLinkedIdentity checks the sibling name right after a publish by link.
// Some union filesystems (mergerfs 2.33) give a linked name its own inode, so
// the identity read from the temp name before the publish would never match
// the sibling again and its undo or recovery would stop at a conflict. When
// the sibling differs from r.NewFile in inode only, the identity read under
// the sibling name is journaled (still planned) before the caller writes done.
// Anything else under the sibling name is a conflict; nothing is moved.
func (s *Swapper) adoptLinkedIdentity(r *Record) error {
	atSib, err := s.identifyName(r.Path)
	if err == nil && atSib.Same(r.NewFile) {
		return nil
	}
	if err == nil && sameButInode(atSib, r.NewFile) {
		atSib.FullHash = r.NewFile.FullHash // the same content: the copy's journaled hash stays
		r.NewFile = atSib
		return s.save(r, StatePlanned, "identity re-read under the published name: the link got its own inode")
	}
	note := "the published name no longer holds the converted file"
	if err != nil {
		note += " (" + err.Error() + ")"
	}
	note += "; nothing was moved, converted file left at " + r.Converted
	_ = s.save(r, StateConflict, note)
	return fmt.Errorf("%w: %s", ErrConflict, note)
}

// sameButInode reports whether a and b agree on everything Same compares
// except the inode.
func sameButInode(a, b fsops.Identity) bool {
	return a.Device == b.Device && a.Size == b.Size &&
		a.MTimeNanos == b.MTimeNanos && a.SampleHash == b.SampleHash
}

// UndoReplace reverses a finished replace while the held original still has
// its retention name: the two files are exchanged back with RENAME_EXCHANGE,
// then the converted file goes to its hidden UndoneName with a no-replace
// move. undoID is the undo's own job id; the replace's record stays as it is.
//
// Journal: planned → exchanged → done, or conflict. If another program puts a
// file under the library name while the undo runs, the exchange is reversed
// and the job ends in conflict with that file still under the name.
//
// On a pool's member disk the undo runs on the disk the journal names, and only
// while the pool serves the copy and the held original from that disk alone. One
// moved to another disk is a conflict with nothing touched, and the note says
// where each is; a pool that gives no answer leaves the job open to try again.
func (s *Swapper) UndoReplace(undoID string, done Record) (Record, error) {
	if (done.Op != "" && done.Op != OpReplace) || done.State != StateDone {
		return Record{}, fmt.Errorf("%w: job %s is %s/%s, want a finished replace", ErrNotUndoable, done.JobID, opOf(done), done.State)
	}
	if undoID == done.JobID {
		return Record{}, fmt.Errorf("swap: the undo needs its own job id")
	}
	r := Record{
		JobID: undoID, Op: OpUndoReplace, Undoes: done.JobID,
		Path: done.Path, Retention: done.Retention, Quarantine: UndoneName(done.Path, done.JobID),
		Original: done.Original, NewFile: done.NewFile, Member: done.Member.place(),
	}
	on, unpin, err := s.onMember(r.Member, r.Path)
	if err != nil {
		return s.notOnMember(r, err, false)
	}
	defer unpin()
	s = on
	if why, moved := s.poolPlaces(r, r.Path, r.Retention); moved {
		r.Untouched = true
		return s.untouched(r, why+"; nothing was touched")
	}
	if err := s.save(&r, StatePlanned, ""); err != nil {
		return r, err
	}
	return s.advanceUndoReplace(r)
}

// undoOnMember asks the pool, right before an undo renames anything on a member
// disk, whether both its files are still on that disk alone. When they are, and
// off a member disk, stop is false. Otherwise the undo returns the record and the
// error: a file that moved ends the job in conflict, no answer leaves it open in
// its state. movedNothing: no run of the job renamed a file yet.
func (s *Swapper) undoOnMember(r Record, movedNothing bool) (_ Record, stop bool, _ error) {
	why, moved := s.poolPlaces(r, r.Path, r.Retention)
	if why == "" {
		return r, false, nil
	}
	if moved {
		r.Untouched = movedNothing
		r, err := s.untouched(r, why+"; nothing was touched")
		return r, true, err
	}
	err := fmt.Errorf("swap: undo: %s; nothing was touched", why)
	if serr := s.save(&r, r.State, why+"; nothing was touched, the next try asks again"); serr != nil {
		err = errors.Join(err, serr)
	}
	return r, true, err
}

// undoNotWhere ends an undo of a replace whose files are not where the replace
// left them; on a member disk the note says where the pool has them.
func (s *Swapper) undoNotWhere(r Record) (Record, error) {
	note := "the files are not where the replace left them; nothing was touched"
	if why, moved := s.poolPlaces(r, r.Path, r.Retention); moved {
		note += "; " + why
	}
	_ = s.save(&r, StateConflict, note)
	return r, fmt.Errorf("%w: %s", ErrConflict, note)
}

func (s *Swapper) advanceUndoReplace(r Record) (Record, error) {
	atPath, errPath := s.identifyName(r.Path)
	atHeld, errHeld := s.identifyName(r.Retention)
	atHid, errHid := s.identifyName(r.Quarantine)
	pathIs := func(id fsops.Identity) bool { return errPath == nil && atPath.Same(id) }
	heldIs := func(id fsops.Identity) bool { return errHeld == nil && atHeld.Same(id) }
	hidIsNew := errHid == nil && atHid.Same(r.NewFile)

	switch {
	case pathIs(r.Original) && hidIsNew:
		// Finished; only the final journal write was lost.
		note := "recovered from disk"
		if heldIs(r.NewFile) {
			note += "; the held name is a second name of the converted file: " + r.Retention
		}
		return r, s.save(&r, StateDone, note)

	case pathIs(r.NewFile) && heldIs(r.Original):
		// Nothing moved yet.
		if s.Hooks.BeforeExchange != nil {
			s.Hooks.BeforeExchange()
		}
		if s.pin != nil {
			if stopped, stop, err := s.undoOnMember(r, true); stop {
				return stopped, err
			}
			// The identities are read last: nothing but the exchange comes after.
			at, errAt := s.identifyName(r.Path)
			held, errAtHeld := s.identifyName(r.Retention)
			if errAt != nil || errAtHeld != nil || !at.Same(r.NewFile) || !held.Same(r.Original) {
				r.Untouched = true
				return s.undoNotWhere(r)
			}
		}
		if err := s.exchange(r.Retention, r.Path); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				// A name went away after the last look: nothing moved.
				r.Untouched = true
				return s.undoNotWhere(r)
			}
			_ = s.save(&r, StatePlanned, "exchange failed, nothing moved: "+err.Error())
			return r, fmt.Errorf("swap: undo exchange: %w", err)
		}
		if s.Hooks.AfterExchange != nil {
			s.Hooks.AfterExchange()
		}
		// Only the planned pair may have changed places. Anything else means
		// another program put a file under one of the names before the
		// exchange; give it its name back.
		back, errB := s.identifyName(r.Path)
		displaced, errD := s.identifyName(r.Retention)
		if errB != nil || errD != nil || !back.Same(r.Original) || !displaced.Same(r.NewFile) {
			return s.reverseUndo(r, "another file took a name before the undo exchange; exchange reversed, every file left where it was")
		}
		if err := s.save(&r, StateExchanged, ""); err != nil {
			return r, err
		}
		return s.hideUndoneReplace(r)

	case pathIs(r.Original) && heldIs(r.NewFile):
		// Exchanged back, converted file not yet hidden.
		if r.State != StateExchanged {
			if err := s.save(&r, StateExchanged, "recovered from disk"); err != nil {
				return r, err
			}
		}
		if stopped, stop, err := s.undoOnMember(r, false); stop {
			return stopped, err
		}
		return s.hideUndoneReplace(r)

	case r.State == StatePlanned && pathIs(r.Original) && errHeld == nil && !atHeld.Same(r.NewFile):
		// Interrupted between the undo exchange and its check, and the file
		// displaced to the held name is not the converted one: another program
		// put it under the library name before the exchange. The journal never
		// said "exchanged", so the exchange is ours to reverse.
		if stopped, stop, err := s.undoOnMember(r, false); stop {
			return stopped, err
		}
		return s.reverseUndo(r, "recovered from disk: another file took the library name before the undo exchange; exchange reversed, every file left where it was")

	default:
		return s.undoNotWhere(r)
	}
}

// reverseUndo exchanges the library name and the held name back after an
// undo exchange displaced a file it did not plan to move.
func (s *Swapper) reverseUndo(r Record, why string) (Record, error) {
	if e := s.exchange(r.Retention, r.Path); e != nil {
		note := "a name changed during the undo and the exchange could not be reversed: " + e.Error()
		_ = s.save(&r, StateConflict, note)
		return r, fmt.Errorf("%w: %s; both files are still on disk at %s and %s", ErrConflict, note, r.Path, r.Retention)
	}
	_ = s.save(&r, StateConflict, why)
	return r, fmt.Errorf("%w: %s", ErrConflict, why)
}

func (s *Swapper) hideUndoneReplace(r Record) (Record, error) {
	err := s.hide(r.Retention, r.Quarantine, r.NewFile)
	if errors.Is(err, fsops.ErrUnsupported) {
		// As in park: a filesystem that exchanges but refuses flagged
		// renames still links. The held name stays as a second name of the
		// converted file; nothing is unlinked.
		if err = s.link(r.Retention, r.Quarantine); err == nil {
			return r, s.save(&r, StateDone, "hidden by link; the held name is a second name of the converted file: "+r.Retention)
		}
	}
	if errors.Is(err, ErrConflict) {
		_ = s.save(&r, StateConflict, err.Error())
		return r, err
	}
	if err != nil {
		_ = s.save(&r, StateExchanged, "the original is back under the library name; the converted file is still under the held name: "+err.Error())
		return r, fmt.Errorf("swap: hiding the converted file: %w", err)
	}
	return r, s.save(&r, StateDone, "")
}

// UndoKeepBoth takes a published sibling out of view by moving it to its
// hidden UndoneName with a no-replace move. source is the library file the
// copy was made from; it is journaled and only the link-only route reads it.
//
// Where the filesystem has no RENAME_NOREPLACE, the link-only exception
// (docs/decisions/2026-11-22-undo-copy-on-link-only-roots.md) applies: if the
// publish left the copy with a second, hidden name (its temp name, on the link
// route) and every check of linkOnlyCheck holds, the visible name is unlinked
// and the data stays under the hidden name until the retention purge. The
// outcomes when it does not:
//
//   - a check of linkOnlyCheck failing or unknown, or fsops.UnlinkSecondName
//     finding the two names no longer one file with exactly two names: state
//     refused, ErrNoReplaceUnavailable, nothing changed; while the visible
//     name still holds the copy the note says how a person may remove it by
//     hand (handAdvice: never through a pool), or else says it does not;
//   - the mergerfs branch guard refusing the unlink (fsops.ErrBranches: a
//     name on more than one member disk, or the pool's answer unreadable):
//     state conflict, ErrConflict, nothing changed; the note gives no advice
//     to remove the name by hand, since removing it through the pool would
//     remove that name on every member disk.
//
// Journal: planned → done, conflict, or refused; on the link-only route
// planned → unlinking → done, refused or conflict.
func (s *Swapper) UndoKeepBoth(undoID string, done Record, source string) (Record, error) {
	if done.Op != OpKeepBoth || done.State != StateDone {
		return Record{}, fmt.Errorf("%w: job %s is %s/%s, want a finished keep-both", ErrNotUndoable, done.JobID, opOf(done), done.State)
	}
	if undoID == done.JobID {
		return Record{}, fmt.Errorf("swap: the undo needs its own job id")
	}
	r := Record{
		JobID: undoID, Op: OpUndoKeepBoth, Undoes: done.JobID,
		Path: done.Path, Quarantine: UndoneName(done.Path, done.JobID), NewFile: done.NewFile,
		Converted: done.Converted, Source: source, Via: done.Via,
	}
	s, leave := s.enterVia(r)
	defer leave()
	if err := s.save(&r, StatePlanned, ""); err != nil {
		return r, err
	}
	return s.advanceUndoKeepBoth(r)
}

func (s *Swapper) advanceUndoKeepBoth(r Record) (Record, error) {
	if r.State == StateUnlinking {
		return s.unlinkVisible(r)
	}
	atSib, errSib := s.identifyName(r.Path)
	atHid, errHid := s.identifyName(r.Quarantine)

	switch {
	case errors.Is(errSib, fs.ErrNotExist) && errHid == nil && atHid.Same(r.NewFile):
		// Hidden; only the final journal write was lost.
		return r, s.save(&r, StateDone, "recovered from disk")

	case s.via != nil && errors.Is(errSib, fs.ErrNotExist) && errHid == nil && numberedByPath(atHid, r.NewFile):
		// The same, on a pool that gave the hidden name a number of its own.
		return r, s.save(&r, StateDone, "recovered from disk; "+s.adoptPoolIdentity(&r, r.Quarantine, r.NewFile))

	case errSib == nil && atSib.Same(r.NewFile):
		return s.hideSibling(r, r.NewFile, nil)

	case errors.Is(errSib, fs.ErrNotExist) && errHid == nil && !atHid.SameContent(r.NewFile):
		// The crash window between hide's move and its identity check: another
		// file took the sibling name just before the move, and the move carried
		// it to the hidden name. Put it back, as hide would have in-process.
		// Only a different size or sample hash proves another file: a remount
		// can change the device number of the journaled copy itself, and that
		// copy must never return to the visible name.
		if err := s.move(r.Quarantine, r.Path); err != nil {
			note := fmt.Sprintf("another file took %s before the move and was carried to %s; moving it back failed, so it was left under the hidden name: %v",
				r.Path, r.Quarantine, err)
			_ = s.save(&r, StateConflict, note)
			return r, fmt.Errorf("%w: %s", ErrConflict, note)
		}
		note := fmt.Sprintf("recovered from disk: another file took %s before the move; it was moved back from %s to %s",
			r.Path, r.Quarantine, r.Path)
		_ = s.save(&r, StateConflict, note)
		return r, fmt.Errorf("%w: %s", ErrConflict, note)

	case errors.Is(errSib, fs.ErrNotExist) && errHid == nil:
		// Hidden before a reboot renumbered the copy; only the final journal
		// write was lost. Recognised, nothing is moved.
		n, ok, why, err := s.rebind(&r, stepRecoverUndo, r.Quarantine, r.NewFile)
		if err != nil {
			return r, err
		}
		if !ok {
			return s.undoNotPublished(r, why)
		}
		s.auditOutcome(&r, []RebindNote{n}, "recognised: the undo is recorded as done with this note; nothing moved")
		return r, s.save(&r, StateDone, "recovered from disk; "+renumbered(n))

	case errSib == nil:
		// The visible name may hold the copy renumbered by a reboot. The move
		// to the hidden name is a no-replace rename, no unlink; on a root
		// without one the link-only route checks both names again itself.
		n, ok, why, err := s.rebind(&r, stepUndoMove, r.Path, r.NewFile)
		if err != nil {
			return r, err
		}
		if !ok {
			return s.undoNotPublished(r, why)
		}
		return s.hideSibling(r, n.Live, []RebindNote{n})

	default:
		return s.undoNotPublished(r, "")
	}
}

// undoNotPublished ends an undo of a keep-both whose sibling name does not
// hold the published copy, with nothing touched.
func (s *Swapper) undoNotPublished(r Record, why string) (Record, error) {
	note := "the sibling name does not hold the published file; nothing was touched" + because(s, why)
	r.Untouched = true
	_ = s.save(&r, StateConflict, note)
	return r, fmt.Errorf("%w: %s", ErrConflict, note)
}

// hideSibling moves the visible name of the copy, read as want, to its hidden
// name, or takes the link-only route where the filesystem has no no-replace
// rename. notes are the rebinds that recognised the copy; their outcome is
// audited here (the link-only route rebinds both names again itself).
func (s *Swapper) hideSibling(r Record, want fsops.Identity, notes []RebindNote) (Record, error) {
	err := s.hide(r.Path, r.Quarantine, want)
	switch {
	case err == nil:
		note := ""
		if len(notes) > 0 {
			note = renumbered(notes[0])
		}
		if n := s.adoptPoolIdentity(&r, r.Quarantine, want); n != "" {
			note = strings.TrimPrefix(note+"; "+n, "; ")
		}
		s.auditOutcome(&r, notes, "moved to "+r.Quarantine)
		return r, s.save(&r, StateDone, note)
	case errors.Is(err, fsops.ErrUnsupported):
		s.auditOutcome(&r, notes, "no move: the filesystem has no no-replace rename; the link-only route decides")
		return s.undoLinkOnly(r)
	case errors.Is(err, fsops.ErrExists):
		s.auditOutcome(&r, notes, "no move: the hidden name is taken")
		note := "the hidden name is taken; the sibling was left in place"
		r.Untouched = true
		_ = s.save(&r, StateConflict, note)
		return r, fmt.Errorf("%w: %s", ErrConflict, note)
	case errors.Is(err, ErrConflict):
		s.auditOutcome(&r, notes, "conflict: "+err.Error())
		_ = s.save(&r, StateConflict, err.Error())
		return r, err
	default:
		s.auditOutcome(&r, notes, "the move failed: "+err.Error())
		_ = s.save(&r, StatePlanned, "move failed, the sibling was left in place: "+err.Error())
		return r, fmt.Errorf("swap: hiding the sibling: %w", err)
	}
}

// undoLinkOnly is the undo of a keep-both on a root without a no-replace
// rename. It runs every check of the link-only exception, journals the
// unlinking state, and unlinks the visible name (unlinkVisible). A failing
// check refuses and changes nothing.
func (s *Swapper) undoLinkOnly(r Record) (Record, error) {
	reason, notes, err := s.linkOnlyCheck(&r, stepUndoLinkOnly)
	if err != nil {
		return r, err
	}
	if reason != "" {
		return s.refuseLinkOnly(r, reason)
	}
	note := "every check of the link-only undo passed; unlinking " + r.Path + ", the copy stays under " + r.Converted
	if len(notes) > 0 {
		note += "; " + renumbered(notes[0])
	}
	s.auditOutcome(&r, notes, "every check passed: the unlinking state is journaled; the unlink checks both names again")
	if err := s.save(&r, StateUnlinking, note); err != nil {
		return r, err
	}
	return s.unlinkVisible(r)
}

// unlinkVisible is the step after the unlinking state was journaled, in
// process and on resume. A visible name already gone while the hidden name
// still holds the journaled copy means the unlink happened before a crash: the
// job ends done without a second unlink. Otherwise every check runs again,
// immediately before the unlink, and fsops.UnlinkSecondName checks once more
// that the two names are one file with exactly two names. After the unlink
// the hidden name is the copy's only name, so no later run can unlink twice.
func (s *Swapper) unlinkVisible(r Record) (Record, error) {
	if s.Hooks.BeforeUnlink != nil {
		s.Hooks.BeforeUnlink()
	}
	if err := s.lstat(r.Path); errors.Is(err, fs.ErrNotExist) {
		atHid, err := s.identifyName(r.Converted)
		if err == nil && atHid.Same(r.NewFile) {
			return r, s.save(&r, StateDone, "recovered from disk; "+linkOnlyDoneNote(r))
		}
		// The unlink happened, and a reboot renumbered the copy since. Only
		// recognised; nothing is removed.
		why := ""
		if err == nil {
			n, ok, w, jerr := s.rebind(&r, stepRecoverUndo, r.Converted, r.NewFile)
			if jerr != nil {
				return r, jerr
			}
			if ok {
				s.auditOutcome(&r, []RebindNote{n}, "recognised: the undo is recorded as done with this note; nothing removed")
				return r, s.save(&r, StateDone, "recovered from disk; "+renumbered(n)+"; "+linkOnlyDoneNote(r))
			}
			why = w
		}
		note := "the visible name " + r.Path + " is gone and the hidden name " + r.Converted +
			" does not hold the copy the journal recorded" + because(s, why) + "; nothing was changed"
		_ = s.save(&r, StateConflict, note)
		return r, fmt.Errorf("%w: %s", ErrConflict, note)
	}
	reason, notes, err := s.linkOnlyCheck(&r, stepUndoUnlink)
	if err != nil {
		return r, err
	}
	if reason != "" {
		return s.refuseLinkOnly(r, reason)
	}
	unlink := fsops.UnlinkSecondName
	if s.unlinkSecond != nil {
		unlink = s.unlinkSecond
	}
	if err := unlink(r.Path, r.Converted); errors.Is(err, fsops.ErrBranches) {
		// A pool whose member disks hold more than this one file under the
		// name: removing it by hand through the pool would take the others
		// too, so a person decides.
		s.auditOutcome(&r, notes, "not unlinked: "+err.Error())
		note := "the copy was not taken out of view: " + err.Error()
		r.Untouched = true
		_ = s.save(&r, StateConflict, note)
		return r, fmt.Errorf("%w: %s", ErrConflict, note)
	} else if err != nil {
		s.auditOutcome(&r, notes, "not unlinked: "+err.Error())
		return s.refuseLinkOnly(r, err.Error())
	}
	s.auditOutcome(&r, notes, "unlinked "+r.Path+"; the copy stays under "+r.Converted)
	note := linkOnlyDoneNote(r)
	if len(notes) > 0 {
		note = renumbered(notes[0]) + "; " + note
	}
	return r, s.save(&r, StateDone, note)
}

// handAdviceFor reads what holds path and words handAdvice.
func (s *Swapper) handAdviceFor(path string) string {
	mk, mp := fsops.MountKind, fsops.MemberPaths
	if s.mountKind != nil {
		mk = s.mountKind
	}
	if s.memberPaths != nil {
		mp = s.memberPaths
	}
	kind, fstype, kindErr := mk(filepath.Dir(path))
	var members []string
	var membersErr error
	if kindErr == nil && kind == fsops.UnionMergerfs {
		members, membersErr = mp(path)
	}
	return handAdvice(path, kind, fstype, kindErr, members, membersErr)
}

// handAdvice is how a person may remove the copy's visible name path by hand.
// On an ordinary filesystem: remove it. On a pool, removing a name through the
// pool removes that name on every member disk (mergerfs's default unlink), so
// the advice never says to remove it there: on a mergerfs pool that names one
// member path, remove it on that member disk; otherwise, or where the members
// cannot be counted or the filesystem type is unknown, resolve it only after
// checking the member disks.
func handAdvice(path string, kind fsops.UnionKind, fstype string, kindErr error, members []string, membersErr error) string {
	const pool = "removing a name through the pool removes that name on every member disk"
	switch {
	case kindErr != nil:
		return "do not remove " + path + " before checking what holds it: the filesystem type of its folder is unknown (" + kindErr.Error() +
			"), and on a pool removing a name through the pool may remove that name on every member disk; resolve it by hand only after checking the member disks"
	case kind == fsops.UnionMergerfs && membersErr == nil && len(members) == 1:
		return "do not remove " + path + " through the pool: it is on a mergerfs pool, where " + pool +
			"; a person may remove it by hand on the member disk that holds it, " + members[0]
	case kind == fsops.UnionMergerfs:
		which := "which member disks hold it could not be read"
		if membersErr != nil {
			which += " (" + membersErr.Error() + ")"
		} else if len(members) > 1 {
			which = fmt.Sprintf("mergerfs reports it on %d member disks (%s)", len(members), strings.Join(members, ", "))
		}
		return "do not remove " + path + " through the pool: it is on a mergerfs pool, where " + pool + ", and " + which +
			"; resolve it by hand only after checking each member disk"
	case kind == fsops.UnionUncountable:
		return "do not remove " + path + " through the pool: it is on " + fstype + ", a union whose member disks cannot be counted, where removing a name through the pool may remove that name on every member disk" +
			"; resolve it by hand only after checking the member disks"
	}
	return "a person may remove " + path + " by hand"
}

func linkOnlyDoneNote(r Record) string {
	return "this filesystem has no no-replace rename, so the copy's visible name " + r.Path +
		" was unlinked; its data stays under the hidden name " + r.Converted + " until a retention purge a person starts removes it"
}

// refuseLinkOnly ends a link-only undo in refused with nothing changed, and,
// when the visible name still holds the copy, says how a person may remove it
// by hand (handAdvice): through the folder on an ordinary filesystem, never
// through a pool.
func (s *Swapper) refuseLinkOnly(r Record, reason string) (Record, error) {
	note := "this filesystem has no no-replace rename and the copy could not be taken out of view safely: " + reason + "; nothing was changed"
	if at, err := s.identifyName(r.Path); err == nil && at.Same(r.NewFile) {
		note += "; " + s.handAdviceFor(r.Path)
	} else {
		note += "; " + r.Path + " does not hold the copy and was left as it is"
	}
	_ = s.save(&r, StateRefused, note)
	return r, fmt.Errorf("%w: %s", ErrNoReplaceUnavailable, note)
}

// linkOnlyCheck checks the four conditions of the link-only exception for an
// undo of a keep-both and returns why one fails, or "" when all hold:
//  1. the record undoes this service's finished keep-both, whose publish left
//     a second, hidden name of the copy in the same folder (r.Converted);
//  2. the visible and the hidden name are one file (device, inode) and both
//     match the journaled identity (size, mtime, sampled bytes), read now;
//  3. the hidden name exists, so the data survives the unlink;
//  4. neither name is the original or a held original, and the file has no
//     name but these two, so no name the journal does not own goes with it.
//
// Anything it cannot read counts as failing.
//
// When a reboot renumbered the copy (condition 2 fails on device or inode
// only), both names must pass a rebind against the journaled copy, be one
// live file (device and inode read now) and each report at least two names;
// content alone never passes. The rebinds' audit notes are returned for the
// caller to write the outcome; the branch guard runs in the unlink itself
// (fsops.UnlinkSecondName). err is a journal that could not take a rebind's
// note: no answer about the files; the caller returns it and changes nothing.
func (s *Swapper) linkOnlyCheck(r *Record, step string) (string, []RebindNote, error) {
	vis, hid := filepath.Clean(r.Path), filepath.Clean(r.Converted)
	switch {
	case r.Op != OpUndoKeepBoth || r.Undoes == "" || r.Undoes == r.JobID:
		return "the record is not an undo of a finished keep-both", nil, nil
	case r.Converted == "":
		return "the publish left no second name of the copy", nil, nil
	case hid == vis || filepath.Dir(hid) != filepath.Dir(vis) || !strings.HasPrefix(filepath.Base(hid), "."):
		return "the copy's second name " + r.Converted + " is not the service's hidden name beside " + r.Path, nil, nil
	case r.Source == "":
		return "the copy's original is not known", nil, nil
	case filepath.Clean(r.Source) == vis || filepath.Clean(r.Source) == hid:
		return "a name of the copy is the original's name", nil, nil
	case heldOriginalName(vis) || heldOriginalName(hid):
		return "a name of the copy is a held original's name", nil, nil
	}
	atVis, err := s.identifyName(vis)
	if err != nil {
		return "the visible name " + vis + " cannot be read: " + err.Error(), nil, nil
	}
	if !atVis.Same(r.NewFile) && s.Audit == nil {
		return "the visible name " + vis + " no longer holds the copy the journal recorded", nil, nil
	}
	atHid, err := s.identifyName(hid)
	if err != nil {
		return "the hidden name " + hid + " cannot be read, so the data would not survive: " + err.Error(), nil, nil
	}
	if !atHid.Same(r.NewFile) && s.Audit == nil {
		return "the hidden name " + hid + " no longer holds the copy the journal recorded", nil, nil
	}
	if atVis.Same(r.NewFile) && atHid.Same(r.NewFile) {
		if atVis.Links != 2 {
			return fmt.Sprintf("the copy has %d names, want exactly its visible and its hidden name", atVis.Links), nil, nil
		}
		return "", nil, nil
	}
	return s.linkPairRebind(r, step, vis, hid, atVis, atHid)
}

// linkPairRebind is linkOnlyCheck's second chance after a renumbering: both
// names pass a rebind, are one live file, and each has at least two names
// (the visible one exactly two, as without a drift). A stale link count of 1
// fails closed.
func (s *Swapper) linkPairRebind(r *Record, step, vis, hid string, atVis, atHid fsops.Identity) (string, []RebindNote, error) {
	strictWhy := func(name, path string, at fsops.Identity, why string) string {
		msg := "the " + name + " name " + path + " no longer holds the copy the journal recorded"
		if at.Same(r.NewFile) {
			msg = "the " + name + " name " + path + " is not recognised after the other name was renumbered"
		}
		return msg + because(s, why)
	}
	nv, ok, why, err := s.rebind(r, step, vis, r.NewFile)
	if err != nil {
		return "", nil, err
	}
	if !ok {
		return strictWhy("visible", vis, atVis, why), nil, nil
	}
	notes := []RebindNote{nv}
	nh, ok, why, err := s.rebind(r, step, hid, r.NewFile)
	if err != nil {
		return "", nil, err
	}
	if !ok {
		reason := strictWhy("hidden", hid, atHid, why)
		s.auditOutcome(r, notes, "refused: "+reason)
		return reason, nil, nil
	}
	notes = append(notes, nh)
	var reason string
	switch {
	case nv.Live.Device != nh.Live.Device || nv.Live.Inode != nh.Live.Inode:
		reason = "the visible and the hidden name of the copy are not one file any more"
	case nv.Live.Links < 2 || nh.Live.Links < 2:
		reason = fmt.Sprintf("the copy reports %d and %d names under its visible and hidden name, want at least two each", nv.Live.Links, nh.Live.Links)
	case nv.Live.Links != 2:
		reason = fmt.Sprintf("the copy has %d names, want exactly its visible and its hidden name", nv.Live.Links)
	}
	if reason != "" {
		s.auditOutcome(r, notes, "refused: "+reason)
		return reason, nil, nil
	}
	return "", notes, nil
}

// heldOriginalName reports whether path is a retention name (Names) that a
// replace parks an original under.
func heldOriginalName(path string) bool {
	return strings.Contains(filepath.Base(path), ".dpd-original-")
}

// hide moves from to the hidden name to with a no-replace move and confirms
// by identity that the file it moved is want. A different file that took the
// name between the caller's check and the move is moved back at once.
//
// The window between the move and the identity check is marked by the
// AfterMove hook: a crash there leaves that different file under the hidden
// name, and only a resume can put it back.
func (s *Swapper) hide(from, to string, want fsops.Identity) error {
	if s.Hooks.BeforeMove != nil {
		s.Hooks.BeforeMove()
	}
	read := s.identifyName
	if s.via != nil {
		// The move is made on the pool's disk, so the file is told by what that
		// disk says of it before and after: the pool may number it by its name.
		at, err := s.identifyVia(from)
		if err != nil {
			return fmt.Errorf("reading %s on its disk: %w", from, err)
		}
		if !sameFileOnDisk(at, want) {
			return fmt.Errorf("%w: the pool's disk holds another file as %s; nothing was moved", ErrConflict, from)
		}
		want, read = at, s.identifyVia
	}
	if err := s.move(from, to); err != nil {
		return err
	}
	if s.Hooks.AfterMove != nil {
		s.Hooks.AfterMove()
	}
	moved, err := read(to)
	if err == nil && moved.Same(want) {
		return nil
	}
	if back := s.move(to, from); back != nil {
		return fmt.Errorf("%w: a different file was moved from %s to %s and could not be moved back: %v", ErrConflict, from, to, back)
	}
	return fmt.Errorf("%w: another file took %s before the move; it was moved back", ErrConflict, from)
}

func opOf(r Record) Op {
	if r.Op == "" {
		return OpReplace
	}
	return r.Op
}
