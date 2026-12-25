package fixqueue

// The retention purge as a person runs it
// (docs/decisions/2026-12-06-retention-purge-open-questions.md). PurgePlan is
// the dry run: the list internal/purge makes, with the names on a busy or
// unprobed library root held back. It changes nothing in the library, but
// building it may record on a fix that its replaced copy was superseded
// before it was seen playing (Record.SupersededUnseenAt, never cleared): so
// does every plan this file builds. Purge is a person's
// run: refused while fixes are off (as an undo is), it waits for the idle
// rule by returning rather than blocking, then removes eligible names one at a
// time through the journaled swap.Swapper.Purge, at most PurgeMaxNames of
// them, and stops at the first conflict. The automatic run on a library whose
// person gave the purge consent in advance is autopurge.go; it acts through
// the same purgeNames.
//
// Each name is chosen under the worker's lock, like an undo: the plan is
// rebuilt inside the lock, so a fix that started on the root meanwhile, an
// undo or an earlier name's removal is seen before the next name is touched.
// The lock is held across the name's purge too, except for a name whose
// purge may read a file whole (minutes on a film: an undone copy's last name,
// or a held original, whose copy at the library name is re-proven by its full
// SHA-256): then the root is marked (w.purgeRoot) so no fix starts there, and
// the lock is released.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// PurgeMaxNames is the most names one run acts on.
const PurgeMaxNames = 20

// Errors of Purge a caller tells apart.
var (
	// ErrPurgeOff: fixes are switched off; the purge changes the library too.
	ErrPurgeOff = errors.New("fixqueue: fixes are switched off (" + EnvFix + "=off); the purge changes the library too")
	// ErrPurgeRunning: another purge run has not ended.
	ErrPurgeRunning = errors.New("fixqueue: a purge run is in progress")
	// ErrPurgeWaiting: the idle rule holds the run (something plays, or the
	// media server does not answer); nothing was removed.
	ErrPurgeWaiting = errors.New("fixqueue: the purge waits until nothing plays on the media server; nothing was removed")
	// ErrPurgeChanged: the list of eligible names is not the one the person
	// starting the run saw (purge.PlanHash); nothing was removed.
	ErrPurgeChanged = errors.New("fixqueue: the list of names to delete changed since it was shown; nothing was removed, look at it again")
)

// Why a run stopped before every eligible name was acted on (PurgeRun.StopCode).
const (
	PurgeStopRequestEnded = "request_ended"
	PurgeStopPlaying      = "playing"
	PurgeStopUnreachable  = "media_server_unreachable"
	PurgeStopConflict     = "conflict"
	PurgeStopRefused      = "refused"
	PurgeStopFailed       = "failed"
	PurgeStopCap          = "cap"
	// PurgeStopSettingsChanged: the library's purge consent was withdrawn or
	// its retention raised while the run went on; the rest of that library
	// waits for the next run, which plans under the new settings.
	PurgeStopSettingsChanged = "settings_changed"
	// PurgeStopProblemReported: a person reported "something was wrong" for
	// the copy of an original the run was to remove (or for its kind on its
	// device) during the run; that original stays until it is answered, and a held
	// original also until the complaint is dismissed (problemUntil).
	PurgeStopProblemReported = "problem_reported"
)

// ProblemOpenReason is why an original stays while a person's report of
// "something was wrong" for its copy's kind on its device, or a regression
// question of the fix itself (opened from a forecast, with no person
// reporting), is unanswered.
const ProblemOpenReason = `a copy of this kind was reported wrong on its device ("something was wrong" is open), or this copy's own regression question is open; answer that first`

// Outcomes of one name in a run.
const (
	PurgeRemoved  = "removed"  // this run removed the name
	PurgeGone     = "gone"     // the name was already gone; nothing removed
	PurgeDelayed  = "delayed"  // the name still reports another link; the next run decides again
	PurgeConflict = "conflict" // the name holds a different file; the run stopped
	PurgeRefused  = "refused"  // the purge stopped before the unlink; the run stopped
	PurgeFailed   = "failed"   // a read or the database failed; the run stopped
)

// PurgeStageRecheck is the stage of a held original's purge that reads the
// copy at the film's library name whole and compares its SHA-256 with the
// journaled one before the original's unlink (PurgeAction.Stages).
const PurgeStageRecheck = "recheck_copy"

// PurgeAction is what a run did with one name.
type PurgeAction struct {
	Item    purge.Candidate `json:"item"`
	JobID   string          `json:"purge_job_id,omitempty"`
	Outcome string          `json:"outcome"`
	Note    string          `json:"note,omitempty"`
	// Stages is how long the name's purge took, for a held original: its
	// PurgeStageRecheck (the full read of the copy, then the unlink).
	Stages []fix.StageTime `json:"stages,omitempty"`
}

