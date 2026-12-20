package fsops

import "strings"

// The single-name unlink after a drift
// (docs/decisions/2026-12-16-file-identity-across-reboots.md, conditions 4-5).
//
// A reboot that renumbers the disks (or a mergerfs pool's recomputed inode)
// leaves the journaled device and/or inode of the service's own copy stale.
// Rebind recognises such a file by its size, mtime, sampled bytes and
// provenance token, which is enough while another name of the same file stays
// (the link-route undo). Removing a file's last name needs more: the journal
// must hold both the copy's provenance token and the SHA-256 of all its
// bytes, and both must match what one open descriptor reads
// (UnlinkOwnedRebound). Records without either (copies made before them,
// roots without extended attributes) keep the strict Identity.Same.

// DriftEvidence returns why journaled cannot authorise the unlink of a
// renumbered file's last name, or "" when it holds both a provenance token
// and a full hash.
func DriftEvidence(journaled Identity) string {
	var missing []string
	if journaled.Token == "" {
		missing = append(missing, "provenance token")
	}
	if journaled.FullHash == "" {
		missing = append(missing, "full hash")
	}
	if len(missing) == 0 {
		return ""
	}
	return "the journal holds no " + strings.Join(missing, " and no ") +
		" for this copy, so a renumbered last name is never removed"
}

// DriftCheck is the decision on a first read of a renumbered name: the
// journal holds the evidence (DriftEvidence), and the live file passes
// Rebind's own check (every journaled field present; size, mtime and sampled
// hash equal; the journaled token on it). Only device and/or inode may
// differ. It returns why not, or "". The full hash is compared later, on the
// descriptor the unlink is decided through.
func DriftCheck(journaled, live Identity) string {
	if why := DriftEvidence(journaled); why != "" {
		return why
	}
	return rebindCheck(journaled, live)
}

// driftUnlinkCheck is UnlinkOwnedRebound's decision on what it read: fd is the
// identity read through the one open descriptor (fstat, sampled hash, token),
// name the name's own lstat (device, inode, size, mtime), fullHash the SHA-256
// of the descriptor's whole stream. It returns why not, or "".
func driftUnlinkCheck(journaled, fd, name Identity, fullHash string) string {
	if why := DriftEvidence(journaled); why != "" {
		return why
	}
	if why := sameStat(fd, name); why != "" {
		return "the open file and its name are not one file (" + why + ")"
	}
	if why := rebindCheck(journaled, fd); why != "" {
		return why
	}
	if fullHash == "" || fullHash != journaled.FullHash {
		return "the file's full SHA-256 is not the journaled one"
	}
	return ""
}

// sameStat names what differs between two stat readings of one file: device,
// inode, size and mtime. "" when nothing does.
func sameStat(a, b Identity) string {
	var d []string
	if a.Device != b.Device {
		d = append(d, "device")
	}
	if a.Inode != b.Inode {
		d = append(d, "inode")
	}
	if a.Size != b.Size {
		d = append(d, "size")
	}
	if a.MTimeNanos != b.MTimeNanos {
		d = append(d, "mtime")
	}
	return strings.Join(d, ", ")
}
