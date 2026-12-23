// Package fsops holds the only operations the doctor is allowed to perform on
// names inside a media library.
//
// The no-overwrite invariant: a library path is never the target of a plain
// rename, a copy-over or an unlink. Names change only through Exchange (two
// existing names swap atomically; Pair.Exchange is the same swap made through
// the pair's own open folder), MoveNoReplace (fails if the target exists)
// and LinkNoReplace (a second name for a file, fails if the target exists).
// Everything else in the code base must go through these.
//
// Three unlinks exist for names of published or undone copies, and nothing else
// in the code base may remove such a name. (internal/fix removes the
// service's own single-name partial copies that were never published, in
// Claim.Discard and DiscardLeftover; whether those belong here too is an open
// owner question in the purge decision record.)
//
//   - UnlinkSecondName (owner decision 2026-11-22) removes one name of a file
//     that keeps exactly one other name, for the undo of the doctor's own
//     side-by-side copy on roots without RENAME_NOREPLACE.
//   - UnlinkOwnedName is the retention purge's deletion
//     (docs/decisions/2026-12-06-retention-purge-open-questions.md). It removes
//     a hidden name the journal says the doctor made, only after the folder
//     and the file prove to be the ones recorded, read through the very
//     descriptors the unlink uses. It is called only from the purge
//     (swap.Swapper.Purge), never from fixes or undo.
//   - UnlinkOwnedRebound is the same purge's deletion of an undone copy's
//     last name after a reboot renumbered its device and/or inode: allowed
//     only by the journaled provenance token and full SHA-256, both read
//     through the one descriptor the decision is made on
//     (docs/decisions/2026-12-16-file-identity-across-reboots.md).
//
// All three, and the discard of a fix's own partial, run the branch guard
// (CheckUnlinkBranches) right before the unlink: on a mergerfs pool a name
// must sit on exactly one member disk.
package fsops

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
)

// ErrUnsupported means the platform or the filesystem cannot perform the
// operation atomically. Callers must degrade (keep-both or report-only),
// never fall back to a non-atomic sequence.
var ErrUnsupported = errors.New("fsops: operation not supported here")

// ErrExists means the target name is already taken; nothing was changed.
var ErrExists = errors.New("fsops: target exists")

// ErrNotSecondName means UnlinkSecondName found the two names were not one
// file with exactly two names; nothing was changed.
var ErrNotSecondName = errors.New("fsops: not a second name of a file with exactly two names; nothing removed")

// ErrMismatch means UnlinkOwnedName found the folder, the name or the kept
// name to be something other than what the caller recorded; nothing was
// removed. Errors wrapping it are *MismatchError values that say what differed.
var ErrMismatch = errors.New("fsops: not the recorded file; nothing removed")

// ErrNameGone means UnlinkOwnedName found the recorded folder but no entry
// under the name: an earlier call (or something else) already removed it.
var ErrNameGone = errors.New("fsops: the name is already gone; nothing removed")

// ErrUnlinkedNotSynced means UnlinkOwnedName removed the name but could not
// make the removal durable: after a power cut the name may come back. The
// returned Identity is the removed file's.
var ErrUnlinkedNotSynced = errors.New("fsops: name removed, folder sync failed")

// ErrRechecked means UnlinkOwnedReboundChecked's caller, asked again after the
// full read, refused the unlink; nothing was removed.
var ErrRechecked = errors.New("fsops: the caller's re-check after the full read refused the unlink; nothing removed")

// MismatchError says which check of UnlinkOwnedName failed. It wraps
// ErrMismatch.
type MismatchError struct {
	Name   string
	Reason string
	// Absent: nothing is at the name of a folder, which is also what a disk
	// that is not mounted yet looks like; not set where another one is there.
	Absent bool
}

func (e *MismatchError) Error() string {
	return fmt.Sprintf("fsops: %s: %s; nothing removed", e.Name, e.Reason)
}

// Unwrap makes errors.Is(err, ErrMismatch) hold.
func (e *MismatchError) Unwrap() error { return ErrMismatch }

func mismatch(name, format string, args ...any) error {
	return &MismatchError{Name: name, Reason: fmt.Sprintf(format, args...)}
}

// DirIdentity recognises a folder: the device and inode of the directory a
// name lives in. A folder renamed away and replaced by another of the same
// path has a different inode.
type DirIdentity struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

