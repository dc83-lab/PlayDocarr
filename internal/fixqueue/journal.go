package fixqueue

// The placement journal as the fix queue uses it: every copy is published
// through the journaled swap.Swapper.PublishSibling (or, on a library that
// replaces, behind an open gate, the journaled exchange swap.Swapper.Replace),
// and at start the placements an earlier run left unfinished (a crash or a
// power cut mid-publish) are resumed before the worker takes new work.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/words"
)

// rebindLog is the swapper's log sink for rebinds (swap.RebindNote): one
// service log line per note, before the step and with its outcome after. The
// durable audit is the job's journal record (swap.Record.Rebinds); no line
// here and no note there authorises anything.
func rebindLog(logf func(string, ...any)) func(swap.RebindNote) error {
	return func(n swap.RebindNote) error {
		when := "before the step"
		if n.Outcome != "" {
			when = "outcome: " + n.Outcome
		}
		token := "none journaled"
		if n.Journaled.Token != "" {
			token = "on the file as journaled"
		}
		logf("rebind: job %s: %s: %s: journaled device %d inode %d, now device %d inode %d (size %d, mtime_ns %d, links %d, provenance token %s); %s",
			n.JobID, n.Step, n.Path, n.Journaled.Device, n.Journaled.Inode, n.Live.Device, n.Live.Inode,
			n.Live.Size, n.Live.MTimeNanos, n.Live.Links, token, when)
		return nil
	}
}

// errNoJournal: a copy is never published without a journal entry.
var errNoJournal = errors.New("fixes: no journal is configured; a copy is never published unjournaled")

// publish is the fix.Publisher of every attempt: the journaled keep-both
// placement under the attempt's job id. The copy was verified by fix.Run
// before this is called; verified holds only its full SHA-256, which the
// journal keeps with the copy's identity.
func (w *Worker) publish(jobID, partial, sibling string, verified fsops.Identity) (bool, error) {
	if w.cfg.Swapper == nil {
		return false, errNoJournal
	}
	r, err := w.cfg.Swapper.PublishSibling(jobID, partial, sibling, verified.FullHash)
	return w.besideOutcome(jobID, partial, r, err)
}

// publishWaiting is publish for a copy that is to replace its original later.
// from is asked at the publish: the original the copy was made from, with its
// full SHA-256, or nil when nothing vouches for it.
func (w *Worker) publishWaiting(from func() *fsops.Identity) fix.Publisher {
	return func(jobID, partial, sibling string, verified fsops.Identity) (bool, error) {
		made := from()
		if made == nil || w.cfg.Swapper == nil {
			return w.publish(jobID, partial, sibling, verified)
		}
		r, err := w.cfg.Swapper.PublishWaiting(swap.Waiting{JobID: jobID, Converted: partial, Sibling: sibling, FullHash: verified.FullHash, MadeFrom: *made})
		return w.besideOutcome(jobID, partial, r, err)
	}
}

// publishBesideOnMember is publish for a copy built on the disk of a mergerfs
// pool that holds the original, in the folder on: one that is to replace the
// original once seeding has ended, which takes both files on one disk. partial
// and sibling are the disk's names; the journal gets the pool's, whose folder is
// poolDir, so everything that reads the publication sees an ordinary copy. from is
// publishWaiting's.
func (w *Worker) publishBesideOnMember(poolDir string, on swap.DiskFolder, from func() *fsops.Identity) fix.Publisher {
	return func(jobID, partial, sibling string, verified fsops.Identity) (bool, error) {
		if w.cfg.Swapper == nil {
			return false, errNoJournal
		}
		if !replaceOpen() {
			return false, fmt.Errorf("fixes: replacing is not enabled in this version")
		}
		partial = filepath.Join(poolDir, filepath.Base(partial))
		sibling = filepath.Join(poolDir, filepath.Base(sibling))
		var r swap.Record
		var err error
		if made := from(); made != nil {
			r, err = w.cfg.Swapper.PublishWaiting(swap.Waiting{JobID: jobID, Converted: partial, Sibling: sibling, FullHash: verified.FullHash, MadeFrom: *made, On: &on})
		} else {
			r, err = w.cfg.Swapper.PublishSiblingOnDisk(jobID, partial, sibling, verified.FullHash, on)
		}
		return w.besideOutcome(jobID, partial, r, err)
	}
}

