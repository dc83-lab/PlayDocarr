package fixqueue

// The pool visibility watcher
// (docs/decisions/2026-12-18-replace-via-member-disk.md, conditions 6 and 10).
// After a replace, or its undo, on a member disk of a mergerfs pool the pool may
// go on serving the old bytes for as long as any program holds the old file open
// through it. This watcher asks, while the service is idle and one file at a
// time, whether the pool serves the new content (swap.Swapper.ConfirmVisible:
// the sampled hash first, the whole file only when that matches, at most once an
// hour per file). What is open is read from the journal, so a restart goes on
// where the last run stopped. It only reads the library, and how long each
// confirmation took stays in this service's log and status.

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/dc83-lab/playdocarr/internal/swap"
)

// visibleLane is how the watcher appears as the lane's holder.
const visibleLane = "pool_visibility"

// PoolVisibleSlow is how long a pool may go on serving the old file before the
// log says so.
const PoolVisibleSlow = 24 * time.Hour

// RunPoolVisible looks every CheckEvery for files the pool was not seen to serve
// yet, until ctx ends. Like every part of the member-disk route it returns at
// once while the replace gate is shut, and when fixes are off or there is no
// journal.
func (w *Worker) RunPoolVisible(ctx context.Context) {
	if w.cfg.Disabled || w.cfg.Journal == nil || w.cfg.Swapper == nil || !replaceOpen() {
		return
	}
	w.Replay() // placements an earlier run left unfinished first
	for ctx.Err() == nil {
		w.poolVisibleTurn(ctx)
		c, stop := w.clock.After(w.cfg.CheckEvery)
		select {
		case <-ctx.Done():
		case <-c:
		}
		stop()
	}
}

// poolVisibleTurn is one look: each open file is asked about at most once,
// oldest first, while nothing plays and no other disk-heavy work runs.
func (w *Worker) poolVisibleTurn(ctx context.Context) {
	open, ok := w.poolVisibleOpen()
	if !ok {
		return
	}
	now := w.clock.Now()
	var due []swap.Record
	for _, r := range open {
		// An exchange whose original is not parked yet is settled by the next start.
		if r.State == swap.StateDone && !r.Member.ReadHeld(now) {
			due = append(due, r)
		}
	}
	if len(due) == 0 || w.purgeRootNow() != "" || !w.visibleIdle(ctx) {
		return
	}
	for i, r := range due {
		if i > 0 && w.visibleBusy(ctx) {
			break
		}
		if !w.cfg.Lane.TryAcquire(visibleLane, false) {
			break // a fix or file analysis has the disk, or a fix waits for it
		}
		played := w.poolVisibleOne(ctx, r)
		w.cfg.Lane.Release(visibleLane)
		if played || ctx.Err() != nil {
			break
		}
	}
	w.poolVisibleOpen() // the status says what is left
}

// poolVisibleOne asks about one file and logs a confirmation. It reports whether
// playback stopped the read.
func (w *Worker) poolVisibleOne(ctx context.Context, r swap.Record) (played bool) {
	rctx, cancel := context.WithCancel(ctx)
	watched := w.watchPurgeRead(rctx, cancel)
	got, err := w.cfg.Swapper.ConfirmVisible(rctx, r)
	cancel()
	if played = <-watched != ""; played {
		w.visQuiet, w.visSawBusy = 0, true
	}
	switch {
	case err != nil && !played && ctx.Err() == nil:
		w.cfg.Logf("pool visibility: %s: %v", r.Path, err)
	case err == nil && got.Member != nil && got.Member.Visibility == swap.VisibilitySuperseded:
		w.cfg.Logf("pool visibility no longer asked: %s: %s", swap.PoolName(got, got.Path), got.Member.VisibleNote)
	case err == nil && got.Member != nil && got.Member.Visibility == swap.VisibilityConfirmed:
		w.cfg.Logf("pool visibility confirmed after %s: %s",
			got.Member.VisibleAt.Sub(got.Member.PendingSince).Round(time.Second), swap.PoolName(got, got.Path))
	}
	return played
}

