package fsops

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Replace through the member disk (docs/decisions/2026-12-18-replace-via-member-disk.md,
// condition 1). mergerfs refuses the atomic exchange on the pool, while the
// disks under it perform it. This file decides whether a library root on a
// mergerfs pool could be served that way: what the pool says about itself, and
// what a trial on each of its disks shows. It only answers the question; no
// library file is read or changed here. Whatever is unknown or unreadable
// means "not qualified", with a reason a person can act on.

// mergerfsFSType is the one mountinfo type that can qualify. Other unions
// (Unraid's shfs) never do: they cannot say which disk holds a file.
const mergerfsFSType = "fuse.mergerfs"

// mergerfsControlFile sits in the pool's top folder; its extended attributes
// are the pool's settings.
const mergerfsControlFile = ".mergerfs"

const mergerfsAttrPrefix = "user.mergerfs."

// Branch modes (mergerfs documentation, "branches").
const (
	BranchRW = "RW" // reads, writes and new files
	BranchRO = "RO" // reads only
	BranchNC = "NC" // no new files
)

// MergerfsBranch is one disk folder a pool is made of.
type MergerfsBranch struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
}

// MergerfsFacts is what a pool's control file says about the pool.
type MergerfsFacts struct {
	Version        string `json:"version,omitempty"`
	CacheFiles     string `json:"cache_files,omitempty"`
	CacheWriteback string `json:"cache_writeback,omitempty"`
	// CacheAttr and CacheEntry are the kernel's attribute and name cache
	// times, in seconds.
	CacheAttr  uint32 `json:"cache_attr"`
	CacheEntry uint32 `json:"cache_entry"`
	InodeCalc  string `json:"inodecalc,omitempty"`
	// Branches is the pool's own list; a probe result shows it as
	// MemberProbe.Branches, with the outcome of each trial.
	Branches []MergerfsBranch `json:"-"`
}

// CachePeriod is how long the kernel may answer from its cache of the pool's
// names and attributes: the longer of the two cache times.
func (f MergerfsFacts) CachePeriod() time.Duration {
	return time.Duration(max(f.CacheAttr, f.CacheEntry)) * time.Second
}

// readMergerfsFacts reads the pool's settings through get, which returns one
// extended attribute of the control file. The facts that could be read are
// returned even with an error; the error names every setting that could not.
func readMergerfsFacts(get func(attr string) ([]byte, error)) (MergerfsFacts, error) {
	var f MergerfsFacts
	var errs []error
	read := func(key string, set func(string) error) {
		v, err := get(mergerfsAttrPrefix + key)
		if err == nil {
			s := strings.TrimRight(string(v), "\x00\n")
			if s == "" {
				err = errors.New("empty answer")
			} else {
				err = set(s)
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
		}
	}
	text := func(dst *string) func(string) error {
		return func(s string) error { *dst = s; return nil }
	}
	seconds := func(dst *uint32) func(string) error {
		return func(s string) error {
			n, err := strconv.ParseUint(s, 10, 32)
			if err != nil {
				return fmt.Errorf("%q is not a number of seconds", s)
			}
			*dst = uint32(n)
			return nil
		}
	}
	read("version", text(&f.Version))
	read("cache.files", text(&f.CacheFiles))
	read("cache.writeback", text(&f.CacheWriteback))
	read("cache.attr", seconds(&f.CacheAttr))
	read("cache.entry", seconds(&f.CacheEntry))
	read("inodecalc", text(&f.InodeCalc))
	read("branches", func(s string) (err error) {
		f.Branches, err = parseMergerfsBranches(s)
		return err
	})
	return f, errors.Join(errs...)
}

// parseMergerfsBranches reads the branch list: path=MODE or
// path=MODE,minfreespace, separated by colons. An entry that does not fit (a
// relative path, no mode, an unknown mode, a path with a colon in it) is an
// error: a list that may be misread must not decide anything.
func parseMergerfsBranches(s string) ([]MergerfsBranch, error) {
	var out []MergerfsBranch
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ":") {
		i := strings.LastIndex(part, "=")
		if i < 0 {
			return nil, fmt.Errorf("branch %q has no mode", part)
		}
		mode, _, _ := strings.Cut(part[i+1:], ",")
		b := MergerfsBranch{Path: part[:i], Mode: mode}
		if !strings.HasPrefix(b.Path, "/") {
			return nil, fmt.Errorf("branch %q is not an absolute path", b.Path)
		}
		b.Path = filepath.Clean(b.Path)
		switch {
		case mode != BranchRW && mode != BranchRO && mode != BranchNC:
			return nil, fmt.Errorf("branch %s has an unknown mode %q", b.Path, mode)
		case seen[b.Path]:
			return nil, fmt.Errorf("branch %s is listed twice", b.Path)
		}
		seen[b.Path] = true
		out = append(out, b)
	}
	return out, nil
}