// besideOutcome is what a side-by-side publisher returns for the swapper's
// answer.
func (w *Worker) besideOutcome(jobID, partial string, r swap.Record, err error) (bool, error) {
	switch {
	case err == nil:
		// Where only link(2) could publish, the partial name stays on disk
		// holding the copy's content: a second name of it where the link
		// shares the inode, a separate copy-sized file where it does not
		// (mergerfs 2.33), which undo and purge then leave to a person.
		return leftoverPartial(partial, r.NewFile), nil
	case r.State == swap.StateDone:
		// Published; only the journal's last write failed. The next start
		// finds the copy under its name and records it as done.
		w.cfg.Logf("journal: %s published but not recorded as done: %v", jobID, err)
		return leftoverPartial(partial, r.NewFile), nil
	case r.JobID == "", r.State == swap.StatePlanned && !w.journaled(jobID):
		return false, err // nothing journaled, nothing moved: the attempt discards its copy
	}
	return false, &fix.KeptError{Copy: copyPlace(r), Reason: publishFailure(r, err), Err: err}
}

// publishReplace is the fix.Publisher of an attempt on a library that
// replaces (only behind an open gate): the journaled exchange
// swap.Swapper.Replace puts the verified copy under the original's name and
// holds the original under its hidden retention name. orig is the original's
// identity read before the copy was made, verified the copy's identity read
// when its verification passed. Right before anything moves, a name that no
// longer holds that original, or a partial that is no longer that copy, ends
// the attempt as a conflict with nothing renamed; a different file under the
// name at the exchange itself is put back and the copy set aside.
func (w *Worker) publishReplace(orig fsops.Identity) fix.Publisher {
	return func(jobID, partial, path string, verified fsops.Identity) (bool, error) {
		if w.cfg.Swapper == nil {
			return false, errNoJournal
		}
		if !replaceOpen() {
			return false, fmt.Errorf("fixes: replacing is not enabled in this version")
		}
		r, err := w.cfg.Swapper.Replace(jobID, path, partial, orig, verified)
		return false, w.replaceOutcome(jobID, r, err)
	}
}

// ownHandles is fsops.OwnHandlesUnder; a test seam.
var ownHandles = fsops.OwnHandlesUnder

// errPoolHandle: this service itself still reads the original through the
// pool. Nothing was journaled or moved, and the attempt is queued again.
var errPoolHandle = errors.New("the service still has the original open through the pool, which would keep showing the old file after the exchange")

// publishReplaceOnMember is publishReplace for an attempt that ran on the disk
// of a mergerfs pool (fix.Job.Member): orig and every name are the disk's,
// poolOriginal is the original's path through the pool and route the pool's
// side of the job. While a pool handle of the old file is open the pool serves
// the old bytes to new readers too, so the service's own must be closed first.
func (w *Worker) publishReplaceOnMember(orig fsops.Identity, poolOriginal string, route swap.MemberRoute) fix.Publisher {
	return func(jobID, partial, path string, verified fsops.Identity) (bool, error) {
		if w.cfg.Swapper == nil {
			return false, errNoJournal
		}
		if !replaceOpen() {
			return false, fmt.Errorf("fixes: replacing is not enabled in this version")
		}
		if open := ownHandles(poolOriginal); len(open) > 0 {
			return false, fmt.Errorf("fixes: %w (%s)", errPoolHandle, strings.Join(open, ", "))
		}
		r, err := w.cfg.Swapper.ReplaceOnMember(jobID, path, partial, orig, verified, route)
		return false, w.replaceOutcome(jobID, r, err)
	}
}