// PurgeRun is one person's run.
type PurgeRun struct {
	At         time.Time `json:"at"`
	Removed    int       `json:"removed"`
	FreedBytes int64     `json:"freed_bytes"`
	Conflict   bool      `json:"conflict"`
	// Stopped says why the run ended before every eligible name was acted
	// on; "" when it ran out of eligible names.
	Stopped string `json:"stopped,omitempty"`
	// StopCode is Stopped as one of the PurgeStop codes, which name no file:
	// what a run summary keeps.
	StopCode string `json:"stop_code,omitempty"`
	// Waiting is set when the idle rule held the run: before the first name
	// (nothing acted on), between two names (the run stopped there), or while
	// an undone copy was read whole (that name is acted on as refused,
	// nothing removed).
	Waiting *Waiting      `json:"waiting,omitempty"`
	Acted   []PurgeAction `json:"acted"`
	// Root and Consent are set on an automatic run only: the library root it
	// acted on, and when that library's purge consent was given. An
	// automatic run without Consent acted only on originals a person asked
	// to delete (ReleasedBy).
	Root    string     `json:"root,omitempty"`
	Consent *time.Time `json:"consent_since,omitempty"`
	// Items is the plan as it stands after the run.
	Items []purge.Candidate `json:"items,omitempty"`
}

// AutoBy is what the journal says of the names an automatic run removed:
// ConsentBy of the library's consent, or ReleasedBy for a run on a library
// without it, which acts only on originals a person asked to delete.
func (r PurgeRun) AutoBy() string {
	if r.Consent != nil {
		return ConsentBy(*r.Consent)
	}
	return ReleasedBy
}

// PurgedWhat names, in plain words, what a hidden name of this kind holds:
// an original, or a copy this service made.
func PurgedWhat(k swap.PurgeKind) string {
	if k == swap.PurgeReleasedOriginal || k == swap.PurgeHeldOriginal {
		return "original"
	}
	return "copy"
}

// purgeSetup is what a plan reads outside the worker's lock: the roots in
// every spelling the journal may hold, each one's retention days, and the
// configured roots a run must leave alone, with the reason.
type purgeSetup struct {
	roots []string
	days  map[string]int
	held  map[string]string
	// paused are the roots whose held originals stay (Config.OriginalsPaused).
	paused map[string]bool
	// consent is when each configured root's purge consent was given
	// (placement AutoPurge), by the root as configured; a root without it
	// is absent.
	consent map[string]PurgeConsent
	// problem is the fixes with an unanswered "something was wrong"
	// (Config.ProblemOpen): their originals are held. problemErr is why that
	// could not be read; every original is held then. purgeNames reads both
	// again before each name.
	problem    map[string]bool
	problemErr error
	// kinds is, by fix id, whether every fix kind a replaced fix applied is
	// confirmed on its device (Config.KindsConfirmed); a fix absent here is
	// not. purgeNames reads it again before each name.
	kinds map[string]kindsVerdict
	// seen is, by fix id, whether the server's direct play of the fix's own
	// copy is on record (Config.CopySeenDirect); a fix absent here is not.
	// purgeNames reads it again before each name.
	seen map[string]bool
	// device and deviceName word an open complaint's reason
	// (complaintDevices): the device of a fix's complaint that names none, by
	// fix id, and each device's name, by device id.
	device, deviceName map[string]string
	// explain asks the plan for every rule's answer on each held original
	// (purge.Input.Explain): a list a person reads.
	explain bool
}

// kindsVerdict is one answer of Config.KindsConfirmed.
type kindsVerdict struct {
	ok  bool
	why string
}

// readHeld is the planner's read of a held original's film and link count
// (heldread_*.go); a test may replace it.
var readHeld = heldOnDisk

// PurgePlan lists every hidden name the journal accounts for, each with its
// state and reason. It changes nothing in the library; it may record on a fix
// that its copy was superseded unseen (purgeItems).
func (w *Worker) PurgePlan() ([]purge.Candidate, error) {
	if w.cfg.Journal == nil {
		return nil, errNoJournal
	}
	s := w.purgeSetup(true)
	s.explain = true
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.purgeItems(s)
}

// PurgeDates is when each undone copy's hidden names become eligible, by fix
// id: the eligible_at of the fix's names the plan lists as eligible or
// waiting. A fix whose names a person decides, are kept or are gone has no
// date. Unlike PurgePlan it asks no root's probe (a probe only holds a name
// back, it does not move the date). It changes nothing in the library; it
// may record on a fix that its copy was superseded unseen (purgeItems). Without a
// journal nothing was ever undone, so it is empty.
func (w *Worker) PurgeDates() (map[string]time.Time, error) {
	out := map[string]time.Time{}
	if w.cfg.Journal == nil {
		return out, nil
	}
	s := w.purgeSetup(false)
	w.mu.Lock()
	items, err := w.purgeItems(s)
	w.mu.Unlock()
	if err != nil {
		return nil, err
	}
	for _, c := range items {
		if c.FixID == "" || c.EligibleAt.IsZero() || (c.State != purge.Eligible && c.State != purge.Waiting) {
			continue
		}
		if c.EligibleAt.After(out[c.FixID]) {
			out[c.FixID] = c.EligibleAt
		}
	}
	return out, nil
}

