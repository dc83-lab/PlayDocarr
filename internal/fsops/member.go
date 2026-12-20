package fsops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The reads behind a replace through the member disk
// (docs/decisions/2026-12-18-replace-via-member-disk.md, conditions 3-6): which
// disk holds a pool file, whether the pool serves a name from exactly that
// disk, and whether the pool already shows the new bytes. Nothing here changes
// a file. A pool identity and a member identity of one file differ in device
// and inode by design, so the two are compared by size, mtime and content
// only, and never with Identity.Same.

// ErrMemberUnresolved means ResolveMember could not tell, beyond doubt, which
// one disk holds the file. The error text says why.
var ErrMemberUnresolved = errors.New("fsops: the disk that holds the file is not certain")

// MemberFile is a pool file found on the one disk that holds it.
type MemberFile struct {
	Path   string   // the file's path on the disk
	Branch string   // the disk's top folder, as the pool lists it
	Member Identity // read on the disk
	Pool   Identity // read through the pool
}

// memberOps are the system calls the rules below make; tests replace them.
type memberOps struct {
	mountOf  func(dir string) (MountEntry, error) // the mount that holds dir
	getAttr  func(path, attr string) ([]byte, error)
	open     func(path string) (*os.File, error) // a regular file, never through a symlink at path
	identify func(f *os.File) (Identity, error)
	wait     func(ctx context.Context, d time.Duration) error
}

// sleepCtx waits for d or until ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (o memberOps) allPaths(name string) ([]string, error) {
	v, err := o.getAttr(name, mergerfsAllPaths)
	if err != nil {
		return nil, err
	}
	return parseAllPaths(v), nil
}

// diskOf names the disk a member path is on, for messages only: its mount
// point, or the path's folder when the disk is not a mount of its own here.
func (o memberOps) diskOf(path string) string {
	dir := filepath.Dir(path)
	if m, err := o.mountOf(dir); err == nil && m.MountPoint != "/" {
		return m.MountPoint
	}
	return dir
}

// disksOf lists where each member path is: "on /disks/1, on /disks/2".
func (o memberOps) disksOf(paths []string) string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = "on " + o.diskOf(p)
	}
	return strings.Join(out, ", ")
}

