package fixqueue

// The batched seeding notice (docs/decisions/2026-12-09-batched-seeding-notice.md).
// The later-replace scans mark on each fix when its copy started waiting for
// seeding to end and when that wait ended (markSeedingWait). After each
// later-replace turn the notice step collects what nobody was told yet and,
// when the batching rule allows, hands it over as one SeedingNotice: a night
// of fixes gives one message after the night, not one per film. It runs only
// where RunLaterReplace runs, so never behind the shut replace gate.

import (
	"time"

	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/seeding"
)

// seedingNoticeMaxAge: an item nobody was told of this long goes out with the
// next notice turn even while fixes run or are queued.
const seedingNoticeMaxAge = 24 * time.Hour

// seedingLongWaits are the waits of the fix queue that last hours: while the
// queue waits on one of them, a pending notice does not wait for it to empty.
var seedingLongWaits = map[string]bool{
	WaitWindow:  true,
	WaitConsent: true,
	WaitCanary:  true,
	WaitWhenNow: true,
	WaitLimit:   true,
	WaitSpace:   true,
}

// SeedingItem is one copy a seeding notice tells of.
type SeedingItem struct {
	FixID    string `json:"fix_id"`
	Title    string `json:"title,omitempty"`
	SourceID string `json:"source_id,omitempty"`
	// Since is when the copy started waiting (the first scan that found the
	// original still seeding).
	Since time.Time `json:"since"`
	// EndedAt is when seeding ended (zero for a wait that still holds or
	// stopped).
	EndedAt time.Time `json:"ended_at,omitzero"`
	// Seeding is the latest scan's seeding answer (qBittorrent's when it
	// answered, else the link count's) while the copy still waits for its
	// turn (nil once it replaced).
	Seeding *seeding.Answer `json:"seeding,omitempty"`
	// Replaced: the copy holds the original's name.
	Replaced bool `json:"replaced,omitempty"`
	// OriginalAt and OriginalUnsure are the fix result's: a replace that did not
	// end cleanly, and where its original is or may be.
	OriginalAt     string `json:"original_at,omitempty"`
	OriginalUnsure bool   `json:"original_unsure,omitempty"`
}

// SeedingNotice is one batched notice: copies that started waiting for
// seeding to end, waits that ended, and waits that no longer hold (the
// replace stopped; each item says where the copy and the original are).
type SeedingNotice struct {
	Waiting         []SeedingItem `json:"waiting,omitempty"`
	Ended           []SeedingItem `json:"ended,omitempty"`
	NoLongerWaiting []SeedingItem `json:"no_longer_waiting,omitempty"`
}

// Empty says whether the notice tells nothing.
func (n SeedingNotice) Empty() bool {
	return len(n.Waiting) == 0 && len(n.Ended) == 0 && len(n.NoLongerWaiting) == 0
}

// markSeedingWait carries one later-replace scan into the fix's seeding
// wait: a scan that was not quiet starts the wait (once), and the scan that
// makes the replace due after a wait ends it (once). A scan that finds the
// original seeding again after its wait ended (the replace was still held
// back) undoes the end: an end nobody was told of is cleared, and after an
// end that was told a new wait starts, told like the first.
func markSeedingWait(rec *Record, quiet, due bool, at time.Time) {
	sw := SeedingWait{}
	if rec.SeedingWait != nil {
		sw = *rec.SeedingWait
	}
	if !quiet && !sw.EndedAt.IsZero() {
		if sw.EndNoticed.IsZero() {
			sw.EndedAt = time.Time{}
		} else {
			sw = SeedingWait{}
		}
	}
	if !quiet && sw.WaitSince.IsZero() {
		sw.WaitSince = at
	}
	if due && !sw.WaitSince.IsZero() && sw.EndedAt.IsZero() {
		sw.EndedAt = at
	}
	if sw != (SeedingWait{}) {
		rec.SeedingWait = &sw
	}
}

// What a fix's seeding wait holds for the notice.
type seedingPending int

const (
	seedingNothing  seedingPending = iota
	seedingWaiting                 // started waiting; not told yet
	seedingEnded                   // the told wait ended
	seedingNoLonger                // the told wait no longer holds (stopped, or its copy is gone)
	seedingSilent                  // nobody needs to hear of it: marked told without a notice
)

// seedingPendingOf says what a fix's seeding wait still has to tell.
func seedingPendingOf(r Record) seedingPending {
	sw := r.SeedingWait
	if sw == nil || sw.WaitSince.IsZero() || !sw.EndNoticed.IsZero() {
		return seedingNothing
	}
	if r.State != StateDone {
		return seedingSilent // undone (or no longer a published copy)
	}
	replaced := r.Result != nil && r.Result.Replaced
	waiting := r.LaterReplace != nil && r.LaterReplace.Stopped == ""
	ended := !sw.EndedAt.IsZero()
	switch {
	case sw.WaitNoticed.IsZero():
		if waiting && !ended {
			return seedingWaiting
		}
		return seedingSilent // ended or stopped before it was ever told
	case ended && (replaced || waiting):
		return seedingEnded
	case waiting:
		return seedingNothing // told, still waiting
	}
	return seedingNoLonger
}

