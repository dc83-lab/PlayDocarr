//go:build linux

package fsops

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// originalFixture is a folder holding a held original under a hidden name
// and the service's copy under the film's visible name.
type originalFixture struct {
	ownedFixture
	visible   string // the visible name, one element
	visibleID Identity
}

func newOriginal(t *testing.T) originalFixture {
	t.Helper()
	o := originalFixture{ownedFixture: newOwned(t, "the original")}
	o.visible = "film.mkv"
	p := filepath.Join(o.dir, o.visible)
	write(t, p, "the verified copy")
	var err error
	if o.visibleID, err = Identify(p); err != nil {
		t.Fatal(err)
	}
	return o
}

func (o originalFixture) unlink() (Identity, error) {
	return UnlinkOwnedOriginal(o.dir, o.base, o.id, o.dirID, o.visible, o.visibleID)
}

func (o originalFixture) visiblePath() string { return filepath.Join(o.dir, o.visible) }

// wantVisibleMismatch: the unlink refused on the visible name and the
// original is still there.
func (o originalFixture) wantVisibleMismatch(t *testing.T, err error) {
	t.Helper()
	var me *MismatchError
	if !errors.Is(err, ErrMismatch) || !errors.As(err, &me) || me.Name != o.visible {
		t.Fatalf("want a mismatch on the visible name, got %v", err)
	}
	if _, err := os.Lstat(o.path); err != nil {
		t.Fatalf("the original is gone: %v", err)
	}
}

func TestUnlinkOwnedOriginalRemovesWhileTheCopyHoldsTheFilm(t *testing.T) {
	o := newOriginal(t)
	if _, err := o.unlink(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(o.path); !os.IsNotExist(err) {
		t.Fatalf("the original is still there: %v", err)
	}
	if _, err := os.Lstat(o.visiblePath()); err != nil {
		t.Fatalf("the copy went: %v", err)
	}
}

// The visible name is read again as the unlink's last step, through the
// checked folder descriptor: a film swapped after the caller's own checks
// (here during the branch guard, after the first read of the visible name)
// keeps the original.
func TestUnlinkOwnedOriginalRereadsTheFilmRightBeforeTheUnlink(t *testing.T) {
	for name, strike := range map[string]func(t *testing.T, visible string){
		"replaced": func(t *testing.T, visible string) {
			if err := os.Remove(visible); err != nil {
				t.Fatal(err)
			}
			write(t, visible, "an upgrade, another file")
		},
		"removed": func(t *testing.T, visible string) {
			if err := os.Remove(visible); err != nil {
				t.Fatal(err)
			}
		},
		"rewritten in place": func(t *testing.T, visible string) {
			if err := os.WriteFile(visible, []byte("the verified copy, longer now"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOriginal(t)
			old := mountTypeOf
			mountTypeOf = func(dir string) (string, error) {
				strike(t, o.visiblePath())
				return "ext4", nil
			}
			t.Cleanup(func() { mountTypeOf = old })
			_, err := o.unlink()
			o.wantVisibleMismatch(t, err)
		})
	}
}

// A symlink at the film's name, even to the verified copy itself, is not the
// copy: the visible name is never followed.
func TestUnlinkOwnedOriginalRefusesASymlinkAtTheFilm(t *testing.T) {
	o := newOriginal(t)
	moved := filepath.Join(o.dir, "elsewhere.mkv")
	if err := os.Rename(o.visiblePath(), moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, o.visiblePath()); err != nil {
		t.Fatal(err)
	}
	_, err := o.unlink()
	o.wantVisibleMismatch(t, err)
}

func TestUnlinkOwnedOriginalNeedsTheVisibleName(t *testing.T) {
	o := newOriginal(t)
	for _, tc := range []struct {
		visible string
		id      Identity
	}{{"", o.visibleID}, {o.visible, Identity{}}, {o.base, o.visibleID}, {"../film.mkv", o.visibleID}} {
		if _, err := UnlinkOwnedOriginal(o.dir, o.base, o.id, o.dirID, tc.visible, tc.id); !errors.Is(err, ErrMismatch) {
			t.Errorf("%q: got %v", tc.visible, err)
		}
	}
	if _, err := os.Lstat(o.path); err != nil {
		t.Fatalf("the original is gone: %v", err)
	}
}
