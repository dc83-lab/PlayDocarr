package fixqueue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// Errors a caller tells apart.
var (
	ErrNotFound  = errors.New("fixqueue: no such fix")
	ErrNotCanary = errors.New("fixqueue: this fix is not a canary waiting for confirmation")
)

// Refusal codes.
const (
	RefuseUnknownRemedy = "unknown_remedy"
	RefuseRemedyOff     = "remedy_off"         // this remedy is switched off, or a tool only it needs is missing
	RefuseNotApproved   = "lossy_not_approved" // a lossy remedy without a person's approval of the file
	// RefuseLibraryNotApproved: an additive remedy (the added audio track) in
	// a library whose add_audio_tracks approval is off.
	RefuseLibraryNotApproved = "library_not_approved"
	RefuseNoSourceID         = "no_source_id"
	RefusePath               = "path_refused"     // the path rules do not allow this file
	RefuseReportOnly         = "report_only"      // its library is set to report only
	RefusePreset             = "preset_disabled"  // its library's preset does not act in this version
	RefuseReadOnly           = "folder_read_only" // this service cannot create a file next to it
	// RefuseFilesystem: the library root's probe found neither rename without
	// replace nor link(2), so no copy can be published without risking a name.
	RefuseFilesystem = "filesystem_unsupported"
)

// Worker fixes one queued file at a time while the work settings allow it.
type Worker struct {
	cfg    Config
	off    []OffReason
	remOff []RemedyOff // remedies refused although fixes are on
	clock  analysis.Clock
	wake   chan struct{}

	// replayMu serialises the journal replay; replayed is set once a replay
	// read the journal and saved everything it settled, so it runs at most once
	// per process after that, and again after a failed read or save.
	replayMu sync.Mutex
	replayed bool
	// purging is held for a whole purge run, so two runs never interleave.
	purging sync.Mutex
	// bg counts the rescans running off the worker's path (rescan.go).
	bg sync.WaitGroup

	// mu guards the fields below and serialises queue changes: picking the
	// next job, Enqueue, Confirm and Stop.
	mu      sync.Mutex
	cur     *current
	waiting *Waiting
	unsaved *Record // a finished fix the store refused; nothing runs until it is saved
	// purgeRoot is the library root on which the retention purge reads a file
	// whole without holding mu (purge.go, readsWhole): no fix
	// starts there until it is cleared, as no purge acts on a root being fixed.
	purgeRoot string
	purgeName string // the name being read there, which the plan shows as in progress
	purgeFix  string // the fix whose name it is; no undo of it runs until it is cleared (UndoAs)
	// proofRoot is the library root on which a replace after seeding reads a
	// renumbered original and its copy whole without holding mu (laterproof.go):
	// no fix starts there until it is cleared.
	proofRoot string
	// seedingSent is when this process last sent a seeding notice
	// (seedingnotice.go); a restart forgets it, and the records' marks keep
	// it from sending anything twice.
	seedingSent time.Time

	// Only the Run goroutine touches these.
	quiet   int
	sawBusy bool
	// fixRoot is each queued fix's library root as the room check located it
	// (space.go); only the worker's own goroutine reads it.
	fixRoot map[string]string

	// autoMu guards the automatic purge's idle rule: the quiet checks in a
	// row, and whether playback (or a media server that did not answer) was
	// seen since its last run started. Every purge path that sees playback
	// resets them (purgeBusy), a person's run and a delete-original run too,
	// so the next automatic unlink waits for the full quiet period.
	autoMu      sync.Mutex
	autoQuiet   int
	autoSawBusy bool
	// Only the RunAutoPurge goroutine touches this: when a root whose last
	// automatic run was refused or failed is tried again.
	autoRetry map[string]time.Time
	// conflictWhy is the last reason conflictsHeld logged (RunAutoPurge
	// goroutine only), so a hold that lasts is logged once, not every turn.
	conflictWhy string

	// poolPending and poolOldest are what the pool visibility watcher last found
	// open (poolvisible.go). Guarded by mu.
	poolPending int
	poolOldest  time.Time
	// Only the RunPoolVisible goroutine touches these: its idle rule, and the
	// jobs already logged as pending for PoolVisibleSlow.
	visQuiet   int
	visSawBusy bool
	visSlow    map[string]bool
}

