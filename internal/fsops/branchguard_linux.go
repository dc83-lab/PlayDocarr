//go:build linux

package fsops

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"
)

// Test seams: the filesystem type of a folder and the xattr read. Production
// uses mountTypeOfDir and lgetxattr.
var (
	mountTypeOf = mountTypeOfDir
	getxattr    = lgetxattr
)

// MountKind returns how the identity rules treat the filesystem that holds
// the folder dir, and its mountinfo type. An unreadable mount table or a
// folder no mount covers is an error: the caller treats it as a conflict.
func MountKind(dir string) (UnionKind, string, error) {
	t, err := mountTypeOf(dir)
	if err != nil {
		return UnionNone, "", err
	}
	return UnionKindOf(t), t, nil
}

// CheckUnlinkBranches is the branch guard for names in one folder, run right
// before they (or the first of them, keeping the second) are unlinked. It
// returns nil on a filesystem where the unlink reaches one place, and an
// error wrapping ErrBranches otherwise; a mount table it cannot read is a
// conflict too. Two names are the two names of one file.
func CheckUnlinkBranches(names ...string) error {
	return checkUnlinkBranches(names, names)
}

// checkUnlinkBranches checks names (as reported in errors) whose xattrs are
// read through xattrPaths, which may reach the same names through a checked
// folder descriptor (/proc/self/fd/N/name).
func checkUnlinkBranches(names, xattrPaths []string) error {
	if len(names) == 0 || len(names) != len(xattrPaths) {
		return branchUncounted("", "no name to check")
	}
	// The names of one file sit on one mount; on a pool checkBranches also
	// requires them in one member folder.
	kind, _, err := MountKind(filepath.Dir(names[0]))
	if err != nil {
		return branchUncounted(names[0], "the filesystem type of its folder is unknown (%v)", err)
	}
	byName := make(map[string]string, len(names))
	for i, n := range names {
		byName[n] = xattrPaths[i]
	}
	return checkBranches(kind, names, func(name string) ([]string, error) {
		v, err := getxattr(byName[name], mergerfsAllPaths)
		if err != nil {
			return nil, err
		}
		return parseAllPaths(v), nil
	})
}

// MemberPaths returns the member disk paths a mergerfs pool reports for path
// (user.mergerfs.allpaths, read without following a symlink at path). It is
// meaningful only on a fuse.mergerfs root (MountKind); any read error is
// returned as is.
func MemberPaths(path string) ([]string, error) {
	v, err := getxattr(path, mergerfsAllPaths)
	if err != nil {
		return nil, err
	}
	return parseAllPaths(v), nil
}

// MemberLinks returns the highest link count among the member disk paths a
// mergerfs pool reports for path, read on each member disk itself. A stat
// through the pool can return a stale count after a link was added or removed
// (measured on a test bed: 1 through the pool, 2 on the disk); the member
// disk's own count is current. It returns an error where path is not on a
// mergerfs pool or no member could be read.
func MemberLinks(path string) (uint64, error) {
	ms, err := MemberPaths(path)
	if err != nil {
		return 0, err
	}
	var most uint64
	read := false
	for _, m := range ms {
		var st syscall.Stat_t
		if err := syscall.Lstat(m, &st); err != nil {
			continue
		}
		read = true
		most = max(most, uint64(st.Nlink))
	}
	if !read {
		return 0, fmt.Errorf("fsops: no member disk path of %s could be read", path)
	}
	return most, nil
}

// lgetxattr reads the extended attribute attr of path without following a
// symlink at path, growing the buffer while the value does not fit (ERANGE).
func lgetxattr(path, attr string) ([]byte, error) {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return nil, err
	}
	a, err := syscall.BytePtrFromString(attr)
	if err != nil {
		return nil, err
	}
	size := 4096
	for range 8 {
		buf := make([]byte, size)
		n, _, e := syscall.Syscall6(syscall.SYS_LGETXATTR, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(a)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0)
		switch {
		case e == 0:
			return buf[:n], nil
		case e == syscall.ERANGE:
			size *= 4
		default:
			return nil, &os.PathError{Op: "lgetxattr " + attr, Path: path, Err: e}
		}
	}
	return nil, &os.PathError{Op: "lgetxattr " + attr, Path: path, Err: syscall.ERANGE}
}