// replaceOutcome is what a replace's publisher returns for the swapper's
// answer.
func (w *Worker) replaceOutcome(jobID string, r swap.Record, err error) error {
	switch {
	case err == nil:
		return nil
	case r.State == swap.StateDone:
		w.cfg.Logf("journal: %s replaced but not recorded as done: %v", jobID, err)
		return nil
	case r.State == swap.StateExchanged:
		// The copy holds the original's name; the original waits under the
		// temp name until the next start parks it (swap.Swapper.Resume).
		w.cfg.Logf("journal: %s: the copy took the original's name, but the original could not be moved to its held name yet: %v", jobID, err)
		return nil
	case r.JobID == "", r.State == swap.StatePlanned && !w.journaled(jobID):
		return err // nothing journaled, nothing moved: the attempt discards its copy
	}
	return &fix.KeptError{Copy: swap.PoolName(r, copyPlace(r)), Reason: publishFailure(r, err), Err: err,
		OriginalAt: swap.PoolName(r, r.OriginalAt), OriginalUnsure: r.OriginalUnsure}
}

// copyPlace is where the verified copy of a publication that did not finish
// is now: a replace that met a conflict set it aside under its quarantine
// name; otherwise it is still under its temp name. "" when it is in neither,
// and when the replace found another file in the copy's place (the file under
// the temp name is not the verified copy, so it is never named as one).
func copyPlace(r swap.Record) string {
	if opName(r) == swap.OpReplace && exists(r.Quarantine) {
		return r.Quarantine // only the verified copy is ever moved there
	}
	if swap.CopyLost(r) {
		return ""
	}
	if opName(r) == swap.OpReplace && r.State == swap.StateExchanged || swap.CopyPublished(r) {
		return "" // the copy is published; a file under the temp name is not it
	}
	if exists(r.Converted) {
		return r.Converted
	}
	return ""
}

// journaled: the journal holds an unfinished record of the job (its plan
// was written before the publish failed).
func (w *Worker) journaled(jobID string) bool {
	if w.cfg.Journal == nil {
		return false
	}
	recs, err := w.cfg.Journal.Unfinished()
	if err != nil {
		return true // cannot tell: keep the copy rather than discard one the journal may hold
	}
	for _, r := range recs {
		if r.JobID == jobID {
			return true
		}
	}
	return false
}

// uncleanReplace: a replace ended without knowing what the library name holds,
// with another program's file over the published copy, or with the copy
// published and the original not found (or not readable) where it was parked.
// "Nothing in the library was overwritten" and "was not made" are never said of
// one.
func uncleanReplace(r swap.Record) bool {
	if opName(r) != swap.OpReplace {
		return false
	}
	for _, why := range []string{swap.ReversalFailed, swap.CopyOverwritten, swap.CopyUnconfirmed, swap.CopyUnread, swap.NeitherMatches} {
		if strings.HasPrefix(r.Note, why) {
			return true
		}
	}
	// On a pool's disk whose folder changed, an earlier run may have exchanged.
	return swap.CopyPublished(r) || strings.HasPrefix(r.Note, swap.FolderChanged) && !r.Untouched
}

// nothingOverwritten ends the reason of a publication that was not made, when
// it is known to be true.
func nothingOverwritten(r swap.Record) string {
	if uncleanReplace(r) {
		return ""
	}
	return ". Nothing in the library was overwritten"
}

// publishFailure says, for a person, why a journaled publish did not end in a
// published copy, that nothing was overwritten (unless a replace did not end
// cleanly), and where the copy is.
func publishFailure(r swap.Record, err error) string {
	var b strings.Builder
	final := r.State == swap.StateConflict || r.State == swap.StateRefused
	unclean := uncleanReplace(r)
	if final || unclean {
		// The swap notes name the copy's place themselves; it is said once below.
		note, _, _ := strings.Cut(r.Note, "; converted file left at ")
		note, _, _ = strings.Cut(note, "; converted file moved to ")
		if note == "" && err != nil {
			note = err.Error()
		}
		lead := "the copy was not published: "
		if unclean {
			lead = "the replace did not end cleanly: "
		}
		b.WriteString(lead + note)
	} else {
		b.WriteString("publishing the copy did not finish")
		if err != nil {
			b.WriteString(": " + err.Error())
		}
	}
	b.WriteString(nothingOverwritten(r) + "; ")
	switch at := copyPlace(r); {
	case swap.OriginalHeld(r):
		b.WriteString("the copy had been published under the film's own name " + r.Path)
	case swap.CopyPublished(r):
		b.WriteString("the copy holds the film's own name " + r.Path)
	case opName(r) == swap.OpReplace && r.State == swap.StateExchanged:
		b.WriteString("the copy holds the film's own name " + r.Path + " and the original waits under the temporary name " + r.Converted)
	case at != "":
		b.WriteString("the verified copy was left at " + at)
	default:
		b.WriteString("the verified copy is no longer at its temporary name " + r.Converted)
	}
	if !final {
		b.WriteString(", and the next start of the service tries the publish again")
	}
	b.WriteString(".")
	return b.String()
}