// Purge is a person's run of the retention purge; see the file comment.
// planHash is purge.PlanHash of the list that person saw: the run acts only on
// those names, and is refused with ErrPurgeChanged when the list is no longer
// the same. A refusal before any name is touched comes back as an error; a
// run that acted returns nil and says in PurgeRun what it removed, and why it
// stopped.
func (w *Worker) Purge(ctx context.Context, planHash string) (PurgeRun, error) {
	switch {
	case w.cfg.Disabled:
		return PurgeRun{}, ErrPurgeOff
	case w.cfg.Journal == nil || w.cfg.Swapper == nil:
		return PurgeRun{}, errNoJournal
	}
	if !w.purging.TryLock() {
		return PurgeRun{}, ErrPurgeRunning
	}
	defer w.purging.Unlock()
	// Placements an earlier run left unfinished first: an open purge or undo
	// is ended before any name is planned.
	w.Replay()

	run := PurgeRun{At: w.clock.Now(), Acted: []PurgeAction{}}
	s := w.purgeSetup(true)
	finish := func(err error) (PurgeRun, error) {
		s.explain = true // the list the person is shown after the run
		w.mu.Lock()
		items, perr := w.purgeItems(s)
		w.mu.Unlock()
		run.Items = items
		if err == nil && perr != nil {
			err = perr
		}
		if run.Removed > 0 || run.Conflict {
			w.cfg.Logf("purge: %d name(s) removed, %s freed, conflict %t", run.Removed, gb(run.FreedBytes), run.Conflict)
		}
		return run, err
	}
	if b, why := w.purgeBusy(ctx); b {
		detail := "something is playing on the media server"
		if why == analysis.WaitUnreachable {
			detail = "the media server does not answer, so whether something plays is not known"
		}
		run.Waiting = &Waiting{Reason: why, Detail: detail, Since: run.At}
		return finish(fmt.Errorf("%w: %s", ErrPurgeWaiting, detail))
	}

	w.mu.Lock()
	shown, err := w.purgeItems(s)
	w.mu.Unlock()
	if err != nil {
		return finish(err)
	}
	if purge.PlanHash(shown) != planHash {
		return finish(ErrPurgeChanged)
	}
	return finish(w.purgeNames(ctx, &run, s, purge.EligibleNames(shown), ""))
}