// resolveMember is ResolveMember's decision.
func (o memberOps) resolveMember(ctx context.Context, poolPath string, cache time.Duration) (MemberFile, error) {
	no := func(format string, args ...any) (MemberFile, error) {
		return MemberFile{}, fmt.Errorf("%w: %s: %s", ErrMemberUnresolved, poolPath, fmt.Sprintf(format, args...))
	}
	dir, base := filepath.Dir(poolPath), filepath.Base(poolPath)
	m, err := o.mountOf(dir)
	if err != nil {
		return no("the filesystem type of its folder is unknown: %v", err)
	}
	if m.FSType != mergerfsFSType {
		return no("it is not on a mergerfs pool but on %s", m.FSType)
	}

	// The pool may have been remounted with other disks or settings since it
	// was probed, so what can be checked by reading is checked again.
	facts, err := readMergerfsFacts(func(attr string) ([]byte, error) {
		return o.getAttr(filepath.Join(m.MountPoint, mergerfsControlFile), attr)
	})
	if err != nil {
		return no("the pool's settings could not be read: %s", strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	if facts.CacheWriteback != "false" {
		return no("the pool runs with cache.writeback=%s; it must be false", facts.CacheWriteback)
	}
	for _, b := range facts.Branches {
		if _, why := checkMemberMount(memberDeps{mountOf: o.mountOf}, b); why != "" {
			return no("disk %s of the pool does not qualify: %s", b.Path, why)
		}
	}

	rel, err := poolRel(m.MountPoint, dir)
	if err != nil {
		return no("%v", err)
	}
	paths, err := o.allPaths(poolPath)
	switch {
	case err != nil:
		return no("mergerfs did not say which disk holds it: %v", err)
	case len(paths) == 0:
		return no("mergerfs named no disk for it")
	case len(paths) > 1:
		return no("it is on %d disks of the pool at once (%s)", len(paths), o.disksOf(paths))
	}
	out := MemberFile{Path: paths[0]}
	for _, b := range facts.Branches {
		if filepath.Join(b.Path, rel, base) == out.Path {
			out.Branch = b.Path
		}
	}
	if out.Branch == "" {
		return no("mergerfs says it is at %s, which is not its place on any disk of the pool", out.Path)
	}
	memberDir := filepath.Dir(out.Path)
	if real, err := filepath.EvalSymlinks(memberDir); err != nil {
		return no("its folder on the disk cannot be read: %v", err)
	} else if real != memberDir {
		return no("its folder on the disk is reached through a symlink (%s is %s)", memberDir, real)
	}
	if mm, err := o.mountOf(memberDir); err != nil || mm.MountPoint != out.Branch {
		return no("another filesystem is mounted inside %s, at or above %s", out.Branch, memberDir)
	}

	pf, err := o.open(poolPath)
	if err != nil {
		return no("it cannot be opened through the pool: %v", err)
	}
	defer pf.Close()
	mf, err := o.open(out.Path)
	if err != nil {
		return no("it cannot be opened on the disk: %v", err)
	}
	defer mf.Close()
	both := func() (pool, member Identity, err error) {
		if pool, err = o.identify(pf); err != nil {
			return pool, member, fmt.Errorf("read through the pool: %w", err)
		}
		if member, err = o.identify(mf); err != nil {
			return pool, member, fmt.Errorf("read on the disk: %w", err)
		}
		return pool, member, nil
	}
	if out.Pool, out.Member, err = both(); err != nil {
		return no("%v", err)
	}
	if why := poolMemberDiff(out.Pool, out.Member); why != "" {
		return no("the pool and the disk do not show the same file (%s)", why)
	}

	// The first answer may have come from the kernel's cache of the pool; one
	// cache period later it cannot.
	if err := o.wait(ctx, max(cache, facts.CachePeriod(), 0)); err != nil {
		return MemberFile{}, err
	}
	pool, member, err := both()
	switch {
	case err != nil:
		return no("%v", err)
	case !pool.Same(out.Pool):
		return no("the pool's answer about it changed within one cache period")
	case !member.Same(out.Member):
		return no("it changed on the disk while it was being checked")
	}
	if again, err := o.allPaths(poolPath); err != nil || !slices.Equal(again, paths) {
		return no("the disk that holds it changed while it was being checked")
	}
	return out, nil
}

// poolMemberDiff says how a file read through the pool differs from the one
// read on the disk; "" when size, mtime and sampled content agree.
func poolMemberDiff(pool, member Identity) string {
	switch {
	case pool.Size != member.Size:
		return fmt.Sprintf("size %d through the pool, %d on the disk", pool.Size, member.Size)
	case pool.MTimeNanos != member.MTimeNanos:
		return "different modification times"
	case pool.SampleHash != member.SampleHash:
		return "different content"
	}
	return ""
}

// poolGuard is PoolGuard's decision.
func (o memberOps) poolGuard(poolName, memberName string) error {
	m, err := o.mountOf(filepath.Dir(poolName))
	if err != nil {
		return branchUncounted(poolName, "the filesystem type of its folder is unknown (%v)", err)
	}
	if m.FSType != mergerfsFSType {
		return branchUncounted(poolName, "it is not on a mergerfs pool but on %s", m.FSType)
	}
	paths, err := o.allPaths(poolName)
	switch {
	case err != nil:
		return branchUncounted(poolName, "mergerfs did not say which member disks hold it (%v)", err)
	case len(paths) == 0:
		return branchUncounted(poolName, "mergerfs named no member disk for it")
	case len(paths) > 1:
		return branchConflict(poolName, "it must be only on %s, but mergerfs reports it on %d member disks: %s",
			o.diskOf(memberName), len(paths), o.disksOf(paths))
	case paths[0] != memberName:
		return branchConflict(poolName, "it must be %s, but mergerfs reports it on %s (%s)",
			memberName, o.diskOf(paths[0]), paths[0])
	}
	return nil
}

// poolCachePeriod is PoolCachePeriod's read.
func (o memberOps) poolCachePeriod(poolName string) (time.Duration, error) {
	m, err := o.mountOf(filepath.Dir(poolName))
	if err != nil {
		return 0, err
	}
	if m.FSType != mergerfsFSType {
		return 0, fmt.Errorf("%s is not on a mergerfs pool but on %s", poolName, m.FSType)
	}
	facts, err := readMergerfsFacts(func(attr string) ([]byte, error) {
		return o.getAttr(filepath.Join(m.MountPoint, mergerfsControlFile), attr)
	})
	if err != nil {
		return 0, errors.New(strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	return facts.CachePeriod(), nil
}

// poolShows is PoolShows's decision.
func (o memberOps) poolShows(ctx context.Context, poolName, memberName string, want Identity) (bool, string) {
	if want.Token == "" || want.FullHash == "" {
		return false, "the journal holds no token or full hash of the copy to compare with"
	}
	return o.poolShowsFile(ctx, poolName, memberName, want, func() (string, error) { return want.FullHash, nil })
}

// poolShowsFile is PoolShowsFile's decision.
func (o memberOps) poolShowsFile(ctx context.Context, poolName, memberName string, want Identity, full func() (string, error)) (bool, string) {
	if err := ctx.Err(); err != nil {
		return false, "stopped: " + err.Error()
	}
	if err := o.poolGuard(poolName, memberName); err != nil {
		return false, err.Error()
	}
	f, err := o.open(poolName)
	if err != nil {
		return false, "it cannot be opened through the pool: " + err.Error()
	}
	defer f.Close()
	got, err := o.identify(f)
	switch {
	case err != nil:
		return false, "it cannot be read through the pool: " + err.Error()
	case got.Token != want.Token:
		return false, "the pool does not show the file's token yet"
	case !got.SameContent(want):
		return false, "the pool still reads other bytes than the disk's file; a program may hold the old file open"
	}
	wantSum, err := full()
	switch {
	case ctx.Err() != nil:
		return false, "stopped: " + ctx.Err().Error()
	case err != nil:
		return false, "the full hash to compare with is not known: " + err.Error()
	case wantSum == "":
		return false, "the full hash to compare with is not known"
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return false, "it cannot be read through the pool: " + err.Error()
	}
	sum, err := HashStream(ctx, f)
	switch {
	case ctx.Err() != nil:
		return false, "stopped: " + ctx.Err().Error()
	case err != nil:
		return false, "it cannot be read through the pool: " + err.Error()
	case sum != wantSum:
		return false, "the pool reads other bytes than the disk's file (full read)"
	}
	// The full read takes minutes: what was true before it must still be.
	if after, err := o.identify(f); err != nil || !after.Same(got) || after.Token != got.Token {
		return false, "the file changed while it was read through the pool"
	}
	if err := o.poolGuard(poolName, memberName); err != nil {
		return false, err.Error()
	}
	return true, ""
}