// MemberBranch is the trial result of one disk of a pool.
type MemberBranch struct {
	MergerfsBranch
	FSType    string `json:"fs_type,omitempty"` // mountinfo type of the disk as this service sees it
	Qualified bool   `json:"qualified"`
	Reason    string `json:"reason,omitempty"` // why not
	// LeftoverWarning: the trial could not remove its own scratch folder.
	LeftoverWarning string `json:"leftover_warning,omitempty"`
}

// MemberProbe says whether files on a mergerfs pool could be replaced on the
// disk that holds them.
type MemberProbe struct {
	Pool MergerfsFacts `json:"pool"`
	// MountPoint is the pool's top folder as this service sees it.
	MountPoint string         `json:"mount_point,omitempty"`
	Branches   []MemberBranch `json:"branches,omitempty"`
	Qualified  bool           `json:"qualified"`
	Reason     string         `json:"reason,omitempty"` // why not
}

// memberDeps are the system calls the member probe makes; tests replace them.
type memberDeps struct {
	mountOf func(dir string) (MountEntry, error) // the mount that holds dir
	getAttr func(path, attr string) ([]byte, error)
	probe   func(dir string) (Capabilities, error)
	token   func(dir string) error
}

// probeMembersWith decides whether root, whose own exchange trial ended in
// exchangeErr, can replace through the member disks. It returns nil when root
// is not on a mergerfs pool: the question does not arise there.
//
// Everything that can be settled by reading is settled first; scratch files
// are written to the disks only when all of it passed.
func probeMembersWith(d memberDeps, root string, exchangeErr error) *MemberProbe {
	m, err := d.mountOf(root)
	if err != nil {
		return &MemberProbe{Reason: "the filesystem type of this folder is unknown: " + err.Error()}
	}
	if m.FSType != mergerfsFSType {
		return nil
	}
	p := &MemberProbe{MountPoint: m.MountPoint}
	facts, err := readMergerfsFacts(func(attr string) ([]byte, error) {
		return d.getAttr(filepath.Join(m.MountPoint, mergerfsControlFile), attr)
	})
	p.Pool = facts
	switch {
	case err != nil && m.Root != "/":
		p.Reason = "only a subfolder of the pool is mounted here, so its settings cannot be read; mount the whole pool"
	case err != nil:
		p.Reason = "the pool's settings (" + filepath.Join(m.MountPoint, mergerfsControlFile) + ") could not be read: " +
			strings.ReplaceAll(err.Error(), "\n", "; ")
	case !errors.Is(exchangeErr, ErrUnsupported):
		p.Reason = fmt.Sprintf("the trial exchange on the pool did not end in a plain refusal: %v", exchangeErr)
	case facts.CacheWriteback != "false":
		p.Reason = "the pool runs with cache.writeback=" + facts.CacheWriteback + "; it must be false"
	}

	static := true
	for _, b := range facts.Branches {
		mb := MemberBranch{MergerfsBranch: b}
		mb.FSType, mb.Reason = checkMemberMount(d, b)
		static = static && mb.Reason == ""
		p.Branches = append(p.Branches, mb)
	}
	if p.Reason == "" && static {
		rel, err := poolRel(m.MountPoint, root)
		if err != nil {
			p.Reason = err.Error()
		} else {
			for i := range p.Branches {
				tryMember(d, &p.Branches[i], rel)
			}
		}
	}
	tried := p.Reason == "" && static
	var failed []string // each disk with its reason: a person has to know which one to mend
	for i := range p.Branches {
		b := &p.Branches[i]
		if b.Reason != "" {
			failed = append(failed, b.Path+": "+b.Reason)
		} else if !tried {
			b.Reason = "not tried: the pool does not qualify"
		}
		b.Qualified = b.Reason == ""
	}
	if p.Reason == "" && len(failed) > 0 {
		p.Reason = fmt.Sprintf("%d of %d disks of the pool do not qualify: %s", len(failed), len(p.Branches), strings.Join(failed, "; "))
	}
	p.Qualified = p.Reason == "" && len(p.Branches) > 0
	return p
}