type current struct {
	rec     Record
	cancel  context.CancelFunc
	stopped bool // a person stopped it
	// cancelWhy is set when its plan was cancelled while it ran: it may
	// finish, but is not queued again if interrupted.
	cancelWhy string
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) After(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

func randomID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// New builds a worker; Status says why it is off when it is.
func New(cfg Config) *Worker {
	if cfg.Clock == nil {
		cfg.Clock = realClock{}
	}
	if cfg.CheckEvery <= 0 {
		cfg.CheckEvery = analysis.DefaultCheckEvery
	}
	if cfg.QuietTurns <= 0 {
		cfg.QuietTurns = analysis.DefaultQuietTurns
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.NewID == nil {
		cfg.NewID = randomID
	}
	if cfg.Swapper == nil && cfg.Journal != nil {
		cfg.Swapper = &swap.Swapper{Journal: journalErrs{cfg.Journal}, Audit: rebindLog(cfg.Logf)}
	}
	if cfg.Writable == nil {
		cfg.Writable = writableDir
	}
	if cfg.Probe == nil {
		cfg.Probe = fsops.Probe
	}
	if cfg.Identify == nil {
		cfg.Identify = fsops.Identify
	}
	if cfg.MemberLinks == nil {
		cfg.MemberLinks = fsops.MemberLinks
	}
	w := &Worker{cfg: cfg, clock: cfg.Clock, wake: make(chan struct{}, 1), remOff: remediesOff(cfg)}
	if cfg.Disabled {
		w.off = append(w.off, OffReason{Code: OffDisabled, Reason: "fixes are switched off (" + EnvFix + "=off)"})
	}
	if !cfg.ToolsReady {
		w.off = append(w.off, OffReason{Code: OffNoTools, Reason: "ffmpeg, dovi_tool, mkvmerge and mkvpropedit must all be installed"})
	}
	if len(cfg.Roots) == 0 {
		w.off = append(w.off, OffReason{Code: OffNoRoots, Reason: "no library root is configured (PLAYDOCARR_LIBRARY_ROOTS)"})
	}
	if !cfg.Disabled && len(cfg.Roots) > 0 {
		if err := analysis.PrepareScratch(cfg.Scratch, cfg.Roots); err != nil {
			w.off = append(w.off, OffReason{Code: OffScratch, Reason: err.Error()})
		}
	}
	// Asked even when switched off: the operator sees every reason at once.
	if len(cfg.Roots) > 0 {
		writable := false
		for _, r := range cfg.Roots {
			writable = writable || cfg.Writable(r)
		}
		if !writable {
			w.off = append(w.off, OffReason{Code: OffReadOnly,
				Reason: "no library root can be written by this service (mounted read-only?); file analysis works, fixes need a read-write mount"})
		}
	}
	return w
}

// On reports whether the worker runs at all.
func (w *Worker) On() bool { return len(w.off) == 0 }

// RemedyAvailable says whether this worker runs a remedy, and why not when
// it does not: unknown to this version, or switched off. Whether fixes are on
// at all is Status's question.
func (w *Worker) RemedyAvailable(remedy string) (code, why string) {
	if !known(remedy) {
		return RefuseUnknownRemedy, fmt.Sprintf("remedy %q is not available in this version", remedy)
	}
	for _, o := range w.remOff {
		if o.Remedy == remedy {
			return RefuseRemedyOff, o.Reason
		}
	}
	return "", ""
}

// Status reports whether the worker is on, what it fixes and why it waits.
func (w *Worker) Status() Status {
	w.mu.Lock()
	st := Status{On: w.On(), Off: append([]OffReason(nil), w.off...), RemediesOff: append([]RemedyOff(nil), w.remOff...)}
	if w.cur != nil && !w.cur.rec.StartedAt.IsZero() {
		st.Running = &Running{ID: w.cur.rec.ID, Title: w.cur.rec.Title, Since: w.cur.rec.StartedAt}
	}
	if w.waiting != nil {
		v := *w.waiting
		st.Waiting = &v
	}
	if w.poolPending > 0 {
		st.PoolVisibility = &PoolVisibility{Pending: w.poolPending, OldestSince: w.poolOldest,
			OldestSeconds: max(0, w.clock.Now().Sub(w.poolOldest).Seconds())}
	}
	w.mu.Unlock()
	if w.cfg.Work == nil {
		return st
	}
	if ws, err := w.cfg.Work(); err == nil {
		if recs, err := w.cfg.Store.Fixes(); err == nil {
			st.TonightBytes = tonightBytes(recs, work.OpenedAt(w.clock.Now(), ws), "")
		}
	}
	return st
}

// Records lists every fix in queue order.
func (w *Worker) Records() ([]Record, error) { return w.cfg.Store.Fixes() }

// Result returns one fix.
func (w *Worker) Result(id string) (Record, bool, error) { return w.cfg.Store.Fix(id) }

// CopyName is the file name a fix of this file would publish its copy under
// now: the same path rules, library label and naming a job uses. It writes
// nothing and does not check whether the library allows a fix.
func (w *Worker) CopyName(serverPath, kind string) (string, error) {
	local, err := w.cfg.Locate(serverPath)
	if err != nil {
		return "", err
	}
	root, ok := rootOf(local, w.cfg.Roots)
	if !ok {
		return "", errors.New("the file is not under a library root")
	}
	ps, err := w.cfg.Placement(root)
	if err != nil {
		return "", fmt.Errorf("reading the placement settings: %w", err)
	}
	sib, err := fix.SiblingPath(local, kind, ps.Label, ".mkv")
	if err != nil {
		return "", err
	}
	return filepath.Base(sib), nil
}

// LossyOriginalNote is what happens to the original of the file at
// serverPath if a lossy fix of it runs now, in the words a person reads
// before approving the loss (placement.LossyOriginalNote); "" when the
// original stays next to the copy.
func (w *Worker) LossyOriginalNote(serverPath string) (string, error) {
	local, err := w.cfg.Locate(serverPath)
	if err != nil {
		return "", err
	}
	root, ok := rootOf(local, w.cfg.Roots)
	if !ok {
		return "", errors.New("the file is not under a library root")
	}
	ps, err := w.cfg.Placement(root)
	if err != nil {
		return "", fmt.Errorf("reading the placement settings: %w", err)
	}
	note := placement.LossyOriginalNote(ps, replaceOpen())
	if note == "" {
		return "", nil
	}
	// A pool that cannot replace this file as the library is set gets a copy
	// side by side (memberDispatch). A probe that fails keeps the note.
	if caps, err := w.cfg.Probe(root); err == nil && ByMemberDisk(ps, caps) {
		if d, _, _ := memberDispatch(ps, caps); !d.member {
			return "", nil
		}
	}
	return note, nil
}

// Enqueue queues every target that is not queued, running or already fixed.
// One call is one batch: its first published copy is the canary.
func (w *Worker) Enqueue(targets []Target) (EnqueueResult, error) {
	return w.enqueue("", false, targets)
}

// EnqueuePlan queues a plan's approved targets in the batch named by the
// plan's id, so the plan has one canary however many calls queue its files.
// outsideWindow lets these fixes run outside the work window (a person
// allowed the plan to run now).
func (w *Worker) EnqueuePlan(planID string, outsideWindow bool, targets []Target) (EnqueueResult, error) {
	return w.EnqueueBatch(planID, planID, outsideWindow, targets)
}

// EnqueueBatch queues a plan's approved targets in a named batch of it (one
// kind of fix of the plan, say), so each batch has its own canary — or none,
// for targets marked NoCanary.
func (w *Worker) EnqueueBatch(planID, batch string, outsideWindow bool, targets []Target) (EnqueueResult, error) {
	if planID == "" || batch == "" {
		return EnqueueResult{Refused: []Refused{}}, errors.New("fixqueue: a plan needs an id and a batch")
	}
	return w.enqueueIn(planID, batch, outsideWindow, targets)
}

func (w *Worker) enqueue(planID string, outsideWindow bool, targets []Target) (EnqueueResult, error) {
	return w.enqueueIn(planID, planID, outsideWindow, targets)
}

func (w *Worker) enqueueIn(planID, batch string, outsideWindow bool, targets []Target) (EnqueueResult, error) {
	res := EnqueueResult{Refused: []Refused{}, FixIDs: map[string]string{}, Skipped: map[string]string{}}
	w.mu.Lock()
	defer w.mu.Unlock()
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return res, err
	}
	active, fixed := map[string]bool{}, map[string]bool{}
	for _, r := range recs {
		switch r.State {
		case StateQueued, StateRunning:
			active[r.SourceID] = true
		case StateDone:
			fixed[r.SourceID] = true
		}
	}
	if batch == "" {
		batch = w.cfg.NewID()
	}
	for _, r := range recs {
		if r.Batch == batch && endsBatch(r) {
			return res, ErrBatchEnded
		}
	}
	now := w.clock.Now()
	for _, t := range targets {
		code, why := w.RemedyAvailable(t.Remedy)
		switch {
		case t.SourceID == "":
			res.Refused = append(res.Refused, Refused{Title: t.Title, Code: RefuseNoSourceID, Reason: "the media server gave this file no source id"})
			continue
		case code != "":
			res.Refused = append(res.Refused, Refused{SourceID: t.SourceID, Title: t.Title, Code: code, Reason: why})
			continue
		case NeedsApproval(t.Remedy) && !approved(t.Approval):
			res.Refused = append(res.Refused, Refused{SourceID: t.SourceID, Title: t.Title, Code: RefuseNotApproved,
				Reason: approvalRefusal(t.Remedy)})
			continue
		case active[t.SourceID]:
			res.AlreadyQueued++
			res.Skipped[t.SourceID] = AlreadyQueuedCode
			continue
		case fixed[t.SourceID]:
			res.AlreadyFixed++
			res.Skipped[t.SourceID] = AlreadyFixedCode
			continue
		}
		if code, why, err := w.placementAllows(t.ServerPath, t.Remedy); err != nil {
			return res, err
		} else if code != "" {
			res.Refused = append(res.Refused, Refused{SourceID: t.SourceID, Title: t.Title, Code: code, Reason: why})
			continue
		}
		rec := Record{ID: w.cfg.NewID(), Batch: batch, SourceID: t.SourceID, ItemID: t.ItemID, Title: t.Title,
			Kind: t.Kind, ServerPath: t.ServerPath, Remedy: t.Remedy, State: StateQueued, QueuedAt: now,
			AnalysedSize: t.AnalysedSize, AnalysedModTime: t.AnalysedModTime, Approval: t.Approval, Grouping: t.Grouping,
			PlanID: planID, OutsideWindow: outsideWindow && planID != "", ExpiresAt: t.ExpiresAt,
			NoCanary: t.NoCanary, LapseUntilStart: t.LapseUntilStart, DeviceID: t.DeviceID,
			SubtitleTrack: t.SubtitleTrack}
		if err := w.cfg.Store.SaveFix(rec); err != nil {
			return res, err
		}
		active[t.SourceID] = true
		res.FixIDs[t.SourceID] = rec.ID
		res.Queued++
	}
	if res.Queued > 0 {
		res.Batch = batch
		w.nudge()
	}
	return res, nil
}

// Confirm records that a person saw the canary copy play directly on the
// device: the canary passed, and the rest of its batch may run.
func (w *Worker) Confirm(id string) (Record, error) { return w.ConfirmBy(id, CanaryByOwner) }

// ConfirmBy is Confirm with who settled it. Only a person settles a canary:
// CanaryByOwner (it played right) or CanaryByUntested (the rest goes without
// a test). Playback never passes one (decision F), so CanaryByPlayback is
// refused like any unknown settler. A canary somebody answered already is
// ErrNotCanary.
func (w *Worker) ConfirmBy(id, by string) (Record, error) {
	if by != CanaryByOwner && by != CanaryByUntested {
		return Record{}, fmt.Errorf("fixqueue: unknown canary settler %q", by)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, err := w.waitingCanary(id)
	if err != nil {
		return rec, err
	}
	if by == CanaryByOwner {
		rec.ConfirmedAt = w.clock.Now() // a person's word; an untested release confirms nothing
	}
	rec.CanaryState, rec.CanaryBy = CanaryPassed, by
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		return rec, err
	}
	w.nudge()
	return rec, nil
}

// Reject records that a person saw the canary copy fail to play directly:
// the canary failed and the rest of its batch is cancelled. The copy itself
// stays published (done) until someone undoes it; no other batch is touched.
// It returns the canary as stored and how many fixes were cancelled.
func (w *Worker) Reject(id string) (Record, int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, err := w.waitingCanary(id)
	if err != nil {
		return rec, 0, err
	}
	rec.CanaryState, rec.CanaryBy = CanaryFailed, CanaryByOwner
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		return rec, 0, err
	}
	n, err := w.cancelQueued(func(r Record) bool { return r.Batch == rec.Batch },
		"the first copy of this batch did not play directly on the device")
	if n > 0 {
		w.cfg.Logf("fixes: the first copy of batch %s did not play directly; %d queued fix(es) of the batch cancelled", rec.Batch, n)
	}
	return rec, n, err
}

// waitingCanary loads a published canary nobody has answered for yet. The
// caller holds w.mu.
func (w *Worker) waitingCanary(id string) (Record, error) {
	rec, ok, err := w.cfg.Store.Fix(id)
	if err != nil {
		return rec, err
	}
	if !ok {
		return rec, ErrNotFound
	}
	if !rec.AwaitsCanaryAnswer() {
		return rec, ErrNotCanary
	}
	return rec, nil
}

// Stop cancels every queued fix and stops the file being fixed; that attempt
// is recorded as failed ("stopped") and leaves nothing in the library. The
// cancelled records are kept. It returns how many fixes it ended.
func (w *Worker) Stop() (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cur != nil {
		// Marked first, so that cancelQueued does not also mark it as a
		// plan's cancel: a Stop ends the attempt itself (failed, "stopped").
		w.cur.stopped = true
	}
	n, err := w.cancelQueued(func(Record) bool { return true }, StoppedByPerson)
	if err != nil {
		return n, err
	}
	if w.cur != nil {
		w.cur.cancel()
		n++
	}
	w.nudge()
	return n, nil
}

// CancelBatch cancels the queued fixes of one batch (a plan). A fix of the
// batch that runs now is not interrupted: it finishes, as at any safe point.
// It returns how many fixes were cancelled.
func (w *Worker) CancelBatch(batch string) (int, error) {
	return w.CancelBatchFor(batch, "its plan was cancelled")
}

// CancelBatchFor is CancelBatch with the reason the cancelled records keep.
func (w *Worker) CancelBatchFor(batch, why string) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cancelQueued(func(r Record) bool { return r.Batch == batch }, why)
}

// CancelPlanFor cancels the queued fixes of every batch of one plan, with
// the reason they keep. A fix of the plan that runs now finishes.
func (w *Worker) CancelPlanFor(planID, why string) (int, error) {
	if planID == "" {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cancelQueued(func(r Record) bool { return r.PlanID == planID || r.Batch == planID }, why)
}

// CancelFixesFor cancels the named fixes that are still queued (a plan's
// lapsed items, a swapped test film), with the reason they keep.
func (w *Worker) CancelFixesFor(ids []string, why string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cancelQueued(func(r Record) bool { return set[r.ID] }, why)
}

// CancelQueuedFixes cancels those of the named fixes that are still queued
// and leaves one that has started alone (not even marked): the count tells
// the caller whether it was in time. A test swapped for another film uses it,
// since a test that started just before the swap must keep its place.
func (w *Worker) CancelQueuedFixes(ids []string, why string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cancelQueued(func(r Record) bool { return set[r.ID] && r.State == StateQueued }, why)
}

// AllowOutsideWindow lets the queued fixes of one batch (a plan a person let
// run now) start outside the work window. It returns how many it changed.
func (w *Worker) AllowOutsideWindow(batch string) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range recs {
		if r.Batch != batch || r.State != StateQueued || r.OutsideWindow {
			continue
		}
		r.OutsideWindow = true
		if err := w.cfg.Store.SaveFix(r); err != nil {
			return n, err
		}
		n++
	}
	if n > 0 {
		w.nudge()
	}
	return n, nil
}