// purgeNames acts on the eligible names in allowed, one at a time, each chosen
// under the worker's lock (see the file comment for the one purge that runs
// outside it), at most PurgeMaxNames of them, and stops at the first
// conflict, refusal or failure, or when something starts playing. Before each
// name it reads the library's placement settings again: a retention raised
// since s was read, or (on an automatic run by consent) the consent withdrawn
// or given anew, stops the run before that name (PurgeStopSettingsChanged),
// and settings it cannot read stop it as failed. by is journaled with every
// name ("" for a person's run). What it did is in run; the error is a
// database failure that ended it.
func (w *Worker) purgeNames(ctx context.Context, run *PurgeRun, s purgeSetup, allowed map[string]bool, by string) error {
	tried := map[string]bool{}
	for len(run.Acted) < PurgeMaxNames {
		if len(run.Acted) > 0 && !untried(allowed, tried) {
			// Every name was acted on: a request that ended meanwhile (a
			// person's whole read outlives it) did not stop the run.
			break
		}
		if ctx.Err() != nil {
			run.Stopped, run.StopCode = "the request ended before the run did", PurgeStopRequestEnded
			break
		}
		// The idle rule holds for every name, not only the first: a run
		// stops as soon as something starts playing (spec §2.10, O4). Only
		// while a name the person saw is still to be acted on.
		if len(run.Acted) > 0 && untried(allowed, tried) {
			if b, why := w.purgeBusy(ctx); b {
				detail, code := "something started playing", PurgeStopPlaying
				if why == analysis.WaitUnreachable {
					detail, code = "the media server stopped answering, so whether something plays is not known", PurgeStopUnreachable
				}
				run.Waiting = &Waiting{Reason: why, Detail: detail, Since: w.clock.Now()}
				run.Stopped, run.StopCode = detail+"; the rest waits for the next run", code
				break
			}
		}
		// Read outside the worker's lock, as purgeSetup reads them.
		settings := w.settingsNow()
		s.problem, s.problemErr = w.problemsNow()
		s.kinds = w.kindsNow()
		s.seen = w.seenNow()
		w.mu.Lock()
		items, err := w.purgeItems(s)
		if err != nil {
			w.mu.Unlock()
			run.Stopped, run.StopCode = err.Error(), PurgeStopFailed
			return err
		}
		if stop, code := problemStop(s, items, tried, allowed); stop != "" {
			w.mu.Unlock()
			w.cfg.Logf("purge: %s", stop)
			run.Stopped, run.StopCode = stop, code
			return nil
		}
		c, ok := nextEligible(items, tried, allowed)
		if !ok {
			w.mu.Unlock()
			break
		}
		if stop, code := w.settingsChanged(s, settings, run, c); stop != "" {
			w.mu.Unlock()
			w.cfg.Logf("purge: %s", stop)
			run.Stopped, run.StopCode = stop, code
			return nil
		}
		tried[c.Name] = true
		jobID := c.Job + "-purge-" + w.cfg.NewID()
		sc := c.Swap()
		sc.By = by
		if by != "" && c.Kind == swap.PurgeReleasedOriginal {
			// An automatic run removes it on a person's request, not on the
			// library's standing consent: the journal says so.
			sc.By = ReleasedBy
		}
		var got swap.Record
		var stages []fix.StageTime
		playing := "" // why the read below was stopped for playback, or ""
		// Why the re-read after the read refused the purge, and its stop code.
		recheck, recheckCode := "", ""
		if readsWhole(c.Kind) {
			// An undone copy's last name may be read whole before its unlink
			// (a reboot renumbered it: swap/purge_drift.go), and a held
			// original's copy at the library name always is
			// (swap.Swapper.Purge), minutes on a film. The worker's lock is
			// not held across that: no other path of the worker writes those
			// names, two purge runs never interleave (w.purging), and the next
			// name's plan is built again under the lock. Playback, or the
			// service stopping, stops the read with nothing removed.
			w.beginPurgeRead(c)
			w.mu.Unlock()
			// A person's run comes from a request: the read must not end
			// when the client stops waiting (the CLI gives up after 5
			// minutes, a film reads for longer), as the unlink did not
			// before. An automatic run's context is the service's.
			base := ctx
			if by == "" {
				base = context.WithoutCancel(ctx)
			}
			rctx, cancel := context.WithCancel(base)
			sc.Ctx = rctx
			// What the name was chosen on is read again after the read,
			// right before the unlink: a consent withdrawn, a retention
			// raised, a problem reported or a kind no longer confirmed
			// during it keeps the name.
			sc.Recheck = func() string {
				recheck, recheckCode = w.recheckAfterRead(s, run, c)
				return recheck
			}
			watched := w.watchPurgeRead(rctx, cancel)
			began := w.clock.Now()
			got, err = w.cfg.Swapper.Purge(jobID, sc)
			if c.Kind == swap.PurgeHeldOriginal {
				stages = []fix.StageTime{{Name: PurgeStageRecheck, Seconds: max(0, w.clock.Now().Sub(began).Seconds())}}
			}
			cancel()
			playing = <-watched
			w.mu.Lock()
			w.endPurgeRead()
			w.mu.Unlock()
		} else {
			got, err = w.cfg.Swapper.Purge(jobID, sc)
			w.mu.Unlock()
		}

		act := PurgeAction{Item: c, JobID: got.JobID, Note: got.Note, Stages: stages}
		stop, code := "", ""
		switch {
		case playing != "" && errors.Is(err, swap.ErrPurgeRefused):
			// The idle rule, inside one name: nothing was removed, and the
			// rest waits for the next run.
			act.Outcome, act.Note = PurgeRefused, err.Error()
			detail, why := "something started playing", PurgeStopPlaying
			if playing == analysis.WaitUnreachable {
				detail, why = "the media server stopped answering, so whether something plays is not known", PurgeStopUnreachable
			}
			run.Waiting = &Waiting{Reason: playing, Detail: detail, Since: w.clock.Now()}
			read := c.Name
			if c.Kind == swap.PurgeHeldOriginal {
				read = "the copy of " + c.Name
			}
			stop, code = detail+" while "+read+" was read whole; nothing was removed, the rest waits for the next run", why
		case got.State == swap.StateDone:
			act.Outcome = PurgeGone
			if swap.PurgeRemoved(got) {
				act.Outcome = PurgeRemoved
				run.Removed++
				if c.Kind != swap.PurgeSecondName { // a second name frees nothing: the copy's last name holds the data
					run.FreedBytes += c.Size
				}
			}
			if err != nil {
				// Removed on disk; only the journal's last write failed. The
				// next start finds the name gone and records the job done.
				act.Note = err.Error()
				stop, code = "the local database failed after a name was removed: "+err.Error(), PurgeStopFailed
			}
		case errors.Is(err, fsops.ErrNameGone):
			act.Outcome, act.Note = PurgeGone, err.Error()
		case errors.Is(err, swap.ErrPurgeDelayed):
			act.Outcome, act.Note = PurgeDelayed, err.Error()
		case errors.Is(err, swap.ErrConflict):
			act.Outcome, run.Conflict = PurgeConflict, true
			act.Note = err.Error()
			code = PurgeStopConflict
			stop = "the name " + c.Name + " no longer holds the " + PurgedWhat(c.Kind) + " the journal recorded; nothing was removed there, and a person decides before any purge of it"
			switch {
			case strings.Contains(err.Error(), swap.NotOnItsDisk):
				stop = "the " + PurgedWhat(c.Kind) + " " + c.PoolName() + " or the film's file is on another disk of the pool than its job left it; " +
					"nothing was removed, and a person decides before any purge of it"
			case strings.Contains(err.Error(), swap.VisibleNotCopy):
				stop = "the film's visible file is not the verified copy any more, so the " + PurgedWhat(c.Kind) + " " + c.Name +
					" was kept; a person decides before any purge of it"
			case swap.CopyConflict(err.Error()):
				// The copy failed its re-proof: the original is the good file.
				stop = "the copy at the film's name could not be proven to be the verified copy (its full SHA-256 " +
					"differs, was never recorded, or could not be read), so the " + PurgedWhat(c.Kind) + " " + c.Name +
					" was kept; look at the copy, and a person decides before any purge of the original"
			}
		case errors.Is(err, swap.ErrPurgeRefused) && recheck != "":
			act.Outcome = PurgeRefused
			stop, code = recheck+"; "+c.Name+" was read whole and then kept, nothing was removed", recheckCode
		case errors.Is(err, swap.ErrPurgeRefused):
			act.Outcome = PurgeRefused
			stop, code = "the purge of "+c.Name+" was refused: "+err.Error(), PurgeStopRefused
		default:
			act.Outcome = PurgeFailed
			if err == nil {
				err = fmt.Errorf("the purge of %s ended %s", c.Name, got.State)
			}
			act.Note, stop, code = err.Error(), err.Error(), PurgeStopFailed
		}
		if act.Outcome != PurgeDelayed || by == "" {
			// An automatic run meets a delayed name at every turn; only a
			// person's run tells of it each time.
			w.cfg.Logf("purge: %s %s: %s", c.Name, act.Outcome, act.Note)
		}
		run.Acted = append(run.Acted, act)
		if stop != "" {
			run.Stopped, run.StopCode = stop, code
			return nil
		}
	}
	if run.Stopped == "" && len(run.Acted) == PurgeMaxNames {
		run.Stopped = fmt.Sprintf("a run acts on at most %d names; run it again for the rest", PurgeMaxNames)
		run.StopCode = PurgeStopCap
	}
	return nil
}