// validOwnedBase reports why base cannot be a name UnlinkOwnedName removes:
// it must be one path element and hidden (the doctor's own names all start
// with a dot), never "." or "..".
func validOwnedBase(base string) string {
	switch {
	case base == "":
		return "empty name"
	case base == "." || base == "..":
		return "not a file name"
	case strings.ContainsRune(base, '/'):
		return "not a single path element"
	case !strings.HasPrefix(base, "."):
		return "not a hidden name"
	case strings.ContainsRune(base, 0):
		return "contains a NUL byte"
	}
	return ""
}

// validKeepBase is validOwnedBase without the hidden-name rule: the kept
// name may be any single element in the same folder.
func validKeepBase(base string) string {
	switch {
	case base == "." || base == "..":
		return "not a file name"
	case strings.ContainsRune(base, '/'):
		return "not a single path element"
	case strings.ContainsRune(base, 0):
		return "contains a NUL byte"
	}
	return ""
}

// Identity is what the doctor remembers about a file in order to recognise it
// later. Device and inode catch a replaced file, size and mtime catch an
// in-place rewrite, the sampled hash catches both when a filesystem recycles
// inode numbers.
type Identity struct {
	Device     uint64 `json:"device"`
	Inode      uint64 `json:"inode"`
	Size       int64  `json:"size"`
	MTimeNanos int64  `json:"mtime_ns"`
	Links      uint64 `json:"links"`
	SampleHash string `json:"sample_hash"`
	// Token is the hex of the file's provenance token (TokenAttr), read
	// with the rest; empty when the file carries none or it cannot be read.
	// Only a rebind compares it (token.go).
	Token string `json:"token,omitempty"`
	// FullHash is the hex SHA-256 of the whole file, journaled only for a copy
	// the service made (read once it was complete and verified, before its
	// identity was journaled for publication). Identify never sets it and Same
	// never compares it; it is evidence for a purge after a reboot renumbered
	// the copy (docs/decisions/2026-12-16-file-identity-across-reboots.md).
	FullHash string `json:"full_hash,omitempty"`
}

// Same reports whether two identities describe the same file content at the
// same place. Link count is deliberately not compared: giving a file a second
// name does not change what it is. Nor is the provenance token: Same stays
// the strict check it was before tokens, for records with and without one.
func (i Identity) Same(o Identity) bool {
	return i.Device == o.Device && i.Inode == o.Inode && i.Size == o.Size &&
		i.MTimeNanos == o.MTimeNanos && i.SampleHash == o.SampleHash
}

// SameContent compares only what survives a move between names.
func (i Identity) SameContent(o Identity) bool {
	return i.Size == o.Size && i.SampleHash == o.SampleHash
}

const sampleSize = 1 << 20

// sampleHash hashes the size plus up to three 1 MiB windows (start, middle,
// end). Hashing a 60 GB film in full before every step would cost minutes of
// disk time; three windows are enough to tell two releases apart.
func sampleHash(f *os.File, size int64) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "%d:", size)
	offsets := []int64{0}
	if size > 3*sampleSize {
		offsets = append(offsets, size/2-sampleSize/2, size-sampleSize)
	} else if size > sampleSize {
		// Small file: hash it whole.
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
		if _, err := io.Copy(h, f); err != nil {
			return "", err
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	buf := make([]byte, sampleSize)
	for _, off := range offsets {
		n, err := f.ReadAt(buf, off)
		if err != nil && err != io.EOF {
			return "", err
		}
		h.Write(buf[:n])
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func readString(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return "\x00unreadable"
	}
	return string(b)
}

// LinkNoReplace gives src a second name dst. link(2) fails with EEXIST when
// dst exists, on every POSIX filesystem, which makes it the portable
// no-overwrite publish where renameat2 flags are refused.
func LinkNoReplace(src, dst string) error {
	err := os.Link(src, dst)
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: %s", ErrExists, dst)
	}
	return err
}

// SyncDir makes the names inside dir durable: after it returns, a rename,
// exchange or link done in dir survives a power cut. A rename changes only
// the directory, so syncing the files themselves would not be enough.
//
// A filesystem that does not sync directories at all answers EINVAL (FUSE
// already turns a missing fsyncdir into success); that is reported as
// success, as PostgreSQL does, because there is nothing more to make
// durable there. Any other error is returned.
func SyncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("sync-dir: %w", err)
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil || errors.Is(err, syscall.EINVAL) {
		return nil
	}
	return fmt.Errorf("sync-dir %s: %w", dir, err)
}
