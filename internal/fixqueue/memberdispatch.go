package fixqueue

// Which way a fix publishes in a library that replaces originals, and how an
// attempt enters the disk of a mergerfs pool
// (docs/decisions/2026-12-18-replace-via-member-disk.md). An ordinary root
// replaces by its own exchange. A pool that refused the exchange, whose disks
// the probe qualified, replaces on the disk that holds the file, only with the
// library's opt-in; without it the copy goes side by side and says why. All of
// it is behind the replace gate: placementFor decides nothing here while the
// gate is shut.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// dispatch is how an attempt in a library with a replace preset publishes. The
// zero value is the ordinary way: what the preset says, on the library's own
// filesystem.
type dispatch struct {
	member bool   // on the pool's disk that holds the file
	beside string // set: side by side for good, and why
}

// ByMemberDisk: how a library with these settings publishes on a root with this
// probe is decided by memberDispatch: its pool can replace through its disks, or
// the opt-in is off on a mergerfs pool whose disks do not qualify now (their
// mounts taken away after the opt-in, say), where the copy goes side by side all
// the same (the decision's reversal).
func ByMemberDisk(ps placement.Settings, caps fsops.Capabilities) bool {
	return caps.ReplaceViaMember() || !caps.ReplaceAllowed() && caps.Member != nil && !ps.MemberDiskReplace
}

// memberDispatch is the dispatch on a root that can replace only through the
// pool's disks (ByMemberDisk); code is set when neither way is possible.
func memberDispatch(ps placement.Settings, caps fsops.Capabilities) (d dispatch, code, why string) {
	action, reason := placement.MemberRootAction(ps)
	switch {
	case action == placement.Exchange:
		return dispatch{member: true}, "", ""
	case action == placement.PlaceBy && caps.KeepBothAllowed():
		return dispatch{beside: reason}, "", ""
	}
	return dispatch{}, RefuseFilesystem, "this library's pool refused the trial exchange and both ways to publish a copy without overwriting a name in its probe; " +
		"it can only be report only here"
}

// resolveMember, identifyDir and pinFolder are the fsops calls an attempt
// enters the disk with; test seams.
var (
	resolveMember = fsops.ResolveMember
	identifyDir   = fsops.IdentifyDir
	pinFolder     = func(dir string, want fsops.DirIdentity) (fix.PinnedFolder, func() error, error) {
		p, err := fsops.PinDir(dir, want)
		if err != nil {
			return nil, nil, err // never a nil *PinnedDir inside the interface
		}
		return p, p.Close, nil
	}
)

// errNotOnOneDisk: the file could not be tied, beyond doubt, to one disk of the
// pool. The fix is refused; nothing was written anywhere.
var errNotOnOneDisk = errors.New("the film was left untouched: it cannot be replaced through the pool's disk")

// enterMember turns job, planned on the pool's path local, into a job on the
// disk that holds the file: it finds that disk, pins the film's folder there
// and sets the publisher (the exchange, or for a copy that replaces its original
// after seeding the publish beside it, with what publishWaiting's from vouches for).
// The caller calls done once the job has ended. It
// waits one cache period of the pool, until ctx ends at most. It writes nothing.
func (w *Worker) enterMember(ctx context.Context, job *fix.Job, local string, from func() *fsops.Identity) (done func(), err error) {
	no := func(err error) (func(), error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %w", errNotOnOneDisk, err)
	}
	// The pool's own cache setting decides the wait (fsops.ResolveMember).
	mf, err := resolveMember(ctx, local, 0)
	if err != nil {
		return no(err)
	}
	dir := filepath.Dir(mf.Path)
	id, err := identifyDir(dir)
	if err != nil {
		return no(err)
	}
	pin, unpin, err := pinFolder(dir, id)
	if err != nil {
		return no(err)
	}
	job.Original = mf.Path
	job.Member = &fix.MemberJob{PoolOriginal: local, Pin: pin}
	if job.Replace {
		job.Publish = w.publishReplaceOnMember(mf.Member, local,
			swap.MemberRoute{PoolDir: filepath.Dir(local), Branch: mf.Branch, DirID: id, PoolOriginal: mf.Pool})
	} else {
		job.Publish = w.publishBesideOnMember(filepath.Dir(local), swap.DiskFolder{Dir: dir, ID: id}, from)
	}
	return func() { _ = unpin() }, nil
}

// inPool names the result of an attempt on a pool's disk as the library knows
// it: the published copy, and a partial name left of it, are in the film's folder
// through the pool. What the journal says of it (noteReplaced, placeOriginal) is
// named so already.
func inPool(res fix.Result, onDisk, local string) fix.Result {
	res.Sibling, res.LeftoverPartial = poolNameOf(res.Sibling, onDisk, local), poolNameOf(res.LeftoverPartial, onDisk, local)
	return res
}

// poolNameOf is the pool's name of a file beside the film, which is onDisk on its
// disk and local through the pool. Any other name stays.
func poolNameOf(name, onDisk, local string) string {
	if name == "" || filepath.Dir(name) != filepath.Dir(onDisk) {
		return name
	}
	return filepath.Join(filepath.Dir(local), filepath.Base(name))
}

// diskOf is the pool's disk a journaled job ran on, "" for any other.
func diskOf(r swap.Record) string {
	if r.Member == nil {
		return ""
	}
	return r.Member.Branch
}