// ErrNotRetryable: only a failed fix is queued again, only while no other fix
// of its file is queued, running or done, and never one whose replace left, or
// may have left, the original away from the film's name.
var ErrNotRetryable = errors.New("fixqueue: this fix cannot be queued again")

// Requeue queues a failed fix again in its own batch (a person's "retry").
// The record keeps its id and attempt count; a new attempt writes under a new
// job id. Its batch's canary rule applies as before.
func (w *Worker) Requeue(id string) (Record, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, ok, err := w.cfg.Store.Fix(id)
	switch {
	case err != nil:
		return rec, err
	case !ok:
		return rec, ErrNotFound
	case rec.State != StateFailed:
		return rec, fmt.Errorf("%w: it is %s, not failed", ErrNotRetryable, rec.State)
	case rec.Result != nil && (rec.Result.KeptCopy != "" || rec.Result.Sibling != ""):
		// As in settle: a copy the attempt left in place is never written a
		// second time; a person deals with the kept copy first.
		return rec, fmt.Errorf("%w: its last attempt left a copy in place", ErrNotRetryable)
	case rec.Result != nil && rec.Result.HeldOriginal != "":
		// A retry clears the result, the record of where the original is.
		return rec, fmt.Errorf("%w: its last attempt replaced the film and the original is held at %s", ErrNotRetryable, rec.Result.HeldOriginal)
	case rec.Result != nil && (rec.Result.OriginalAt != "" || rec.Result.OriginalUnsure):
		return rec, errOriginalAway(rec.Result.OriginalAt, rec.Result.OriginalUnsure)
	}
	// The journal decides even when the fix's result does not show it.
	if j, away, err := w.awayConflict(rec.JobID()); err != nil {
		return rec, err
	} else if away {
		return rec, errOriginalAway(swap.PoolName(j, j.OriginalAt), j.OriginalUnsure)
	}
	// A placement the journal still holds unfinished is this fix's to settle
	// at the next start (reflect); a new attempt now would race it.
	if w.cfg.Journal != nil {
		open, err := w.cfg.Journal.Unfinished()
		if err != nil {
			return rec, err
		}
		for _, j := range open {
			if fid, ok := fixIDOf(j.JobID); ok && fid == rec.ID {
				return rec, fmt.Errorf("%w: its last placement is unfinished; it is settled at the next start", ErrNotRetryable)
			}
		}
	}
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return rec, err
	}
	for _, r := range recs {
		if r.Batch == rec.Batch && endsBatch(r) {
			return rec, fmt.Errorf("%w: %v", ErrNotRetryable, ErrBatchEnded)
		}
	}
	for _, r := range recs {
		if r.ID != rec.ID && r.SourceID == rec.SourceID &&
			(r.State == StateQueued || r.State == StateRunning || r.State == StateDone) {
			return rec, fmt.Errorf("%w: another fix of this file is %s", ErrNotRetryable, r.State)
		}
	}
	rec.State, rec.Error, rec.Reason, rec.Result, rec.PlacementBegun = StateQueued, "", "", nil, false
	rec.QueuedAt, rec.StartedAt, rec.FinishedAt, rec.Seconds = w.clock.Now(), time.Time{}, time.Time{}, 0
	rec.Partial, rec.MemberPartial, rec.Candidate = "", nil, nil
	rec.Crashes, rec.Stops = 0, 0 // a person looked at it: the limits count afresh
	rec.DeleteOriginal = nil      // asked for the copy that was lost (correctAfterConflict), not for the next one
	rec.clearMeasures()
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		return rec, err
	}
	w.nudge()
	return rec, nil
}

// The restart limits: a fix whose attempts the service died during
// MaxCrashes times, or that designed stops ended MaxStops times without one
// attempt finishing, is failed with CrashLimitReason or StopLimitReason
// instead of being queued again. A file that crashes the service (or its
// tool) is otherwise retried at every start, for ever.
const (
	MaxCrashes = 3
	MaxStops   = 50
)

// CrashLimitReason and StopLimitReason are the errors of a fix the restart
// limits failed.
var (
	CrashLimitReason = fmt.Sprintf("stopped after %d interrupted attempts — the service stopped while it ran each time; "+
		"look at the log, then queue it again", MaxCrashes)
	StopLimitReason = fmt.Sprintf("stopped after %d attempts that never finished; queue it again when it can run for long enough", MaxStops)
)

// stopLimitError is StopLimitReason with what ended the last attempt.
func stopLimitError(last string) string {
	return StopLimitReason + ". What ended the last one: " + last
}

// PlacementAllows checks a file against the path rules and its library's
// preset as Enqueue would for this remedy (and, for an added audio track,
// against the library's approval of it): code is "" when the fix may write a
// copy next to it.
func (w *Worker) PlacementAllows(serverPath, remedy string) (code, why string, err error) {
	return w.placementAllows(serverPath, remedy)
}

// SourceState is the file's size and modification time now, as the worker
// compares them with what file analysis read before it starts a fix.
func (w *Worker) SourceState(serverPath string) (int64, time.Time, error) {
	local, err := w.cfg.Locate(serverPath)
	if err != nil {
		return 0, time.Time{}, err
	}
	fi, err := os.Stat(local)
	if err != nil {
		return 0, time.Time{}, err
	}
	return fi.Size(), fi.ModTime(), nil
}

// cancelQueued marks every queued record that match selects cancelled with
// why. The one running now is not interrupted: it is marked (CancelRequested)
// so that an interruption cancels it instead of queueing it again, unless a
// Stop already ends it. It wakes the worker, whose waiting reason may change.
// The caller holds w.mu.
func (w *Worker) cancelQueued(match func(Record) bool, why string) (int, error) {
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return 0, err
	}
	n, now := 0, w.clock.Now()
	for _, r := range recs {
		if w.cur != nil && w.cur.rec.ID == r.ID {
			// The running fix finishes; mark it so that an interruption
			// (playback, a restart) does not start it again.
			if match(w.cur.rec) && !w.cur.stopped && w.cur.cancelWhy == "" {
				w.cur.cancelWhy = why
				r.CancelRequested = why
				if err := w.cfg.Store.SaveFix(r); err != nil {
					return n, err
				}
			}
			continue
		}
		if r.State != StateQueued || !match(r) {
			continue
		}
		r.State, r.Reason, r.FinishedAt = StateCancelled, why, now
		if err := w.cfg.Store.SaveFix(r); err != nil {
			return n, err
		}
		w.dropKept(r.ID)
		n++
	}
	if n > 0 {
		w.nudge()
	}
	return n, nil
}

// placementAllows checks a file against the path rules and its library's
// preset; code is "" when a fix may write a copy next to it.
func (w *Worker) placementAllows(serverPath, remedy string) (code, why string, err error) {
	local, err := w.cfg.Locate(serverPath)
	if err != nil {
		return RefusePath, err.Error(), nil
	}
	_, _, code, why, err = w.placementFor(local, remedy)
	return code, why, err
}

// replaceGateShutForTests shuts the replace gate for this package's tests
// only, so that the shut gate stays proven as a way back: an unexported hook no
// env var, flag or setting reaches. Shipped code never sets it, so a release
// acts as placement.ReplaceGateOpen says.
var replaceGateShutForTests bool

// replaceOpen is the gate every replace path of the fix queue reads.
func replaceOpen() bool { return placement.ReplaceGateOpen && !replaceGateShutForTests }

// placementFor reads the settings of the library that holds local, a path
// the path rules already resolved, and checks them; the job then writes
// next to that same path. A KeepBothOnly remedy checks a library that
// replaces, behind an open gate, as side by side: that copy is never
// published in the original's place. An additive remedy (the added audio
// track) needs the library's own approval of it (AddAudioTracks). d is how a
// replacing library's fix publishes (memberdispatch.go).
func (w *Worker) placementFor(local, remedy string) (ps placement.Settings, d dispatch, code, why string, err error) {
	root, ok := rootOf(local, w.cfg.Roots)
	if !ok {
		return ps, d, RefusePath, "the file is not under a library root", nil
	}
	ps, err = w.cfg.Placement(root)
	if err != nil {
		return ps, d, "", "", fmt.Errorf("reading the placement settings: %w", err)
	}
	if Additive(remedy) && !ps.AddAudioTracks {
		return ps, d, RefuseLibraryNotApproved, "this library is not approved for added audio tracks; " +
			"the owner approves it in Settings → Libraries (add audio tracks)", nil
	}
	keepBoth := KeepBothOnly(remedy)
	preset := ps.Preset
	if keepBoth && preset.IsReplace() && replaceOpen() {
		preset = placement.SideBySide
	}
	switch preset {
	case placement.ReplaceKeep, placement.WaitOneLink:
		if !replaceOpen() {
			break
		}
		if !w.cfg.Writable(filepath.Dir(local)) {
			return ps, d, RefuseReadOnly, "this service cannot create a file in the film's folder (read-only mount or permissions)", nil
		}
		caps, err := w.cfg.Probe(root)
		if err != nil {
			return ps, d, "", "", fmt.Errorf("probing the library filesystem: %w", err)
		}
		switch {
		case caps.ReplaceAllowed():
			return ps, d, "", "", nil
		case ByMemberDisk(ps, caps):
			d, code, why = memberDispatch(ps, caps)
			return ps, d, code, why, nil
		}
		// Never a silent fallback to side by side (spec §2.13).
		return ps, d, RefuseFilesystem, "this library's filesystem refused the trial exchange (or both ways to publish a copy without " +
			"overwriting a name) in its probe, so the original cannot be replaced here; choose keep both (side by side) for it", nil
	case placement.SideBySide:
		if !w.cfg.Writable(filepath.Dir(local)) {
			return ps, d, RefuseReadOnly, "this service cannot create a file in the film's folder (read-only mount or permissions)", nil
		}
		caps, err := w.cfg.Probe(root)
		if err != nil {
			return ps, d, "", "", fmt.Errorf("probing the library filesystem: %w", err)
		}
		if !caps.KeepBothAllowed() {
			return ps, d, RefuseFilesystem, "this library's filesystem refused both ways to publish a copy without overwriting a name " +
				"(rename without replace and link) in its probe; it can only be report only here", nil
		}
		return ps, d, "", "", nil
	case placement.ReportOnly:
		return ps, d, RefuseReportOnly, "this library is set to report only; choose side by side for it in Settings → Libraries", nil
	}
	return ps, d, RefusePreset, fmt.Sprintf("the %s preset does not act in this version: only side by side is enabled until the replace acceptance test passes", ps.Preset), nil
}

