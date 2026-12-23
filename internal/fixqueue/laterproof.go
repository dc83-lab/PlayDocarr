package fixqueue

// A replace after seeding whose original or copy a reboot renumbered
// (docs/decisions/2026-12-23-later-replace-after-renumbering.md).
//
// The strict check refuses such a file. When everything else still matches and
// the publication journaled the SHA-256 of both files, they are read whole and
// the exchange runs on that proof (swap/renumbered.go). The read takes minutes,
// so it runs without the worker's lock, one film at a time, and only once
// everything that may be known before it says that the replace is due. Playback,
// a blackout or a stop ends it. Then the connectors and the idle rule are asked
// again, and laterReplaceOne decides everything anew under the lock; the proof
// only stands in for the two numbers. A proof is never kept for a later scan.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/seeding"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// maxFailedProofs is how many whole reads may end without an answer before the
// replace stops for a person: each costs the disk both files.
const maxFailedProofs = 3

// laterProof is one whole read of an original and its copy.
type laterProof struct {
	proven   swap.Proven    // nil: err says why
	orig, cp fsops.Identity // the files it is about, as read under the library's names before it
	err      error
	stopped  string // what ended the read before it was done
	done     func() // lets the library's fixes start again
}

func (p *laterProof) close() {
	if p == nil {
		return
	}
	if p.proven != nil {
		_ = p.proven.Close()
	}
	p.done()
}

// originalEvidence says why the publication pub cannot prove a renumbered
// original of lr, or "".
func originalEvidence(pub swap.Record, lr LaterReplace) string {
	if pub.MadeFrom == nil {
		return "the journal does not hold the original's full SHA-256"
	}
	if !pub.MadeFrom.Same(lr.Original) {
		return "the journal holds the SHA-256 of another original"
	}
	return fsops.PairEvidence(*pub.MadeFrom, pub.NewFile)
}

// renumbered describes to the swapper the exchange of rec's original and copy,
// read as at and copyAt now, on d's disk when d is set. why: they can never be
// proven.
func renumbered(rec Record, pub swap.Record, at, copyAt fsops.Identity, d *laterDisk) (q swap.Renumbered, why string) {
	if why := originalEvidence(pub, *rec.LaterReplace); why != "" {
		return q, why
	}
	q = swap.Renumbered{JobID: swap.LaterReplaceJob(pub.JobID), Path: rec.LocalPath, Converted: pub.Path,
		Original: swap.RenumberedFile{Name: rec.LocalPath, Journaled: *pub.MadeFrom, Live: at, OnDisk: at},
		Copy:     swap.RenumberedFile{Name: pub.Path, Journaled: pub.NewFile, Live: copyAt, OnDisk: copyAt}}
	if d != nil {
		q.Path, q.Converted, q.Original.OnDisk, q.Copy.OnDisk = d.orig.Path, d.copy.Path, d.orig.Member, d.copy.Member
		q.Route = &swap.MemberRoute{PoolDir: filepath.Dir(rec.LocalPath), Branch: d.orig.Branch, DirID: d.dir, PoolOriginal: d.orig.Pool}
	}
	return q, swap.RenumberedWhy(q.Original, q.Copy)
}

