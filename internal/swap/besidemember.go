package swap

// A side-by-side copy in a mergerfs pool that is to replace its original later
// (docs/decisions/2026-12-22-replace-per-film-by-seeding.md). The exchange that
// follows needs both files on one disk and the copy under a single name. The
// pool gives neither: its create policy may put a new file on another disk, and
// it refuses a no-replace rename, so a publish through it leaves the temp name
// as a second link. The copy is therefore built on the disk that holds the
// original, and its publish is a no-replace rename in that disk's folder. What
// is journaled is an ordinary keep-both: the pool's names, and the identity the
// pool reports.

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// DiskFolder is a film's folder on the disk of a pool that holds it.
type DiskFolder struct {
	Dir string            `json:"dir"`
	ID  fsops.DirIdentity `json:"id"`
}

// maxPoolSettle bounds one wait for the kernel's cache of the pool to expire
// around a publish; a pool set to a longer cache period fails the publish
// before anything moves, or keeps the identity the copy had before it.
const maxPoolSettle = 2 * time.Minute

// throughDisk returns a copy of s whose publish of name, a pool path, renames in
// the folder on. The caller calls done when the job returns.
func (s *Swapper) throughDisk(on DiskFolder, name string) (_ *Swapper, done func(), err error) {
	if !filepath.IsAbs(on.Dir) || filepath.Clean(on.Dir) != on.Dir || on.Dir == filepath.Dir(name) || on.ID == (fsops.DirIdentity{}) {
		return nil, nil, fmt.Errorf("swap: %q is not a folder on a disk of the pool of %s", on.Dir, name)
	}
	pin, unpin, err := s.pinDisk(on.Dir, on.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("swap: %w", err)
	}
	c := *s
	c.via = pin
	return &c, func() { _ = unpin() }, nil
}

// pinDisk is fsops.PinDir, or the test's.
func (s *Swapper) pinDisk(dir string, id fsops.DirIdentity) (pinnedFolder, func() error, error) {
	if s.pinFolder != nil {
		return s.pinFolder(dir, id)
	}
	p, err := fsops.PinDir(dir, id)
	if err != nil {
		return nil, nil, err // never a nil *PinnedDir inside the interface
	}
	return p, p.Close, nil
}

// PublishSiblingOnDisk is PublishSibling for a copy built in the folder on, the
// original's on the disk that holds it. converted and sibling are the pool's
// names. Before anything is journaled the pool must serve converted from that
// folder alone, with the content and the token it has there; otherwise nothing
// happens and the error says why. A sibling name taken meanwhile is a conflict,
// as in PublishSibling: the rename overwrites nothing.
func (s *Swapper) PublishSiblingOnDisk(jobID, converted, sibling, fullHash string, on DiskFolder) (Record, error) {
	return s.publishOnDisk(jobID, converted, sibling, fullHash, on, nil)
}

func (s *Swapper) publishOnDisk(jobID, converted, sibling, fullHash string, on DiskFolder, from *fsops.Identity) (Record, error) {
	if filepath.Dir(converted) != filepath.Dir(sibling) {
		return Record{}, fmt.Errorf("swap: sibling must be in the same directory")
	}
	via, done, err := s.throughDisk(on, converted)
	if err != nil {
		return Record{}, err
	}
	defer done()
	newID, err := via.sameOnDisk(converted, filepath.Join(on.Dir, filepath.Base(converted)))
	if err != nil {
		return Record{}, fmt.Errorf("swap: converted file: %w", err)
	}
	newID.FullHash = fullHash
	r := Record{JobID: jobID, Op: OpKeepBoth, Path: sibling, Converted: converted, NewFile: newID, Via: &on, MadeFrom: from}
	if err := via.save(&r, StatePlanned, ""); err != nil {
		return r, err
	}
	return via.advanceKeepBoth(r)
}

