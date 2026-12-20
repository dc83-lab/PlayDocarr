//go:build linux

package fsops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const (
	atFdCwd         = -100
	renameNoReplace = 1
	renameExchange  = 2
)

func renameat2(oldpath, newpath string, flags uintptr) error {
	o, err := syscall.BytePtrFromString(oldpath)
	if err != nil {
		return err
	}
	n, err := syscall.BytePtrFromString(newpath)
	if err != nil {
		return err
	}
	fd := atFdCwd
	_, _, e := syscall.Syscall6(sysRenameat2, uintptr(fd), uintptr(unsafe.Pointer(o)),
		uintptr(fd), uintptr(unsafe.Pointer(n)), flags, 0)
	if e != 0 {
		return e
	}
	return nil
}

func classify(op string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.EEXIST):
		return fmt.Errorf("%w (%s)", ErrExists, op)
	case errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.ENOSYS),
		errors.Is(err, syscall.ENOTSUP), errors.Is(err, syscall.EXDEV):
		return fmt.Errorf("%w: %s: %v", ErrUnsupported, op, err)
	default:
		return fmt.Errorf("%s: %w", op, err)
	}
}

// Exchange atomically swaps the files behind two existing names.
func Exchange(a, b string) error {
	return classify("exchange", renameat2(a, b, renameExchange))
}

// MoveNoReplace renames src to dst and fails with ErrExists if dst is taken.
func MoveNoReplace(src, dst string) error {
	return classify("move-no-replace", renameat2(src, dst, renameNoReplace))
}

// UnlinkSecondName removes the name name of a file that is also reachable as
// keep, and nothing else. It unlinks only when, read by lstat right before the
// unlink, both names are regular files, they are one file (device and inode)
// and that file has exactly two names, so the data stays reachable under keep.
// Otherwise it returns ErrNotSecondName and changes nothing. On a mergerfs
// pool both names must also sit in one member folder on one member disk
// (CheckUnlinkBranches); otherwise it returns an error wrapping ErrBranches
// and changes nothing.
//
// This is the one unlink of a library name the doctor performs: the undo of
// its own side-by-side copy on a root without RENAME_NOREPLACE
// (docs/decisions/2026-11-22-undo-copy-on-link-only-roots.md). The caller
// matches both names against its journal before calling.
func UnlinkSecondName(name, keep string) error {
	if name == keep {
		return fmt.Errorf("%w: %s is the name to keep", ErrNotSecondName, name)
	}
	if err := checkSecondName(name, keep); err != nil {
		return err
	}
	// On a mergerfs pool both names must sit on one member disk, or the
	// unlink would reach a name the checks never saw. The guard runs before
	// the last check of the two names, so that check is the last thing
	// before the unlink (docs/decisions/2026-11-22-undo-copy-on-link-only-roots.md).
	if err := CheckUnlinkBranches(name, keep); err != nil {
		return err
	}
	if err := checkSecondName(name, keep); err != nil {
		return err
	}
	if err := syscall.Unlink(name); err != nil {
		return fmt.Errorf("unlink %s: %w", name, err)
	}
	return nil
}

// checkSecondName is UnlinkSecondName's check, read by lstat now: both names
// are regular files, one file (device and inode), with exactly two names.
func checkSecondName(name, keep string) error {
	var a, b syscall.Stat_t
	if err := syscall.Lstat(name, &a); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrNotSecondName, name, err)
	}
	if err := syscall.Lstat(keep, &b); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrNotSecondName, keep, err)
	}
	switch {
	case a.Mode&syscall.S_IFMT != syscall.S_IFREG || b.Mode&syscall.S_IFMT != syscall.S_IFREG:
		return fmt.Errorf("%w: %s or %s is not a regular file", ErrNotSecondName, name, keep)
	case a.Dev != b.Dev || a.Ino != b.Ino:
		return fmt.Errorf("%w: %s and %s are different files", ErrNotSecondName, name, keep)
	case a.Nlink != 2:
		return fmt.Errorf("%w: %s has %d names, want exactly 2", ErrNotSecondName, name, a.Nlink)
	}
	return nil
}

