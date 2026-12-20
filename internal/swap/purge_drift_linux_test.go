//go:build linux

package swap

// The purge of an undone copy's last name after a reboot renumbered it
// (purge_drift.go; decision 2026-12-16-file-identity-across-reboots,
// conditions 4-5), on a real filesystem. The release-blocking cases: the real
// file after a device-only and a device+inode drift is purged; a 16 MiB
// variant with one changed byte at 4 MiB survives with no token and with a
// cloned token; a legacy record after a drift is refused while its two-link
// undo still works; a name without the fix's job stays strict; a purge
// interrupted on this route is only ever finished through this same gate.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// partialName is the name the fix writes job j1's copy under.
const partialName = ".Film (2020) - compatible.mkv.j1" + partialSuffix

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// evidencedUndone publishes job j1's copy, content data, from its partial
// name, with a provenance token (unless legacy) and its full hash (unless
// legacy), and undoes it. On a rename root the copy's only name is then its
// UndoneName, on a link-only root its partial name.
func evidencedUndone(t *testing.T, linkRoot, legacy bool, data string) (path, hidden string, done Record) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, "Film (2020).mkv")
	put(t, path, "A original")
	conv := filepath.Join(dir, partialName)
	put(t, conv, data)
	hash := ""
	if !legacy {
		withToken(t, conv)
		hash = sha256Hex(data)
	}
	sib := filepath.Join(dir, sibName)
	pub, undo := &Swapper{Journal: &memJournal{}}, &Swapper{Journal: &memJournal{}}
	if linkRoot {
		pub, undo = linkOnly(&memJournal{}), linkOnly(&memJournal{})
	}
	done, err := pub.PublishSibling("j1", conv, sib, hash)
	if err != nil {
		t.Fatal(err)
	}
	if !legacy && (done.NewFile.Token == "" || done.NewFile.FullHash != hash) {
		t.Fatalf("the publication journaled no evidence: %+v", done.NewFile)
	}
	if _, err := undo.UndoKeepBoth("u1", done, path); err != nil {
		t.Fatal(err)
	}
	hidden = UndoneName(sib, "j1")
	if linkRoot {
		hidden = conv
	}
	if id, err := fsops.Identify(hidden); err != nil || id.Links != 1 || !id.Same(done.NewFile) {
		t.Fatalf("the undone copy is not alone under %s: %+v %v", hidden, id, err)
	}
	return path, hidden, done
}

func kindOf(linkRoot bool) PurgeKind {
	if linkRoot {
		return PurgeUndoneCopyLinkOnly
	}
	return PurgeUndoneCopy
}

func TestPurgeRemovesARenumberedCopy(t *testing.T) {
	for _, root := range []string{"rename root", "link-only root"} {
		for _, drift := range []string{"device", "device and inode"} {
			t.Run(root+"/"+drift, func(t *testing.T) {
				linkRoot := root == "link-only root"
				path, hidden, done := evidencedUndone(t, linkRoot, false, "A' converted")
				c := PurgeCandidate{Kind: kindOf(linkRoot), Job: "j1", Path: hidden,
					Identity: renumber(done.NewFile, drift == "device and inode")}
				j := &memJournal{}
				s := &Swapper{Journal: j}
				a := audited(s)
				r, err := s.Purge("p1", c)
				if err != nil {
					t.Fatal(err)
				}
				wantStates(t, j, StatePlanned, StateDone)
				gone(t, hidden)
				wantOriginal(t, path)
				if !PurgeRemoved(r) || !strings.Contains(r.Note, "full SHA-256 equal") {
					t.Fatalf("note %q", r.Note)
				}
				if r.NewFile != c.Identity {
					t.Fatalf("the journaled identity was overwritten: %+v", r.NewFile)
				}
				wantBalancedAudit(t, a, 1)
				wantJournaledAudit(t, j, a)
				if a.notes[1].Outcome != "removed" || a.notes[0].Step != stepPurgeRenumbered {
					t.Fatalf("audit notes %+v", a.notes)
				}
				entries, _ := os.ReadDir(filepath.Dir(path))
				if len(entries) != 1 {
					t.Fatalf("only the original may remain, found %d names", len(entries))
				}
			})
		}
	}
}