// Wake makes the queue look at its next fix now rather than at its next turn.
func (w *Worker) Wake() { w.nudge() }

func (w *Worker) nudge() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Run works the queue until ctx ends; it returns at once when the worker is
// off. An attempt a dead process left running goes back to the queue first,
// and its scratch folder is removed.
func (w *Worker) Run(ctx context.Context) error {
	if !w.On() {
		return nil
	}
	// The journal first: an attempt that crashed mid-publish is finished
	// (or set aside) there before its record is looked at below. A database
	// error here (a full disk, a locked file) is retried with back-off; until
	// it passes no fix starts, and the status says why (WaitStartRecovery).
	if !w.recoverAtStart(ctx) {
		return nil
	}
	defer w.cfg.Lane.Unwant(LaneName)
	for ctx.Err() == nil {
		rec, local, size, ws, ok := w.ready(ctx)
		if !ok {
			continue
		}
		w.runNext(ctx, rec, local, size, ws)
		w.cfg.Lane.Release(LaneName)
	}
	return nil
}

// maxRecoveryWait caps the back-off between two tries of the start-up
// recovery.
const maxRecoveryWait = 10 * time.Minute

// recoverAtStart runs the journal replay and requeueInterrupted until both
// pass, waiting CheckEvery after the first failure and twice as long after
// each further one, up to maxRecoveryWait. It reports false when ctx ended
// first.
func (w *Worker) recoverAtStart(ctx context.Context) bool {
	delay := w.cfg.CheckEvery
	for {
		err := w.Replay()
		if err == nil {
			err = w.requeueInterrupted()
		}
		if err == nil {
			w.setWaiting("", "", time.Time{})
			return true
		}
		w.cfg.Logf("fixes: the queue could not be recovered at start: %v; no fix starts until it is, next try in %s", err, delay)
		w.setWaiting(WaitStartRecovery, "the queue could not be recovered at start: "+err.Error()+"; it is tried again", w.clock.Now().Add(delay))
		if !w.sleep(ctx, delay) {
			return false
		}
		delay = min(2*delay, maxRecoveryWait)
	}
}

func (w *Worker) requeueInterrupted() error {
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return err
	}
	for _, r := range recs {
		if r.State != StateRunning {
			continue
		}
		if dir, err := fix.ScratchDir(w.cfg.Scratch, r.JobID()); err == nil {
			os.RemoveAll(dir) // the attempt's own scratch folder, never a library path
		}
		if open, err := w.openReplace(r.JobID()); err != nil {
			return err
		} else if open {
			// Before anything else: the replay passed but left this replace open (a
			// filesystem error, or a directory sync swap leaves to the next start):
			// the next start settles it. A new attempt now would forget where the
			// original is, so nothing is changed.
			w.cfg.Logf("fixes: %s: the journal still holds the replace of its last attempt unfinished; it is left as it is until the next start settles it", r.ID)
			continue
		}
		done, ok, finish, err := w.publishedBeforeCrash(r)
		if err != nil {
			// The journal failed: nothing about this fix is decided; the
			// start-up recovery is tried again (recoverAtStart).
			return err
		}
		if ok {
			w.cfg.Logf("fixes: %s was published just before the service stopped; it is recorded as done", r.ID)
			err := w.cfg.Store.SaveFix(done)
			if finish != nil {
				outcome := "the fix was recorded as done; nothing moved"
				if err != nil {
					outcome = "the fix could not be recorded as done: " + err.Error()
				}
				if ferr := finish(outcome); ferr != nil {
					w.cfg.Logf("fixes: %s: the outcome of the rebind could not be journaled: %v", r.ID, ferr)
				}
			}
			if err != nil {
				return err
			}
			if w.cfg.OnFinish != nil {
				w.cfg.OnFinish(done)
			}
			w.afterPlacement(done, RescanAfterFix)
			continue
		}
		if j, away, err := w.awayConflict(r.JobID()); err != nil {
			return err
		} else if away {
			// The replace ended and the service stopped before the fix was
			// saved: a new attempt would forget where the original is.
			tell, err := w.reflect(j, nil)
			if err != nil {
				return err
			}
			if tell != nil {
				tell()
			}
			continue
		}
		if r.Partial != "" && w.replaceJournaled(r.JobID()) {
			// After an exchange the partial name holds the original itself:
			// never a leftover to discard, whatever the journal's state.
			w.cfg.Logf("fixes: %s: the journal holds a replace of this attempt; its partial name %s is left as it is", r.ID, r.Partial)
		} else if j, done := w.keepBothDone(r.JobID()); r.Partial != "" && done {
			// The journal says this attempt's copy was published, though its
			// name no longer holds it: the partial is no unfinished partial of
			// its own to discard (docs/decisions/2026-12-07-discard-own-partial.md).
			w.cfg.Logf("fixes: %s: the journal holds this attempt's copy as published, but %s no longer holds it; its partial name %s is left as it is", r.ID, j.Path, r.Partial)
		} else if r.Partial != "" {
			var removed bool
			var err error
			if r.MemberPartial != nil {
				removed, err = discardMemberLeftover(*r.MemberPartial)
			} else {
				removed, err = discardLeftover(r.Partial)
			}
			switch {
			case err != nil:
				// Partial is cleared below: the fix record keeps the name and
				// why, so the file is never lost from view.
				w.cfg.Logf("fixes: %s: the interrupted attempt's partial is left in place: %v", r.ID, err)
				r.LeftPartials = append(r.LeftPartials, LeftPartial{Path: r.Partial, Reason: leftPartialReason(err), At: w.clock.Now()})
			case removed:
				w.cfg.Logf("fixes: %s: removed the interrupted attempt's partial copy", r.ID)
			}
		}
		r.MemberPartial = nil // discarded, held by the journal, or named in LeftPartials
		failed := false
		switch {
		case r.CancelRequested != "":
			w.cfg.Logf("fixes: %s was interrupted after its plan was cancelled; it is not queued again", r.ID)
			r.State, r.Reason, r.FinishedAt = StateCancelled, r.CancelRequested, w.clock.Now()
			r.StartedAt, r.Partial, r.Candidate = time.Time{}, "", nil
		case r.Crashes+1 >= MaxCrashes:
			r.Crashes++
			w.cfg.Logf("fixes: %s failed: %s", r.ID, CrashLimitReason)
			r.State, r.Error, r.FinishedAt = StateFailed, CrashLimitReason, w.clock.Now()
			r.Partial, r.Candidate, r.LaterReplace = "", nil, nil
			r.PlacementBegun = w.replaceJournaled(r.JobID())
			failed = true
		default:
			r.Crashes++
			w.cfg.Logf("fixes: %s was interrupted (%d of %d); it is queued again", r.ID, r.Crashes, MaxCrashes)
			r.State, r.StartedAt, r.Partial, r.Candidate = StateQueued, time.Time{}, "", nil
		}
		if err := w.cfg.Store.SaveFix(r); err != nil {
			return err
		}
		if failed && w.cfg.OnFinish != nil {
			w.cfg.OnFinish(r) // told like any other failure: a notice and a decision to retry
		}
	}
	// What a stopped attempt kept stays only for a fix that runs again.
	w.sweepKept()
	return nil
}

// notePartialLeft appends a LeftPartial when err says an ended attempt could
// not discard its partial (fix.PartialLeftError) and the file is still there.
func (w *Worker) notePartialLeft(rec *Record, err error) {
	var pl *fix.PartialLeftError
	if !errors.As(err, &pl) || pl.Path == "" {
		return
	}
	if _, serr := os.Lstat(pl.Path); os.IsNotExist(serr) {
		return
	}
	w.cfg.Logf("fixes: %s: the attempt's partial is left in place: %v", rec.ID, pl.Err)
	rec.LeftPartials = append(rec.LeftPartials, LeftPartial{Path: pl.Path, Reason: leftPartialReason(pl.Err), At: w.clock.Now()})
}

// discardLeftover is fix.DiscardLeftover; a test seam.
var discardLeftover = fix.DiscardLeftover

// discardMemberLeftover is fix.DiscardMemberLeftover; a test seam.
var discardMemberLeftover = fix.DiscardMemberLeftover

// leftPartialReason says why an interrupted attempt's partial was not
// discarded, for the fix record.
func leftPartialReason(err error) string {
	const throughPool = "; a person decides, and removing it through the pool would remove that name on every member disk"
	switch {
	case fsops.BranchesUncounted(err):
		return "not removed: on this pool the member disks that hold the name could not be counted (" + err.Error() + ")" + throughPool
	case errors.Is(err, fsops.ErrBranches):
		return "not removed: on this mergerfs pool the name is not on exactly one member disk, so removing it would reach another disk's file (" + err.Error() + ")" + throughPool
	case errors.Is(err, fix.ErrClaimChanged):
		return "not removed: it is no longer a regular file with a single name (" + err.Error() + ")"
	default:
		return "not removed: " + err.Error()
	}
}

// publishedBeforeCrash: the attempt stored its verified candidate and the
// copy's final name holds exactly that file, so the publish happened and
// only the record of it was lost.
//
// finish is set when a reboot had renumbered the copy and a rebind recognised
// it (siblingPublished): the caller calls it with the outcome once the fix is
// saved, to journal the rebind's outcome note. err is a journal that could
// not take the rebind's note: nothing is decided about the fix.
func (w *Worker) publishedBeforeCrash(r Record) (Record, bool, func(string) error, error) {
	c := r.Candidate
	if c == nil {
		return r, false, nil, nil
	}
	published, finish, err := w.siblingPublished(r.JobID(), c)
	if err != nil || !published {
		return r, false, nil, err
	}
	res := &fix.Result{Sibling: c.Sibling, Report: c.Report, Media: c.Media}
	if r.MemberPartial != nil && filepath.Dir(c.Sibling) != filepath.Dir(r.LocalPath) {
		res.Sibling = r.LocalPath // a replace: c names it on the pool's disk
	}
	r.MemberPartial = nil
	if w.leftoverOfPublish(r.JobID(), c) {
		res.LeftoverPartial = c.Partial
	}
	w.noteReplaced(res, r.JobID())
	now := w.clock.Now()
	r.State, r.Result, r.FinishedAt, r.Candidate = StateDone, res, now, nil
	w.markCanary(&r)
	return r, true, finish, nil
}

