package fsops

// The decision of the single-name unlink after a drift (drift.go): the
// journal must hold the token and the full hash, the live file must differ
// only in device and/or inode, and the descriptor's full hash decides.

import (
	"strings"
	"testing"
)

const (
	tokA  = "aa11"
	hashA = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

// evidenced is journaledCopy with the evidence a new copy journals.
func evidenced() Identity {
	j := journaledCopy
	j.Token, j.FullHash = tokA, hashA
	return j
}

// liveAfterDrift is the copy read after a reboot renumbered its device and
// inode: a live read never carries a full hash.
func liveAfterDrift() Identity {
	l := evidenced()
	l.Device, l.Inode, l.FullHash = 2065, 91, ""
	return l
}

func TestDriftEvidenceNeedsTokenAndFullHash(t *testing.T) {
	for _, tc := range []struct {
		name        string
		token, hash string
		want        string
	}{
		{"both", tokA, hashA, ""},
		{"no token", "", hashA, "no provenance token"},
		{"no hash", tokA, "", "no full hash"},
		{"legacy", "", "", "no provenance token and no full hash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := journaledCopy
			j.Token, j.FullHash = tc.token, tc.hash
			got := DriftEvidence(j)
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDriftCheck(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(j, l *Identity)
		want  string
	}{
		{"device and inode renumbered", func(j, l *Identity) {}, ""},
		{"device only", func(j, l *Identity) { l.Inode = j.Inode }, ""},
		{"legacy record", func(j, l *Identity) { j.Token, j.FullHash = "", "" }, "no provenance token"},
		{"no full hash journaled", func(j, l *Identity) { j.FullHash = "" }, "no full hash"},
		{"token missing on the file", func(j, l *Identity) { l.Token = "" }, "carries no provenance token"},
		{"another token", func(j, l *Identity) { l.Token = "bb22" }, "is not the journaled one"},
		{"size", func(j, l *Identity) { l.Size++ }, "size"},
		{"mtime", func(j, l *Identity) { l.MTimeNanos++ }, "mtime"},
		{"sample hash", func(j, l *Identity) { l.SampleHash = "other" }, "sample hash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j, l := evidenced(), liveAfterDrift()
			tc.alter(&j, &l)
			got := DriftCheck(j, l)
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The trap the decision names: a variant with one changed byte outside the
// sample windows has the same size, mtime and sampled hash, and even a cloned
// token; only the full hash tells it apart.
func TestDriftUnlinkCheckDecidesOnTheFullHash(t *testing.T) {
	j, fd := evidenced(), liveAfterDrift()
	name := fd
	if why := driftUnlinkCheck(j, fd, name, hashA); why != "" {
		t.Fatalf("the journaled copy was refused: %q", why)
	}
	if why := driftUnlinkCheck(j, fd, name, "0000"); !strings.Contains(why, "full SHA-256") {
		t.Fatalf("a variant with a cloned token passed: %q", why)
	}
	if why := driftUnlinkCheck(j, fd, name, ""); !strings.Contains(why, "full SHA-256") {
		t.Fatalf("an unread hash passed: %q", why)
	}
	noTok := fd
	noTok.Token = ""
	if why := driftUnlinkCheck(j, noTok, noTok, hashA); !strings.Contains(why, "provenance token") {
		t.Fatalf("a file without the token passed: %q", why)
	}
}

func TestDriftUnlinkCheckNeedsOneFile(t *testing.T) {
	j, fd := evidenced(), liveAfterDrift()
	for _, tc := range []struct {
		name  string
		alter func(*Identity)
		field string
	}{
		{"another inode", func(n *Identity) { n.Inode++ }, "inode"},
		{"another device", func(n *Identity) { n.Device++ }, "device"},
		{"another size", func(n *Identity) { n.Size++ }, "size"},
		{"another mtime", func(n *Identity) { n.MTimeNanos++ }, "mtime"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := fd
			tc.alter(&name)
			why := driftUnlinkCheck(j, fd, name, hashA)
			if !strings.Contains(why, "not one file") || !strings.Contains(why, tc.field) {
				t.Fatalf("got %q", why)
			}
		})
	}
	legacy := j
	legacy.Token = ""
	if why := driftUnlinkCheck(legacy, fd, fd, hashA); !strings.Contains(why, "no provenance token") {
		t.Fatalf("a legacy record passed: %q", why)
	}
}