// recheckAfterRead reads again, after a purge's long read of c and right
// before its unlink, everything c was chosen on that a person may change
// meanwhile: the library's consent and retention (settingsChanged), an
// unanswered "something was wrong" or regression for an original's copy
// (problemHold), and for a held original its fix record (an open complaint
// about the copy, an undo, the copy found superseded unseen), whether every
// kind its fix applied is still confirmed, and whether a direct play of the
// copy is still on record. It returns why c must stay, and the run's stop
// code, or "" when nothing changed. Anything it cannot read keeps c. The caller does not hold
// w.mu.
func (w *Worker) recheckAfterRead(s purgeSetup, run *PurgeRun, c purge.Candidate) (string, string) {
	if stop, code := w.settingsChanged(s, w.settingsNow(), run, c); stop != "" {
		return stop, code
	}
	now := s
	now.problem, now.problemErr = w.problemsNow()
	if why := problemHold(now, c); why != "" {
		if now.problemErr != nil {
			return why, PurgeStopFailed
		}
		return "a problem was reported with the copy of " + c.Name + ` ("something was wrong") while it was read; ` +
			"the original stays until " + problemUntil(c), PurgeStopProblemReported
	}
	if c.Kind == swap.PurgeHeldOriginal {
		// The fix record itself: a complaint about the copy, an undo, or the
		// copy found superseded unseen during the read keeps the original.
		rec, ok, err := w.cfg.Store.Fix(c.FixID)
		switch {
		case err != nil:
			return "the fix record of " + c.Name + " could not be read again after the read (" + err.Error() + ")", PurgeStopFailed
		case !ok:
			return "the fix record of " + c.Name + " is gone", PurgeStopFailed
		case len(rec.OpenComplaints()) > 0:
			return "the copy of " + c.Name + ` was reported "something was wrong" while it was read; ` +
				"the original stays until a person dismisses that complaint", PurgeStopProblemReported
		case rec.State != StateDone:
			return fmt.Sprintf("the fix of %s is %s now, no longer done; the original stays", c.Name, rec.State), PurgeStopRefused
		case !rec.SupersededUnseenAt.IsZero():
			return "the copy of " + c.Name + " was found superseded before it was seen playing; the original is kept for good", PurgeStopRefused
		}
		v, ok := w.kindsNow()[c.FixID]
		if !ok || !v.ok {
			why := v.why
			if why == "" {
				why = purge.KindsNotRead
			}
			return "whether this fix's kind is confirmed on its device changed while the copy was read (" + why + ")",
				PurgeStopRefused
		}
		if !copySeen(w.seenNow(), rec) {
			return "a direct play of the copy of " + c.Name + " is no longer on record; the original stays", PurgeStopRefused
		}
	}
	return "", ""
}

// rootSettings is one library's placement settings as a run reads them again
// before each name: its retention days and when its purge consent was given
// (nil without it), or why they could not be read.
type rootSettings struct {
	paused  bool // its held originals stay
	days    int
	consent *PurgeConsent
	err     error
}

// settingsNow reads every configured root's placement settings, by the root
// as configured; nil without a placement source. The caller does not hold
// w.mu (the read may reach the database).
func (w *Worker) settingsNow() map[string]rootSettings {
	if w.cfg.Placement == nil {
		return nil
	}
	out := map[string]rootSettings{}
	for _, r := range w.cfg.Roots {
		r = filepath.Clean(r)
		ps, err := w.cfg.Placement(r)
		if err != nil {
			out[r] = rootSettings{err: err}
			continue
		}
		rs := rootSettings{days: ps.RetentionDays, paused: w.originalsPaused(ps)}
		if c, ok := w.purgeConsentOf(ps); ok {
			rs.consent = &c
		}
		out[r] = rs
	}
	return out
}

// settingsChanged says why the run must stop before c, and the stop code, or
// "" when it may go on. It compares the settings read now with what the run
// acts under: the retention days of s (an undone copy's or held name's age
// rule; an original a person asked to delete is due at once and has none),
// and on an automatic run by consent the consent it journals (run.Consent).
// Settings it needs and cannot read stop the run as failed.
func (w *Worker) settingsChanged(s purgeSetup, now map[string]rootSettings, run *PurgeRun, c purge.Candidate) (string, string) {
	if w.cfg.Placement == nil {
		return "", "" // nothing was read when the run was planned either
	}
	root, ok := rootOf(c.PoolName(), w.cfg.Roots)
	if !ok {
		return "", "" // purgeItems holds such a name back; it is never eligible
	}
	needConsent := run.Consent != nil && run.Root == root
	needDays := c.Kind != swap.PurgeReleasedOriginal
	if !needConsent && !needDays {
		return "", ""
	}
	cur, read := now[root]
	switch {
	case !read || cur.err != nil:
		why := "not read"
		if cur.err != nil {
			why = cur.err.Error()
		}
		return "the settings of the library " + root + " could not be read again before the next name (" + why +
			"); nothing more was removed", PurgeStopFailed
	case c.Kind == swap.PurgeHeldOriginal && cur.paused:
		return originalsPausedWhy + "; nothing more was removed in the library " + root, PurgeStopSettingsChanged
	case needConsent && (cur.consent == nil || !cur.consent.Since.Equal(*run.Consent) || !cur.consent.covers(c.Kind)):
		return "the automatic purge consent of the library " + root + " was withdrawn or given anew during the run; " +
				"nothing more was removed there, the next run plans under the library's settings as they are now",
			PurgeStopSettingsChanged
	}
	if was, known := s.days[root]; needDays && (!known || cur.days > was) {
		return fmt.Sprintf("the retention period of the library %s was raised during the run (now %d days); nothing "+
			"more was removed there, the next run plans under the longer period", root, cur.days), PurgeStopSettingsChanged
	}
	return "", ""
}