// siblingPublished: the copy's final name holds the file the attempt
// published. Where the journal holds the attempt's keep-both, it decides: the
// record reached done and the sibling name is a regular file (read without
// following a symlink) with the journaled NewFile's device, inode and
// content. On the link route swap journals as NewFile the identity read under
// the sibling name, so a filesystem that gives a linked name its own inode
// (mergerfs 2.33) is recognised too. A keep-both not done, or whose sibling no
// longer holds that file, is not a publish. Only with no journaled keep-both
// is the claimed partial's inode under the sibling name the evidence.
//
// After a reboot that renumbered the copy's device or inode, a done keep-both
// is recognised by the swapper's rebind (swap.Swapper.RecognisePublished),
// whose audit note is journaled on the keep-both's own record before it
// answers; finish then journals the outcome note there. Nothing is moved or
// removed on that evidence: it only records a publish that happened. A
// journal that cannot take the rebind's note returns its error.
func (w *Worker) siblingPublished(jobID string, c *fix.Candidate) (bool, func(string) error, error) {
	j, ok := w.journaledKeepBoth(jobID)
	if !ok {
		return sameInode(c.Sibling, c.Dev, c.Ino), nil, nil
	}
	if j.State != swap.StateDone {
		return false, nil, nil
	}
	if holdsJournaled(c.Sibling, j.NewFile) {
		return true, nil, nil
	}
	rp, can := w.cfg.Swapper.(publishedRecogniser)
	if !can || c.Sibling == "" {
		return false, nil, nil
	}
	finish, ok, why, err := rp.RecognisePublished(j, c.Sibling)
	if err != nil {
		return false, nil, err
	}
	if !ok {
		w.cfg.Logf("fixes: %s: %s is not recognised as the published copy: %s", jobID, c.Sibling, why)
		return false, nil, nil
	}
	return true, finish, nil
}

// publishedRecogniser is the rebind of crash recovery (*swap.Swapper); a
// Swapper without it never recognises a renumbered copy.
type publishedRecogniser interface {
	RecognisePublished(done swap.Record, path string) (finish func(outcome string) error, ok bool, why string, err error)
}

// The production swapper must keep the rebind of crash recovery: a changed
// signature would silently make every renumbered copy unrecognised.
var _ publishedRecogniser = (*swap.Swapper)(nil)

// journaledKeepBoth: the journal's latest record of job jobID, when it is a
// keep-both.
func (w *Worker) journaledKeepBoth(jobID string) (swap.Record, bool) {
	if w.cfg.Journal == nil {
		return swap.Record{}, false
	}
	j, ok, err := w.cfg.Journal.Job(jobID)
	if err != nil || !ok || opName(j) != swap.OpKeepBoth {
		return swap.Record{}, false
	}
	return j, true
}

// keepBothDone: the journal holds the keep-both of attempt jobID done, so its
// partial was published (on the link route the partial name stays on disk as
// the copy's leftover) and is never an unfinished partial to discard.
func (w *Worker) keepBothDone(jobID string) (swap.Record, bool) {
	j, ok := w.journaledKeepBoth(jobID)
	return j, ok && j.State == swap.StateDone
}

// holdsJournaled: path is a regular file, read without following a symlink,
// on the journaled file's device and inode with its content.
func holdsJournaled(path string, journaled fsops.Identity) bool {
	if path == "" || journaled == (fsops.Identity{}) {
		return false
	}
	at, err := fsops.IdentifyOwned(path)
	return err == nil && at.Device == journaled.Device && at.Inode == journaled.Inode && at.SameContent(journaled)
}

// leftoverOfPublish: the keep-both publish of attempt jobID left the
// candidate's partial name on disk. Where the journal holds that keep-both,
// it decides (leftoverPartial: the name is a regular file with the journaled
// copy's content, whatever its inode). A replace leaves no partial of the
// copy behind. With no journaled publication to read, a partial that is the
// claimed file itself (same inode, one regular file) is the only evidence.
func (w *Worker) leftoverOfPublish(jobID string, c *fix.Candidate) bool {
	if w.cfg.Journal != nil {
		j, ok, err := w.cfg.Journal.Job(jobID)
		if err == nil && ok {
			return opName(j) == swap.OpKeepBoth && leftoverPartial(c.Partial, j.NewFile)
		}
	}
	return sameInode(c.Partial, c.Dev, c.Ino)
}

// openReplace: the journal holds a replace of the attempt jobID (its own, or
// the one that followed its side-by-side publish) unfinished.
func (w *Worker) openReplace(jobID string) (bool, error) {
	if w.cfg.Journal == nil {
		return false, nil
	}
	recs, err := w.cfg.Journal.Unfinished()
	if err != nil {
		return false, err
	}
	for _, j := range recs {
		if opName(j) == swap.OpReplace && swap.PublicationJob(j.JobID) == jobID {
			return true, nil
		}
	}
	return false, nil
}

// replaceJournaled: the journal holds a replace under job jobID, or cannot
// tell.
func (w *Worker) replaceJournaled(jobID string) bool {
	if w.cfg.Journal == nil {
		return false
	}
	r, ok, err := w.cfg.Journal.Job(jobID)
	return err != nil || (ok && opName(r) == swap.OpReplace)
}

// noteReplaced marks res as a replace when the journal's publication of job
// jobID is an exchange that put the copy under the original's name: Replaced,
// and where the original is (placeOriginal).
func (w *Worker) noteReplaced(res *fix.Result, jobID string) {
	if res == nil || w.cfg.Journal == nil {
		return
	}
	r, ok, err := w.cfg.Journal.Job(jobID)
	if err != nil || !ok || opName(r) != swap.OpReplace || (r.State != swap.StateDone && r.State != swap.StateExchanged) {
		return
	}
	res.Sibling, res.Replaced = swap.PoolName(r, r.Path), true
	placeOriginal(res, r)
}

func sameInode(path string, dev, ino uint64) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && fi.Mode().IsRegular() && uint64(st.Dev) == dev && uint64(st.Ino) == ino //nolint:unconvert
}

// ready waits one turn and reports whether the next file may start now. On
// true the worker holds the lane.
func (w *Worker) ready(ctx context.Context) (Record, string, int64, work.Settings, bool) {
	var ws work.Settings
	if err := w.saveUnsaved(); err != nil {
		w.setWaiting(WaitStore, err.Error(), time.Time{})
		w.sleep(ctx, w.cfg.CheckEvery)
		return Record{}, "", 0, ws, false
	}
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		w.cfg.Logf("fixes: reading the queue: %v", err)
		w.sleep(ctx, w.cfg.CheckEvery)
		return Record{}, "", 0, ws, false
	}
	rec, queued := next(recs)
	if rec == nil {
		w.cfg.Lane.Unwant(LaneName)
		if queued {
			w.setWaiting(WaitCanary, "the first copy of the batch waits for a person to confirm it plays directly", time.Time{})
		} else {
			w.setWaiting("", "", time.Time{})
		}
		select {
		case <-ctx.Done():
		case <-w.wake:
		}
		return Record{}, "", 0, ws, false
	}
	wait := func(reason, detail string, next time.Time) (Record, string, int64, work.Settings, bool) {
		w.cfg.Lane.Unwant(LaneName)
		w.setWaiting(reason, detail, next)
		w.sleep(ctx, w.cfg.CheckEvery)
		return Record{}, "", 0, ws, false
	}
	if ws, err = w.cfg.Work(); err != nil {
		return wait(WaitSettings, err.Error(), time.Time{})
	}
	now := w.clock.Now()
	pick := func(Record) bool { return true }
	if open, why, nextOpen := work.Open(now, ws); !open {
		// Outside the window only a fix a person let run now may start.
		pick = func(r Record) bool { return r.OutsideWindow }
		if rec, _ = nextWhere(recs, pick); rec == nil {
			return wait(WaitWindow, why, nextOpen)
		}
		// Even then, never through a blackout (a backup, a parity check).
		if black, why, next := work.InBlackout(now, ws); black {
			return wait(WaitWindow, why, next)
		}
	}
	// While the retention purge reads an undone copy whole on one library
	// root, no fix starts there; a fix on another root may.
	// The same while a replace after seeding reads a renumbered film and its copy.
	for _, reading := range []struct{ root, what string }{
		{w.purgeRootNow(), "the retention purge is reading an undone copy whole on this library root; the fix starts when it ends"},
		{w.proofRootNow(), "an original that finished seeding and its copy are being read whole on this library root, before the copy replaces it; the fix starts when that ends"},
	} {
		pr, was := reading.root, pick
		if pr == "" {
			continue
		}
		onPurgeRoot := func(r Record) bool {
			l, err := w.cfg.Locate(r.ServerPath)
			if err != nil {
				return false // refused below, as without a purge
			}
			root, ok := rootOf(l, w.cfg.Roots)
			return ok && root == pr
		}
		pick = func(r Record) bool { return was(r) && !onPurgeRoot(r) }
		if rec, _ = nextWhere(recs, pick); rec == nil {
			return wait(WaitPurgeReading, reading.what, time.Time{})
		}
	}
	if ws.LosslessConsent.Granted && !Lapsed(*rec, recs, now) {
		// The queue runs in waves that fit: a fix without room waits and the
		// next one that has it goes first.
		room, first := w.roomCheck(ws, recs), rec
		if why := room.short(*first); why != "" {
			was := pick
			if rec, _ = nextWhere(recs, func(r Record) bool { return was(r) && room.short(r) == "" }); rec == nil {
				return wait(WaitSpace, why, time.Time{})
			}
		}
	}
	if Lapsed(*rec, recs, now) {
		w.expire(*rec)
		return Record{}, "", 0, ws, false
	}
	if !ws.LosslessConsent.Granted {
		return wait(WaitConsent, "lossless fixes need the one-time consent (Settings → Schedule & storage)", time.Time{})
	}
	local, err := w.cfg.Locate(rec.ServerPath)
	if err != nil {
		w.refuse(*rec, err.Error())
		return Record{}, "", 0, ws, false
	}
	fi, err := os.Stat(local)
	if err != nil {
		w.fail(*rec, err.Error())
		return Record{}, "", 0, ws, false
	}
	if fi.Size() != rec.AnalysedSize || !fi.ModTime().Equal(rec.AnalysedModTime) {
		w.refuse(*rec, fix.ErrChanged.Error())
		return Record{}, "", 0, ws, false
	}
	if lim := ws.NightlyLimitBytes; lim > 0 {
		opened := work.OpenedAt(now, ws)
		if opened.IsZero() && rec.OutsideWindow {
			// Run now, outside the window: the limit counts the last 24 hours.
			opened = now.Add(-24 * time.Hour)
		}
		used := tonightBytes(recs, opened, rec.ID) // its own paused attempt is size below
		size := NightlyBytes(rec.Remedy, fi.Size())
		if used+size > lim {
			detail := fmt.Sprintf("%s rewritten tonight; the next file (%s) would pass the limit of %s", gb(used), gb(size), gb(lim))
			if size > lim {
				detail = fmt.Sprintf("the next file (%s) is larger than the whole nightly limit (%s); raise the limit to fix it", gb(size), gb(lim))
			}
			return wait(WaitLimit, detail, time.Time{})
		}
	}
	if !w.mayStart(ctx) {
		w.cfg.Lane.Unwant(LaneName)
		w.sleep(ctx, w.cfg.CheckEvery)
		return Record{}, "", 0, ws, false
	}
	// Asked at every attempt: the server may have been upgraded since the
	// fix was queued. Unreachable is told by mayStart above.
	if w.cfg.VersionGate != nil {
		if err := w.cfg.VersionGate(ctx); err != nil {
			return wait(WaitServerVersion, err.Error(), time.Time{})
		}
	}
	// Asking the media server can take a while; the window may have closed.
	if open, why, nextOpen := work.Open(w.clock.Now(), ws); !open && !rec.OutsideWindow {
		return wait(WaitWindow, why, nextOpen)
	}
	if black, why, next := work.InBlackout(w.clock.Now(), ws); black {
		return wait(WaitWindow, why, next)
	}
	if w.visibleFirst() {
		w.cfg.Lane.Unwant(LaneName)
		w.setWaiting(WaitOtherWork, "the film replaced last is being checked through the pool; the fix starts when it ends", time.Time{})
		w.sleep(ctx, w.cfg.CheckEvery)
		return Record{}, "", 0, ws, false
	}
	if !w.cfg.Lane.TryAcquire(LaneName, true) {
		who := "file analysis is reading a file"
		if w.cfg.Lane.Holder() == visibleLane {
			who = "a replaced file is being read through the pool"
		}
		w.setWaiting(WaitOtherWork, who+"; the fix starts when it ends", time.Time{})
		w.sleep(ctx, w.cfg.CheckEvery)
		return Record{}, "", 0, ws, false
	}
	return *rec, local, fi.Size(), ws, true
}

