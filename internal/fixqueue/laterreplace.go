package fixqueue

// Copy now, replace after seeding
// (docs/decisions/2026-11-22-copy-then-replace-after-seeding.md). On a
// `wait for one link` library a film found not seeding at its turn is replaced
// at once (docs/decisions/2026-12-22-replace-per-film-by-seeding.md); the copy of
// any other is published side by side, with the original untouched, and the fix
// keeps a LaterReplace. A scan, at
// most every placement.LinkScanEvery per fix, reads the original's link count
// and, with qBittorrent connected, asks whether it still seeds
// (docs/decisions/2026-12-09-seeding-signal-from-arr-history.md). A scan is
// quiet when qBittorrent said definitely "not seeding" (whatever the link
// count), or, with no signal saying "seeding", when it saw one link
// (placement.Seeding.Quiet). Once placement.SingleLinkScansToReplace scans in
// a row were quiet (seeding has ended), the copy takes the original's place
// by the journaled exchange
// (swap.Swapper.Replace under swap.LaterReplaceJob of the publication), and
// the original is held under its hidden name for undo and the retention
// purge, as for a fix that replaced at once.
//
// Only behind an open gate. The exchange waits for the idle rule, for no fix
// running on the same library, and for the batch's test answer; a failed
// test of the copy, a changed original or copy, a library that no longer
// replaces, or a filesystem that refuses the exchange stops it for good
// (LaterReplace.Stopped): the copy stays side by side and a person decides.
// Only an exchange that did not end cleanly may leave it elsewhere, and the fix
// then says where (correctAfterConflict).

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/seeding"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// RunLaterReplace scans every CheckEvery the copies that wait to replace
// their originals, until ctx ends. It returns at once when fixes are off,
// there is no journal, or the replace gate is shut: then no copy waits.
func (w *Worker) RunLaterReplace(ctx context.Context) {
	if w.cfg.Disabled || w.cfg.Journal == nil || w.cfg.Swapper == nil || !replaceOpen() {
		return
	}
	w.Replay() // placements an earlier run left unfinished first
	for ctx.Err() == nil {
		w.laterReplaceTurn(ctx)
		w.seedingNoticeTurn()
		c, stop := w.clock.After(w.cfg.CheckEvery)
		select {
		case <-ctx.Done():
		case <-c:
		}
		stop()
	}
}

// laterReplaceTurn scans each waiting copy whose last scan is at least
// placement.LinkScanEvery old, and replaces the originals that are due. It
// returns the ids of the fixes whose copies took their originals' places.
func (w *Worker) laterReplaceTurn(ctx context.Context) []string {
	if w.cfg.Disabled || w.cfg.Journal == nil || w.cfg.Swapper == nil || !replaceOpen() {
		return nil
	}
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		w.cfg.Logf("replace after seeding: reading the fixes: %v", err)
		return nil
	}
	now := w.clock.Now()
	var due []string
	for _, r := range recs {
		lr := r.LaterReplace
		if r.State != StateDone || lr == nil || lr.Stopped != "" {
			continue
		}
		if !lr.LastScan.IsZero() && now.Sub(lr.LastScan) < placement.LinkScanEvery {
			continue
		}
		due = append(due, r.ID)
	}
	if len(due) == 0 {
		return nil
	}
	// The idle rule is asked once a turn, outside the lock: it may ask the
	// media server. A scan still counts while something plays; only the
	// exchange waits.
	busy, busyWhy := w.busy(ctx)
	var replaced []string
	for _, id := range due {
		// The connectors are asked outside the lock, as the idle rule is;
		// the scan completes the answer with the link count it reads.
		var pre seeding.Answer
		var disk *laterDisk
		for _, r := range recs {
			if r.ID == id && r.LaterReplace != nil {
				pre = w.askSeeding(ctx, r.LocalPath, r.LaterReplace.Original.Size)
				if !busy {
					disk = w.findLaterDisk(ctx, r)
				}
				break
			}
		}
		var proof *laterProof
		if !busy {
			proof = w.proveLater(ctx, id, pre, disk)
		}
		if proof != nil && proof.proven != nil {
			// The read took minutes: what was asked before it is asked again.
			busy, busyWhy = w.busy(ctx)
			if rec, ok, err := w.cfg.Store.Fix(id); err == nil && ok && rec.LaterReplace != nil {
				pre = w.askSeeding(ctx, rec.LocalPath, rec.LaterReplace.Original.Size)
			}
		}
		if w.laterReplaceOne(id, busy, busyWhy, pre, disk, proof) {
			replaced = append(replaced, id)
		}
		proof.close()
		if ctx.Err() != nil {
			return replaced
		}
	}
	return replaced
}