// The trap from the decision: a 16 MiB variant with one byte changed at
// 4 MiB, outside every sample window, same size and mtime_ns, so the same
// sampled hash. It survives without a token (the first read refuses it) and
// with a cloned token (the full hash on the unlink's descriptor refuses it).
func TestPurgeKeepsAOneByteVariantAfterADrift(t *testing.T) {
	film := make([]byte, 16<<20)
	for i := range film {
		film[i] = byte(i % 251)
	}
	for _, tc := range []struct {
		name   string
		clone  bool
		states []State
	}{
		{"no token", false, []State{StateConflict}},
		{"cloned token", true, []State{StatePlanned, StateConflict}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, hidden, done := evidencedUndone(t, false, false, string(film))
			var tok []byte
			if tc.clone {
				var err error
				if tok, err = hex.DecodeString(done.NewFile.Token); err != nil {
					t.Fatal(err)
				}
			}
			variant := append([]byte(nil), film...)
			variant[4<<20] ^= 0xff
			if err := os.Remove(hidden); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(hidden, variant, 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.clone {
				if err := syscall.Setxattr(hidden, fsops.TokenAttr, tok, 0); err != nil {
					t.Fatal(err)
				}
			}
			mt := time.Unix(0, done.NewFile.MTimeNanos)
			if err := os.Chtimes(hidden, mt, mt); err != nil {
				t.Fatal(err)
			}
			live, err := fsops.Identify(hidden)
			if err != nil {
				t.Fatal(err)
			}
			if live.Size != done.NewFile.Size || live.MTimeNanos != done.NewFile.MTimeNanos || live.SampleHash != done.NewFile.SampleHash {
				t.Fatalf("the variant is not the trap: %+v vs %+v", live, done.NewFile)
			}
			j := &memJournal{}
			s := &Swapper{Journal: j}
			audited(s)
			_, err = s.Purge("p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: renumber(done.NewFile, true)})
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("want a conflict, got %v", err)
			}
			wantStates(t, j, tc.states...)
			if get(t, hidden) != string(variant) {
				t.Fatal("the variant was touched")
			}
		})
	}
}

// A copy journaled before tokens and full hashes: after a drift its two-link
// undo still works (Rebind), but its last name is never purged.
func TestPurgeRefusesALegacyRecordAfterADrift(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Film (2020).mkv")
	put(t, path, "A original")
	conv := filepath.Join(dir, partialName)
	put(t, conv, "A' converted")
	sib := filepath.Join(dir, sibName)
	done, err := linkOnly(&memJournal{}).PublishSibling("j1", conv, sib, "")
	if err != nil {
		t.Fatal(err)
	}
	done.NewFile = renumber(done.NewFile, true)
	us := linkOnly(&memJournal{})
	audited(us)
	if _, err := us.UndoKeepBoth("u1", done, path); err != nil {
		t.Fatalf("the two-link undo after a drift failed: %v", err)
	}
	gone(t, sib)

	j := &memJournal{}
	s := &Swapper{Journal: j}
	audited(s)
	r, err := s.Purge("p1", PurgeCandidate{Kind: PurgeUndoneCopyLinkOnly, Job: "j1", Path: conv, Identity: done.NewFile})
	if !errors.Is(err, ErrConflict) || !strings.Contains(r.Note, "no provenance token") {
		t.Fatalf("want a conflict, got %v / %q", err, r.Note)
	}
	if get(t, conv) != "A' converted" {
		t.Fatal("the copy was touched")
	}
}

// A hidden name that does not carry the fix's job stays strict after a
// drift, even with the token and full hash journaled.
func TestPurgeOfANameWithoutTheJobStaysStrict(t *testing.T) {
	_, hidden, done := evidencedUndone(t, false, false, "A' converted")
	other := filepath.Join(filepath.Dir(hidden), ".Film (2020) - compatible.mkv.kept")
	if err := os.Rename(hidden, other); err != nil {
		t.Fatal(err)
	}
	unlinks := 0
	j := &memJournal{}
	s := &Swapper{Journal: j, unlinkRebound: func(context.Context, string, string, fsops.Identity, fsops.DirIdentity, func() string) (fsops.Identity, error) {
		unlinks++
		return fsops.Identity{}, nil
	}}
	audited(s)
	r, err := s.Purge("p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: other, Identity: renumber(done.NewFile, false)})
	if !errors.Is(err, ErrConflict) || !strings.Contains(r.Note, "does not carry") || unlinks != 0 {
		t.Fatalf("got %v / %q, unlinks %d", err, r.Note, unlinks)
	}
	if get(t, other) != "A' converted" {
		t.Fatal("the copy was touched")
	}
}

// A file that takes the name after the first read is seen on the unlink's
// own descriptor and stays.
func TestPurgeOfARenumberedCopyReplacedBeforeTheUnlink(t *testing.T) {
	_, hidden, done := evidencedUndone(t, false, false, "A' converted")
	j := &memJournal{}
	s := &Swapper{Journal: j}
	audited(s)
	s.Hooks.BeforePurgeUnlink = func() {
		if err := os.Remove(hidden); err != nil {
			t.Error(err)
		}
		put(t, hidden, "A' converted")
	}
	_, err := s.Purge("p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: renumber(done.NewFile, true)})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want a conflict, got %v", err)
	}
	wantStates(t, j, StatePlanned, StateConflict)
	if get(t, hidden) != "A' converted" {
		t.Fatal("the new file was touched")
	}
}