// next is the oldest queued record whose batch does not wait on a canary;
// queued reports whether anything is queued at all. A batch whose published
// canary has not passed (waiting, or failed) runs nothing more; cancelled
// records are never picked.
func next(recs []Record) (*Record, bool) {
	return nextWhere(recs, func(Record) bool { return true })
}

// nextWhere is next among the queued records ok accepts; queued still
// reports whether anything at all is queued.
func nextWhere(recs []Record, ok func(Record) bool) (*Record, bool) {
	blocked := map[string]bool{}
	for _, r := range recs {
		if canaryHolds(r) {
			blocked[r.Batch] = true
		}
	}
	queued := false
	for i := range recs {
		if recs[i].State != StateQueued {
			continue
		}
		queued = true
		if !blocked[recs[i].Batch] && ok(recs[i]) {
			return &recs[i], true
		}
	}
	return nil, queued
}

// tonightBytes adds up the files started since the window opened, except
// the record skip (the one about to start, which the caller adds itself). A
// file whose attempt was paused counts in full: what it wrote stays written.
func tonightBytes(recs []Record, opened time.Time, skip string) int64 {
	if opened.IsZero() {
		return 0
	}
	var n int64
	for _, r := range recs {
		if r.ID != skip && !r.LastStart.IsZero() && !r.LastStart.Before(opened) {
			n += NightlyBytes(r.Remedy, r.Size)
		}
	}
	return n
}

// NightlyBytes is what a fix of a file of size counts toward the nightly
// limit: what it writes. A copy is about as large as the file; an SRT sidecar
// only reads the film and writes at most fix.SRTMaxBytes beside it.
func NightlyBytes(remedy string, size int64) int64 {
	if remedy == RemedySRTSidecar {
		return fix.SRTMaxBytes
	}
	return size
}

func gb(n int64) string { return fmt.Sprintf("%.1f GB", float64(n)/1e9) }

// busy asks what is playing; anything playing, or no answer, is busy.
func (w *Worker) busy(ctx context.Context) (bool, string) {
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	obs, err := w.cfg.Playing(c)
	switch {
	case err != nil:
		return true, analysis.WaitUnreachable
	case len(obs) > 0:
		return true, analysis.WaitPlayback
	}
	return false, ""
}

// mayStart is the idle rule of the analysis worker: one quiet check before
// the first start, QuietTurns in a row once playback was seen.
func (w *Worker) mayStart(ctx context.Context) bool {
	if b, why := w.busy(ctx); b {
		w.quiet, w.sawBusy = 0, true
		w.setWaiting(why, "", time.Time{})
		return false
	}
	w.quiet++
	need := 1
	if w.sawBusy {
		need = w.cfg.QuietTurns
	}
	if w.quiet < need {
		w.setWaiting(analysis.WaitQuiet, "", time.Time{})
		return false
	}
	w.quiet, w.sawBusy = 0, false
	w.setWaiting("", "", time.Time{})
	return true
}

func (w *Worker) setWaiting(reason, detail string, next time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case reason == "":
		w.waiting = nil
	case w.waiting == nil || w.waiting.Reason != reason:
		w.waiting = &Waiting{Reason: reason, Detail: detail, Since: w.clock.Now(), Next: next}
	default:
		w.waiting.Detail, w.waiting.Next = detail, next
	}
}

func (w *Worker) sleep(ctx context.Context, d time.Duration) bool {
	c, stop := w.clock.After(d)
	defer stop()
	select {
	case <-ctx.Done():
		return false
	case <-c:
		return true
	case <-w.wake:
		return true
	}
}

// saveUnsaved retries storing a finished fix the store refused before.
func (w *Worker) saveUnsaved() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.unsaved == nil {
		return nil
	}
	if err := w.cfg.Store.SaveFix(*w.unsaved); err != nil {
		return fmt.Errorf("saving fix %s: %w", w.unsaved.ID, err)
	}
	rec := *w.unsaved
	w.unsaved = nil
	if w.cfg.OnFinish != nil && (rec.State == StateDone || rec.State == StateFailed) {
		go w.cfg.OnFinish(rec)
	}
	if rec.State == StateDone {
		w.afterPlacement(rec, RescanAfterFix)
	}
	return nil
}

func (w *Worker) refuse(rec Record, why string) {
	rec.State, rec.Reason, rec.FinishedAt = StateRefused, why, w.clock.Now()
	w.cfg.Logf("fixes: %s refused: %s", rec.ID, why)
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		w.cfg.Logf("fixes: saving %s: %v", rec.ID, err)
	}
	w.dropKept(rec.ID)
}

// dropKept removes what an earlier attempt of the fix kept for the next one
// (fix.KeptDir): the fix has ended, or will not run again as it is.
func (w *Worker) dropKept(id string) {
	dir, err := fix.KeptDir(w.cfg.Scratch, id)
	if err != nil || w.cfg.Scratch == "" {
		return
	}
	if err := os.RemoveAll(dir); err != nil { // the fix's own folder on the scratch disk, never a library path
		w.cfg.Logf("fixes: %s: removing its kept conversion: %v", id, err)
	}
}

// sweepKept removes every kept folder in the scratch root whose fix is no
// longer queued or running: one that ended (done, failed, refused,
// cancelled) or is not in the store at all. Nothing is removed when the
// store cannot be read.
func (w *Worker) sweepKept() {
	if w.cfg.Scratch == "" {
		return
	}
	es, err := os.ReadDir(w.cfg.Scratch)
	if err != nil {
		return
	}
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return
	}
	live := map[string]bool{}
	for _, r := range recs {
		if r.State == StateQueued || r.State == StateRunning {
			live[r.ID] = true
		}
	}
	for _, e := range es {
		id, ok := strings.CutPrefix(e.Name(), fix.KeptDirPrefix)
		if ok && e.IsDir() && !live[id] {
			w.dropKept(id)
		}
	}
}

// ExpiredReason is why a fix whose approval lapsed before its turn was
// cancelled.
const ExpiredReason = "its approval expired before it ran"

// expire cancels a queued fix whose approval lapsed, if it is still queued.
func (w *Worker) expire(rec Record) {
	w.mu.Lock()
	defer w.mu.Unlock()
	cur, ok, err := w.cfg.Store.Fix(rec.ID)
	if err != nil || !ok || cur.State != StateQueued {
		return
	}
	cur.State, cur.Reason, cur.FinishedAt = StateCancelled, ExpiredReason, w.clock.Now()
	w.cfg.Logf("fixes: %s cancelled: %s", cur.ID, ExpiredReason)
	if err := w.cfg.Store.SaveFix(cur); err != nil {
		w.cfg.Logf("fixes: saving %s: %v", cur.ID, err)
	}
	w.dropKept(cur.ID)
}

func (w *Worker) fail(rec Record, why string) {
	rec.State, rec.Error, rec.FinishedAt = StateFailed, why, w.clock.Now()
	w.cfg.Logf("fixes: %s failed: %s", rec.ID, why)
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		w.cfg.Logf("fixes: saving %s: %v", rec.ID, err)
	}
	w.dropKept(rec.ID)
	if w.cfg.OnFinish != nil {
		w.cfg.OnFinish(rec)
	}
}

// rootOf is the configured library root that holds local (the longest
// match). local comes from the path rules with symlinks resolved, so a root
// matches by its configured spelling or by its resolved one; the configured
// spelling is returned, because placement settings are kept under it.
// approved says whether an approval is complete enough to act on.
func approved(a *Approval) bool { return a != nil && !a.At.IsZero() && a.Loss != "" }

// RootOf is the library root among roots that holds the local file.
func RootOf(local string, roots []string) (string, bool) { return rootOf(local, roots) }