// staysBeside ends the reason of a replace that was stopped before any
// exchange: true until a later request moves the files (moveStaleStop).
const staysBeside = "; the copy stays side by side and the original as it is"

// moveStaleStop rewrites the end of a stop told before a person's request to
// delete the original, once that request's exchange left the files anywhere but
// side by side: the reason of the stop stays, and where the files are is said
// as it is now. rec has a result, corrected already.
func moveStaleStop(rec *Record) {
	if rec.LaterReplace == nil || !strings.HasSuffix(rec.LaterReplace.Stopped, staysBeside) {
		return
	}
	now := ""
	switch res := rec.Result; {
	case res.Replaced:
		now = "; since then the copy took the film's own name, when a person asked to delete the original"
	case rec.State != StateDone || res.OriginalAt != "" || res.OriginalUnsure:
		now = "; since then a person asked to delete the original, and that exchange did not end cleanly"
	default:
		return // still side by side
	}
	lr := *rec.LaterReplace
	lr.Stopped = strings.TrimSuffix(lr.Stopped, staysBeside) + now
	rec.LaterReplace = &lr
}

// seedingTimeout bounds one seeding question to the connectors.
const seedingTimeout = time.Minute

// askSeeding asks the connectors whether a library file is still seeding,
// with its link count left unknown (seeding.WithLinks completes it). Without
// connectors (Config.Seeding nil, or nothing connected) the answer is the
// zero Answer: not asked, the link count alone decides.
func (w *Worker) askSeeding(ctx context.Context, path string, size int64) seeding.Answer {
	if w.cfg.Seeding == nil || path == "" {
		return seeding.Answer{}
	}
	c, cancel := context.WithTimeout(ctx, seedingTimeout)
	defer cancel()
	return w.cfg.Seeding(c, seeding.File{Path: path, Size: size})
}

// seedingRead is one reading of whether an original still seeds.
type seedingRead struct {
	links int
	// answer is the signal the seeding list and the notice name: qBittorrent
	// through the *arr's import record, then a same-named file in a torrent (it
	// only holds), then the link count (seeding decision 2026-12-09).
	answer seeding.Answer
	// fact is what decides. A definite "not seeding" from qBittorrent is quiet
	// even while another link exists; with no connector asked it is the zero
	// Seeding, and the link count alone decides.
	fact placement.Seeding
}

// readSeeding completes pre, the connectors' answer, with the link count of the
// original at local, just read as at. On a mergerfs pool the count through the
// pool can be stale; the member disks' own count is current, and the higher one
// is the safe one.
func (w *Worker) readSeeding(pre seeding.Answer, local string, at fsops.Identity) seedingRead {
	r := seedingRead{links: int(at.Links)}
	if ml, err := w.cfg.MemberLinks(local); err == nil && int(ml) > r.links {
		r.links = int(ml)
	}
	r.answer, r.fact = seeding.Decide(pre, r.links)
	return r
}

