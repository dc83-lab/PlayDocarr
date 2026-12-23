package fixqueue

// The automatic purge by consent
// (docs/decisions/2026-12-07-originals-choice-at-setup.md, item 2). A person
// who chose, for one library, how long the service keeps what it may delete
// gave the purge's consent in advance (placement AutoPurge): when a name on
// that library becomes eligible, the worker runs the same purge a person
// would run, for that library only. Every rule of a person's run stands:
// refused while fixes are off, the idle rule (one quiet check, QuietTurns in
// a row once playback was seen — before a run, between its names or by any
// other purge path: purgeBusy), the plan rebuilt under the worker's lock
// before each name, the library's consent and retention read again before
// each name (withdrawn or raised: the run stops there, PurgeStopSettingsChanged),
// the identity re-check in swap.Swapper.Purge, a name that
// still reports another link only delayed, at most PurgeMaxNames names a run,
// and a stop at the first conflict. Each removal is journaled with
// "automatic, consent given <date>". A conflict also holds every later
// automatic run until a person answers the decision it opens
// (Config.AutoPurgeHold); a conflict the journal holds without its decision
// (the process ended between the two writes) gets it at the next start or
// turn, and until that is made sure of every automatic run waits
// (Config.PurgeConflictsJournaled).
//
// Two things run by themselves, and only these. On a library with the
// consent: every name the purge may remove there (undone copies' hidden
// names, held originals) once its retention days have passed. On any
// library, with or without the consent: an original a person asked to delete
// ("Delete original") whose purge right after the exchange could not remove
// it (something started playing, a link appeared); it goes at the next quiet
// moment, journaled as ReleasedBy, because that person's request was the
// consent for it. Nothing else on a library without the consent is removed
// unless a person starts a run.

