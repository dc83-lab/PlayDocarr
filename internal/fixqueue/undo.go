package fixqueue

// The undo of one finished fix, and the fix reads undone. A side-by-side copy
// goes out of the library's view through the journaled
// swap.Swapper.UndoKeepBoth (a hidden name, or on a link-only root the
// decision's one unlink). A copy that replaced its original — at once, or
// after seeding ended (laterreplace.go) — is undone through
// swap.Swapper.UndoReplace while the original is held: the original gets its
// name back and the copy a hidden name. Undo runs at once, outside the work
// window: it is a rename, not a conversion. It holds the worker's lock while
// it runs, so no fix starts meanwhile, and it refuses while a fix runs on the
// same library root.
//
// The undo of a replace is not behind the replace gate: it only restores an
// original, and a replace exists only where the gate was open. There is no
// undo of more than one fix per call.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/dc83-lab/playdocarr/internal/swap"
)

// Errors of Undo a caller tells apart. A refusal of the swap step itself
// comes back as swap.ErrNoReplaceUnavailable or swap.ErrConflict, with the
// journal record that says why.
var (
	// ErrNotUndoable: the fix has no finished publication to undo (failed,
	// refused, queued, running, already undone, or a replace still unfinished).
	ErrNotUndoable = errors.New("fixqueue: this fix has no finished copy to undo")
	// ErrBusy: a fix runs on the same library root, or the retention purge
	// reads a name of the same film whole; the undo waits for it.
	ErrBusy = errors.New("fixqueue: a fix or a purge is working on this film's library root")
	// ErrUndoOff: fixes are switched off, and an undo writes to the library
	// too; with fixes off the journal is left as it is.
	ErrUndoOff = errors.New("fixqueue: fixes are switched off (" + EnvFix + "=off); an undo changes the library too")
	// ErrStore: the local database (the fix records or the placement
	// journal) failed.
	ErrStore = errors.New("fixqueue: the local database failed")
)

// storeErr marks err as a failure of the local database.
func storeErr(err error) error { return fmt.Errorf("%w: %w", ErrStore, err) }

// journalErrs marks every journal write failure as ErrStore, so that a caller
// tells a database failure from a filesystem one.
type journalErrs struct{ Journal }

func (j journalErrs) Save(r swap.Record) error {
	if err := j.Journal.Save(r); err != nil {
		return storeErr(err)
	}
	return nil
}

// Undo takes the copy of one finished side-by-side fix out of the library.
// It returns the fix as stored after the undo and the undo's journal record.
// An earlier undo of the same fix that a crash left unfinished is resumed
// rather than started again. A swap refusal leaves the fix done and returns
// the refused (or conflict) journal record with the error.
func (w *Worker) Undo(id string) (Record, swap.Record, error) { return w.UndoAs(id, false) }

// AgentUndoWindow is the span in which an agent undoes at most one fix.
const AgentUndoWindow = 24 * time.Hour

// ErrAgentUndoLimit: an agent already undid a fix of this batch (plan), or
// one in the last 24 hours. A person may still undo it.
var ErrAgentUndoLimit = errors.New("fixqueue: an agent undoes at most one fix per plan and one per 24 hours")