// The mount cache: the filesystem type of a folder, kept while the folder's
// mount id (statx) and device number stay the same. Without statx (kernels
// before 5.8) the mount table is read on every call.
type mountCacheEntry struct {
	mntID, dev uint64
	fstype     string
}

var (
	mountCacheMu sync.Mutex
	mountCache   = map[string]mountCacheEntry{}
)

const mountCacheMax = 4096

const (
	statxMntID   = 0x1000 // STATX_MNT_ID
	statxMntIDAt = 144    // offset of stx_mnt_id in struct statx
	statxSize    = 256
)

// statxMountID returns the mount id of dir (the same number as the first
// field of mountinfo), or ok false when the kernel does not report one.
func statxMountID(dir string) (id uint64, ok bool) {
	p, err := syscall.BytePtrFromString(dir)
	if err != nil {
		return 0, false
	}
	var buf [statxSize]byte
	fd := atFdCwd
	_, _, e := syscall.Syscall6(sysStatx, uintptr(fd), uintptr(unsafe.Pointer(p)), 0, statxMntID,
		uintptr(unsafe.Pointer(&buf[0])), 0)
	if e != 0 {
		return 0, false
	}
	mask := *(*uint32)(unsafe.Pointer(&buf[0]))
	if mask&statxMntID == 0 {
		return 0, false
	}
	return *(*uint64)(unsafe.Pointer(&buf[statxMntIDAt])), true
}

// mountTypeOfDir returns the mountinfo filesystem type of the mount holding
// dir: the entry with dir's statx mount id, or, without statx, the longest
// mount point prefix of dir with its symlinks resolved.
func mountTypeOfDir(dir string) (string, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(dir, &st); err != nil {
		return "", &os.PathError{Op: "stat", Path: dir, Err: err}
	}
	id, haveID := statxMountID(dir)
	if haveID {
		mountCacheMu.Lock()
		c, hit := mountCache[dir]
		mountCacheMu.Unlock()
		if hit && c.mntID == id && c.dev == uint64(st.Dev) { //nolint:unconvert
			return c.fstype, nil
		}
	}
	e, err := lookupMount(dir, id, haveID)
	if err != nil {
		return "", err
	}
	if haveID {
		mountCacheMu.Lock()
		if len(mountCache) >= mountCacheMax {
			mountCache = map[string]mountCacheEntry{}
		}
		mountCache[dir] = mountCacheEntry{mntID: id, dev: uint64(st.Dev), fstype: e.FSType} //nolint:unconvert
		mountCacheMu.Unlock()
	}
	return e.FSType, nil
}

// lookupMount reads the mount table and returns the mount holding dir: the one
// with mount id id, or, when haveID is false, the longest mount point prefix
// of dir with its symlinks resolved.
func lookupMount(dir string, id uint64, haveID bool) (MountEntry, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return MountEntry{}, err
	}
	entries, err := ParseMountinfo(f)
	f.Close()
	if err != nil {
		return MountEntry{}, err
	}
	var e MountEntry
	var found bool
	if haveID {
		e, found = MountByID(entries, int(id))
	} else {
		real, rerr := filepath.EvalSymlinks(dir)
		if rerr != nil {
			return MountEntry{}, rerr
		}
		e, found = MountForPath(entries, filepath.Clean(real))
	}
	if !found {
		return MountEntry{}, errors.New("no mount in /proc/self/mountinfo holds " + dir)
	}
	return e, nil
}

// mountOfDir returns the mount holding dir, read from the mount table now.
func mountOfDir(dir string) (MountEntry, error) {
	id, haveID := statxMountID(dir)
	return lookupMount(dir, id, haveID)
}

// procFdPath names base inside the folder open as dfd, so a path-based
// syscall reaches the folder the descriptor holds, whatever its path does.
func procFdPath(dfd int, base string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", dfd, base)
}