// Replay resumes every placement the journal holds unfinished: it trusts the
// disk over the journal (swap.Swapper.Resume), logs one line per job and
// carries the outcome into the matching fix record. The fix is saved before
// the journal closes the job: a save that fails leaves the job open and the
// replay reports it, so Run tries the replay again before any fix starts; a
// stop between the two leaves it to the next start. Either way no fix reads
// clean while a closed journal knows better. After one replay that passed it
// does nothing for the rest of the process.
// serve starts it in the background so the HTTP server is never held; Run
// waits for it before it takes new work. A second start with nothing
// unfinished does nothing. Placements outside the configured library roots
// are left as they are, and with fixes switched off nothing is replayed.
//
// It returns an error when the journal could not be read, or when a
// placement could not be saved (its fix, the journal's own end of the job, or
// any journal write the resume made): that job is still open, and the next
// call replays it again before any fix starts. A filesystem error leaves the
// job open without an error, for the next start, as swap documents.
func (w *Worker) Replay() error {
	w.replayMu.Lock()
	defer w.replayMu.Unlock()
	if w.replayed {
		return nil
	}
	if err := w.replay(); err != nil {
		return err
	}
	w.replayed = true
	return nil
}

func (w *Worker) replay() error {
	if w.cfg.Journal == nil || w.cfg.Swapper == nil {
		return nil
	}
	recs, err := w.cfg.Journal.Unfinished()
	if err != nil {
		w.cfg.Logf("journal: reading unfinished placements: %v; nothing was replayed", err)
		return fmt.Errorf("reading the journal's unfinished placements: %w", err)
	}
	if len(recs) == 0 {
		return nil
	}
	if w.cfg.Disabled {
		w.cfg.Logf("journal: %d unfinished placement(s) wait; they are finished at a start with fixes on (%s)", len(recs), EnvFix)
		return nil
	}
	w.setWaiting(WaitReplay, "finishing "+words.Count(len(recs), "placement", "")+" an earlier run left unfinished", time.Time{})
	defer w.setWaiting("", "", time.Time{})
	unsaved := 0
	for _, r := range recs {
		if _, ok := rootOf(swap.PoolName(r, r.Path), w.cfg.Roots); !ok {
			w.cfg.Logf("journal: %s %s %s left %s: not under a configured library root", r.JobID, opName(r), r.Path, r.State)
			continue
		}
		var tell func()
		var serr error
		settled := false
		got, err := w.cfg.Swapper.ResumeSettled(r, func(end swap.Record) error {
			settled = true
			tell, serr = w.reflect(end, nil)
			return serr
		})
		if !settled { // the job stays open, or was closed already
			tell, serr = w.reflect(got, err)
		}
		line := fmt.Sprintf("journal: %s %s %s: %s -> %s", r.JobID, opName(r), r.Path, r.State, got.State)
		if got.Note != "" {
			line += " (" + got.Note + ")"
		}
		if err != nil {
			line += ": " + err.Error()
		}
		w.cfg.Logf("%s", line)
		if serr != nil {
			unsaved++
			w.cfg.Logf("journal: %s: its fix could not be saved, so the replay comes back to it: %v", r.JobID, serr)
		} else if errors.Is(err, ErrStore) {
			// A journal write of the resume failed (the database, not the disk).
			unsaved++
			w.cfg.Logf("journal: %s: the journal could not be written, so the replay comes back to it", r.JobID)
		} else if terminalState(got.State) {
			// swap ignores a failed write of a job's end; read it back.
			if jr, ok, jerr := w.cfg.Journal.Job(r.JobID); jerr != nil || !ok || jr.State != got.State {
				unsaved++
				w.cfg.Logf("journal: %s: its end (%s) is not in the journal, so the replay comes back to it", r.JobID, got.State)
			}
		}
		if tell != nil {
			tell()
		}
	}
	if unsaved > 0 {
		return fmt.Errorf("%s settled but not saved", words.Count(unsaved, "placement", ""))
	}
	return nil
}