// UndoAs is Undo by an agent (agent true) or a person. An agent's undo is
// limited to one per batch (plan) and one per AgentUndoWindow, counted from
// the fix records' UndoneBy under the worker's lock, so two agent calls at
// once never both pass.
func (w *Worker) UndoAs(id string, agent bool) (Record, swap.Record, error) {
	if w.cfg.Disabled {
		return Record{}, swap.Record{}, ErrUndoOff
	}
	// Placements an earlier run left unfinished first; this waits if the
	// replay is running now.
	w.Replay()

	w.mu.Lock()
	defer w.mu.Unlock()
	rec, ok, err := w.cfg.Store.Fix(id)
	switch {
	case err != nil:
		return rec, swap.Record{}, storeErr(err)
	case !ok:
		return rec, swap.Record{}, ErrNotFound
	case rec.State == StateUndone:
		return rec, swap.Record{}, fmt.Errorf("%w: it was undone already", ErrNotUndoable)
	case rec.State != StateDone || rec.Result == nil || rec.Result.Sibling == "":
		return rec, swap.Record{}, fmt.Errorf("%w: the fix is %s", ErrNotUndoable, rec.State)
	case w.cfg.Journal == nil || w.cfg.Swapper == nil:
		return rec, swap.Record{}, fmt.Errorf("%w: %w", ErrNotUndoable, errNoJournal)
	}
	pub, ok, err := w.cfg.Journal.Job(rec.JobID())
	switch {
	case err != nil:
		return rec, swap.Record{}, storeErr(err)
	case !ok:
		return rec, swap.Record{}, fmt.Errorf("%w: the placement journal holds no publication of this fix", ErrNotUndoable)
	}
	// A side-by-side copy that later replaced its original is undone as a
	// replace; one whose replace stopped is still the side-by-side copy.
	if pub.Op == swap.OpKeepBoth && pub.State == swap.StateDone {
		later, ok, err := w.cfg.Journal.Job(swap.LaterReplaceJob(pub.JobID))
		switch {
		case err != nil:
			return rec, swap.Record{}, storeErr(err)
		case !ok:
		case (later.State == swap.StateConflict || later.State == swap.StateRefused) && rec.Result.Replaced:
			// The copy left the name its publication journaled, and no original
			// is held to put back: an undo could only be refused.
			return rec, swap.Record{}, fmt.Errorf("%w: the copy has the film's own name, and its original is not held where an undo could put it back from; a person looks at it first", ErrNotUndoable)
		case later.State == swap.StateConflict, later.State == swap.StateRefused:
		case later.State == swap.StateDone:
			pub = later
		default:
			return rec, swap.Record{}, fmt.Errorf("%w: the copy's replace after seeding (%s) is unfinished; the next start of the service finishes it", ErrNotUndoable, later.State)
		}
	}
	switch {
	case opName(pub) == swap.OpReplace && pub.State == swap.StateDone:
	case pub.Op == swap.OpKeepBoth && pub.State == swap.StateDone:
	default:
		return rec, swap.Record{}, fmt.Errorf("%w: its publication is %s/%s", ErrNotUndoable, opName(pub), pub.State)
	}
	if agent {
		if err := w.agentMayUndo(rec); err != nil {
			return rec, swap.Record{}, err
		}
	}
	root, ok := rootOf(swap.PoolName(pub, pub.Path), w.cfg.Roots)
	if !ok {
		return rec, swap.Record{}, fmt.Errorf("%w: the copy %s is not under a configured library root", ErrNotUndoable, swap.PoolName(pub, pub.Path))
	}
	if w.cur != nil {
		if r, ok := rootOf(w.cur.rec.LocalPath, w.cfg.Roots); ok && r == root {
			return rec, swap.Record{}, fmt.Errorf("%w: %q is being fixed now; undo when it ends", ErrBusy, w.cur.rec.Title)
		}
	}

	if w.purgeReading(rec.ID, pub) {
		// The purge reads this film's copy whole outside the lock before it
		// unlinks the original or a hidden name beside it: an undo moving
		// those names now would race it. It is refused, never queued.
		return rec, swap.Record{}, fmt.Errorf("%w: the retention purge is reading this film's copy whole now; try the undo again when it ends", ErrBusy)
	}

	got, err := w.undoStep(rec, pub)
	if got.State != swap.StateDone {
		return rec, got, err
	}
	if err != nil {
		// Undone on disk; only the journal's last write failed. The next
		// start finds the copy hidden and records the undo as done.
		w.cfg.Logf("fixes: %s undone but not recorded as done in the journal: %v", rec.ID, err)
	}
	rec.State, rec.UndoneAt, rec.UndoJournalID = StateUndone, w.clock.Now(), got.JobID
	rec.UndoneBy = UndoneByOwner
	dropLaterWait(&rec)
	if agent {
		rec.UndoneBy = UndoneByAgent
	}
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		return rec, got, storeErr(err)
	}
	if err := w.endBatchOfUndoneCanary(rec); err != nil {
		return rec, got, storeErr(err)
	}
	w.nudge()
	w.cfg.Logf("fixes: %s undone: %s", rec.ID, got.Note)
	w.afterPlacement(rec, RescanAfterUndo)
	return rec, got, nil
}

// dropLaterWait ends the wait of an undone copy to replace its original: there
// is no copy left to do it. A replace that stopped keeps its reason, so nobody
// is told later that the original was never touched.
func dropLaterWait(rec *Record) {
	if rec.LaterReplace != nil && rec.LaterReplace.Stopped == "" {
		rec.LaterReplace = nil
	}
}

// Undoable reports whether an undo of the fix can run, as far as its record and
// the disk say. For a done fix it is false when the copy holds the film's name
// and no original is held to put back (the replace did not end cleanly, or the
// held original was deleted), and true when the copy is under its own name,
// even with the result's OriginalAt or OriginalUnsure set: that undo only hides
// the copy. Whether fixes are switched off (ErrUndoOff) is not asked here.
func Undoable(r Record) bool {
	if r.State != StateDone || r.Result == nil || r.Result.Sibling == "" {
		return false
	}
	if !r.Result.Replaced {
		return true
	}
	if r.Result.HeldOriginal == "" {
		return false
	}
	held, err := lexists(r.Result.HeldOriginal)
	return held || err != nil // not readable now is not gone
}

// agentMayUndo: no agent undid a fix of rec's plan (of its batch, for a fix
// of no plan: a plan queues each kind of fix in a batch of its own), nor any
// fix in the last AgentUndoWindow. The caller holds w.mu.
func (w *Worker) agentMayUndo(rec Record) error {
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return storeErr(err)
	}
	since := w.clock.Now().Add(-AgentUndoWindow)
	for _, r := range recs {
		if r.UndoneBy != UndoneByAgent {
			continue
		}
		if (rec.PlanID != "" && r.PlanID == rec.PlanID) || (rec.PlanID == "" && r.Batch == rec.Batch) {
			return fmt.Errorf("%w: an agent already undid %q of this plan", ErrAgentUndoLimit, r.Title)
		}
		if r.UndoneAt.After(since) {
			return fmt.Errorf("%w: an agent undid %q at %s", ErrAgentUndoLimit, r.Title, r.UndoneAt.UTC().Format(time.RFC3339))
		}
	}
	return nil
}

