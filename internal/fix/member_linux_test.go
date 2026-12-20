package fix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// realMember is asMember with the disk's folder really pinned; only the pool's
// answer is stood in for, and the token (a temp folder may keep no attributes).
func realMember(t *testing.T, j *Job) {
	t.Helper()
	asMember(t, j)
	dir := filepath.Dir(j.Original)
	id, err := fsops.IdentifyDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := fsops.PinDir(dir, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pin.Close() })
	j.Member.Pin = pin
	identifyCopy = fsops.Identify // asMember restores the original after the test
}

func TestMemberJobOnARealPin(t *testing.T) {
	f, j := setup(t)
	realMember(t, &j)
	if _, err := Run(context.Background(), f, j); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(j.Original); string(b) != "converted film" {
		t.Fatalf("the film holds %q", b)
	}
}

// The folder is renamed away and another takes its path while the tool writes:
// neither folder loses a file.
func TestMemberJobFolderSwappedDuringTheMux(t *testing.T) {
	f, j := setup(t)
	realMember(t, &j)
	dir, partial := filepath.Dir(j.Original), partialOf(t, j)
	f.onMux = func() {
		if err := os.Rename(dir, dir+".away"); err != nil {
			t.Error(err)
		}
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Error(err)
		}
	}
	_, err := Run(context.Background(), f, j)
	if !errors.Is(err, fsops.ErrMismatch) {
		t.Fatalf("got %v", err)
	}
	assertLeft(t, err, partial, "converted film")
	for _, name := range []string{filepath.Base(partial), filepath.Base(j.Original)} {
		if _, err := os.Lstat(filepath.Join(dir+".away", name)); err != nil {
			t.Error(err)
		}
	}
}

func TestDiscardMemberLeftoverOnARealPin(t *testing.T) {
	_, j := setup(t)
	realMember(t, &j)
	p := *j.Member.Partial(partialOf(t, j))
	if err := os.WriteFile(p.Path, []byte("half a copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := p
	other.Dir.Inode++
	if removed, err := DiscardMemberLeftover(other); removed || !errors.Is(err, fsops.ErrMismatch) {
		t.Fatalf("another folder: removed %v, err %v", removed, err)
	}
	if removed, err := DiscardMemberLeftover(p); !removed || err != nil {
		t.Fatalf("removed %v, err %v", removed, err)
	}
}