func terminalState(s swap.State) bool {
	return s == swap.StateDone || s == swap.StateConflict || s == swap.StateRefused
}

func opName(r swap.Record) swap.Op {
	if r.Op == "" {
		return swap.OpReplace
	}
	return r.Op
}

// reflect carries a replayed keep-both into the fix whose attempt journaled
// it (and a replayed undo into the fix it undoes, reflectUndo; a replayed
// purge passes through): done makes the fix done, a conflict or refusal makes it failed with
// the reason and the copy's place, and a placement still unfinished fails a
// fix the crash left running, so that its kept copy is not discarded as a
// leftover. A fix that moved on (another attempt, done, queued) is left alone,
// except a done replace whose copy turns out to be lost: that one fails; one
// whose copy is published while its original was not recognised where it was
// parked: that one stays done and says where the original may be; and one whose
// original is parked only now: that one names the held original.
//
// It returns the fix store's failure, if any, and what is left to do once the
// journal has the outcome too (nil: nothing): the log lines, the notices and
// the *arr's rescan.
func (w *Worker) reflect(r swap.Record, err error) (tell func(), _ error) {
	switch r.Op {
	case swap.OpUndoKeepBoth, swap.OpUndoReplace:
		return w.reflectUndo(r)
	case swap.OpPurge:
		// A purge changes no fix: the fix stays undone whether its hidden
		// name was removed or not, and the next purge plan reads the record.
		return nil, nil
	case swap.OpKeepBoth:
	case "", swap.OpReplace:
		if swap.PublicationJob(r.JobID) != r.JobID {
			return w.reflectLaterReplace(r, err)
		}
	default:
		return nil, nil
	}
	id, ok := fixIDOf(r.JobID)
	if !ok {
		return nil, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, ok, ferr := w.cfg.Store.Fix(id)
	if ferr != nil {
		return nil, storeErr(ferr)
	}
	replaced := opName(r) == swap.OpReplace
	// A fix that reads done although its replace ended in this conflict: the
	// exchange ran, a journal write after it failed, and the copy is not known to
	// hold the library name now. The fix must say so, and what was found there.
	lost := rec.State == StateDone && replaced && r.State == swap.StateConflict && swap.CopyLost(r)
	published := rec.State == StateDone && rec.Result != nil && r.State == swap.StateConflict && swap.CopyPublished(r)
	// The exchange was good but the original was not parked then; it is now.
	parked := rec.State == StateDone && rec.Result != nil && rec.Result.Replaced && replaced && r.State == swap.StateDone &&
		rec.Result.HeldOriginal != swap.PoolName(r, r.Retention)
	if !ok || rec.JobID() != r.JobID || (rec.State != StateRunning && rec.State != StateFailed && !lost && !published && !parked) {
		return nil, nil
	}
	if published || parked {
		said := "its copy holds the film's name, but its original was not recognised where it was parked"
		if parked {
			res := *rec.Result
			placeOriginal(&res, r)
			rec.Result, said = &res, "its original is held now"
		} else {
			correctAfterConflict(&rec, r, "") // it stays done, so there is no failure to explain
		}
		if err := w.cfg.Store.SaveFix(rec); err != nil {
			return nil, storeErr(err)
		}
		return func() { w.cfg.Logf("journal: fix %s stays done: %s", rec.ID, said) }, nil
	}
	now := w.clock.Now()
	switch {
	// An exchanged replace is published: the copy holds the original's name,
	// and only parking the original is left to a later start.
	case r.State == swap.StateDone, replaced && r.State == swap.StateExchanged:
		res := fix.Result{Sibling: swap.PoolName(r, r.Path)}
		switch {
		case rec.Candidate != nil:
			res.Report, res.Media = rec.Candidate.Report, rec.Candidate.Media
		case rec.Result != nil:
			res.Report, res.MuxWarnings, res.Media = rec.Result.Report, rec.Result.MuxWarnings, rec.Result.Media
		}
		if replaced {
			res.Replaced = true
			placeOriginal(&res, r)
		} else if leftoverPartial(r.Converted, r.NewFile) {
			res.LeftoverPartial = r.Converted
		}
		rec.State, rec.Result, rec.Error, rec.Reason, rec.PlacementBegun = StateDone, &res, "", "", false
		w.markCanary(&rec)
	case r.State == swap.StateConflict, r.State == swap.StateRefused:
		rec.State, rec.Error, rec.LaterReplace, rec.PlacementBegun = StateFailed, publishFailure(r, err), nil, true
		if rec.Result != nil || swap.OriginalHeld(r) || swap.OriginalAway(r) {
			var res fix.Result
			if rec.Result != nil {
				res = *rec.Result
			} else if rec.Candidate != nil {
				res.Report, res.Media = rec.Candidate.Report, rec.Candidate.Media
			}
			if lost {
				res.Sibling, res.Replaced = "", false // no longer true
			}
			placesAfterConflict(&res, r)
			rec.Result = &res
		}
	default:
		if rec.State != StateRunning {
			return nil, nil // already failed with a kept copy; the next start tries again
		}
		rec.State, rec.Error, rec.LaterReplace, rec.PlacementBegun = StateFailed, publishFailure(r, err), nil, true
	}
	if rec.StartedAt.IsZero() {
		rec.StartedAt = now
	}
	rec.FinishedAt, rec.Seconds = now, now.Sub(rec.StartedAt).Seconds()
	rec.Partial, rec.MemberPartial, rec.Candidate = "", nil, nil
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		return nil, storeErr(err)
	}
	return func() {
		w.cfg.Logf("journal: fix %s is %s", rec.ID, rec.State)
		if w.cfg.OnFinish != nil {
			w.cfg.OnFinish(rec)
		}
		if rec.State == StateDone {
			w.afterPlacement(rec, RescanAfterFix)
		}
	}, nil
}