// proveLater reads the original and the copy of fix id whole when the replace
// is due at this scan and only a proof is missing. nil: there is nothing to
// read, or something else holds the replace back, which laterReplaceOne says.
// The caller closes the answer after laterReplaceOne.
func (w *Worker) proveLater(ctx context.Context, id string, pre seeding.Answer, disk *laterDisk) *laterProof {
	rec, ok, err := w.cfg.Store.Fix(id)
	if err != nil || !ok || rec.State != StateDone || rec.LaterReplace == nil || rec.LaterReplace.Stopped != "" ||
		rec.Result == nil || rec.Result.Sibling == "" || rec.LocalPath == "" ||
		rec.CanaryStatus() == CanaryWaiting || rec.CanaryStatus() == CanaryFailed {
		return nil
	}
	lr := *rec.LaterReplace
	root, ok := rootOf(rec.LocalPath, w.cfg.Roots)
	if !ok {
		return nil
	}
	ps, err := w.cfg.Placement(root)
	if err != nil || !ps.Preset.IsReplace() {
		return nil
	}
	pub, ok, err := w.cfg.Journal.Job(rec.JobID())
	if err != nil || !ok || pub.Op != swap.OpKeepBoth || pub.State != swap.StateDone || pub.Path != rec.Result.Sibling {
		return nil
	}
	later, tried, err := w.cfg.Journal.Job(swap.LaterReplaceJob(pub.JobID))
	if err != nil || tried && !swap.ProofPending(later) {
		return nil
	}
	at, err := w.cfg.Identify(rec.LocalPath)
	if err != nil {
		return nil
	}
	copyAt, err := w.cfg.Identify(pub.Path)
	if err != nil || at.Same(lr.Original) && copyAt.Same(pub.NewFile) {
		return nil
	}
	seen := w.readSeeding(pre, rec.LocalPath, at)
	if !seen.fact.Quiet(seen.links) || !placement.LaterReplaceDueWith(seen.fact, seen.links, lr.SingleLinkScans+1) {
		return nil
	}
	caps, err := w.cfg.Probe(root)
	if err != nil {
		return nil
	}
	if caps.ReplaceAllowed() {
		disk = nil
	} else if why, _ := disk.ready(at, copyAt, pub); !caps.ReplaceViaMember() || !ps.MemberDiskReplace || why != "" {
		return nil
	}
	q, why := renumbered(rec, pub, at, copyAt, disk)
	if why != "" {
		return nil
	}
	q.Earlier = later.Rebinds

	if why := w.proofHeld(); why != "" {
		return &laterProof{orig: at, cp: copyAt, stopped: why, done: func() {}}
	}
	w.mu.Lock()
	running := ""
	if w.cur != nil {
		running, _ = rootOf(w.cur.rec.LocalPath, w.cfg.Roots)
	}
	if running == root || w.purgeRoot != "" {
		purging := w.purgeRoot != ""
		w.mu.Unlock()
		if !purging {
			return nil // told by laterReplaceOne
		}
		return &laterProof{orig: at, cp: copyAt, stopped: "the retention purge is reading a file whole", done: func() {}}
	}
	w.proofRoot = root
	w.mu.Unlock()
	p := &laterProof{orig: at, cp: copyAt, done: func() { w.mu.Lock(); w.proofRoot = ""; w.mu.Unlock() }}

	w.cfg.Logf("replace after seeding: fix %s: the original or its copy has another file number since the copy was made; both are read whole now", rec.ID)
	began := w.clock.Now()
	c, cancel := context.WithCancel(ctx)
	ended := w.watchProof(c, cancel)
	p.proven, p.err = w.cfg.Swapper.ProveRenumbered(c, q)
	cancel()
	p.stopped = <-ended
	switch {
	case p.err == nil:
		p.stopped = "" // it passed before the stop reached it
	case ctx.Err() != nil:
		p.stopped = "the service is stopping"
	}
	if p.err != nil {
		p.proven = nil // whatever an implementation returned beside its error
		w.cfg.Logf("replace after seeding: fix %s: the two files are not proven: %v", rec.ID, p.err)
	} else {
		w.cfg.Logf("replace after seeding: fix %s: both files read whole in %.0f s; each is the journaled one", rec.ID, w.clock.Now().Sub(began).Seconds())
	}
	return p
}

// proofRootNow is the library root on which a replace after seeding reads two
// files whole now, or "".
func (w *Worker) proofRootNow() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.proofRoot
}

// proofHeld says why no whole read may run now although nothing plays: a
// blackout (a backup, a parity check). Settings that cannot be read hold too.
func (w *Worker) proofHeld() string {
	s, err := w.cfg.Work()
	if err != nil {
		return "the work settings could not be read: " + err.Error()
	}
	if black, why, _ := work.InBlackout(w.clock.Now(), s); black {
		return why
	}
	return ""
}

// watchProof ends a whole read when something plays, the media server does not
// answer, or a blackout begins, checked every CheckEvery as for a running fix.
// The channel yields once, after ctx ends: what it ended the read for, or "".
func (w *Worker) watchProof(ctx context.Context, cancel context.CancelFunc) <-chan string {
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
				b, why := w.busy(ctx)
				if !b {
					why = w.proofHeld()
				}
				if why != "" && ctx.Err() == nil {
					cancel()
					out <- why
					return
				}
			}
		}
	}()
	return out
}

// onProof says why the exchange of a renumbered pair must not run on p, or "":
// at and copyAt are the two files as they are now. final: a later scan would
// find the same. It counts a read without an answer on lr.
func (p *laterProof) onProof(lr *LaterReplace, at, copyAt fsops.Identity) (why string, final bool) {
	const read = "the original or its copy has another file number since the copy was made, so both are read whole first"
	switch {
	case p == nil:
		return read, false
	case p.stopped != "":
		return read + "; that was not done now (" + p.stopped + ")", false
	case errors.Is(p.err, fsops.ErrNotProven):
		return "the original or its copy has another file number since the copy was made, and they could not be proven to be the same files: " + p.err.Error(), true
	case p.err != nil:
		return proofFailed(lr, read+"; that failed: "+p.err.Error())
	case !p.orig.Same(at) || !p.cp.Same(copyAt):
		return proofFailed(lr, read+"; one of them changed since")
	}
	return "", false
}

// proofFailed counts one more whole read that brought no exchange.
func proofFailed(lr *LaterReplace, why string) (string, bool) {
	lr.FailedProofs++
	if lr.FailedProofs < maxFailedProofs {
		return why, false
	}
	return fmt.Sprintf("%s; this was try %d without a result", why, lr.FailedProofs), true
}