// networkFS are filesystems whose other users this machine cannot see; a
// member disk must be a local one.
var networkFS = map[string]bool{"nfs": true, "nfs4": true, "cifs": true, "smb3": true, "smbfs": true,
	"ceph": true, "afs": true, "9p": true}

// checkMemberMount says, by reading only, whether a branch is a writable local
// disk this service sees at the path the pool names. It returns the disk's
// filesystem type and the reason it does not qualify.
func checkMemberMount(d memberDeps, b MergerfsBranch) (fstype, reason string) {
	addMount := fmt.Sprintf("mount the disk into the container at the same path (-v %s:%s)", b.Path, b.Path)
	if b.Mode != BranchRW {
		return "", fmt.Sprintf("the pool uses it in mode %s; every disk must be %s", b.Mode, BranchRW)
	}
	if fi, err := os.Stat(b.Path); err != nil || !fi.IsDir() {
		return "", "this service does not see it; " + addMount
	}
	m, err := d.mountOf(b.Path)
	switch {
	case err != nil:
		return "", "its filesystem type is unknown: " + err.Error()
	case m.MountPoint != b.Path || m.MountPoint == "/" || m.FSType == "overlay":
		return m.FSType, "the folder here is not the disk itself, only a folder on " + m.FSType + "; " + addMount
	case strings.HasPrefix(m.FSType, "fuse"):
		return m.FSType, "it is a FUSE filesystem (" + m.FSType + "), not a disk"
	case networkFS[m.FSType]:
		return m.FSType, "it is a network filesystem (" + m.FSType + "), not a local disk"
	case m.ReadOnly:
		return m.FSType, "it is mounted read-only; " + addMount + " without :ro"
	}
	return m.FSType, ""
}

// tryMember runs the trials on one disk, in the library's own folder there
// (or the nearest parent folder the disk has): the files will be changed in
// that folder, with its permissions, and a scratch folder an interrupted
// trial leaves there is seen and removed through the pool at the next start.
func tryMember(d memberDeps, b *MemberBranch, rel string) {
	dir := memberFolder(b.Path, rel)
	if m, err := d.mountOf(dir); err != nil || m.MountPoint != b.Path {
		b.Reason = "another filesystem is mounted inside it, at or above " + dir
		return
	}
	c, err := d.probe(dir)
	b.LeftoverWarning = c.LeftoverWarning
	own := filepath.Join(b.Path, rel)
	switch {
	case errors.Is(err, fs.ErrPermission) && dir != own:
		// A disk that holds nothing of the library yet: the pool may put the
		// next film there, so it has to pass too.
		b.Reason = "the library has no folder on this disk yet and this service may not write in " + dir +
			"; create " + own + " and make it writable for the user this service runs as, then test again"
	case err != nil:
		b.Reason = "the trial in " + dir + " could not run: " + err.Error()
	case !c.Exchange:
		b.Reason = "it refused the atomic exchange: " + c.ExchangeError
	case !c.ReplaceAllowed():
		b.Reason = "it refused both ways to park the original without overwriting"
	default:
		if err := d.token(dir); err != nil {
			b.Reason = "it does not keep extended attributes: " + err.Error()
		}
	}
}

// poolRel is root's path below the pool's top folder ("." for the top).
func poolRel(mountPoint, root string) (string, error) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(mountPoint, real)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s is not inside the pool at %s", real, mountPoint)
	}
	return rel, nil
}

// memberFolder is the deepest existing folder of rel below branch, never
// following a symlink.
func memberFolder(branch, rel string) string {
	dir := branch
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		next := filepath.Join(dir, part)
		if fi, err := os.Lstat(next); err != nil || !fi.IsDir() {
			break
		}
		dir = next
	}
	return dir
}

// probeToken writes a provenance token to a scratch file in a fresh folder
// inside dir, reads it back, and removes both.
func probeToken(dir string) (err error) {
	scratch, err := os.MkdirTemp(dir, ProbePrefix)
	if err != nil {
		return err
	}
	defer func() {
		if rerr := removeProbeDir(scratch); rerr != nil && err == nil {
			err = fmt.Errorf("scratch directory not removed: %s: %w", scratch, rerr)
		}
	}()
	f, err := os.OpenFile(filepath.Join(scratch, "a"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	_, err = WriteToken(f)
	return errors.Join(err, f.Close())
}
