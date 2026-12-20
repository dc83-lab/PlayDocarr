//go:build linux

package swap

// The re-proof of the copy before a held original goes, on a real
// filesystem: the copy at the film's name is read whole and must match the
// full SHA-256 journaled at publication.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// heldAfterReplace exchanges a verified copy into the original's name and
// returns the held original's candidate, the copy's full hash journaled.
func heldAfterReplace(t *testing.T) (visible string, c PurgeCandidate) {
	t.Helper()
	visible, c = releasedAfterExchange(t)
	c.Kind = PurgeHeldOriginal
	sum := sha256.Sum256([]byte(get(t, visible)))
	c.VisibleIdentity.FullHash = hex.EncodeToString(sum[:])
	return visible, c
}

func TestPurgeHeldOriginalReprovesTheCopy(t *testing.T) {
	withHeldUnlink(t)
	t.Run("equal copy", func(t *testing.T) {
		visible, c := heldAfterReplace(t)
		j := &memJournal{}
		r, err := (&Swapper{Journal: j}).Purge("p1", c)
		if err != nil || !PurgeRemoved(r) {
			t.Fatalf("purge: %v %+v", err, r)
		}
		wantStates(t, j, StatePlanned, StateDone)
		gone(t, c.Path)
		if get(t, visible) != "A' converted" {
			t.Fatal("the copy changed")
		}
	})
	t.Run("no journaled hash", func(t *testing.T) {
		_, c := heldAfterReplace(t)
		c.VisibleIdentity.FullHash = ""
		j := &memJournal{}
		r, err := (&Swapper{Journal: j}).Purge("p1", c)
		wantPurgeConflict(t, j, err, StatePlanned, StateConflict)
		if !strings.Contains(r.Note, CopyHashNotJournaled) || get(t, c.Path) != "A original" {
			t.Fatalf("the original must stay with the plain reason: %+v", r)
		}
	})
	t.Run("one changed byte", func(t *testing.T) {
		visible, c := heldAfterReplace(t)
		// One byte changed in place, the same file and size. A small file's
		// sampled hash covers it whole, so the identity is journaled as the
		// changed copy has it now (as a change outside the sampled blocks of
		// a film would leave it): only the full SHA-256 differs.
		b := []byte(get(t, visible))
		b[len(b)-1] ^= 1
		f, err := os.OpenFile(visible, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt(b, 0); err != nil {
			t.Fatal(err)
		}
		f.Close()
		now := copyNow(visible)
		now.FullHash = c.VisibleIdentity.FullHash
		c.VisibleIdentity = now
		j := &memJournal{}
		r, err := (&Swapper{Journal: j}).Purge("p1", c)
		wantPurgeConflict(t, j, err, StatePlanned, StateConflict)
		if !strings.Contains(r.Note, CopyHashMismatch) || get(t, c.Path) != "A original" {
			t.Fatalf("the original must stay with the plain reason: %+v", r)
		}
	})
	t.Run("another file at the name", func(t *testing.T) {
		visible, c := heldAfterReplace(t)
		if err := os.Remove(visible); err != nil {
			t.Fatal(err)
		}
		put(t, visible, "B another release")
		j := &memJournal{}
		r, err := (&Swapper{Journal: j}).Purge("p1", c)
		wantPurgeConflict(t, j, err, StatePlanned, StateConflict)
		if !strings.Contains(r.Note, VisibleNotCopy) || get(t, c.Path) != "A original" {
			t.Fatalf("the original must stay with the plain reason: %+v", r)
		}
	})
}

// The film's visible name is read without following a symlink: the copy
// moved away with a symlink to it left at the film's name is not the copy at
// the film's name, and its original stays (a released original has no full
// read to catch it earlier).
func TestPurgeOriginalRefusesASymlinkAtTheFilm(t *testing.T) {
	visible, c := releasedAfterExchange(t)
	moved := visible + ".moved"
	if err := os.Rename(visible, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, visible); err != nil {
		t.Fatal(err)
	}
	j := &memJournal{}
	r, err := (&Swapper{Journal: j}).Purge("p1", c)
	wantPurgeConflict(t, j, err, StatePlanned, StateConflict)
	if !strings.Contains(r.Note, VisibleNotCopy) || get(t, c.Path) != "A original" {
		t.Fatalf("the original must stay with the plain reason: %+v", r)
	}
}

// The candidate's re-check runs after the full read of the copy, before the
// unlink: a change it reports keeps the original, refused, nothing removed.
func TestPurgeHeldOriginalRechecksAfterTheRead(t *testing.T) {
	withHeldUnlink(t)
	_, c := heldAfterReplace(t)
	hashed := false
	s := &Swapper{Journal: &memJournal{}}
	s.hashVisible = func(ctx context.Context, p string, want fsops.Identity) (string, error) {
		hashed = true
		return fsops.HashOwned(ctx, p, want)
	}
	c.Recheck = func() string {
		if !hashed {
			t.Error("re-checked before the copy was read whole")
		}
		return "the retention of the library was raised during the read"
	}
	r, err := s.Purge("p1", c)
	if !errors.Is(err, ErrPurgeRefused) || r.State != StateRefused || !strings.Contains(r.Note, "retention") {
		t.Fatalf("got %v %+v", err, r)
	}
	if get(t, c.Path) != "A original" {
		t.Fatal("the original went")
	}
}

// Purge hands an original's unlink the film's visible name and the verified
// copy's identity, so the unlink re-reads them as its last step; a mismatch
// on that name is a conflict that keeps the original (VisibleNotCopy).
func TestPurgeHandsTheVisibleNameToTheUnlinkOfAnOriginal(t *testing.T) {
	withHeldUnlink(t)
	for _, kind := range []PurgeKind{PurgeReleasedOriginal, PurgeHeldOriginal} {
		t.Run(string(kind), func(t *testing.T) {
			_, c := heldAfterReplace(t)
			c.Kind = kind
			asked := false
			j := &memJournal{}
			s := &Swapper{Journal: j, unlinkOwned: func(_ string, base string, _ fsops.Identity, _ fsops.DirIdentity, keep, visible string, visibleWant fsops.Identity) (fsops.Identity, error) {
				asked = true
				if visible != filepath.Base(c.Visible) || !visibleWant.Same(c.VisibleIdentity) || keep != "" {
					t.Errorf("the unlink got visible %q %+v, want %q %+v", visible, visibleWant, filepath.Base(c.Visible), c.VisibleIdentity)
				}
				return fsops.Identity{}, &fsops.MismatchError{Name: visible, Reason: "the film's visible name holds another file"}
			}}
			r, err := s.Purge("p1", c)
			if !asked {
				t.Fatalf("the unlink was not reached: %v %+v", err, r)
			}
			wantPurgeConflict(t, j, err, StatePlanned, StateConflict)
			if !strings.Contains(r.Note, VisibleNotCopy) || get(t, c.Path) != "A original" {
				t.Fatalf("the original must stay with the plain reason: %+v", r)
			}
		})
	}
}