// Crash recovery: a purge interrupted on this route is never finished by an
// unlink in the replay; the next run passes the same gate from the start.
func TestPurgeOfARenumberedCopyAfterACrash(t *testing.T) {
	_, hidden, done := evidencedUndone(t, false, false, "A' converted")
	c := PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: renumber(done.NewFile, true)}
	j := &memJournal{}
	s := &Swapper{Journal: j}
	audited(s)
	s.unlinkRebound = func(context.Context, string, string, fsops.Identity, fsops.DirIdentity, func() string) (fsops.Identity, error) {
		return fsops.Identity{}, errors.New("the process stopped here")
	}
	if _, err := s.Purge("p1", c); err == nil {
		t.Fatal("the stand-in crash did not stop the purge")
	}
	planned := j.recs[0]
	if planned.State != StatePlanned {
		t.Fatalf("first record %s", planned.State)
	}
	out, err := (&Swapper{Journal: &memJournal{}}).Resume(planned)
	if !errors.Is(err, ErrPurgeRefused) || out.State != StateRefused {
		t.Fatalf("replay: %s %v", out.State, err)
	}
	if get(t, hidden) != "A' converted" {
		t.Fatal("the replay touched the copy")
	}

	j2 := &memJournal{}
	s2 := &Swapper{Journal: j2}
	a := audited(s2)
	if _, err := s2.Purge("p2", c); err != nil {
		t.Fatal(err)
	}
	gone(t, hidden)
	wantBalancedAudit(t, a, 1)

	// Without an audit sink the same renumbered copy is never recognised.
	_, hidden3, done3 := evidencedUndone(t, false, false, "A' converted")
	r, err := (&Swapper{Journal: &memJournal{}}).Purge("p3", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden3, Identity: renumber(done3.NewFile, false)})
	if !errors.Is(err, ErrConflict) || !strings.Contains(r.Note, "no audit") {
		t.Fatalf("without an audit: %v / %q", err, r.Note)
	}
	if get(t, hidden3) != "A' converted" {
		t.Fatal("the copy was touched without an audit")
	}
}

// A stop while the copy is read whole (the run's context ends: the service
// stops, or playback starts) removes nothing and ends refused, so the next
// run decides again from its first read.
func TestPurgeOfARenumberedCopyStoppedDuringTheRead(t *testing.T) {
	_, hidden, done := evidencedUndone(t, false, false, "A' converted")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: renumber(done.NewFile, true), Ctx: ctx}
	j := &memJournal{}
	s := &Swapper{Journal: j}
	audited(s)
	r, err := s.Purge("p1", c)
	if !errors.Is(err, ErrPurgeRefused) || r.State != StateRefused || !strings.Contains(r.Note, "stopped while the copy was read whole") {
		t.Fatalf("got %v / %s %q", err, r.State, r.Note)
	}
	if get(t, hidden) != "A' converted" {
		t.Fatal("a stopped read removed the copy")
	}
	c.Ctx = nil
	if _, err := (&Swapper{Journal: &memJournal{}, Audit: s.Audit}).Purge("p2", c); err != nil {
		t.Fatal(err)
	}
	gone(t, hidden)
}

// The candidate's re-check runs on this route too, after the full read of the
// renumbered copy and before its unlink: a change it reports (a consent
// withdrawn, a retention raised during the read) keeps the copy, refused.
func TestPurgeOfARenumberedCopyRechecksAfterTheRead(t *testing.T) {
	_, hidden, done := evidencedUndone(t, false, false, "A' converted")
	asked := 0
	c := PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: renumber(done.NewFile, true),
		Recheck: func() string {
			asked++
			return "the retention period of the library was raised during the read"
		}}
	j := &memJournal{}
	s := &Swapper{Journal: j}
	audited(s)
	r, err := s.Purge("p1", c)
	if !errors.Is(err, ErrPurgeRefused) || r.State != StateRefused || !strings.Contains(r.Note, "retention") || asked != 1 {
		t.Fatalf("got %v %+v (asked %d)", err, r, asked)
	}
	if _, err := os.Lstat(hidden); err != nil {
		t.Fatalf("the copy went: %v", err)
	}
	// Nothing changed: the same route removes it.
	c.Recheck = func() string { return "" }
	if r, err := s.Purge("p2", c); err != nil || !PurgeRemoved(r) {
		t.Fatalf("unchanged: %v %+v", err, r)
	}
}