import (
	"context"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// AutoPurgeRetryAfter is how long a library waits for its next automatic run
// after one was refused or failed (the journal holds why); a conflict waits
// for a person instead.
const AutoPurgeRetryAfter = time.Hour

// PurgeConsent is what the purge may remove by itself on one library, and
// since when that consent acts.
type PurgeConsent struct {
	Since         time.Time
	UndoneCopies  bool
	HeldOriginals bool
}

// purgeConsentOf is the consent of a library with these settings.
func (w *Worker) purgeConsentOf(ps placement.Settings) (PurgeConsent, bool) {
	if !ps.AutoPurge || ps.AutoPurgeSince == nil || ps.AutoPurgeSince.IsZero() {
		return PurgeConsent{}, false
	}
	c := PurgeConsent{Since: *ps.AutoPurgeSince, UndoneCopies: true, HeldOriginals: true}
	if w.cfg.PurgeConsent != nil {
		c = w.cfg.PurgeConsent(ps)
	}
	return c, c.UndoneCopies || c.HeldOriginals
}

// covers: an automatic run by this consent may remove a name of this kind.
func (c PurgeConsent) covers(k swap.PurgeKind) bool {
	if k == swap.PurgeHeldOriginal {
		return c.HeldOriginals
	}
	return k == swap.PurgeReleasedOriginal || c.UndoneCopies
}

// ConsentBy is what the journal and the audit journal say of a name an
// automatic run removed: that no person started it, and when the consent it
// acts on was given.
func ConsentBy(since time.Time) string {
	return "automatic, consent given " + since.UTC().Format("2006-01-02")
}

// RunAutoPurge looks every CheckEvery for names an automatic run may remove,
// until ctx ends. It returns at once when there is no journal. With fixes
// switched off it removes nothing, but each look still builds the plan once
// (heldLook): that records a replaced copy superseded before it was seen
// playing, evidence that cannot be rebuilt later.
func (w *Worker) RunAutoPurge(ctx context.Context) {
	if w.cfg.Journal == nil {
		return
	}
	if !w.cfg.Disabled && w.cfg.Swapper != nil {
		w.Replay() // placements an earlier run left unfinished first
		// A conflict an earlier process journaled but did not ask about (it
		// stopped between the two writes) is asked about now, before any look.
		w.conflictsHeld()
	}
	for ctx.Err() == nil {
		w.autoPurgeTurn(ctx)
		c, stop := w.clock.After(w.cfg.CheckEvery)
		select {
		case <-ctx.Done():
		case <-c:
		}
		stop()
	}
}

// autoPurgeTurn is one look: for each library root with the consent, in the
// configured order, a run when one of its names is eligible and nothing
// plays. It returns the runs it made. A look that may run nothing (fixes off,
// no library with the consent and nothing a person asked to delete) still
// builds the plan once (heldLook).
func (w *Worker) autoPurgeTurn(ctx context.Context) []PurgeRun {
	if w.cfg.Journal == nil {
		return nil
	}
	if w.cfg.Disabled || w.cfg.Swapper == nil {
		w.heldLook(w.purgeSetup(false))
		return nil
	}
	// A first look without the probes: most turns find nothing eligible,
	// and then no probe and no media server is asked.
	s := w.purgeSetup(false)
	released := w.anyReleased() // also carries a finished exchange the fix missed into it
	if len(s.consent) == 0 && !released {
		w.heldLook(s)
		return nil
	}
	w.mu.Lock()
	items, err := w.purgeItems(s)
	w.mu.Unlock()
	if err != nil {
		w.cfg.Logf("automatic purge: reading the plan: %v", err)
		return nil
	}
	now := w.clock.Now()
	due := map[string]bool{}
	for root := range s.consent {
		if len(w.autoAllowed(items, root, s.consent[root])) > 0 && !now.Before(w.autoRetry[root]) {
			due[root] = true
		}
	}
	// An original a person asked to delete is due on any library: that
	// request was the consent for it.
	for _, c := range releasedNames(items) {
		if root, ok := rootOf(c.PoolName(), w.cfg.Roots); ok && !now.Before(w.autoRetry[root]) {
			due[root] = true
		}
	}
	if len(due) == 0 {
		return nil
	}
	// Every conflict the journal holds has its decision before the hold
	// below is read; one that cannot be made sure of holds the run itself.
	if w.conflictsHeld() != "" {
		return nil
	}
	if w.cfg.AutoPurgeHold != nil {
		if why := w.cfg.AutoPurgeHold(); why != "" {
			return nil // a person answers an earlier conflict first
		}
	}
	if !w.autoIdle(ctx) {
		return nil
	}
	if !w.purging.TryLock() {
		return nil // a person's run is going; the next turn looks again
	}
	defer w.purging.Unlock()
	w.Replay()

	var runs []PurgeRun
	s = w.purgeSetup(true)
	for _, root := range w.cfg.Roots {
		root = filepath.Clean(root) // as purgeSetup and rootOf key it
		if !due[root] {
			continue
		}
		var consent *time.Time
		if c, ok := s.consent[root]; ok {
			consent = &c.Since
		}
		if len(runs) > 0 {
			// Between two libraries the idle rule is asked again, and
			// playback an earlier run of this turn saw (it stopped there)
			// ends the turn even if it has stopped since: the next library
			// waits for the full quiet period like any other unlink.
			if w.autoSawPlayback() {
				break
			}
			if b, _ := w.purgeBusy(ctx); b {
				break
			}
		}
		run, ok := w.autoPurgeRoot(ctx, s, root, consent)
		if !ok {
			continue
		}
		runs = append(runs, run)
		if run.Conflict {
			break // a person answers before any other automatic run
		}
	}
	return runs
}

// heldLook builds the purge plan once for what building it records, and
// acts on nothing: a replaced copy found superseded (the film's name gone or
// holding another file) before it was seen playing is marked on its fix
// (purgeItems, Record.SupersededUnseenAt), so its held original is kept for
// good even if no library has the purge consent now, fixes are switched off
// or the exact copy comes back before anyone opens the list. It reads and
// records; it never unlinks.
func (w *Worker) heldLook(s purgeSetup) {
	w.mu.Lock()
	_, err := w.purgeItems(s)
	w.mu.Unlock()
	if err != nil {
		w.cfg.Logf("automatic purge: reading the plan for the held originals: %v", err)
	}
}

// autoPurgeRoot is one automatic run on root; false when, under the worker's
// lock, nothing on it was eligible any more. consent is when the library's
// purge consent was given; without it (nil) the run acts only on originals a
// person asked to delete. The caller holds w.purging.
func (w *Worker) autoPurgeRoot(ctx context.Context, s purgeSetup, root string, consent *time.Time) (PurgeRun, bool) {
	w.mu.Lock()
	items, err := w.purgeItems(s)
	w.mu.Unlock()
	if err != nil {
		w.cfg.Logf("automatic purge: reading the plan: %v", err)
		return PurgeRun{}, false
	}
	allowed := w.autoAllowed(items, root, s.consent[root])
	if len(allowed) == 0 {
		return PurgeRun{}, false
	}
	run := PurgeRun{At: w.clock.Now(), Acted: []PurgeAction{}, Root: root}
	if consent != nil {
		t := *consent
		run.Consent = &t
	}
	by := run.AutoBy()
	err = w.purgeNames(ctx, &run, s, allowed, by)
	w.mu.Lock()
	run.Items, _ = w.purgeItems(s)
	w.mu.Unlock()
	if err != nil && run.Stopped == "" {
		run.Stopped, run.StopCode = err.Error(), PurgeStopFailed
	}
	switch run.StopCode {
	case PurgeStopRefused, PurgeStopFailed:
		if w.autoRetry == nil {
			w.autoRetry = map[string]time.Time{}
		}
		w.autoRetry[root] = w.clock.Now().Add(AutoPurgeRetryAfter)
	}
	if run.Removed > 0 || run.Conflict || run.StopCode == PurgeStopRefused || run.StopCode == PurgeStopFailed {
		w.cfg.Logf("automatic purge (%s) on %s: %d name(s) removed, %s freed, conflict %t",
			by, root, run.Removed, gb(run.FreedBytes), run.Conflict)
		if w.cfg.OnAutoPurge != nil {
			w.cfg.OnAutoPurge(run)
		}
	}
	return run, true
}

// JournaledConflict is one purge conflict an automatic run left in the
// journal: a name that no longer held the file the journal recorded, where
// the run stopped and removed nothing. Config.PurgeConflictsJournaled makes
// sure a person is asked about each.
type JournaledConflict struct {
	// JobID is the purge job that stopped at the conflict.
	JobID string
	// FixID is the fix the name belongs to, read from the job whose name it
	// is; "" when that job id names none.
	FixID string
	Kind  swap.PurgeKind
	Name  string
	// By is what the journal says of the run: ConsentBy, or ReleasedBy.
	By string
	At time.Time
	// Note is the journal's reason for the conflict: a different file under
	// the hidden name, or (swap.VisibleNotCopy) the film's visible file no
	// longer the verified copy while the original is intact.
	Note string
}

// JournaledConflicts lists the purge conflicts automatic runs left in the
// journal, oldest first. A person's run (By "") is not among them: that
// person read the conflict in the run's result.
func (w *Worker) JournaledConflicts() ([]JournaledConflict, error) {
	if w.cfg.Journal == nil {
		return nil, nil
	}
	recs, err := w.cfg.Journal.Jobs(math.MaxInt32, swap.StateConflict)
	if err != nil {
		return nil, storeErr(err)
	}
	var out []JournaledConflict
	for _, r := range recs {
		if r.Op != swap.OpPurge || r.State != swap.StateConflict || r.By == "" {
			continue
		}
		fixID, _ := fixOfJob(swap.PublicationJob(r.Purges))
		out = append(out, JournaledConflict{JobID: r.JobID, FixID: fixID, Kind: r.Kind, Name: r.Path, By: r.By, At: r.UpdatedAt, Note: r.Note})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].JobID < out[j].JobID
	})
	return out, nil
}