// Identify records the identity of the file currently behind path.
func Identify(path string) (Identity, error) {
	f, err := os.Open(path)
	if err != nil {
		return Identity{}, err
	}
	defer f.Close()
	return identifyFile(f)
}

// IdentifyOwned records the identity of the file behind one of the service's
// own names, read the way UnlinkOwnedName reads it: the name is opened inside
// its folder without following a symlink and without blocking on a FIFO, and
// only a regular file is measured. A name that is absent (or whose folder is)
// returns an error wrapping fs.ErrNotExist; a symlink, FIFO, directory or
// other non-regular entry returns an error wrapping ErrMismatch.
func IdentifyOwned(path string) (Identity, error) {
	f, err := openName(path)
	if err != nil {
		return Identity{}, err
	}
	defer f.Close()
	return identifyFile(f)
}

// openName opens the regular file at path inside its folder (openOwned). An
// absent name returns an error wrapping fs.ErrNotExist.
func openName(path string) (*os.File, error) {
	dir, base := filepath.Dir(path), filepath.Base(path)
	if validKeepBase(base) != "" {
		return nil, mismatch(path, "not a name inside a folder")
	}
	dfd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	defer syscall.Close(dfd)
	f, err := openOwned(dfd, dir, base)
	if errors.Is(err, syscall.ENOENT) {
		return nil, &os.PathError{Op: "open", Path: path, Err: syscall.ENOENT}
	}
	return f, err
}

// HashOwned reads the file behind path whole, through one descriptor opened
// the way IdentifyOwned opens it (inside its folder, never following a
// symlink, never blocking on a FIFO), and returns the hex of its SHA-256
// (Identity.FullHash). The descriptor must be the file want describes
// (Identity.Same) before the read, and its fstat must be unchanged after it;
// otherwise the error wraps ErrMismatch. An absent name wraps fs.ErrNotExist;
// a read error is returned as is. A ctx that ends stops the read between
// blocks and returns ctx's error. It reads, never changes, anything.
func HashOwned(ctx context.Context, path string, want Identity) (string, error) {
	f, err := openName(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	got, err := identifyFile(f)
	if err != nil {
		return "", fmt.Errorf("identify %s: %w", path, err)
	}
	if !got.Same(want) {
		return "", mismatch(path, "is not the file the journal recorded (%s)", identityDiff(got, want))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	sum, err := HashStream(ctx, f)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return "", cerr
		}
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	var after syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &after); err != nil {
		return "", fmt.Errorf("fstat %s: %w", path, err)
	}
	if d := sameStat(got, statIdentity(&after)); d != "" {
		return "", mismatch(path, "changed while it was read in full (%s)", d)
	}
	return sum, nil
}

// identifyFile records the identity of an open file: fstat, the sampled hash
// and the provenance token, all read through f, so the answer describes
// exactly the file behind the descriptor whatever its names do meanwhile.
// Read through a descriptor IdentifyOwned opened without following a
// symlink, the token is the name's own attribute, as lgetxattr would read it.
func identifyFile(f *os.File) (Identity, error) {
	fi, err := f.Stat()
	if err != nil {
		return Identity{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return Identity{}, ErrUnsupported
	}
	h, err := sampleHash(f, fi.Size())
	if err != nil {
		return Identity{}, err
	}
	return Identity{
		Device: uint64(st.Dev), Inode: uint64(st.Ino), Size: fi.Size(),
		MTimeNanos: fi.ModTime().UnixNano(), Links: uint64(st.Nlink), SampleHash: h,
		Token: readToken(int(f.Fd())),
	}, nil
}

// IdentifyDir records the identity of the folder dir. A symlink at dir is
// refused, as UnlinkOwnedName refuses it.
func IdentifyDir(dir string) (DirIdentity, error) {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return DirIdentity{}, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return DirIdentity{}, &os.PathError{Op: "fstat", Path: dir, Err: err}
	}
	return DirIdentity{Device: uint64(st.Dev), Inode: uint64(st.Ino)}, nil
}

// syncFD makes a folder's names durable; a test seam.
var syncFD = syscall.Fsync

// openOwned opens name inside the folder dfd without following a symlink
// and without blocking on a FIFO, and returns it only when it is a regular
// file, switched back to blocking reads. ENOENT is returned unwrapped so the
// caller can tell a gone name from a wrong one.
// oPath is Linux's O_PATH (the same value on amd64 and arm64; amd64's
// syscall package does not name it).
const oPath = 0x200000