// laterReplaceOne scans the original of fix id once and, when the replace is
// due and allowed now, exchanges. It holds the worker's lock, so no fix
// starts and no undo runs meanwhile. pre is the connectors' seeding answer,
// asked before the lock (the zero Answer when not asked), and disk where a pool
// has the two files, found before it too (nil when not looked for). proof is the
// whole read of renumbered files, made before it as well (nil when not made). It
// reports whether the copy took the original's place.
func (w *Worker) laterReplaceOne(id string, busy bool, busyWhy string, pre seeding.Answer, disk *laterDisk, proof *laterProof) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, ok, err := w.cfg.Store.Fix(id)
	if err != nil || !ok || rec.State != StateDone || rec.LaterReplace == nil || rec.LaterReplace.Stopped != "" ||
		rec.Result == nil || rec.Result.Sibling == "" || rec.LocalPath == "" {
		return false
	}
	lr := *rec.LaterReplace
	save := func() bool {
		rec.LaterReplace = &lr
		if err := w.cfg.Store.SaveFix(rec); err != nil {
			w.cfg.Logf("replace after seeding: saving fix %s: %v", rec.ID, err)
		}
		return false
	}
	stop := func(why string) bool {
		lr.Stopped = why + staysBeside
		lr.StoppedAt = w.clock.Now()
		w.cfg.Logf("replace after seeding: fix %s: %s", rec.ID, lr.Stopped)
		return save()
	}
	if later, ok, err := w.cfg.Journal.Job(swap.LaterReplaceJob(rec.JobID())); err != nil {
		w.cfg.Logf("replace after seeding: fix %s: reading the journal: %v", rec.ID, err)
		return false
	} else if ok && !swap.ProofPending(later) {
		// Tried already: the outcome is (or, at the next start, will be)
		// carried into the fix by applyLaterReplace; never a second exchange.
		// It comes before every reason to stop: a stop says that the copy stays
		// side by side, which the exchange may have ended.
		// Saved as applyLaterReplace left it: save() would put this turn's
		// copy of the pending replace back over the outcome.
		was := rec.Result.Replaced
		applyLaterReplace(&rec, later, nil)
		if err := w.cfg.Store.SaveFix(rec); err != nil {
			w.cfg.Logf("replace after seeding: saving fix %s: %v", rec.ID, err)
		} else {
			w.tellLostCopy(rec)
		}
		if !was && rec.Result.Replaced {
			w.afterPlacement(rec, RescanAfterReplace)
		}
		return rec.Result.Replaced
	}
	local := rec.LocalPath
	root, ok := rootOf(local, w.cfg.Roots)
	if !ok {
		return stop("the original is no longer under a configured library root")
	}
	ps, err := w.cfg.Placement(root)
	if err != nil {
		w.cfg.Logf("replace after seeding: fix %s: reading the placement settings: %v", rec.ID, err)
		return false
	}
	if !ps.Preset.IsReplace() {
		return stop("the library no longer replaces originals (" + string(ps.Preset) + ")")
	}
	pub, ok, err := w.cfg.Journal.Job(rec.JobID())
	switch {
	case err != nil:
		w.cfg.Logf("replace after seeding: fix %s: reading the journal: %v", rec.ID, err)
		return false
	case !ok || pub.Op != swap.OpKeepBoth || pub.State != swap.StateDone || pub.Path != rec.Result.Sibling:
		return stop("the journal holds no finished side-by-side publication of this copy")
	}
	// A copy whose test did not pass never replaces its original, however
	// long seeding goes on: stopped now, so it leaves the seeding list and
	// the notice says it no longer waits.
	if rec.CanaryStatus() == CanaryFailed {
		return stop("the test of this copy did not pass")
	}

	// The scan.
	at, err := w.cfg.Identify(local)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return stop("the original is no longer there")
	case err != nil:
		lr.Links, lr.SingleLinkScans, lr.LastScan = 0, 0, w.clock.Now()
		lr.Note = "the original could not be read (" + err.Error() + "); the scans start again"
		return save()
	case !at.Same(lr.Original) && at.SameContent(lr.Original) && at.MTimeNanos == lr.Original.MTimeNanos:
		// Only the whole content of both files can tell now, once the replace is
		// due, and only against what the publication journaled.
		if why := originalEvidence(pub, lr); why != "" {
			return stop("the original has another file number since the copy was made (the library was moved or mounted anew, or a reboot renumbered it), " +
				"so it cannot be proven to be the same file: " + why)
		}
	case !at.Same(lr.Original):
		return stop("the original changed since the copy was made")
	}
	// Which signal says whether seeding ended: readSeeding. The two-scans rule
	// stays whatever the signal.
	seen := w.readSeeding(pre, local, at)
	ans, fact := seen.answer, seen.fact
	lr.Links, lr.LastScan, lr.Seeding = seen.links, w.clock.Now(), &ans
	quiet := fact.Quiet(lr.Links)
	if quiet {
		lr.SingleLinkScans++
	} else {
		lr.SingleLinkScans = 0
	}
	due := placement.LaterReplaceDueWith(fact, lr.Links, lr.SingleLinkScans)
	markSeedingWait(&rec, quiet, due, lr.LastScan)
	if !due {
		fromQBit := ans.Source == seeding.SourceQBittorrent || ans.Source == seeding.SourceQBittorrentHint
		switch {
		case fromQBit && quiet:
			lr.Note = fmt.Sprintf("%s (%d of %d scans in a row); it is replaced after the next one",
				ans.Reason, lr.SingleLinkScans, placement.SingleLinkScansToReplace)
		case fromQBit:
			lr.Note = ans.Reason + "; the copy stays side by side"
		case ans.State == seeding.NotKnown && lr.Links == 1:
			lr.Note = ans.Reason + "; the copy stays side by side"
		case lr.Links == 1:
			lr.Note = fmt.Sprintf("the original has no other link (%d of %d scans in a row); it is replaced after the next one",
				lr.SingleLinkScans, placement.SingleLinkScansToReplace)
		default:
			lr.Note = fmt.Sprintf("the original still has %d links, probably seeding; the copy stays side by side", lr.Links)
		}
		return save()
	}

	// Due. What still holds the exchange back, and for how long.
	if rec.CanaryStatus() == CanaryWaiting {
		lr.Note = "seeding has ended; the original is replaced once the test of this copy is answered"
		return save()
	}
	if busy {
		lr.Note = "seeding has ended; the original is replaced when nothing plays (" + busyWhy + ")"
		return save()
	}
	if w.cur != nil {
		if r, ok := rootOf(w.cur.rec.LocalPath, w.cfg.Roots); ok && r == root {
			lr.Note = "seeding has ended; the original is replaced when the fix running on this library ends"
			return save()
		}
	}
	caps, err := w.cfg.Probe(root)
	if err != nil {
		lr.Note = "seeding has ended; the library's filesystem could not be probed (" + err.Error() + "); tried again at the next scan"
		return save()
	}
	byDisk := !caps.ReplaceAllowed() && caps.ReplaceViaMember()
	switch {
	case byDisk && !ps.MemberDiskReplace:
		return stop("replacing through the pool's disk is turned off for this library")
	case !caps.ReplaceAllowed() && !byDisk && caps.Member != nil && ps.MemberDiskReplace:
		// One disk mounted late or read-only turns the whole pool down until
		// the next check, so this is not the last word.
		lr.Note = "seeding has ended; the pool's disks do not allow the replace now (" + caps.Member.Reason +
			"); it is tried again at the next scan after the library folder is checked again"
		return save()
	case !caps.ReplaceAllowed() && !byDisk:
		return stop("this library's filesystem refused the trial exchange")
	}
	copyAt, err := w.cfg.Identify(pub.Path)
	drifted := err == nil && (!at.Same(lr.Original) || !copyAt.Same(pub.NewFile))
	if err != nil || drifted && fsops.RenumberedWhy(pub.NewFile, copyAt) != "" {
		return stop("the copy " + pub.Path + " is not the file that was published")
	}
	if filepath.Dir(pub.Path) != filepath.Dir(local) {
		return stop("the copy is not in the original's folder")
	}
	if drifted {
		// Without the evidence, or with another file in between, no read helps.
		if _, why := renumbered(rec, pub, at, copyAt, nil); why != "" {
			return stop("the original or its copy has another file number since the copy was made, so they cannot be proven to be the same files: " + why)
		}
	}

	// This scan's marks (EndedAt among them) reach the store with the
	// outcome below. Should the process stop between the exchange and that
	// save, or the save fail, the recovery that applies the journal's outcome
	// to the stored record sets EndedAt from the journal (applyLaterReplace).
	// The exchange reads both names again right before it moves anything:
	// the original the copy was made from, and the copy its publication
	// journaled.
	job := swap.LaterReplaceJob(pub.JobID)
	var got swap.Record
	if byDisk {
		why, final := disk.ready(at, copyAt, pub)
		if why == "" {
			if open := ownHandles(local); len(open) > 0 {
				why = errPoolHandle.Error()
			}
		}
		switch {
		case final:
			return stop(why)
		case why != "":
			lr.Note = "seeding has ended; " + why + "; tried again at the next scan"
			return save()
		}
	}
	switch {
	case drifted:
		if why, final := proof.onProof(&lr, at, copyAt); final {
			return stop(why)
		} else if why != "" {
			lr.Note = "seeding has ended; " + why + "; tried again at the next scan"
			return save()
		}
		rec.LaterReplace = &lr // applyLaterReplace counts on it
		got, err = proof.proven.Replace()
	case byDisk:
		got, err = disk.replace(w.cfg.Swapper, job, filepath.Dir(local), pub)
	default:
		got, err = w.cfg.Swapper.Replace(job, local, pub.Path, lr.Original, pub.NewFile)
	}
	if err != nil && got.JobID == "" { // nothing was journaled, nothing moved
		if drifted {
			if why, final := proofFailed(&lr, "the replace could not start ("+err.Error()+")"); final {
				return stop(why)
			}
		}
		lr.Note = "seeding has ended; the replace could not start (" + err.Error() + "); tried again at the next scan"
		return save()
	}
	applyLaterReplace(&rec, got, err)
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		w.cfg.Logf("replace after seeding: saving fix %s: %v", rec.ID, err)
	} else {
		w.tellLostCopy(rec)
	}
	if rec.Result.Replaced {
		if lr := rec.LaterReplace; lr != nil {
			w.cfg.Logf("replace after seeding: fix %s: the copy holds the original's name %s; %s", rec.ID, rec.Result.Sibling, lr.Stopped)
		} else if rec.Result.HeldOriginal == "" {
			w.cfg.Logf("replace after seeding: fix %s: the copy took the original's name %s; the original could not be parked yet and may be at %s",
				rec.ID, rec.Result.Sibling, rec.Result.OriginalAt)
		} else {
			w.cfg.Logf("replace after seeding: fix %s: the copy took the original's name %s; the original is held under %s",
				rec.ID, rec.Result.Sibling, rec.Result.HeldOriginal)
		}
		w.afterPlacement(rec, RescanAfterReplace)
		return true
	}
	return false
}