// conflictsHeld hands every journaled conflict of an automatic run to
// Config.PurgeConflictsJournaled, which opens the decision a crash may have
// kept from being written. It returns why every automatic run waits — the
// journal or the decisions could not be read, or a decision not opened —
// and "" when each conflict has its decision (the decision itself then holds
// the runs, through Config.AutoPurgeHold). A reason is logged when it
// changes. Only the RunAutoPurge goroutine calls it.
func (w *Worker) conflictsHeld() string {
	if w.cfg.PurgeConflictsJournaled == nil {
		return ""
	}
	why := ""
	cs, err := w.JournaledConflicts()
	if err == nil {
		err = w.cfg.PurgeConflictsJournaled(cs)
	}
	if err != nil {
		why = "whether every purge conflict in the journal has its decision could not be made sure of (" + err.Error() +
			"); every automatic purge waits"
	}
	if why != w.conflictWhy && why != "" {
		w.cfg.Logf("automatic purge: %s", why)
	}
	w.conflictWhy = why
	return why
}

// fixOfJob is the fix id in an attempt's job id (id-attempt).
func fixOfJob(jobID string) (string, bool) {
	i := strings.LastIndexByte(jobID, '-')
	if i <= 0 {
		return "", false
	}
	return jobID[:i], true
}