func openOwned(dfd int, dir, name string) (*os.File, error) {
	fd, err := syscall.Openat(dfd, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil, syscall.ENOENT
		}
		if errors.Is(err, syscall.ELOOP) {
			return nil, mismatch(name, "is a symlink")
		}
		// An entry that cannot be opened (a socket: ENXIO; a folder or file
		// with no read permission: EACCES) is still a conflict when the
		// entry itself, not followed, is not a regular file.
		// O_PATH opens any entry without reading it or needing permission.
		if pfd, perr := syscall.Openat(dfd, name, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0); perr == nil {
			var st syscall.Stat_t
			serr := syscall.Fstat(pfd, &st)
			syscall.Close(pfd)
			if serr == nil && st.Mode&syscall.S_IFMT != syscall.S_IFREG {
				return nil, mismatch(name, "is not a regular file")
			}
		}
		return nil, fmt.Errorf("open %s in %s: %w", name, dir, err)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return nil, fmt.Errorf("fstat %s in %s: %w", name, dir, err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		syscall.Close(fd)
		return nil, mismatch(name, "is not a regular file")
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		syscall.Close(fd)
		return nil, fmt.Errorf("open %s in %s: %w", name, dir, err)
	}
	return os.NewFile(uintptr(fd), dir+"/"+name), nil
}

// UnlinkOwnedName is the retention purge's deletion: it removes the name base
// inside dir, and nothing else, only when every check below passes, all read
// through descriptors so a path swapped between the checks and the unlink
// cannot redirect it:
//
//  1. dir opens without following a symlink and is the folder dirID;
//  2. base is a single hidden path element (not "." or "..");
//  3. the file behind base is a regular file whose device, inode, size,
//     mtime and sampled hash equal want, and that carries want's provenance
//     token when want has one;
//  4. when keep is set, the name keep in the same folder is that same file
//     (device, inode and identity), so the data stays reachable there;
//  5. on a mergerfs pool, base (and keep) sit on exactly one member disk, in
//     one member folder (the branch guard; a refusal wraps ErrBranches);
//  6. re-opened after the guard, right before the unlink, base is still that
//     device and inode, and so is keep when it is set (a missing kept name
//     refuses).
//
// Then it unlinks base relative to the folder's descriptor and syncs the
// folder (EINVAL from a filesystem that cannot sync folders counts as
// success, as in SyncDir). A link count is never used to allow the unlink.
//
// Any failed check returns an error wrapping ErrMismatch and removes nothing;
// a name already absent from the right folder returns ErrNameGone. The
// returned Identity is the file as measured (zero when it was not reached).
func UnlinkOwnedName(dir, base string, want Identity, dirID DirIdentity, keep string) (Identity, error) {
	return unlinkOwned(dir, base, want, dirID, keep, "", Identity{})
}

// UnlinkOwnedOriginal is UnlinkOwnedName for an original an exchange parked
// under the hidden name base, while the film's visible name visible (one
// element in the same folder) holds the service's verified copy visibleWant.
// On top of every check of UnlinkOwnedName, through the same folder
// descriptor: before the branch guard, visible must be a regular file (never
// followed through a symlink) that is visibleWant (Identity.Same); and as the
// very last read before the unlink, after the re-check of base, visible must
// still be that device, inode, size and modification time. Any difference,
// a visible name that is gone or is not a regular file, returns an error
// wrapping ErrMismatch whose MismatchError.Name is visible, and removes
// nothing: the original may then be the film's only remaining file.
func UnlinkOwnedOriginal(dir, base string, want Identity, dirID DirIdentity, visible string, visibleWant Identity) (Identity, error) {
	if visible == "" || visibleWant == (Identity{}) {
		return Identity{}, mismatch(base, "an original is removed only while the film's visible name is checked")
	}
	return unlinkOwned(dir, base, want, dirID, "", visible, visibleWant)
}