// pendingSince is when an item became news, for the 24-hour rule.
func pendingSince(r Record, p seedingPending) time.Time {
	sw := r.SeedingWait
	switch p {
	case seedingEnded:
		return sw.EndedAt
	case seedingNoLonger:
		if r.LaterReplace != nil && !r.LaterReplace.StoppedAt.IsZero() {
			return r.LaterReplace.StoppedAt
		}
		// A record stopped before StoppedAt was kept: the latest scan is
		// the nearest time known.
		if r.LaterReplace != nil && r.LaterReplace.LastScan.After(sw.WaitSince) {
			return r.LaterReplace.LastScan
		}
	}
	return sw.WaitSince
}

// seedingItem is the notice's view of one fix.
func seedingItem(r Record) SeedingItem {
	it := SeedingItem{FixID: r.ID, Title: r.Title, SourceID: r.SourceID, Since: r.SeedingWait.WaitSince,
		EndedAt: r.SeedingWait.EndedAt}
	if r.Result != nil {
		it.Replaced, it.OriginalAt, it.OriginalUnsure = r.Result.Replaced, r.Result.OriginalAt, r.Result.OriginalUnsure
	}
	if r.LaterReplace != nil && r.LaterReplace.Seeding != nil {
		a := *r.LaterReplace.Seeding
		it.Seeding = &a
	}
	return it
}

// seedingNoticeTurn collects the seeding waits nobody was told of and, when
// the batching rule allows, tells them as one notice. It returns the notice
// it handed over (empty when none).
func (w *Worker) seedingNoticeTurn() SeedingNotice {
	if w.cfg.Disabled || w.cfg.Journal == nil || w.cfg.Swapper == nil || !replaceOpen() {
		return SeedingNotice{}
	}
	w.mu.Lock()
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		w.mu.Unlock()
		w.cfg.Logf("seeding notice: reading the fixes: %v", err)
		return SeedingNotice{}
	}
	now := w.clock.Now()
	var n SeedingNotice
	sent := map[string]seedingPending{}
	var oldest time.Time
	queued := false
	for _, r := range recs {
		queued = queued || r.State == StateQueued
		p := seedingPendingOf(r)
		switch p {
		case seedingNothing:
			continue
		case seedingSilent:
			w.markSeedingNoticed(r, p, now)
			continue
		case seedingWaiting:
			n.Waiting = append(n.Waiting, seedingItem(r))
		case seedingEnded:
			n.Ended = append(n.Ended, seedingItem(r))
		case seedingNoLonger:
			n.NoLongerWaiting = append(n.NoLongerWaiting, seedingItem(r))
		}
		sent[r.ID] = p
		if at := pendingSince(r, p); oldest.IsZero() || at.Before(oldest) {
			oldest = at
		}
	}
	if n.Empty() || !w.seedingNoticeDue(now, oldest, queued) {
		w.mu.Unlock()
		return SeedingNotice{}
	}
	w.seedingSent = now
	w.mu.Unlock()

	if w.cfg.OnSeedingNotice != nil {
		w.cfg.OnSeedingNotice(n)
	}

	// Marked after the hand-over, each only while it is still what was told:
	// a wait that changed meanwhile is told at a later turn.
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, p := range sent {
		rec, ok, err := w.cfg.Store.Fix(id)
		if err != nil || !ok || seedingPendingOf(rec) != p {
			continue
		}
		w.markSeedingNoticed(rec, p, now)
	}
	return n
}

// seedingNoticeDue is the batching rule: never twice within
// placement.LinkScanEvery; at once when the oldest item is a day old;
// otherwise only while no fix runs, and either none is queued or the queue
// waits for something that lasts hours. The caller holds the lock.
func (w *Worker) seedingNoticeDue(now, oldest time.Time, queued bool) bool {
	switch {
	case !w.seedingSent.IsZero() && now.Sub(w.seedingSent) < placement.LinkScanEvery:
		return false
	case now.Sub(oldest) >= seedingNoticeMaxAge:
		return true
	case w.cur != nil:
		return false
	case !queued:
		return true
	}
	return w.waiting != nil && seedingLongWaits[w.waiting.Reason]
}

// markSeedingNoticed records that a fix's pending seeding item was told (or,
// for seedingSilent, needs no telling). The caller holds the lock.
func (w *Worker) markSeedingNoticed(rec Record, p seedingPending, now time.Time) {
	sw := *rec.SeedingWait
	switch p {
	case seedingWaiting:
		sw.WaitNoticed = now
	case seedingEnded, seedingNoLonger, seedingSilent:
		if sw.WaitNoticed.IsZero() {
			sw.WaitNoticed = now
		}
		sw.EndNoticed = now
	default:
		return
	}
	rec.SeedingWait = &sw
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		w.cfg.Logf("seeding notice: saving fix %s: %v", rec.ID, err)
	}
}