// applyLaterReplace carries the outcome of the exchange that follows a
// side-by-side publish into its fix: published (done, or exchanged with only
// the parking left to a later start) makes the copy's place the original's
// name; a conflict or refusal stops the replace for good, and one that lost
// or moved the copy corrects the fix (correctAfterConflict); anything else
// waits for the next start, which finishes the journal's job.
func applyLaterReplace(rec *Record, r swap.Record, err error) {
	if rec.Result == nil {
		return
	}
	if rec.DeleteOriginal != nil {
		applyDeleteOriginal(rec, r, err)
		return
	}
	lr := LaterReplace{}
	if rec.LaterReplace != nil {
		lr = *rec.LaterReplace
	}
	if swap.ProofPending(r) { // no outcome: nothing was renamed, and a later scan tries again
		why, final := proofFailed(&lr, "seeding has ended; "+r.Note)
		if final {
			lr.Stopped, lr.StoppedAt = why+staysBeside, r.UpdatedAt
		} else {
			lr.Note = why
		}
		rec.LaterReplace = &lr
		return
	}
	switch r.State {
	case swap.StateDone, swap.StateExchanged:
		rec.Result.Sibling, rec.Result.Replaced = swap.PoolName(r, r.Path), true
		placeOriginal(rec.Result, r)
		rec.LaterReplace = nil
		// A wait whose end the scan marked only in memory (the process
		// stopped, or the save failed, before the outcome was kept) ends at
		// the exchange, so the notice says the copy replaced its original.
		if sw := rec.SeedingWait; sw != nil && !sw.WaitSince.IsZero() && sw.EndedAt.IsZero() {
			end := *sw
			if end.EndedAt = r.UpdatedAt; end.EndedAt.IsZero() {
				end.EndedAt = lr.LastScan
			}
			rec.SeedingWait = &end
		}
		return
	case swap.StateConflict, swap.StateRefused:
		why := r.Note
		if why == "" && err != nil {
			why = err.Error()
		}
		lr.StoppedAt = r.UpdatedAt
		lead := "the replace after seeding was not made: "
		if uncleanReplace(r) {
			lead = "the replace after seeding did not end cleanly: "
		}
		lr.Stopped = lead + why + nothingOverwritten(r)
		if at := copyPlace(r); at != "" && at != r.Converted {
			lr.Stopped += "; the copy was set aside at " + swap.PoolName(r, at)
		}
		correctAfterConflict(rec, r, lr.Stopped)
	default:
		lr.Note = "the replace after seeding did not finish"
		if err != nil {
			lr.Note += " (" + err.Error() + ")"
		}
		lr.Note += "; the next start of the service finishes it"
	}
	rec.LaterReplace = &lr
}

// reflectLaterReplace carries a replayed exchange that followed a side-by-side
// publish into its fix. It returns as reflect does.
func (w *Worker) reflectLaterReplace(r swap.Record, err error) (tell func(), _ error) {
	pubJob := swap.PublicationJob(r.JobID)
	id, ok := fixIDOf(pubJob)
	if !ok {
		return nil, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, ok, ferr := w.cfg.Store.Fix(id)
	if ferr != nil {
		return nil, storeErr(ferr)
	}
	if !ok || rec.JobID() != pubJob || rec.State != StateDone {
		return nil, nil
	}
	if rec.Result != nil { // applyLaterReplace writes into it, and the save may fail
		res := *rec.Result
		rec.Result = &res
	}
	was := rec.Result != nil && rec.Result.Replaced
	applyLaterReplace(&rec, r, err)
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		return nil, storeErr(err)
	}
	return func() {
		w.cfg.Logf("journal: fix %s: replace after seeding is %s", rec.ID, r.State)
		w.tellLostCopy(rec)
		if !was && rec.Result != nil && rec.Result.Replaced {
			w.afterPlacement(rec, RescanAfterReplace)
		}
	}, nil
}