// unlinkOwned is UnlinkOwnedName, and with visible set UnlinkOwnedOriginal.
func unlinkOwned(dir, base string, want Identity, dirID DirIdentity, keep, visible string, visibleWant Identity) (Identity, error) {
	if why := validOwnedBase(base); why != "" {
		return Identity{}, mismatch(base, "%s", why)
	}
	if keep != "" {
		if why := validKeepBase(keep); why != "" {
			return Identity{}, mismatch(keep, "kept name: %s", why)
		}
		if keep == base {
			return Identity{}, mismatch(base, "is also the name to keep")
		}
	}
	if visible != "" {
		if why := validKeepBase(visible); why != "" {
			return Identity{}, mismatch(visible, "visible name: %s", why)
		}
		if visible == base || visible == keep {
			return Identity{}, mismatch(visible, "the visible name is also a name this unlink reads as its own")
		}
	}
	dfd, err := openRecordedDir(dir, dirID)
	if err != nil {
		return Identity{}, err
	}
	defer syscall.Close(dfd)

	f, err := openOwned(dfd, dir, base)
	if errors.Is(err, syscall.ENOENT) {
		return Identity{}, fmt.Errorf("%w: %s in %s", ErrNameGone, base, dir)
	}
	if err != nil {
		return Identity{}, err
	}
	got, err := identifyFile(f)
	f.Close()
	if err != nil {
		return Identity{}, fmt.Errorf("identify %s in %s: %w", base, dir, err)
	}
	if !got.Same(want) {
		return got, mismatch(base, "differs from the recorded file (%s)", identityDiff(got, want))
	}
	// A journaled provenance token must be on the file too, read through the
	// same descriptor (docs/decisions/2026-12-16-file-identity-across-reboots.md).
	if why := tokenCheck(want.Token, got.Token); why != "" {
		return got, mismatch(base, "%s", why)
	}

	if keep != "" {
		kf, err := openOwned(dfd, dir, keep)
		if errors.Is(err, syscall.ENOENT) {
			return got, mismatch(keep, "kept name is missing")
		}
		if err != nil {
			return got, err
		}
		kept, err := identifyFile(kf)
		kf.Close()
		if err != nil {
			return got, fmt.Errorf("identify %s in %s: %w", keep, dir, err)
		}
		if !kept.Same(want) {
			return got, mismatch(keep, "kept name is not the same file (%s)", identityDiff(kept, want))
		}
	}

	if visible != "" {
		if err := checkVisible(dfd, dir, visible, visibleWant, true); err != nil {
			return got, err
		}
	}

	// On a mergerfs pool the name (and the kept name) must sit on exactly one
	// member disk, read through the checked folder descriptor. It runs before
	// the re-check below, so that the identity check is the last thing before
	// the unlink (docs/decisions/2026-11-22-undo-copy-on-link-only-roots.md).
	names, xattrPaths := []string{filepath.Join(dir, base)}, []string{procFdPath(dfd, base)}
	if keep != "" {
		names, xattrPaths = append(names, filepath.Join(dir, keep)), append(xattrPaths, procFdPath(dfd, keep))
	}
	if err := checkUnlinkBranches(names, xattrPaths); err != nil {
		return got, err
	}

	// The hash reads above take time; re-check that the name, and the kept
	// name, still point at the file they measured, as late as the API allows.
	if err := recheckOwned(dfd, dir, base, want); err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return got, fmt.Errorf("%w: %s in %s", ErrNameGone, base, dir)
		}
		return got, err
	}
	if keep != "" {
		if err := recheckOwned(dfd, dir, keep, want); err != nil {
			if errors.Is(err, syscall.ENOENT) {
				return got, mismatch(keep, "kept name is missing")
			}
			return got, err
		}
	}

	// An original goes only while the film's visible name holds the verified
	// copy: the last read before the unlink, so a swap of the film after the
	// caller's own checks still keeps the original.
	if visible != "" {
		if err := checkVisible(dfd, dir, visible, visibleWant, false); err != nil {
			return got, err
		}
	}

	if err := syscall.Unlinkat(dfd, base); err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return got, fmt.Errorf("%w: %s in %s", ErrNameGone, base, dir)
		}
		return got, fmt.Errorf("unlink %s in %s: %w", base, dir, err)
	}
	if err := syncFD(dfd); err != nil && !errors.Is(err, syscall.EINVAL) {
		return got, fmt.Errorf("%w: %s: %v", ErrUnlinkedNotSynced, dir, err)
	}
	return got, nil
}

