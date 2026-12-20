package fsops

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

// Rebind (docs/decisions/2026-12-16-file-identity-across-reboots.md).
//
// After a host reboot the kernel may number the disks differently, so a
// journaled device number no longer matches the file it described; on a
// mergerfs pool (use_ino, inodecalc=hybrid-hash) the inode changes too.
// Identity.Same stays strict and refuses such a file. Rebind is the explicit,
// narrower question a few callers may ask instead: is the file under this name
// the journaled one, with only its device and/or inode number renumbered?
//
// Rebind alone never allows an unlink of a file's last name. The callers that
// may use it are the keep-both undo (where an unlink happens only on the link
// route, and only while two names of one file both pass Rebind), crash
// recovery recognising what is already on disk, and the retention purge of an
// undone copy's last name under a name carrying its fix id, where the unlink
// itself is decided by UnlinkOwnedRebound (the journaled token and full
// SHA-256, read on one descriptor), never by Rebind.

// RebindDrift says what a passing Rebind found renumbered.
func RebindDrift(journaled, live Identity) string {
	switch {
	case journaled.Device != live.Device && journaled.Inode != live.Inode:
		return "device and inode"
	case journaled.Device != live.Device:
		return "device"
	case journaled.Inode != live.Inode:
		return "inode"
	}
	return "nothing"
}

// rebindCheck is Rebind's decision on two identities read already: every
// journaled field is present, size, mtime and the sampled hash are equal, a
// journaled provenance token is on the file, and only device and/or inode may
// differ. It returns why not, or "".
func rebindCheck(journaled, live Identity) string {
	var missing []string
	if journaled.Device == 0 {
		missing = append(missing, "device")
	}
	if journaled.Inode == 0 {
		missing = append(missing, "inode")
	}
	if journaled.Size <= 0 {
		missing = append(missing, "size")
	}
	if journaled.MTimeNanos == 0 {
		missing = append(missing, "mtime")
	}
	if journaled.SampleHash == "" {
		missing = append(missing, "sample hash")
	}
	if len(missing) > 0 {
		return "the journal does not hold the file's " + strings.Join(missing, ", ")
	}
	if live.Inode == 0 || live.SampleHash == "" {
		return "the file's identity could not be read in full"
	}
	var differ []string
	if live.Size != journaled.Size {
		differ = append(differ, "size")
	}
	if live.MTimeNanos != journaled.MTimeNanos {
		differ = append(differ, "mtime")
	}
	if live.SampleHash != journaled.SampleHash {
		differ = append(differ, "sample hash")
	}
	if len(differ) > 0 {
		return "the file differs from the journaled one in " + strings.Join(differ, ", ")
	}
	return tokenCheck(journaled.Token, live.Token)
}

// rebind is Rebind with the reads injected: read measures the name (a regular
// file, never through a symlink), kind classifies the filesystem of its folder.
func rebind(journaled Identity, path string, read func(string) (Identity, error),
	kind func(dir string) (UnionKind, string, error)) (Identity, bool, string) {
	if path == "" || !filepath.IsAbs(path) {
		return Identity{}, false, fmt.Sprintf("the name %q is not an absolute path", path)
	}
	k, fstype, err := kind(filepath.Dir(path))
	if err != nil {
		return Identity{}, false, "the filesystem type of " + filepath.Dir(path) + " is unknown (" + err.Error() + ")"
	}
	if !k.RebindAllowed() {
		return Identity{}, false, "a renumbered file is never recognised on " + fstype + " (" + k.String() + "): whether a name sits on more than one member disk cannot be counted there"
	}
	live, err := read(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Identity{}, false, path + " is gone"
	case errors.Is(err, ErrMismatch):
		return Identity{}, false, path + " is not a regular file (" + err.Error() + ")"
	case err != nil:
		return Identity{}, false, path + " could not be read (" + err.Error() + ")"
	}
	if why := rebindCheck(journaled, live); why != "" {
		return live, false, path + ": " + why
	}
	return live, true, ""
}
