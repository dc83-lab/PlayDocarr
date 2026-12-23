package fsops

// What proves an original and its waiting copy once a reboot renumbered one or
// both (docs/decisions/2026-12-23-later-replace-after-renumbering.md). The
// decisions here read nothing; Pair (pair_linux.go) reads the two files through
// descriptors and exchanges their names.

import (
	"errors"
	"strings"
)

var (
	// ErrUnsettled: a file of a pair, or a name of it, was not still while it
	// was read or is not what it was then. It decides nothing: a later try reads
	// again.
	ErrUnsettled = errors.New("a file changed while it was being proven")
	// ErrNotProven: a file of a pair was read whole and is not the one whose
	// SHA-256 the journal holds, or could not be read whole. A later try would
	// find the same.
	ErrNotProven = errors.New("the file is not proven to be the journaled one")
)

// PairFile is one file of a Pair.
type PairFile struct {
	Base string // its name in the pair's folder
	// Journaled is the evidence: size, modification time, sampled hash, full
	// SHA-256 and, for the service's own copy, the provenance token. Its device
	// and inode are what they were then.
	Journaled Identity
	// Live is the file as the caller read it now, on the same filesystem as the
	// pair's folder; the descriptor must be that very file.
	Live Identity
}

// RenumberedWhy says why live is not the journaled file with nothing but its
// device and/or inode number changed, or "" (every journaled field present; size,
// modification time and sampled hash equal; a journaled token on the file).
func RenumberedWhy(journaled, live Identity) string { return rebindCheck(journaled, live) }

// PairEvidence says why the journal cannot prove a renumbered original or its
// copy, or "": it needs the full SHA-256 of each and the copy's token.
func PairEvidence(original, cp Identity) string {
	var missing []string
	if !isSHA256(original.FullHash) {
		missing = append(missing, "the original's full SHA-256")
	}
	if !isSHA256(cp.FullHash) {
		missing = append(missing, "the copy's full SHA-256")
	}
	if cp.Token == "" {
		missing = append(missing, "the copy's provenance token")
	}
	if len(missing) == 0 {
		return ""
	}
	return "the journal does not hold " + strings.Join(missing, " and ")
}

func isSHA256(h string) bool {
	return len(h) == 64 && strings.Trim(h, "0123456789abcdef") == ""
}