// placeOriginal puts into the result of a fix whose copy took the film's name
// where its original is. It is held, and may be deleted later, only once the
// journal says it was parked. Until then (the parking failed, or could not be
// made durable) it may be under the temporary name or already under the held
// one; the next start parks it. A job on a pool's disk is told by the pool's
// names, and the disk is named beside them (fix.Result.Disk).
func placeOriginal(res *fix.Result, r swap.Record) {
	res.HeldOriginal, res.OriginalAt, res.OriginalUnsure = "", "", false
	res.Disk = diskOf(r)
	switch {
	case r.State == swap.StateDone:
		res.HeldOriginal = swap.PoolName(r, r.Retention)
	case r.OriginalAt != "" || r.OriginalUnsure:
		res.OriginalAt, res.OriginalUnsure = swap.PoolName(r, r.OriginalAt), r.OriginalUnsure
	case !exists(r.Converted) && exists(r.Retention):
		res.OriginalAt, res.OriginalUnsure = swap.PoolName(r, r.Retention), true
	default:
		res.OriginalAt, res.OriginalUnsure = swap.PoolName(r, r.Converted), true
	}
}

// placesAfterConflict puts into a failed fix's result where its copy was set
// aside and where its original is held, each named only while it is known, and
// where the original is, or may be, when the conflict left it away from the
// film's name.
func placesAfterConflict(res *fix.Result, r swap.Record) {
	res.KeptCopy, res.HeldOriginal = swap.PoolName(r, copyPlace(r)), ""
	res.Disk = diskOf(r)
	if swap.OriginalHeld(r) {
		res.HeldOriginal = swap.PoolName(r, r.Retention)
	}
	res.OriginalAt, res.OriginalUnsure = swap.PoolName(r, r.OriginalAt), r.OriginalUnsure
}

// awayConflict is the journal's record of a replace of the attempt jobID (its
// own, or the one that followed its side-by-side publish) that ended in a
// conflict with the original left, or possibly left, away from the film's name.
func (w *Worker) awayConflict(jobID string) (swap.Record, bool, error) {
	if w.cfg.Journal == nil {
		return swap.Record{}, false, nil
	}
	for _, id := range []string{jobID, swap.LaterReplaceJob(jobID)} {
		r, ok, err := w.cfg.Journal.Job(id)
		if err != nil {
			return r, false, err
		}
		if ok && swap.OriginalAway(r) {
			return r, true, nil
		}
	}
	return swap.Record{}, false, nil
}