// openRecordedDir opens dir without following a symlink and returns its
// descriptor only when it is the folder dirID; otherwise an error wrapping
// ErrMismatch (or the open's own error).
func openRecordedDir(dir string, dirID DirIdentity) (int, error) {
	return openDirAs(dir, dirID, syscall.O_RDONLY)
}

// openDirAs is openRecordedDir with the access mode: O_RDONLY, or oPath for a
// descriptor that only names the folder.
func openDirAs(dir string, dirID DirIdentity, mode int) (int, error) {
	dfd, err := syscall.Open(dir, mode|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ENOENT) {
			return -1, &MismatchError{Name: dir, Reason: fmt.Sprintf("folder is not the recorded directory: %v", err),
				Absent: errors.Is(err, syscall.ENOENT)}
		}
		return -1, fmt.Errorf("open folder %s: %w", dir, err)
	}
	var dst syscall.Stat_t
	if err := syscall.Fstat(dfd, &dst); err != nil {
		syscall.Close(dfd)
		return -1, fmt.Errorf("fstat folder %s: %w", dir, err)
	}
	if uint64(dst.Dev) != dirID.Device || uint64(dst.Ino) != dirID.Inode {
		syscall.Close(dfd)
		return -1, mismatch(dir, "folder is not the recorded one (device %d inode %d, want %d %d)",
			dst.Dev, dst.Ino, dirID.Device, dirID.Inode)
	}
	return dfd, nil
}

// atSymlinkNoFollow is AT_SYMLINK_NOFOLLOW: fstatat reads the name itself.
const atSymlinkNoFollow = 0x100

// statName is lstat of the name base in the folder dfd: its identity (device,
// inode, size, mtime, links) and whether it is a regular file. An absent name
// returns an error wrapping syscall.ENOENT.
func statName(dfd int, base string) (Identity, bool, error) {
	var st syscall.Stat_t
	if err := fstatat(dfd, base, &st, atSymlinkNoFollow); err != nil {
		return Identity{}, false, err
	}
	return statIdentity(&st), st.Mode&syscall.S_IFMT == syscall.S_IFREG, nil
}

// fstatat is newfstatat(2), which the syscall package does not export on
// every architecture.
func fstatat(dfd int, name string, st *syscall.Stat_t, flags int) error {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, e := syscall.Syscall6(sysFstatat, uintptr(dfd), uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(st)), uintptr(flags), 0, 0)
	if e != 0 {
		return &os.PathError{Op: "lstat", Path: name, Err: e}
	}
	return nil
}

func statIdentity(st *syscall.Stat_t) Identity {
	return Identity{Device: uint64(st.Dev), Inode: uint64(st.Ino), Size: st.Size,
		MTimeNanos: st.Mtim.Nano(), Links: uint64(st.Nlink)}
}

// afterFullHash runs in UnlinkOwnedRebound between the full hash and the
// branch guard; a test seam.
var afterFullHash func()

// UnlinkOwnedRebound is the retention purge's deletion of the last name of
// the service's own copy after a reboot renumbered it: the journaled device
// and/or inode are stale, everything else must still be the copy's
// (docs/decisions/2026-12-16-file-identity-across-reboots.md, conditions
// 4-5). It removes the name base inside dir, and nothing else, only when:
//
//  1. journaled holds the copy's provenance token and full hash
//     (DriftEvidence); records without either never get here;
//  2. dir is on a filesystem where a renumbered file may be recognised
//     (UnionKind.RebindAllowed), opens without following a symlink and is the
//     folder dirID (read by the caller now, after the reboot);
//  3. base is a single hidden path element and, on ONE descriptor opened
//     O_RDONLY|O_NOFOLLOW, a regular file whose fstat (device, inode, size,
//     mtime) equals the name's lstat; its size, mtime and sampled hash equal
//     the journal's; its TokenAttr (fgetxattr) equals the journaled token;
//     and the SHA-256 of everything the descriptor yields equals the
//     journaled full hash, with fstat unchanged after that read;
//  4. on a mergerfs pool, base sits on exactly one member disk (the branch
//     guard; a refusal wraps ErrBranches);
//  5. lstat right before the unlink still shows the identity measured.
//
// Then it unlinks base relative to the folder's descriptor and syncs the
// folder, as UnlinkOwnedName does. A failed check returns an error wrapping
// ErrMismatch and removes nothing; a name already absent returns ErrNameGone;
// a read error is returned as is and removes nothing. A ctx that ends stops
// the full read between blocks and returns ctx's error, with nothing removed:
// the read takes minutes on a film, and a stop or playback must not wait for
// it. The returned Identity is the live file as measured, its FullHash the
// hash read.
func UnlinkOwnedRebound(ctx context.Context, dir, base string, journaled Identity, dirID DirIdentity) (Identity, error) {
	return UnlinkOwnedReboundChecked(ctx, dir, base, journaled, dirID, nil)
}

