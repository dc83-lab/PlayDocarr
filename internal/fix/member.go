package fix

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// MemberJob makes a job run on the disk of a mergerfs pool that holds
// the file (docs/decisions/2026-12-18-replace-via-member-disk.md, conditions
// 3-4): a Replace job, or one whose side-by-side copy is to replace the original
// later and must be on its disk for that. Job.Original is then the file's path on that disk: the original is
// read there, the partial is built in that folder, and free space is asked of
// that disk. The pool is only read, to see that it serves the partial from
// that disk and no other.
type MemberJob struct {
	PoolOriginal string       // the original's path through the pool
	Pin          PinnedFolder // the disk's folder that holds Job.Original; the caller closes it after Run
}

// PinnedFolder is a folder held open, so that a name in it is reached
// whatever happens to the folder's path; *fsops.PinnedDir implements it, tests
// on a platform without one pass a fake.
type PinnedFolder interface {
	ID() fsops.DirIdentity
	Path(base string) string // base inside the folder; "." is the folder
	Recheck() error          // the folder's path still leads to it
}

// MemberPartial is what a restart needs to discard, as carefully as the
// attempt itself would, a partial an interrupted member job left: the queue
// stores it before the partial is claimed (Job.BeforeClaim).
type MemberPartial struct {
	Path string            `json:"path"` // on the disk
	Pool string            `json:"pool"` // the same name through the pool
	Dir  fsops.DirIdentity `json:"dir"`  // the disk's folder it was claimed in
}

// Partial describes the job's partial, named by its path on the disk.
func (m *MemberJob) Partial(path string) *MemberPartial {
	return &MemberPartial{Path: path, Pool: filepath.Join(filepath.Dir(m.PoolOriginal), filepath.Base(path)), Dir: m.Pin.ID()}
}

// siblingPath is the side-by-side copy's name on the disk. It is derived from
// the pool's path, whose folders are the ones the library names (a disk's top
// folder is not), and it must be free in the whole pool: another disk may hold a
// file of that name.
func (m *MemberJob) siblingPath(j Job, ext string) (string, error) {
	inPool, err := SiblingPath(m.PoolOriginal, j.Kind, j.Label, ext)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(inPool); err == nil {
		return "", fmt.Errorf("%w: %s", ErrTaken, filepath.Base(inPool))
	} else if !os.IsNotExist(err) {
		return "", err
	}
	return filepath.Join(filepath.Dir(j.Original), filepath.Base(inPool)), nil
}

// check refuses a member job whose parts do not belong together, before
// anything is read.
func (m *MemberJob) check(j Job) error {
	switch {
	case m.Pin == nil:
		return errors.New("fix: the folder on the pool's disk is not pinned")
	case j.BeforeClaim == nil:
		return errors.New("fix: a partial on a pool's disk is never claimed before it is stored")
	case !filepath.IsAbs(m.PoolOriginal) || filepath.Clean(m.PoolOriginal) != m.PoolOriginal ||
		m.PoolOriginal == j.Original || filepath.Base(m.PoolOriginal) != filepath.Base(j.Original):
		return fmt.Errorf("fix: %q is not the pool's name of %s", m.PoolOriginal, j.Original)
	}
	if err := m.Pin.Recheck(); err != nil {
		return fmt.Errorf("fix: the folder on the pool's disk: %w", err)
	}
	pinned, err := os.Stat(m.Pin.Path("."))
	if err != nil {
		return fmt.Errorf("fix: the folder on the pool's disk: %w", err)
	}
	dir, err := os.Stat(filepath.Dir(j.Original))
	if err != nil {
		return err
	}
	if !os.SameFile(pinned, dir) {
		return fmt.Errorf("fix: the pinned folder is not the one that holds %s", j.Original)
	}
	return nil
}

// poolGuard is fsops.PoolGuard; a test seam.
var poolGuard = fsops.PoolGuard

// claimMember claims the partial inside the pinned folder. The service
// reaches it only through the pin; the media tools, which are other processes
// and cannot use the pin, are handed its plain path between two Checks, each
// of which proves that the path still leads to the claimed file.
func claimMember(m *MemberJob, path string, perm os.FileMode) (Claim, error) {
	c, err := claimAt(path, m.Pin.Path(filepath.Base(path)), perm)
	if err != nil {
		return Claim{}, err
	}
	c.pin, c.pool = m.Pin, m.Partial(path).Pool
	return c, nil
}

// confirmMember runs right after the claim, before anything is written: the
// partial has its token (without one the exchange could not tell it, nor the
// pool's view of it be confirmed) and the pool serves its name from this disk
// alone. A plain claim passes.
func (c Claim) confirmMember() error {
	if c.pin == nil {
		return nil
	}
	if c.Token == "" {
		return fmt.Errorf("fix: the copy on the pool's disk got no provenance token: %w", c.TokenErr)
	}
	if err := poolGuard(c.pool, c.Path); err != nil {
		return fmt.Errorf("fix: the pool does not show the new copy where it is: %w", err)
	}
	return c.Check()
}

// memberConflict marks a refusal to discard a partial on a pool's disk.
func memberConflict(err error) error {
	return fmt.Errorf("conflict on the pool's disk, nothing was removed: %w", err)
}

// pinFolder is fsops.PinDir with its Close; a test seam.
var pinFolder = func(dir string, want fsops.DirIdentity) (PinnedFolder, func() error, error) {
	p, err := fsops.PinDir(dir, want)
	if err != nil {
		return nil, nil, err // never a nil *PinnedDir inside the interface
	}
	return p, p.Close, nil
}

// DiscardMemberLeftover is DiscardLeftover for a partial an interrupted member
// job left. It removes it only through the folder it was claimed in, while it
// is a regular file with a single name and the pool serves that name from this
// disk alone; those checks run again after the pool answered, on the same
// file. It reports whether it removed one; false without an error means
// nothing is there. Every refusal leaves the partial and is a
// *PartialLeftError.
func DiscardMemberLeftover(p MemberPartial) (bool, error) {
	left := func(err error) (bool, error) {
		return false, &PartialLeftError{Path: p.Path, Err: memberConflict(err)}
	}
	pin, unpin, err := pinFolder(filepath.Dir(p.Path), p.Dir)
	if err != nil {
		return left(err)
	}
	defer unpin()
	at := pin.Path(filepath.Base(p.Path))
	if exists, err := singleNamePartial(at); err != nil {
		return left(err)
	} else if !exists {
		return false, nil
	}
	fi, err := os.Lstat(at)
	if err != nil {
		return left(err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return left(ErrClaimChanged)
	}
	// From here it is this one file or nothing, as for a claim of this process.
	c := Claim{Path: p.Path, at: at, dev: uint64(st.Dev), ino: uint64(st.Ino), pin: pin, pool: p.Pool} //nolint:unconvert
	if err := c.Discard(); err != nil {
		return false, &PartialLeftError{Path: p.Path, Err: err}
	}
	return true, nil
}