// autoAllowed is the eligible names on root: the names an automatic run on
// that library may act on, as far as its consent goes; without one (the zero
// value), only the originals a person asked to delete.
func (w *Worker) autoAllowed(items []purge.Candidate, root string, consent PurgeConsent) map[string]bool {
	out := map[string]bool{}
	for _, c := range items {
		if c.State != purge.Eligible || !consent.covers(c.Kind) {
			continue
		}
		if r, ok := rootOf(c.PoolName(), w.cfg.Roots); ok && r == root {
			out[c.Name] = true
		}
	}
	return out
}

// anyReleased reports whether a fix holds a person's request to delete its
// original that the exchange carried out: the only names an automatic run
// acts on without a library's consent.
func (w *Worker) anyReleased() bool {
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return false
	}
	for _, r := range recs {
		d := r.DeleteOriginal
		if d == nil || d.Stopped != "" || r.State != StateDone || r.Result == nil {
			continue
		}
		if !r.Result.Replaced {
			var ok bool
			if r, ok = w.healDeleteOriginal(r.ID); !ok {
				continue
			}
		}
		if ex, err := lexists(r.Result.HeldOriginal); err != nil || ex {
			return true // still held (or not known): the plan decides
		}
	}
	return false
}

// healDeleteOriginal carries a delete-original exchange the journal holds
// finished into its fix when the fix does not show it: the service stopped
// between the exchange and the save of its outcome. Replay finishes only an
// unfinished job, so without this the fix would read not replaced and its
// held original would wait for a person's run. It returns the fix and
// whether its copy now holds the original's name.
func (w *Worker) healDeleteOriginal(id string) (Record, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, ok, err := w.cfg.Store.Fix(id)
	if err != nil || !ok || rec.DeleteOriginal == nil || rec.DeleteOriginal.Stopped != "" || rec.State != StateDone ||
		rec.Result == nil {
		return rec, false
	}
	if rec.Result.Replaced {
		return rec, true
	}
	later, ok, err := w.cfg.Journal.Job(swap.LaterReplaceJob(rec.JobID()))
	if err != nil || !ok || swap.ProofPending(later) { // an unmade try, older than the request
		return rec, false
	}
	switch later.State {
	case swap.StateDone, swap.StateExchanged, swap.StateConflict, swap.StateRefused:
	default:
		return rec, false // unfinished: the next start's replay finishes it
	}
	applyLaterReplace(&rec, later, nil)
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		w.cfg.Logf("delete original: saving fix %s: %v", rec.ID, err)
		return rec, false
	}
	w.cfg.Logf("delete original: fix %s: the journal's finished exchange (%s) is now on the fix", rec.ID, later.State)
	w.tellLostCopy(rec)
	return rec, rec.Result.Replaced
}

// autoIdle is the idle rule for an automatic run, as for a fix: one quiet
// check before the first run, QuietTurns in a row once playback (or a media
// server that does not answer) was seen, by this rule or by any purge path
// (purgeBusy), including inside a run.
func (w *Worker) autoIdle(ctx context.Context) bool {
	if b, _ := w.purgeBusy(ctx); b {
		return false
	}
	w.autoMu.Lock()
	defer w.autoMu.Unlock()
	w.autoQuiet++
	need := 1
	if w.autoSawBusy {
		need = w.cfg.QuietTurns
	}
	if w.autoQuiet < need {
		return false
	}
	w.autoQuiet, w.autoSawBusy = 0, false
	return true
}

// purgeBusy is busy for every purge path: playback (or no answer) seen
// anywhere a name could be unlinked resets the automatic purge's quiet
// checks, so its next unlink waits for QuietTurns quiet checks in a row
// again, as a fix waits after playback.
func (w *Worker) purgeBusy(ctx context.Context) (bool, string) {
	b, why := w.busy(ctx)
	if b {
		w.autoMu.Lock()
		w.autoQuiet, w.autoSawBusy = 0, true
		w.autoMu.Unlock()
	}
	return b, why
}

// autoSawPlayback reports whether playback was seen since the automatic
// purge's idle rule last let a run start.
func (w *Worker) autoSawPlayback() bool {
	w.autoMu.Lock()
	defer w.autoMu.Unlock()
	return w.autoSawBusy
}