// errOriginalAway refuses a retry of a fix whose replace left its original, or
// may have left it, away from the film's name, and says the place: a retry
// clears the record of it.
func errOriginalAway(at string, unsure bool) error {
	place := "the original was not found at any name of the replace"
	switch {
	case !unsure:
		place = "the original is at " + at
	case at != "":
		place = "the original may be at " + at
	}
	return fmt.Errorf("%w: its last attempt's replace ended in a conflict and %s", ErrNotRetryable, place)
}

// correctAfterConflict corrects a done fix whose later exchange (a replace
// after seeding, a delete of the original) ended in conflict, so that it never
// points at a name the copy has left. Found under the film's name
// (swap.CopyPublished), the copy is the fix's there, and the fix says where its
// original may be. Where the exchange does not know where the copy is, or set
// it aside under a hidden name, the fix fails with why, and names no visible
// copy and no held original that was not found, as reflect does for an
// immediate replace. Where the exchange left the copy's own name as it was
// (swap.CopyStays: the copy is, or may be, still there, or nothing was renamed
// at all) the fix stays done with that copy, unless it already read replaced,
// and still says where its original is, or may be, when the exchange left that
// away from the film's name (swap.OriginalAway). rec has a result.
func correctAfterConflict(rec *Record, r swap.Record, why string) {
	if rec.State != StateDone || r.State != swap.StateConflict {
		return
	}
	res := *rec.Result
	if swap.CopyPublished(r) {
		res.Sibling, res.Replaced, res.HeldOriginal = swap.PoolName(r, r.Path), true, ""
		res.OriginalAt, res.OriginalUnsure = swap.PoolName(r, r.OriginalAt), r.OriginalUnsure
		rec.Result = &res
		return
	}
	at := copyPlace(r)
	setAside := at != "" && at != r.Converted
	if !res.Replaced && !setAside && (!swap.CopyLost(r) || swap.CopyStays(r)) {
		if swap.OriginalAway(r) {
			res.OriginalAt, res.OriginalUnsure = swap.PoolName(r, r.OriginalAt), r.OriginalUnsure
			rec.Result = &res
		}
		return
	}
	res.Sibling, res.Replaced = "", false
	placesAfterConflict(&res, r)
	rec.State, rec.Result, rec.Error, rec.PlacementBegun = StateFailed, &res, why, true
	if !r.UpdatedAt.IsZero() {
		rec.FinishedAt = r.UpdatedAt
	}
}

// tellLostCopy tells of a fix that correctAfterConflict failed, like any other
// failure: a notice and a decision. rec is the fix as saved; it was done
// before. The callers hold w.mu, so OnFinish runs on its own.
func (w *Worker) tellLostCopy(rec Record) {
	if rec.State != StateFailed {
		return
	}
	w.cfg.Logf("fixes: %s failed: %s", rec.ID, rec.Error)
	if w.cfg.OnFinish != nil {
		go w.cfg.OnFinish(rec)
	}
}

// fixIDOf is the fix id in an attempt's job id (Record.JobID: id-attempt).
func fixIDOf(jobID string) (string, bool) {
	i := strings.LastIndexByte(jobID, '-')
	if i <= 0 {
		return "", false
	}
	return jobID[:i], true
}

func exists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return err == nil
}

// leftoverPartial: a keep-both publish left its partial name on disk (the
// link route keeps it as a second name of the copy). It is decided from the
// journal, not from inode equality: the name still exists, is a regular file
// (read without following a symlink) and holds the journaled copy's content —
// journaled is the record's NewFile, compared with SameContent. Where a
// filesystem gives a linked name its own inode (mergerfs 2.33) the partial
// never shares the published file's inode, yet it is still a copy-sized file
// the fix record must name. A partial whose content differs is not the
// leftover. This only decides what the record says; nothing is removed or
// renamed here.
func leftoverPartial(partial string, journaled fsops.Identity) bool {
	if partial == "" || journaled == (fsops.Identity{}) {
		return false
	}
	at, err := fsops.IdentifyOwned(partial)
	return err == nil && at.SameContent(journaled)
}