// poolVisibleOpen reads from the journal the jobs whose result the pool was not
// seen to serve yet, oldest first, keeps their number and age for the status,
// and logs once (per run of the service) each that passed PoolVisibleSlow.
// false: the journal could not be read, and the status keeps the last answer.
func (w *Worker) poolVisibleOpen() ([]swap.Record, bool) {
	recs, err := w.cfg.Journal.Jobs(math.MaxInt32, "")
	if err != nil {
		w.cfg.Logf("pool visibility: reading the journal: %v", err)
		return nil, false
	}
	open := OpenVisibility(recs)
	now := w.clock.Now()
	slow := map[string]bool{}
	for _, r := range open {
		age := now.Sub(r.Member.PendingSince)
		if age < PoolVisibleSlow {
			continue
		}
		slow[r.JobID] = true
		if w.visSlow[r.JobID] {
			continue
		}
		why := r.Member.VisibleNote
		if why == "" {
			why = "it was not checked yet"
		}
		w.cfg.Logf("pool visibility still pending after %s: %s: %s", age.Round(time.Second), swap.PoolName(r, r.Path), why)
	}
	w.visSlow = slow
	w.mu.Lock()
	defer w.mu.Unlock()
	w.poolPending, w.poolOldest = len(open), time.Time{}
	if len(open) > 0 {
		w.poolOldest = open[0].Member.PendingSince
	}
	return open, true
}

// OpenVisibility is the jobs of recs with an open visibility, oldest first. A
// replace with an undo that did not end refused or in conflict is not one: its
// copy has left, or is leaving, the film's name, and the undo has its own.
func OpenVisibility(recs []swap.Record) []swap.Record {
	undone := map[string]bool{}
	for _, r := range recs {
		if r.Op == swap.OpUndoReplace && r.State != swap.StateConflict && r.State != swap.StateRefused {
			undone[r.Undoes] = true
		}
	}
	var out []swap.Record
	for _, r := range recs {
		if swap.VisibilityOpen(r) && !undone[r.JobID] {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Member.PendingSince.Before(out[j].Member.PendingSince) })
	return out
}

// visibleFirstFor is how long after an exchange the next fix may stay back for
// the watcher's first look at that file.
const visibleFirstFor = 10 * time.Minute

// visibleFirst reports whether the next fix stays back: a file was just
// exchanged and the watcher has not looked at it yet. Without this the look
// waits for the whole next fix (48 minutes on the test bed), and the question
// about the replaced film with it. One look ends the wait, whatever it finds,
// and so does visibleFirstFor, so a queue never stands still for it.
func (w *Worker) visibleFirst() bool {
	if !replaceOpen() || w.cfg.Journal == nil || w.cfg.Swapper == nil {
		return false
	}
	recs, err := w.cfg.Journal.Jobs(math.MaxInt32, "")
	if err != nil {
		return false // the watcher logs it
	}
	now := w.clock.Now()
	for _, r := range OpenVisibility(recs) {
		m := r.Member
		if r.State == swap.StateDone && m.VisibleNote == "" && m.VisibleReadAt.IsZero() && now.Before(m.PendingSince.Add(visibleFirstFor)) {
			return true
		}
	}
	return false
}

// visibleBusy asks what is playing; playback starts the quiet count again.
func (w *Worker) visibleBusy(ctx context.Context) bool {
	b, _ := w.busy(ctx)
	if b {
		w.visQuiet, w.visSawBusy = 0, true
	}
	return b
}

// visibleIdle is the fix's idle rule: one quiet check, QuietTurns in a row once
// playback was seen.
func (w *Worker) visibleIdle(ctx context.Context) bool {
	if w.visibleBusy(ctx) {
		return false
	}
	w.visQuiet++
	if w.visSawBusy && w.visQuiet < w.cfg.QuietTurns {
		return false
	}
	w.visQuiet, w.visSawBusy = 0, false
	return true
}