// problemsNow reads which fixes have an unanswered "something was wrong"
// (Config.ProblemOpen); nil, nil without that source. The caller does not hold
// w.mu.
func (w *Worker) problemsNow() (map[string]bool, error) {
	if w.cfg.ProblemOpen == nil {
		return nil, nil
	}
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return nil, storeErr(err)
	}
	return w.cfg.ProblemOpen(recs)
}

// kindsNow asks Config.KindsConfirmed about every replaced fix: whether every
// kind its job applied is confirmed on its device now. nil without that
// source or when the records cannot be read: then no fix is confirmed. The
// caller does not hold w.mu (the answer reads the plans and devices).
func (w *Worker) kindsNow() map[string]kindsVerdict {
	if w.cfg.KindsConfirmed == nil {
		return nil
	}
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		w.cfg.Logf("purge: reading the fixes to ask whether their kinds are confirmed: %v", err)
		return nil
	}
	out := map[string]kindsVerdict{}
	for _, r := range recs {
		if r.State != StateDone || r.Result == nil || !r.Result.Replaced {
			continue
		}
		ok, why := w.cfg.KindsConfirmed(r)
		out[r.ID] = kindsVerdict{ok: ok, why: why}
	}
	return out
}

// seenNow asks Config.CopySeenDirect which fixes' copies the server saw
// playing directly; nil without that source or when it cannot be read: then
// no copy was seen. The caller does not hold w.mu.
func (w *Worker) seenNow() map[string]bool {
	if w.cfg.CopySeenDirect == nil {
		return nil
	}
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		w.cfg.Logf("purge: reading the fixes to ask whether their copies were seen playing: %v", err)
		return nil
	}
	seen, err := w.cfg.CopySeenDirect(recs)
	if err != nil {
		w.cfg.Logf("purge: whether the copies were seen playing could not be read (taken as not seen): %v", err)
		return nil
	}
	return seen
}

// markSupersededUnseen records on fix id that a plan found its copy
// superseded before it was ever seen playing (Record.SupersededUnseenAt): its
// held original is never deleted by the service from now on. Set once; a
// record that cannot be read or saved is logged, and the next plan tries
// again (the planner holds the original meanwhile). The caller holds w.mu.
func (w *Worker) markSupersededUnseen(c purge.Candidate) {
	rec, ok, err := w.cfg.Store.Fix(c.FixID)
	switch {
	case err != nil:
		w.cfg.Logf("purge: reading fix %s to record that its copy was superseded unseen: %v", c.FixID, err)
		return
	case !ok || !rec.SupersededUnseenAt.IsZero():
		return
	}
	rec.SupersededUnseenAt = w.clock.Now()
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		w.cfg.Logf("purge: recording that the copy of fix %s was superseded unseen: %v", c.FixID, err)
		return
	}
	w.cfg.Logf("purge: the copy of %q was superseded before it was seen playing; its original %s is kept for good",
		rec.Title, c.Name)
}

// problemHold is why an original stays because of an unanswered "something
// was wrong", or "" when none holds it. A copy's name is never held by it.
func problemHold(s purgeSetup, c purge.Candidate) string {
	switch {
	case PurgedWhat(c.Kind) != "original":
		return ""
	case s.problemErr != nil:
		return "whether a problem was reported with this copy could not be read (" + s.problemErr.Error() +
			"); the original stays until it can"
	case s.problem[c.FixID]:
		return ProblemOpenReason
	}
	return ""
}

// problemUntil ends "the original stays until ...": a held original waits for
// the question and for the complaint, which only a dismissal closes.
func problemUntil(c purge.Candidate) string {
	if c.Kind == swap.PurgeHeldOriginal {
		return "that question is answered and its complaint is dismissed"
	}
	return "that is answered"
}

// problemStop says why the run must stop, and the stop code, when an
// original the run may still act on (allowed, not tried) is held now by an
// unanswered "something was wrong" (or one that cannot be read) — set after
// the run's names were listed; "" otherwise.
func problemStop(s purgeSetup, items []purge.Candidate, tried, allowed map[string]bool) (string, string) {
	for _, c := range items {
		if !allowed[c.Name] || tried[c.Name] || problemHold(s, c) == "" {
			continue
		}
		if s.problemErr != nil {
			return "whether a problem was reported with a copy could not be read again before the next name (" +
				s.problemErr.Error() + "); nothing more was removed", PurgeStopFailed
		}
		return "a problem was reported with the copy of " + c.Name + ` ("something was wrong") during the run; ` +
			"its original stays until " + problemUntil(c) + ", and nothing more was removed", PurgeStopProblemReported
	}
	return "", ""
}