func rootOf(local string, roots []string) (string, bool) {
	best, bestLen := "", 0
	for _, r := range roots {
		r = filepath.Clean(r)
		forms := []string{r}
		if real, err := filepath.EvalSymlinks(r); err == nil && real != r {
			forms = append(forms, real)
		}
		for _, f := range forms {
			rel, err := filepath.Rel(f, local)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
				continue
			}
			if len(f) > bestLen {
				best, bestLen = r, len(f)
			}
		}
	}
	return best, best != ""
}

type outcome struct {
	res fix.Result
	err error
}

// runNext runs one attempt. Playback, the window closing or a blackout
// starting stops it and puts the file back at the head of the queue; the
// attempt leaves nothing behind (internal/fix discards its partial copy).
func (w *Worker) runNext(ctx context.Context, rec Record, local string, size int64, ws work.Settings) {
	// The queue is re-checked at the file's turn: a record that reached the
	// store some other way never runs a remedy this version does not offer,
	// nor one switched off since it was queued, nor a lossy one nobody
	// approved.
	_, why := w.RemedyAvailable(rec.Remedy)
	switch {
	case why != "":
		w.refuse(rec, why)
		return
	case NeedsApproval(rec.Remedy) && !approved(rec.Approval):
		w.refuse(rec, approvalRefusal(rec.Remedy))
		return
	}
	// The settings may have changed since the file was queued (a library's
	// approval of added tracks withdrawn, say). They are read once, for the
	// very path the job will write next to.
	keepBoth := KeepBothOnly(rec.Remedy)
	ps, way, code, why, err := w.placementFor(local, rec.Remedy)
	if err != nil {
		w.fail(rec, err.Error())
		return
	} else if code != "" {
		w.refuse(rec, why)
		return
	}
	// A replace preset (only behind an open gate: placementFor refused it
	// otherwise) publishes in the original's place by the journaled exchange,
	// at once or, for a film still seeding on a `wait for one link` library, side
	// by side now and in its place once seeding has ended
	// (placement.PublishMode). The original's identity is read before the copy
	// is made: the exchange displaces only that file. A keep-both-only remedy
	// (the remux) is published side by side whatever the preset, and never later
	// in the original's place. Nor is a copy on a pool that cannot replace this
	// file as the library is set (way.beside). On a pool's disk (way.member) the
	// original is found and read there, once the attempt runs (enterMember).
	var later *LaterReplace
	var orig fsops.Identity
	replace := false
	if ps.Preset.IsReplace() && !keepBoth && way.beside == "" {
		if orig, err = w.cfg.Identify(local); err != nil {
			w.fail(rec, "reading the original before the fix: "+err.Error())
			return
		}
		var seen seedingRead
		if ps.Preset == placement.WaitOneLink {
			seen = w.readSeeding(w.askSeeding(ctx, local, orig.Size), local, orig)
		}
		switch mode, modeWhy := placement.PublishMode(ps.Preset, seen.fact, seen.links); {
		case mode == placement.Exchange:
			replace = true
		case mode == placement.PlaceBy:
			later = &LaterReplace{Original: orig, Links: seen.links, Seeding: &seen.answer, Note: modeWhy}
		default:
			w.refuse(rec, modeWhy)
			return
		}
	}
	// A copy that will sit next to its original: the original is read now and
	// again once the copy is verified, so that "delete original" knows the
	// exact file. An original that cannot be read does not stop the fix (the
	// copy displaces nothing); it only can never be deleted from here.
	recordOriginal := !replace && !keepBoth
	if recordOriginal && later == nil {
		if orig, err = w.cfg.Identify(local); err != nil {
			w.cfg.Logf("fixes: %s: reading the original before the fix: %v; the original cannot be deleted later", rec.ID, err)
			orig = fsops.Identity{}
		}
	}

	// The peak space this server's finished fixes of the same recipe used may
	// raise the space reserve above the setting, never lower it; without a
	// readable history the setting alone applies.
	var learned Learned
	if recs, err := w.cfg.Store.Fixes(); err != nil {
		w.cfg.Logf("fixes: reading past fixes for the space reserve of %s: %v; the setting alone applies", rec.ID, err)
	} else {
		learned, _ = LearnHistory(recs).For(rec.Remedy)
	}
	w.sweepKept() // the kept conversions of fixes cancelled or ended meanwhile

	w.mu.Lock()
	cur, still, err := w.cfg.Store.Fix(rec.ID)
	if err != nil || !still || cur.State != StateQueued {
		w.mu.Unlock()
		return // stopped or changed meanwhile
	}
	if root, ok := rootOf(local, w.cfg.Roots); ok && root == w.purgeRoot {
		w.mu.Unlock()
		return // the purge began reading on this root meanwhile; ready waits for it
	} else if ok && root == w.proofRoot {
		w.mu.Unlock()
		return // so did a replace after seeding
	}
	rec = cur
	rec.Attempts++
	rec.State, rec.LocalPath, rec.Size = StateRunning, local, size
	rec.Error, rec.Reason, rec.Result, rec.PlacementBegun = "", "", nil, false
	rec.StartedAt, rec.FinishedAt, rec.Seconds = w.clock.Now(), time.Time{}, 0
	rec.clearMeasures()
	rec.LastStart, rec.Partial, rec.Candidate, rec.LaterReplace = rec.StartedAt, "", nil, later
	rec.MemberPartial = nil    // named again before this attempt claims one
	rec.SeedingWait = nil      // a new attempt's copy waits afresh
	rec.VerifiedOriginal = nil // and is verified against the original as it is now
	rec.PlacementNote = way.beside
	if way.beside != "" {
		w.cfg.Logf("fixes: %s: %s", rec.ID, way.beside)
	}
	// A subtitle sidecar's name, and so its partial's, carries its track's
	// language, which only the fix reads: the job tells it before claiming
	// it (BeforeClaim below). So does a job on a pool's disk, whose folder there
	// is not known yet.
	sidecar := recipeFor(rec.Remedy) == fix.RecipeSRTSidecar
	if !sidecar && !way.member {
		final, err := local, error(nil)
		if !replace {
			final, err = fix.SiblingPath(local, rec.Kind, ps.Label, ".mkv")
		}
		if err == nil {
			rec.Partial, _ = fix.PartialPath(final, rec.JobID())
		}
	}
	// Nothing is written before the store knows the attempt runs: a restart
	// must find it to clean up after it.
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		w.mu.Unlock()
		w.cfg.Logf("fixes: marking %s running: %v; it stays queued", rec.ID, err)
		return
	}
	jctx, cancel := context.WithCancel(ctx)
	c := &current{rec: rec, cancel: cancel}
	w.cur = c
	w.mu.Unlock()

	running := rec
	// Written on the job's goroutine, read by settle after the job ended.
	var verifiedOrig *fsops.Identity
	// madeFrom is the original a waiting copy was made from, with its SHA-256;
	// nil unless it was one still file from the reading before the attempt to the
	// one after the copy was verified.
	var madeFrom *fsops.Identity
	from := func() *fsops.Identity { return madeFrom }
	// Keep: a conversion stopped after its convert leaves its stream for the
	// next attempt of this fix (fix.KeptDir), which reuses it only while the
	// original, the recipe and the tools are the same.
	var job fix.Job
	job = fix.Job{ID: rec.JobID(), Keep: rec.ID, Recipe: recipeFor(rec.Remedy), Original: local, Label: ps.Label, Kind: rec.Kind, ScratchRoot: w.cfg.Scratch,
		Reserve: ws.ScratchReserve, Floor: max(ws.LibraryFloorBytes, ps.FloorBytes),
		LearnedPeak: learned.PeakFactor, LearnedFixes: learned.Fixes,
		ExpectSize: rec.AnalysedSize, ExpectModTime: rec.AnalysedModTime, SubtitleTrack: rec.SubtitleTrack,
		BeforePublish: func(cand fix.Candidate) error {
			if recordOriginal {
				id := w.originalStill(running.ID, local, orig)
				verifiedOrig = &id
				if later != nil && cand.OriginalHash != "" && id != (fsops.Identity{}) {
					made := later.Original
					made.FullHash = cand.OriginalHash
					madeFrom = &made
				}
			}
			if way.member && !replace { // the journal names this copy by the pool
				cand.Sibling, cand.Partial = poolNameOf(cand.Sibling, job.Original, local), poolNameOf(cand.Partial, job.Original, local)
			}
			r := running
			r.Candidate, r.VerifiedOriginal = &cand, verifiedOrig
			w.mu.Lock()
			r.CancelRequested = c.cancelWhy
			w.mu.Unlock()
			return w.cfg.Store.SaveFix(r)
		},
		Publish: w.publish, Replace: replace, HashOriginal: later != nil, Logf: w.cfg.Logf}
	if later != nil {
		job.Publish = w.publishWaiting(from)
	}
	if replace && !way.member {
		job.Publish = w.publishReplace(orig)
	}
	if sidecar || way.member {
		// Called on the job's goroutine before BeforePublish, which saves
		// running too.
		job.BeforeClaim = func(partial string) error {
			running.Partial = partial
			if job.Member != nil {
				running.MemberPartial = job.Member.Partial(partial)
			}
			r := running
			w.mu.Lock()
			r.CancelRequested = c.cancelWhy
			w.mu.Unlock()
			return w.cfg.Store.SaveFix(r)
		}
	}
	done := make(chan outcome, 1)
	go func() {
		if way.member {
			// On the job's goroutine: it may wait a cache period of the pool, and
			// playback, a stop or the window closing must be able to end it.
			leave, err := w.enterMember(jctx, &job, local, from)
			if err != nil {
				done <- outcome{err: err}
				return
			}
			defer leave()
		}
		res, err := w.cfg.Run(jctx, job)
		if way.member {
			res = inPool(res, job.Original, local)
		}
		done <- outcome{res, err}
	}()

	// settle stores an outcome. A copy that reached its final name is
	// recorded as done whatever stopped the attempt meanwhile, so its batch
	// still waits on it; anything else interrupted goes back to the queue,
	// unless its plan was cancelled meanwhile (cancelWhy): then it is
	// cancelled.
	settle := func(o outcome, interrupted string) {
		w.mu.Lock()
		cancelWhy := c.cancelWhy
		w.mu.Unlock()
		rec.CancelRequested, rec.VerifiedOriginal = cancelWhy, verifiedOrig
		// Whatever ends the attempt, a partial it could not discard is named
		// on the record, before any branch below clears Partial.
		w.notePartialLeft(&rec, o.err)
		// A copy the journal kept is never queued again: a retry would
		// write a second copy while the journal still holds the first. Nor is
		// an attempt whose replace left the original away from the film's
		// name: a new one would forget where it is.
		if interrupted != "" && o.err != nil && o.res.Sibling == "" && o.res.KeptCopy == "" && !leftOriginalAway(o.err) {
			if cancelWhy != "" {
				w.cfg.Logf("fixes: %s stopped (%s); its plan was cancelled, so it is not queued again", rec.ID, interrupted)
				rec.State, rec.Reason, rec.FinishedAt = StateCancelled, cancelWhy, w.clock.Now()
				rec.StartedAt, rec.Partial = time.Time{}, ""
			} else if rec.Stops++; rec.Stops >= MaxStops {
				w.cfg.Logf("fixes: %s stopped; failed: %s", rec.ID, stopLimitError(interrupted))
				// The last attempt's measures stay on the failure, like any
				// failed attempt's.
				w.measure(&rec, o)
				rec.State, rec.Error = StateFailed, stopLimitError(interrupted)
				rec.PlacementBegun = errors.As(o.err, new(*fix.KeptError))
				rec.Partial, rec.LaterReplace = "", nil
			} else {
				w.cfg.Logf("fixes: %s stopped (%s); it will run again when allowed", rec.ID, interrupted)
				rec.State, rec.StartedAt, rec.Partial = StateQueued, time.Time{}, ""
			}
		} else {
			w.record(c, &rec, o)
		}
		w.finish(c, rec)
	}
	stopFor := func(why string) {
		cancel()
		settle(<-done, why)
	}
	for {
		tick, stop := w.clock.After(w.cfg.CheckEvery)
		select {
		case o := <-done:
			stop()
			if ctx.Err() != nil {
				settle(o, "the service is stopping")
				return
			}
			again := ""
			if errors.Is(o.err, errPoolHandle) {
				again = errPoolHandle.Error()
			}
			settle(o, again)
			return
		case <-tick:
			if b, why := w.busy(ctx); b {
				w.quiet, w.sawBusy = 0, true
				w.setWaiting(why, "", time.Time{})
				stopFor(why)
				return
			}
			if s, err := w.cfg.Work(); err == nil {
				if open, why, _ := work.Open(w.clock.Now(), s); !open && !rec.OutsideWindow {
					stopFor(why)
					return
				}
				// A fix let run outside the window still stops for a blackout.
				if black, why, _ := work.InBlackout(w.clock.Now(), s); black {
					stopFor(why)
					return
				}
			}
		case <-ctx.Done():
			stop()
			stopFor("the service is stopping")
			return
		}
	}
}