// undoStep resumes an unfinished undo of the publication, or starts one.
func (w *Worker) undoStep(rec Record, pub swap.Record) (swap.Record, error) {
	// An undo the journal already finished (its fix row was not saved: a
	// store error or a stop in between) is reflected, never run twice: on a
	// link-only root a second run would find the visible name gone.
	if done, ok, err := w.cfg.Journal.UndoneBy(pub.JobID); err != nil {
		return swap.Record{}, storeErr(err)
	} else if ok {
		return done, nil
	}
	open, err := w.cfg.Journal.Unfinished()
	if err != nil {
		return swap.Record{}, storeErr(err)
	}
	for _, u := range open {
		if (u.Op == swap.OpUndoKeepBoth || u.Op == swap.OpUndoReplace) && u.Undoes == pub.JobID {
			return w.cfg.Swapper.Resume(u)
		}
	}
	if opName(pub) == swap.OpReplace {
		return w.cfg.Swapper.UndoReplace(pub.JobID+"-undo-"+w.cfg.NewID(), pub)
	}
	source := rec.LocalPath
	if source == "" {
		if source, err = w.cfg.Locate(rec.ServerPath); err != nil {
			return swap.Record{}, fmt.Errorf("%w: the original's place is not known: %v", ErrNotUndoable, err)
		}
	}
	pub.Via = diskFolderNow(pub)
	return w.cfg.Swapper.UndoKeepBoth(pub.JobID+"-undo-"+w.cfg.NewID(), pub, filepath.Clean(source))
}

// findDiskFor bounds the search for a copy's disk folder in an undo.
const findDiskFor = 30 * time.Second

// diskFolderNow is the folder on the pool's disk that holds the copy pub
// published there. A reboot can give a disk another device number, and then the
// journaled folder is not recognised; it is found again through the pool, and
// taken only when the copy there carries the token its publication journaled.
// Otherwise the journaled folder stays, and the undo decides by it.
func diskFolderNow(pub swap.Record) *swap.DiskFolder {
	if pub.Via == nil || pub.NewFile.Token == "" {
		return pub.Via
	}
	if id, err := identifyDir(pub.Via.Dir); err == nil && id == pub.Via.ID {
		return pub.Via
	}
	ctx, cancel := context.WithTimeout(context.Background(), findDiskFor)
	defer cancel()
	at, err := resolveMember(ctx, pub.Path, 0)
	if err != nil || at.Member.Token != pub.NewFile.Token || !at.Member.SameContent(pub.NewFile) {
		return pub.Via
	}
	dir := filepath.Dir(at.Path)
	id, err := identifyDir(dir)
	if err != nil {
		return pub.Via
	}
	return &swap.DiskFolder{Dir: dir, ID: id}
}

// reflectUndo carries a replayed undo into the fix it undoes: a finished undo
// makes the fix undone. A refused or conflicting undo leaves the fix done; it
// changed nothing. It returns as reflect does.
func (w *Worker) reflectUndo(r swap.Record) (tell func(), _ error) {
	if r.State != swap.StateDone {
		return nil, nil
	}
	pubJob := swap.PublicationJob(r.Undoes) // a replace after seeding undoes the fix's own publication
	id, ok := fixIDOf(pubJob)
	if !ok {
		return nil, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, ok, err := w.cfg.Store.Fix(id)
	if err != nil {
		return nil, storeErr(err)
	}
	if !ok || rec.JobID() != pubJob || rec.State != StateDone {
		return nil, nil
	}
	rec.State, rec.UndoneAt, rec.UndoJournalID = StateUndone, w.clock.Now(), r.JobID
	dropLaterWait(&rec)
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		return nil, storeErr(err)
	}
	if err := w.endBatchOfUndoneCanary(rec); err != nil {
		w.cfg.Logf("journal: ending the batch of fix %s: %v", rec.ID, err)
	}
	return func() {
		w.nudge()
		w.cfg.Logf("journal: fix %s is undone", rec.ID)
		w.afterPlacement(rec, RescanAfterUndo)
	}, nil
}

// endBatchOfUndoneCanary: undoing a batch's first copy before it passed is a
// "no" to the batch, so the batch's queued fixes are cancelled (as Stop
// cancels the queue) instead of running unchecked. The caller holds w.mu.
func (w *Worker) endBatchOfUndoneCanary(rec Record) error {
	if rec.CanaryStatus() == "" || rec.CanaryStatus() == CanaryPassed {
		return nil
	}
	n, err := w.cancelQueued(func(r Record) bool { return r.Batch == rec.Batch },
		"the first copy of this batch was undone before it was confirmed")
	if n > 0 {
		w.cfg.Logf("fixes: the first copy of batch %s was undone before it was confirmed; %d queued fix(es) of the batch cancelled", rec.Batch, n)
	}
	return err
}
