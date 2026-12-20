package fsops

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The branch guard (docs/decisions/2026-12-16-file-identity-across-reboots.md).
//
// On a mergerfs pool one name can exist on several member disks at once. With
// mergerfs's defaults (func.getattr=ff, func.unlink=epall) every check the
// doctor makes before an unlink sees only the first member's file, while the
// unlink removes the name from every member: a stale duplicate, a half-finished
// balance or a person's own copy on another disk would go with it. So before
// every unlink the doctor makes in a library folder, on a fuse.mergerfs root,
// mergerfs is asked where the name lives (the user.mergerfs.allpaths xattr) and
// exactly one member path is required; for the two names of one file both must
// sit in the same member folder. Anything else, or no answer, is a conflict.
// The guard runs even when the strict identity check holds.

// ErrBranches means the branch guard refused an unlink: the name lives on
// more than one member disk of a union, or the union could not say where it
// lives. Nothing was removed. Errors wrapping it are *BranchError values.
var ErrBranches = errors.New("fsops: the name is not on exactly one member disk; nothing removed")

// BranchError says why the branch guard refused. It wraps ErrBranches.
type BranchError struct {
	Name   string
	Reason string
	// Uncounted: the guard could not learn which member disks hold the name
	// (no answer from the pool, an empty answer, or an unknown filesystem
	// type). False when the pool answered and the count or the folders were
	// wrong.
	Uncounted bool
}

func (e *BranchError) Error() string {
	return fmt.Sprintf("fsops: %s: %s; nothing removed", e.Name, e.Reason)
}

// Unwrap makes errors.Is(err, ErrBranches) hold.
func (e *BranchError) Unwrap() error { return ErrBranches }

func branchConflict(name, format string, args ...any) error {
	return &BranchError{Name: name, Reason: fmt.Sprintf(format, args...)}
}

// branchUncounted is a refusal because the member disks could not be counted.
func branchUncounted(name, format string, args ...any) error {
	return &BranchError{Name: name, Reason: fmt.Sprintf(format, args...), Uncounted: true}
}

// BranchesUncounted reports whether err is a branch-guard refusal because the
// member disks holding the name could not be counted, rather than a count the
// pool gave that was not one.
func BranchesUncounted(err error) bool {
	var be *BranchError
	return errors.As(err, &be) && be.Uncounted
}

// UnionKind says what a filesystem type means for the identity rules.
type UnionKind int

const (
	// UnionNone is a filesystem where one name is one place on one disk.
	UnionNone UnionKind = iota
	// UnionMergerfs is a mergerfs pool: a name may sit on several member
	// disks, and mergerfs can say which (user.mergerfs.allpaths).
	UnionMergerfs
	// UnionUncountable is a FUSE filesystem that is not mergerfs (unRAID's
	// shfs, sshfs, any other fuse.*): whether a name sits on more than one
	// member cannot be counted, so nothing beyond the strict identity rule is
	// ever allowed there.
	UnionUncountable
)

func (k UnionKind) String() string {
	switch k {
	case UnionNone:
		return "plain"
	case UnionMergerfs:
		return "mergerfs"
	case UnionUncountable:
		return "uncountable union"
	}
	return fmt.Sprintf("UnionKind(%d)", int(k))
}

// RebindAllowed reports whether an identity whose device or inode drifted may
// be recognised by its other fields on this kind of filesystem. Never on a
// union whose members cannot be counted.
func (k UnionKind) RebindAllowed() bool { return k == UnionNone || k == UnionMergerfs }

// UnionKindOf classifies a mountinfo filesystem type. "fuseblk" (a FUSE
// driver over one block device, such as ntfs-3g) is one disk.
func UnionKindOf(fstype string) UnionKind {
	switch {
	case fstype == "fuse.mergerfs":
		return UnionMergerfs
	case fstype == "fuse" || strings.HasPrefix(fstype, "fuse."):
		return UnionUncountable
	}
	return UnionNone
}

// MountEntry is one line of /proc/self/mountinfo, with escaped paths decoded.
type MountEntry struct {
	ID         int
	Parent     int
	Root       string // the path inside the mounted filesystem (a bind mount's subfolder)
	MountPoint string
	FSType     string
	Source     string
	ReadOnly   bool // the mount or the filesystem behind it is read-only
}