// originalStill reads the original again once its copy is verified and
// returns it when it is still the file the attempt's start read (before), the
// zero identity, which matches no file, when it is another one or either read
// failed.
func (w *Worker) originalStill(id, local string, before fsops.Identity) fsops.Identity {
	if before == (fsops.Identity{}) {
		return before
	}
	now, err := w.cfg.Identify(local)
	switch {
	case err != nil:
		w.cfg.Logf("fixes: %s: reading the original after the copy was verified: %v; the original cannot be deleted later", id, err)
	case !now.Same(before):
		w.cfg.Logf("fixes: %s: the original is not the file read before the copy was made; it cannot be deleted later", id)
	default:
		return now
	}
	return fsops.Identity{}
}

// clearMeasures drops an earlier attempt's stage times and space.
func (r *Record) clearMeasures() {
	r.Stages, r.PeakScratchBytes, r.PeakLibraryBytes, r.CopyBytes = nil, 0, 0, 0
}

// record turns the attempt's outcome into the record's result.
// measure stamps the attempt's end on rec with its seconds, stage times,
// peaks and copy size.
func (w *Worker) measure(rec *Record, o outcome) {
	now := w.clock.Now()
	rec.FinishedAt = now
	rec.Seconds = now.Sub(rec.StartedAt).Seconds()
	rec.Stages, rec.PeakScratchBytes, rec.PeakLibraryBytes = o.res.Stages, o.res.PeakScratchBytes, o.res.PeakLibraryBytes
	rec.CopyBytes = o.res.CopyBytes
}

func (w *Worker) record(c *current, rec *Record, o outcome) {
	w.measure(rec, o)
	if len(o.res.Report.Checks) > 0 || o.res.Sibling != "" {
		r := o.res
		rec.Result = &r
	}
	w.mu.Lock()
	stopped := c.stopped
	w.mu.Unlock()
	var kept *fix.KeptError
	switch {
	case o.err == nil || o.res.Sibling != "": // published
		rec.State = StateDone
		w.markCanary(rec)
	case errors.As(o.err, &kept): // journaled but not published: says why and where the copy is
		rec.State, rec.Error, rec.PlacementBegun = StateFailed, kept.Reason, true
		if leftOriginalAway(kept) {
			if rec.Result == nil {
				rec.Result = &fix.Result{}
			}
			rec.Result.OriginalAt, rec.Result.OriginalUnsure = kept.OriginalAt, kept.OriginalUnsure
		}
	case stopped:
		rec.State, rec.Error = StateFailed, StoppedByPerson
	case errors.Is(o.err, fix.ErrUnsupported), errors.Is(o.err, fix.ErrTaken), errors.Is(o.err, fix.ErrBadName),
		errors.Is(o.err, fix.ErrChanged), errors.Is(o.err, errNotOnOneDisk):
		rec.State, rec.Reason = StateRefused, o.err.Error()
	default:
		rec.State, rec.Error = StateFailed, o.err.Error()
	}
	if rec.State == StateDone {
		w.noteReplaced(rec.Result, rec.JobID())
	} else {
		rec.LaterReplace = nil // no copy is published to replace the original later
	}
	switch rec.State {
	case StateDone:
		w.cfg.Logf("fixes: %s done in %.0f s: %s", rec.ID, rec.Seconds, rec.Result.Sibling)
	case StateRefused:
		w.cfg.Logf("fixes: %s refused: %s", rec.ID, rec.Reason)
	case StateFailed:
		w.cfg.Logf("fixes: %s failed: %s", rec.ID, rec.Error)
	}
}

// leftOriginalAway: the attempt's replace ended in a conflict that left, or may
// have left, the original away from the film's name.
func leftOriginalAway(err error) bool {
	var kept *fix.KeptError
	return errors.As(err, &kept) && (kept.OriginalAt != "" || kept.OriginalUnsure)
}

// Lapsed: the approval behind a queued fix has lapsed at now. A fix marked
// LapseUntilStart keeps its approval once a fix of its batch started — itself
// included: an attempt of it that was interrupted and queued again counts.
func Lapsed(rec Record, recs []Record, now time.Time) bool {
	if rec.ExpiresAt.IsZero() || now.Before(rec.ExpiresAt) {
		return false
	}
	return !rec.LapseUntilStart || !BatchStarted(recs, rec.Batch, "")
}

// BatchStarted: a fix of the batch other than skip ("" = none) has started
// (it runs, or an attempt of it ran).
func BatchStarted(recs []Record, batch, skip string) bool {
	for _, r := range recs {
		if r.Batch == batch && r.ID != skip && (r.State == StateRunning || !r.StartedAt.IsZero() || !r.LastStart.IsZero()) {
			return true
		}
	}
	return false
}

// markCanary makes a just-published record its batch's canary, waiting for
// an answer, when no other copy of the batch was published before it. A
// record of a batch that needs no check (NoCanary) is never one.
func (w *Worker) markCanary(rec *Record) {
	rec.Canary = !rec.NoCanary && w.firstOfBatch(*rec)
	if rec.Canary {
		rec.CanaryState, rec.CanaryBy = CanaryWaiting, ""
	}
}

// firstOfBatch: no other copy of the batch was published yet. A canary that
// was undone still counts: its batch never gets a second canary.
func (w *Worker) firstOfBatch(rec Record) bool {
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return true // when unsure, wait for a person
	}
	for _, r := range recs {
		if r.Batch == rec.Batch && r.ID != rec.ID && (r.State == StateDone || (r.State == StateUndone && r.Canary)) {
			return false
		}
	}
	return true
}

// canaryHolds: r is its batch's canary and has not passed, whether its copy
// is still published or was undone since. Nothing else of the batch runs:
// a failed or unanswered canary that was undone ends its batch for good.
func canaryHolds(r Record) bool {
	return r.Canary && r.CanaryStatus() != CanaryPassed && (r.State == StateDone || r.State == StateUndone)
}

// StoppedByPerson is the error of an attempt, and the reason of a queued fix,
// that a person's Stop ended.
const StoppedByPerson = "stopped by a person"

// endsBatch: r is a canary that failed, or that was undone before it passed.
func endsBatch(r Record) bool {
	return r.Canary && (r.CanaryStatus() == CanaryFailed || (r.State == StateUndone && r.CanaryStatus() != CanaryPassed))
}

// ErrBatchEnded: the batch's canary failed or was undone before it passed,
// so nothing more is queued into it.
var ErrBatchEnded = errors.New("fixqueue: the batch's first copy did not pass its check; nothing more runs in it")

func (w *Worker) finish(c *current, rec Record) {
	w.mu.Lock()
	c.cancel()
	rec.Candidate = nil
	err := w.cfg.Store.SaveFix(rec)
	if err != nil {
		// The queue must not move on while the store holds a stale state:
		// a lost "done" would let the rest of the batch skip its canary.
		w.cfg.Logf("fixes: saving %s: %v; nothing else runs until it is saved", rec.ID, err)
		w.unsaved = &rec
	}
	w.cur = nil
	w.mu.Unlock()
	if rec.State != StateQueued {
		// The fix ended: what a stopped attempt of it kept is of no more use.
		w.dropKept(rec.ID)
	}
	if err == nil && w.cfg.OnFinish != nil && (rec.State == StateDone || rec.State == StateFailed) {
		w.cfg.OnFinish(rec)
	}
	if err == nil && rec.State == StateDone {
		w.afterPlacement(rec, RescanAfterFix)
	}
}