// sameOnDisk reads the copy under its pool name and on its disk, and returns the
// pool's identity of it once both show one file. The pool may answer from the
// kernel's cache first, so it is asked again after a cache period.
func (s *Swapper) sameOnDisk(poolName, diskName string) (fsops.Identity, error) {
	guard := fsops.PoolGuard
	if s.poolGuard != nil {
		guard = s.poolGuard
	}
	read := func() (fsops.Identity, error) {
		if err := s.via.Recheck(); err != nil {
			return fsops.Identity{}, fmt.Errorf("%s: %w", FolderChanged, err)
		}
		if err := guard(poolName, diskName); err != nil {
			return fsops.Identity{}, err
		}
		disk, err := s.identifyVia(diskName)
		if err != nil {
			return fsops.Identity{}, fmt.Errorf("on the disk: %w", err)
		}
		pool, err := s.identifyName(poolName)
		switch {
		case err != nil:
			return fsops.Identity{}, fmt.Errorf("through the pool: %w", err)
		case !sameFileOnDisk(disk, pool):
			return fsops.Identity{}, errors.New("the pool does not show the copy as it is on the disk")
		}
		return pool, nil
	}
	id, err := read()
	if err == nil || !s.poolSettles(poolName) {
		return id, err
	}
	return read()
}

// identifyVia reads a name in the pinned folder of the disk.
func (s *Swapper) identifyVia(name string) (fsops.Identity, error) {
	do := fsops.Identify
	if s.identify != nil {
		do = s.identify
	}
	return do(s.via.Path(filepath.Base(name)))
}

// poolSettles waits until the kernel's cache of the pool has expired. false: how
// long that takes is not known, or it is too long to wait here.
func (s *Swapper) poolSettles(poolName string) bool {
	period := fsops.PoolCachePeriod
	if s.poolCachePeriod != nil {
		period = s.poolCachePeriod
	}
	d, err := period(poolName)
	if err != nil || d > maxPoolSettle {
		return false
	}
	time.Sleep(d)
	return true
}

// enterVia is throughDisk for a job that names its disk folder, r.Via: the copy's
// publish, resumed, and its undo. A folder that cannot be entered now, or that
// has none of the copy's names, changes nothing about where the files are: s
// itself is returned, and the pool's own route decides, as for a copy published
// through the pool. The caller calls leave when the job returns.
func (s *Swapper) enterVia(r Record) (on *Swapper, leave func()) {
	stay := func() {}
	if r.Via == nil {
		return s, stay
	}
	on, done, err := s.throughDisk(*r.Via, r.Path)
	if err != nil {
		return s, stay
	}
	for _, name := range []string{r.Path, r.Converted, r.Quarantine} {
		if name == "" {
			continue
		}
		if _, err := on.identifyVia(name); !errors.Is(err, fs.ErrNotExist) {
			return on, done
		}
	}
	done()
	return s, stay
}

// sameFileOnDisk reports whether a, read on the disk, is the file b read through
// the pool: the numbers of the two are never comparable.
func sameFileOnDisk(a, b fsops.Identity) bool {
	return a.SameContent(b) && a.MTimeNanos == b.MTimeNanos && a.Token == b.Token
}

// numberedByPath reports whether a is b under an inode of its own, as a pool with
// inodecalc=path-hash gives a file for each name.
func numberedByPath(a, b fsops.Identity) bool {
	return sameButInode(a, b) && a.Token == b.Token
}

// adoptPoolIdentity runs after a rename on the disk that left the file want, as
// the pool read it before, under name: a pool that numbers a file by its path
// (inodecalc=path-hash) gives it an inode of its own there, which is the one an
// undo or a purge will meet. It returns the note of the finished job. A pool that
// does not show the name yet changes nothing: the record keeps the identity it
// had, and a reader that meets another one asks a person. Off a pool's disk it
// does nothing.
func (s *Swapper) adoptPoolIdentity(r *Record, name string, want fsops.Identity) (note string) {
	if s.via == nil {
		return ""
	}
	at, err := s.identifyName(name)
	if errors.Is(err, fs.ErrNotExist) && s.poolSettles(name) {
		at, err = s.identifyName(name)
	}
	switch {
	case err != nil:
		return "the new name could not be read through the pool yet: " + err.Error()
	case at.Same(want):
		return ""
	case numberedByPath(at, want):
		at.FullHash = r.NewFile.FullHash
		r.NewFile = at
		return "identity re-read under the new name: the pool numbers it by its path"
	}
	return "the pool shows another file under " + name
}