// ParseMountinfo reads the /proc/<pid>/mountinfo format (proc(5)):
//
//	36 35 98:0 /mnt1 /mnt/parent rw,noatime master:1 - ext3 /dev/root rw
//
// The optional fields end at a lone "-"; the filesystem type follows it.
// A line that does not fit the format is an error: a guard that misreads the
// table must not decide anything.
func ParseMountinfo(r io.Reader) ([]MountEntry, error) {
	var out []MountEntry
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Split(line, " ")
		sep := -1
		for i := 6; i < len(f); i++ {
			if f[i] == "-" {
				sep = i
				break
			}
		}
		if len(f) < 7 || sep < 0 || sep+2 >= len(f) {
			return nil, fmt.Errorf("mountinfo line %d: not the mountinfo format", n)
		}
		id, err1 := strconv.Atoi(f[0])
		parent, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("mountinfo line %d: bad mount id", n)
		}
		root, err1 := unescapeMount(f[3])
		mp, err2 := unescapeMount(f[4])
		src, err3 := unescapeMount(f[sep+2])
		if err1 != nil || err2 != nil || err3 != nil || !strings.HasPrefix(mp, "/") || f[sep+1] == "" {
			return nil, fmt.Errorf("mountinfo line %d: bad path or type", n)
		}
		out = append(out, MountEntry{ID: id, Parent: parent, Root: root, MountPoint: mp, FSType: f[sep+1], Source: src,
			ReadOnly: hasOption(f[5], "ro") || sep+3 < len(f) && hasOption(f[sep+3], "ro")})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("mountinfo: %w", err)
	}
	if len(out) == 0 {
		return nil, errors.New("mountinfo: no mounts")
	}
	return out, nil
}

// hasOption reports whether a comma-separated mount option list holds opt.
func hasOption(list, opt string) bool {
	return slices.Contains(strings.Split(list, ","), opt)
}

// unescapeMount decodes the kernel's octal escapes in mountinfo paths
// (\040 space, \011 tab, \012 newline, \134 backslash).
func unescapeMount(s string) (string, error) {
	if !strings.Contains(s, `\`) {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		if i+4 > len(s) {
			return "", fmt.Errorf("truncated escape in %q", s)
		}
		v, err := strconv.ParseUint(s[i+1:i+4], 8, 8)
		if err != nil {
			return "", fmt.Errorf("bad escape in %q", s)
		}
		b.WriteByte(byte(v))
		i += 3
	}
	return b.String(), nil
}

// MountForPath returns the mount a clean absolute path resolves to: the
// longest mount point that is the path or one of its parent folders. Of two
// mounts on the same point the later line wins (it is mounted on top). The
// path must already have its symlinks resolved.
func MountForPath(entries []MountEntry, path string) (MountEntry, bool) {
	best, found := MountEntry{}, false
	for _, e := range entries {
		if !underMount(path, e.MountPoint) {
			continue
		}
		if !found || len(e.MountPoint) >= len(best.MountPoint) {
			best, found = e, true
		}
	}
	return best, found
}

// MountByID returns the entry with mount id id.
func MountByID(entries []MountEntry, id int) (MountEntry, bool) {
	for _, e := range entries {
		if e.ID == id {
			return e, true
		}
	}
	return MountEntry{}, false
}

func underMount(path, mp string) bool {
	return mp == "/" || path == mp || strings.HasPrefix(path, mp+"/")
}

// mergerfsAllPaths is the xattr mergerfs answers with every member path of a
// name, NUL-separated.
const mergerfsAllPaths = "user.mergerfs.allpaths"

// parseAllPaths splits the user.mergerfs.allpaths value into member paths.
func parseAllPaths(v []byte) []string {
	var out []string
	for _, p := range strings.Split(string(v), "\x00") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// checkBranches is the branch guard's decision. On a mergerfs root every
// name must report exactly one member path, and the names of one file (a
// link pair) must report the same member folder. Other kinds pass: a plain
// filesystem has one place per name, and an uncountable union is allowed
// nothing beyond the strict identity rule the caller already applied.
// allPaths returns the member paths of a name; any error is a conflict.
func checkBranches(kind UnionKind, names []string, allPaths func(name string) ([]string, error)) error {
	if kind != UnionMergerfs {
		return nil
	}
	if len(names) == 0 {
		return branchUncounted("", "no name to check")
	}
	memberDir := ""
	for i, name := range names {
		paths, err := allPaths(name)
		switch {
		case err != nil:
			return branchUncounted(name, "mergerfs did not say which member disks hold it (%v)", err)
		case len(paths) == 0:
			return branchUncounted(name, "mergerfs named no member disk for it")
		case len(paths) != 1:
			return branchConflict(name, "mergerfs reports it on %d member disks (%s), and an unlink through the pool would remove every one",
				len(paths), strings.Join(paths, ", "))
		}
		d := filepath.Dir(paths[0])
		if i == 0 {
			memberDir = d
		} else if d != memberDir {
			return branchConflict(name, "the two names of one file sit on different member disks (%s and %s)", memberDir, d)
		}
	}
	return nil
}