// UnlinkOwnedReboundChecked is UnlinkOwnedRebound that asks recheck, when it
// is set, once the full read has passed and before the branch guard and the
// last read of the name: a non-empty answer (the caller's own reasons, read
// again after the minutes the read took) returns an error wrapping
// ErrRechecked and removes nothing.
func UnlinkOwnedReboundChecked(ctx context.Context, dir, base string, journaled Identity, dirID DirIdentity, recheck func() string) (Identity, error) {
	if why := validOwnedBase(base); why != "" {
		return Identity{}, mismatch(base, "%s", why)
	}
	if why := DriftEvidence(journaled); why != "" {
		return Identity{}, mismatch(base, "%s", why)
	}
	k, fstype, err := MountKind(dir)
	if err != nil {
		return Identity{}, mismatch(dir, "the filesystem type is unknown (%v)", err)
	}
	if !k.RebindAllowed() {
		return Identity{}, mismatch(dir, "a renumbered file is never recognised on %s (%s)", fstype, k)
	}
	dfd, err := openRecordedDir(dir, dirID)
	if err != nil {
		return Identity{}, err
	}
	defer syscall.Close(dfd)

	f, err := openOwned(dfd, dir, base)
	if errors.Is(err, syscall.ENOENT) {
		return Identity{}, fmt.Errorf("%w: %s in %s", ErrNameGone, base, dir)
	}
	if err != nil {
		return Identity{}, err
	}
	defer f.Close()
	got, err := identifyFile(f)
	if err != nil {
		return Identity{}, fmt.Errorf("identify %s in %s: %w", base, dir, err)
	}
	name, regular, err := statName(dfd, base)
	switch {
	case errors.Is(err, syscall.ENOENT):
		return got, fmt.Errorf("%w: %s in %s", ErrNameGone, base, dir)
	case err != nil:
		return got, fmt.Errorf("lstat %s in %s: %w", base, dir, err)
	case !regular:
		return got, mismatch(base, "is not a regular file")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return got, fmt.Errorf("read %s in %s: %w", base, dir, err)
	}
	sum, err := HashStream(ctx, f)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return got, cerr
		}
		return got, fmt.Errorf("read %s in %s: %w", base, dir, err)
	}
	got.FullHash = sum
	var after syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &after); err != nil {
		return got, fmt.Errorf("fstat %s in %s: %w", base, dir, err)
	}
	if d := sameStat(got, statIdentity(&after)); d != "" {
		return got, mismatch(base, "changed while it was read in full (%s)", d)
	}
	if why := driftUnlinkCheck(journaled, got, name, sum); why != "" {
		return got, mismatch(base, "%s", why)
	}
	if afterFullHash != nil {
		afterFullHash()
	}
	if recheck != nil {
		if why := recheck(); why != "" {
			return got, fmt.Errorf("%w: %s", ErrRechecked, why)
		}
	}

	if err := checkUnlinkBranches([]string{filepath.Join(dir, base)}, []string{procFdPath(dfd, base)}); err != nil {
		return got, err
	}

	// The full read takes minutes on a large file: the name must still be the
	// file measured, as late as the API allows.
	last, regular, err := statName(dfd, base)
	switch {
	case errors.Is(err, syscall.ENOENT):
		return got, fmt.Errorf("%w: %s in %s", ErrNameGone, base, dir)
	case err != nil:
		return got, fmt.Errorf("lstat %s in %s: %w", base, dir, err)
	case !regular:
		return got, mismatch(base, "is not a regular file any more")
	}
	if d := sameStat(got, last); d != "" {
		return got, mismatch(base, "changed between the full hash and the unlink (%s)", d)
	}

	if err := syscall.Unlinkat(dfd, base); err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return got, fmt.Errorf("%w: %s in %s", ErrNameGone, base, dir)
		}
		return got, fmt.Errorf("unlink %s in %s: %w", base, dir, err)
	}
	if err := syncFD(dfd); err != nil && !errors.Is(err, syscall.EINVAL) {
		return got, fmt.Errorf("%w: %s: %v", ErrUnlinkedNotSynced, dir, err)
	}
	return got, nil
}

