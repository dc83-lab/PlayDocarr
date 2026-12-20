//go:build linux

package fsops

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// liveMemberOps reads the seams at call time, so tests can replace them.
func liveMemberOps() memberOps {
	return memberOps{mountOf: mountOf, getAttr: getxattr, open: openName, identify: identifyFile, wait: sleepCtx}
}

// ResolveMember finds the one disk of a mergerfs pool that holds the file
// poolPath, and proves that the pool and the disk show the same file: mergerfs
// names exactly one path, at the file's own place on a disk this service sees
// as a writable local mount; opened on both sides without following a symlink,
// size, mtime and sampled hash agree; and the pool's answer is the same one
// cache period later (cache, or the pool's own setting when that is longer).
// Whether the disks can exchange files is the probe's question
// (Capabilities.ReplaceViaMember), not asked here.
//
// Every refusal wraps ErrMemberUnresolved; a ctx that ends returns its error.
// Every descriptor is closed on return: an open pool handle would keep new
// pool opens on the old bytes after an exchange.
func ResolveMember(ctx context.Context, poolPath string, cache time.Duration) (MemberFile, error) {
	return liveMemberOps().resolveMember(ctx, poolPath, cache)
}

// PoolGuard is the branch guard of a member operation: the pool must serve
// poolName from memberName and from nowhere else. A refusal is a *BranchError
// naming the disk of each copy; when the pool gave no answer it is Uncounted.
func PoolGuard(poolName, memberName string) error {
	return liveMemberOps().poolGuard(poolName, memberName)
}

// PoolShows reports whether the pool already serves the copy want under
// poolName, proven by content: token and inode can be new while the bytes are
// still the old file's
// (docs/measurements/2026-12-18-mergerfs-open-handle-stale-read.md). Through a
// descriptor opened for this call, the token, the sampled hash and then the
// full SHA-256 must be want's, with PoolGuard passing before and after. When
// it does not, or ctx ends, the answer is false and the reason.
func PoolShows(ctx context.Context, poolName, memberName string, want Identity) (bool, string) {
	return liveMemberOps().poolShows(ctx, poolName, memberName, want)
}

// PoolShowsFile is PoolShows for a file whose full SHA-256 is not known
// beforehand, or whose full read the caller keeps account of: full is asked for
// it only once the pool's token (want.Token, which may be none) and sampled
// hash are want's, right before the pool's file is read whole. An error or ""
// from full ends the check with false.
func PoolShowsFile(ctx context.Context, poolName, memberName string, want Identity, full func() (string, error)) (bool, string) {
	return liveMemberOps().poolShowsFile(ctx, poolName, memberName, want, full)
}

// PoolCachePeriod is how long the kernel may answer from its cache of the pool
// that holds poolName (MergerfsFacts.CachePeriod), as the pool is set now.
func PoolCachePeriod(poolName string) (time.Duration, error) {
	return liveMemberOps().poolCachePeriod(poolName)
}

// PinnedDir holds one folder open, so that every operation on a name in it
// reaches that folder whatever happens to its path. It must not be closed
// while another goroutine uses it or a path it returned.
type PinnedDir struct {
	dir string
	id  DirIdentity
	fd  int
}

// PinDir opens dir without following a symlink and pins it when it is the
// folder want; another folder there, or none (MismatchError.Absent), is an
// error wrapping ErrMismatch. Without
// a working /proc, which Path needs, it is an error too.
func PinDir(dir string, want DirIdentity) (*PinnedDir, error) {
	fd, err := openDirAs(dir, want, oPath)
	if err != nil {
		return nil, err
	}
	p := &PinnedDir{dir: dir, id: want, fd: fd}
	var st syscall.Stat_t
	if err := syscall.Stat(p.Path("."), &st); err != nil {
		p.Close()
		return nil, fmt.Errorf("pin folder %s: /proc is needed: %w", dir, err)
	}
	if uint64(st.Dev) != want.Device || uint64(st.Ino) != want.Inode {
		p.Close()
		return nil, fmt.Errorf("pin folder %s: /proc does not lead to the open folder", dir)
	}
	return p, nil
}

// ID is the identity of the pinned folder.
func (p *PinnedDir) ID() DirIdentity { return p.id }

// Path names base, one path element, inside the pinned folder; "." is the
// folder itself. For any other base, and after Close, it is a path that never
// exists.
func (p *PinnedDir) Path(base string) string {
	if base != "." && (base == "" || validKeepBase(base) != "") {
		return procFdPath(-1, "invalid")
	}
	return procFdPath(p.fd, base)
}

// Recheck returns an error wrapping ErrMismatch when the folder's path no
// longer leads to the pinned folder.
func (p *PinnedDir) Recheck() error {
	if p.fd < 0 {
		return fmt.Errorf("pinned folder %s: %w", p.dir, fs.ErrClosed)
	}
	fd, err := openDirAs(p.dir, p.id, oPath)
	if err != nil {
		return err
	}
	return syscall.Close(fd)
}

// Close lets the folder go; a second call does nothing.
func (p *PinnedDir) Close() error {
	if p.fd < 0 {
		return nil
	}
	fd := p.fd
	p.fd = -1
	return syscall.Close(fd)
}

// OwnHandlesUnder lists this process's open descriptors on the file path, also
// when its name was removed since. A descriptor table that cannot be read is
// reported as an entry too: unknown must never look like "none open".
func OwnHandlesUnder(path string) []string {
	const table = "/proc/self/fd"
	if real, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		path = filepath.Join(real, filepath.Base(path))
	}
	entries, err := os.ReadDir(table)
	if err != nil {
		return []string{"unknown: " + err.Error()}
	}
	var out []string
	for _, e := range entries {
		name := filepath.Join(table, e.Name())
		link, err := os.Readlink(name)
		switch {
		case errors.Is(err, fs.ErrNotExist): // closed since the listing
		case err != nil:
			out = append(out, "unknown: "+err.Error())
		case link == path || link == path+" (deleted)":
			out = append(out, name)
		}
	}
	return out
}
