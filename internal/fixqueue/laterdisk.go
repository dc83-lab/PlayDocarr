package fixqueue

// A replace after seeding on a mergerfs pool
// (docs/decisions/2026-12-22-replace-per-film-by-seeding.md): the exchange runs
// on the one disk that holds both the original and its copy. Which disk that is
// takes a cache period of the pool to prove for each file, so it is found before
// the worker's lock is taken; under the lock the finding must still describe the
// two files as they are, and the swapper checks both again on the disk, right
// before it renames.

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// laterDisk is where a pool has a waiting copy and its original. err: it could
// not be told, which a later scan may.
type laterDisk struct {
	orig, copy fsops.MemberFile
	dir        fsops.DirIdentity // the film's folder on the original's disk
	err        error
}

// findLaterDisk looks for the disk of a copy whose replace may be due at this
// scan, in a library that replaces through its pool's disks. nil: there is
// nothing to look for. It writes nothing.
func (w *Worker) findLaterDisk(ctx context.Context, r Record) *laterDisk {
	if r.LaterReplace.SingleLinkScans+1 < placement.SingleLinkScansToReplace || r.CanaryStatus() == CanaryWaiting ||
		r.Result == nil || r.Result.Sibling == "" || r.LocalPath == "" {
		return nil
	}
	root, ok := rootOf(r.LocalPath, w.cfg.Roots)
	if !ok {
		return nil
	}
	if ps, err := w.cfg.Placement(root); err != nil || !ps.Preset.IsReplace() || !ps.MemberDiskReplace {
		return nil
	}
	if caps, err := w.cfg.Probe(root); err != nil || caps.ReplaceAllowed() || !caps.ReplaceViaMember() {
		return nil
	}
	d := &laterDisk{}
	if d.orig, d.err = resolveMember(ctx, r.LocalPath, 0); d.err != nil {
		return d
	}
	if d.copy, d.err = resolveMember(ctx, r.Result.Sibling, 0); d.err != nil {
		return d
	}
	d.dir, d.err = identifyDir(filepath.Dir(d.orig.Path))
	return d
}

// ready says why the exchange must not run on d, or "": orig and cp are the two
// files as the pool shows them now, pub the copy's publication. final: a later
// scan would find the same.
func (d *laterDisk) ready(orig, cp fsops.Identity, pub swap.Record) (why string, final bool) {
	switch {
	case d == nil:
		return "the disk that holds the film was not looked for yet", false
	case d.err != nil:
		return "the disk that holds the film could not be told (" + d.err.Error() + ")", false
	case !d.orig.Pool.Same(orig) || !d.copy.Pool.Same(cp):
		return "a file changed while its disk was looked for", false
	case d.orig.Branch != d.copy.Branch || filepath.Dir(d.orig.Path) != filepath.Dir(d.copy.Path):
		return "the pool has the original on " + d.orig.Branch + " and the copy on " + d.copy.Branch + ", and one can take the other's place only on one disk", true
	case pub.NewFile.Token == "" || pub.NewFile.FullHash == "" || d.copy.Member.Token != pub.NewFile.Token:
		return "the copy carries no mark that ties it to the one that was verified, so the pool could not be seen to serve it", true
	case d.copy.Member.Links != 1:
		return fmt.Sprintf("the copy has %d names on its disk, and it must have one", d.copy.Member.Links), true
	}
	return "", false
}

// replace is the exchange on d's disk, journaled as job. poolDir is the film's
// folder through the pool. The copy is expected with the full hash its
// publication journaled: ready tied it to that publication.
func (d *laterDisk) replace(s Swapper, job, poolDir string, pub swap.Record) (swap.Record, error) {
	verified := d.copy.Member
	verified.FullHash = pub.NewFile.FullHash
	return s.ReplaceOnMember(job, d.orig.Path, d.copy.Path, d.orig.Member, verified,
		swap.MemberRoute{PoolDir: poolDir, Branch: d.orig.Branch, DirID: d.dir, PoolOriginal: d.orig.Pool})
}