// untried reports whether a name in allowed has not been acted on yet.
func untried(allowed, tried map[string]bool) bool {
	for n := range allowed {
		if !tried[n] {
			return true
		}
	}
	return false
}

// nextEligible is the first eligible name this run has not acted on, among
// the names the person saw (allowed).
func nextEligible(items []purge.Candidate, tried, allowed map[string]bool) (purge.Candidate, bool) {
	for _, c := range items {
		if c.State == purge.Eligible && !tried[c.Name] && allowed[c.Name] {
			return c, true
		}
	}
	return purge.Candidate{}, false
}

// purgeSetup reads the roots' retention days and, with probe, asks each
// root's probe, outside the worker's lock (both may read the database or the
// disk).
func (w *Worker) purgeSetup(probe bool) purgeSetup {
	s := purgeSetup{days: map[string]int{}, held: map[string]string{}, paused: map[string]bool{}, consent: map[string]PurgeConsent{}}
	s.problem, s.problemErr = w.problemsNow()
	s.kinds = w.kindsNow()
	s.seen = w.seenNow()
	s.device, s.deviceName = w.complaintDevices()
	for _, r := range w.cfg.Roots {
		r = filepath.Clean(r)
		forms := []string{r}
		if real, err := filepath.EvalSymlinks(r); err == nil && real != r {
			forms = append(forms, real)
		}
		s.roots = append(s.roots, forms...)
		if w.cfg.Placement != nil {
			if ps, err := w.cfg.Placement(r); err != nil {
				w.cfg.Logf("purge: reading the placement settings of %s: %v", r, err)
			} else {
				for _, f := range forms {
					s.days[f] = ps.RetentionDays
				}
				s.paused[r] = w.originalsPaused(ps)
				if c, ok := w.purgeConsentOf(ps); ok {
					s.consent[r] = c
				}
			}
		}
		if !probe || w.cfg.Probe == nil {
			continue
		}
		switch caps, err := w.cfg.Probe(r); {
		case err != nil:
			s.held[r] = "the probe of this library root failed (" + err.Error() + "); the purge acts only on a root whose probe passed"
		case !caps.KeepBothAllowed():
			s.held[r] = "the probe of this library root found neither a no-replace rename nor link(2); the purge acts only on a root whose probe passed"
		}
	}
	return s
}

func (w *Worker) originalsPaused(ps placement.Settings) bool {
	return w.cfg.OriginalsPaused != nil && w.cfg.OriginalsPaused(ps)
}

// originalsPausedWhy is why a held original stays after a no.
const originalsPausedWhy = "you answered no to replacing files, so originals kept from before stay"

// purgeItems builds the plan and holds back every eligible name on a root
// the setup holds or a fix runs on now. The caller holds w.mu.
func (w *Worker) purgeItems(s purgeSetup) ([]purge.Candidate, error) {
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return nil, storeErr(err)
	}
	journal, err := w.cfg.Journal.Jobs(math.MaxInt32, "")
	if err != nil {
		return nil, storeErr(err)
	}
	items, err := purge.Plan(purge.Input{Journal: journal, Fixes: purgeFixes(recs, s), Roots: s.roots,
		RetentionDays: s.days, Now: w.clock.Now(), Exists: lexists, ReadHeld: readHeld, Explain: s.explain})
	if err != nil {
		return nil, err
	}
	// Conflict c on a copy never seen playing: the first plan that sees it
	// records it, and the original is kept for good. Every plan records it,
	// a read-only list or a dry run included; the automatic purge's look
	// builds one every CheckEvery (30 seconds by default) on every library,
	// with or without the purge consent and with fixes switched off
	// (autopurge.go, heldLook).
	for i, c := range items {
		if c.MarkSupersededUnseen {
			w.markSupersededUnseen(c)
			items[i].MarkSupersededUnseen = false
		}
	}
	running := ""
	if w.cur != nil {
		running, _ = rootOf(w.cur.rec.LocalPath, w.cfg.Roots)
	}
	for i, c := range items {
		if w.purgeName != "" && c.Name == w.purgeName {
			// Its purge record is open because this process is acting on it,
			// not because an earlier one stopped (the planner's reading).
			items[i].State, items[i].Reason = purge.Waiting, "the purge is reading this copy whole now, before its unlink"
			if c.Kind == swap.PurgeHeldOriginal {
				items[i].Reason = "the purge is reading the copy at the film's name whole now, before this original's unlink"
			}
			continue
		}
		if why := problemHold(s, c); why != "" && c.Kind == swap.PurgeHeldOriginal {
			// An unanswered question holds it too, also while the switch keeps
			// every held original: the list must not say it would be eligible.
			if c.Held != nil {
				c.Held.Fail(purge.RuleComplaint, why)
			}
			if c.Reason == purge.HeldPurgeOff {
				items[i].Reason = why
			}
		}
		if c.State != purge.Eligible {
			continue
		}
		root, ok := rootOf(c.PoolName(), w.cfg.Roots)
		switch {
		case !ok:
			items[i].State, items[i].Reason = purge.Waiting, "the name is not under a configured library root now"
		case s.held[root] != "":
			items[i].State, items[i].Reason = purge.Waiting, s.held[root]
		case problemHold(s, c) != "":
			items[i].State, items[i].Reason = purge.Waiting, problemHold(s, c)
		case c.Kind == swap.PurgeHeldOriginal && s.paused[root]:
			items[i].State, items[i].Reason, items[i].Due = purge.Waiting, originalsPausedWhy, true
		case root == running:
			items[i].Due = true
			items[i].State, items[i].Reason = purge.Waiting, fmt.Sprintf("%q is being fixed on this library root now; the purge waits until it ends", w.cur.rec.Title)
		}
	}
	return items, nil
}