// checkVisible opens the film's visible name in the folder dfd the way
// openOwned opens a name (never through a symlink, only a regular file) and
// requires the file want describes: with full, its whole identity
// (Identity.Same, the sampled hash included); without, its device, inode,
// size and modification time from one fstat. Every failure, a name that is
// gone included, is a MismatchError named name.
func checkVisible(dfd int, dir, name string, want Identity, full bool) error {
	f, err := openOwned(dfd, dir, name)
	switch {
	case errors.Is(err, syscall.ENOENT):
		return mismatch(name, "the film's visible name is gone")
	case errors.Is(err, ErrMismatch):
		var me *MismatchError
		if errors.As(err, &me) {
			return mismatch(name, "the film's visible name %s", me.Reason)
		}
		return mismatch(name, "the film's visible name is not a regular file")
	case err != nil:
		return mismatch(name, "the film's visible name could not be read (%v)", err)
	}
	defer f.Close()
	if full {
		got, err := identifyFile(f)
		if err != nil {
			return mismatch(name, "the film's visible name could not be read (%v)", err)
		}
		if !got.Same(want) {
			return mismatch(name, "the film's visible name holds another file (%s)", identityDiff(got, want))
		}
		return nil
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		return mismatch(name, "the film's visible name could not be read (%v)", err)
	}
	if d := sameStat(want, statIdentity(&st)); d != "" {
		return mismatch(name, "the film's visible name changed while it was checked (%s)", d)
	}
	return nil
}

// recheckOwned opens name in the folder dfd the way UnlinkOwnedName does and
// requires the device and inode of want. An absent name returns an error
// wrapping syscall.ENOENT.
func recheckOwned(dfd int, dir, name string, want Identity) error {
	f, err := openOwned(dfd, dir, name)
	if err != nil {
		return err
	}
	var st syscall.Stat_t
	err = syscall.Fstat(int(f.Fd()), &st)
	f.Close()
	if err != nil {
		return fmt.Errorf("fstat %s in %s: %w", name, dir, err)
	}
	if uint64(st.Dev) != want.Device || uint64(st.Ino) != want.Inode {
		return mismatch(name, "changed while it was checked")
	}
	return nil
}

// identityDiff names the fields in which got differs from want.
func identityDiff(got, want Identity) string {
	var d []string
	if got.Device != want.Device || got.Inode != want.Inode {
		d = append(d, "device/inode")
	}
	if got.Size != want.Size {
		d = append(d, "size")
	}
	if got.MTimeNanos != want.MTimeNanos {
		d = append(d, "mtime")
	}
	if got.SampleHash != want.SampleHash {
		d = append(d, "sample hash")
	}
	if len(d) == 0 {
		return "no difference"
	}
	return strings.Join(d, ", ")
}

// Rebind reports whether the file under path is the journaled one with only
// its device and/or inode number renumbered (a reboot that reordered the
// disks, a mergerfs pool's recomputed inode). The name is read as
// IdentifyOwned reads it: never through a symlink, only a regular file. Every
// journaled field must be present; size, mtime and the sampled hash must be
// equal. Never on a union whose members cannot be counted (UnionKind). It
// returns the live identity, whether it passed, and why not. Identity.Same is
// unchanged by it: Rebind is asked only where a caller documents it.
func Rebind(journaled Identity, path string) (live Identity, ok bool, why string) {
	return rebind(journaled, path, IdentifyOwned, MountKind)
}