// copySeen is whether a direct play of rec's own copy is on record: seen is
// Config.CopySeenDirect's answer (a fix absent from it was not seen). A
// sighting on the record itself counts too: seen may be older than rec, or
// empty because the decisions could not be read.
func copySeen(seen map[string]bool, rec Record) bool {
	return (rec.SeenDirect != nil || seen[rec.ID]) && rec.Remedy != RemedySRTSidecar
}

// purgeComplaints are rec's open complaints as the planner names them.
func purgeComplaints(rec Record, s purgeSetup) []purge.Complaint {
	var out []purge.Complaint
	for _, c := range rec.OpenComplaints() {
		dev := c.DeviceID
		if dev == "" {
			dev = s.device[rec.ID]
		}
		out = append(out, purge.Complaint{ID: c.ID, DeviceID: dev, Device: s.deviceName[dev], At: c.At})
	}
	return out
}

// purgeFixes is the fix records as the planner reads them, with whether each
// replaced fix's kinds are confirmed (s.kinds, by fix id; absent = not) and
// the open complaints about its copy.
//
// A copy's own direct play on record is only the server's recorded sighting
// of that copy playing directly (s.seen, Config.CopySeenDirect), never a
// person's "played right" alone (ConfirmedAt): a test passed on the answer
// with nothing seen is not one. An SRT sidecar has no copy of its own to be
// seen.
func purgeFixes(recs []Record, s purgeSetup) []purge.Fix {
	out := make([]purge.Fix, 0, len(recs))
	for _, r := range recs {
		f := purge.Fix{ID: r.ID, State: string(r.State), JobID: r.JobID(), UndoneAt: r.UndoneAt,
			Complaints:         purgeComplaints(r, s),
			SeenDirectPlay:     copySeen(s.seen, r),
			SupersededUnseenAt: r.SupersededUnseenAt}
		f.TestOpen = r.CanaryStatus() == CanaryWaiting
		if k, ok := s.kinds[r.ID]; ok {
			f.KindsConfirmed, f.KindsWhy = k.ok, k.why
		}
		if r.Result != nil {
			f.KeptCopy = r.Result.KeptCopy
		}
		if d := r.DeleteOriginal; d != nil && d.Stopped == "" {
			f.DeleteOriginalAt = d.At
		}
		out = append(out, f)
	}
	return out
}

// lexists is the planner's one read of the disk: whether a name is there.
func lexists(p string) (bool, error) {
	_, err := os.Lstat(p)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, err
}

// readsWhole reports whether the purge of a name of this kind may read a
// whole file before its unlink: an undone copy's last name, after a reboot
// renumbered it (swap/purge_drift.go), and a held original, whose copy at the
// film's library name is re-proven by its full SHA-256 every time.
func readsWhole(k swap.PurgeKind) bool {
	return k == swap.PurgeUndoneCopy || k == swap.PurgeUndoneCopyLinkOnly || k == swap.PurgeHeldOriginal
}

// watchPurgeRead checks for playback every CheckEvery while a purge reads a
// name whole, as a running fix does, and calls cancel when something plays
// (or the media server does not answer). The channel yields once, after ctx
// ends: the busy reason that cancelled it, or "".
func (w *Worker) watchPurgeRead(ctx context.Context, cancel context.CancelFunc) <-chan string {
	out := make(chan string, 1)
	go func() {
		for {
			tick, stop := w.clock.After(w.cfg.CheckEvery)
			select {
			case <-ctx.Done():
				stop()
				out <- ""
				return
			case <-tick:
				if b, why := w.purgeBusy(ctx); b && ctx.Err() == nil {
					cancel()
					out <- why
					return
				}
			}
		}
	}()
	return out
}

// beginPurgeRead marks c as read whole by the purge outside the worker's
// lock: no fix starts on its root (w.purgeRoot), the plan shows it in
// progress (w.purgeName), and no undo of its fix or of a film in its folder
// runs (purgeReading) until endPurgeRead. The caller holds w.mu.
func (w *Worker) beginPurgeRead(c purge.Candidate) {
	root, _ := rootOf(c.PoolName(), w.cfg.Roots)
	w.purgeRoot, w.purgeName, w.purgeFix = root, c.Name, c.FixID
}

// endPurgeRead clears beginPurgeRead's marks. The caller holds w.mu.
func (w *Worker) endPurgeRead() { w.purgeRoot, w.purgeName, w.purgeFix = "", "", "" }

// purgeReading reports whether the purge reads, outside the worker's lock,
// a name of fix id or of the film its publication pub placed: the same fix,
// or a name in the film's folder. The caller holds w.mu.
func (w *Worker) purgeReading(id string, pub swap.Record) bool {
	if w.purgeName == "" {
		return false
	}
	return (w.purgeFix != "" && w.purgeFix == id) || filepath.Dir(w.purgeName) == filepath.Dir(pub.Path)
}

// purgeRootNow is the library root on which the retention purge reads a file
// whole now (w.purgeRoot), or "".
func (w *Worker) purgeRootNow() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.purgeRoot
}
