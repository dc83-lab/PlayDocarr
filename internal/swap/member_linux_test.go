//go:build linux

package swap

// A replace, its undo and a purge on a member disk through a real pinned
// folder; only the pool's answer is stood in for.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

func realMember(t *testing.T) (dir, path, conv string, orig, verified fsops.Identity, route MemberRoute, s *Swapper, j *memJournal) {
	t.Helper()
	dir, path, conv, orig = lib(t)
	f, err := os.OpenFile(conv, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, terr := fsops.WriteToken(f)
	f.Close()
	if terr != nil {
		t.Skipf("no extended attributes here: %v", terr)
	}
	verified = copyNow(conv)
	verified.FullHash = "full"
	id, err := fsops.IdentifyDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	route = MemberRoute{PoolDir: "/pool/films", Branch: dir, DirID: id, PoolOriginal: fsops.Identity{Size: 1}}
	j = &memJournal{}
	s = &Swapper{Journal: j, poolGuard: func(string, string) error { return nil }}
	return
}

func TestMemberReplaceUndoAndPurgeOnARealPin(t *testing.T) {
	_, path, conv, orig, verified, route, s, _ := realMember(t)
	r, err := s.ReplaceOnMember("j1", path, conv, orig, verified, route)
	if err != nil || r.State != StateDone || r.Member.Visibility != VisibilityPending {
		t.Fatalf("%v %+v", err, r)
	}
	if get(t, path) != "A' converted" || get(t, r.Retention) != "A original" {
		t.Fatal("wrong files after the replace")
	}
	u, err := s.UndoReplace("u1", r)
	if err != nil || get(t, path) != "A original" || get(t, u.Quarantine) != "A' converted" {
		t.Fatalf("undo: %v %+v", err, u)
	}

	_, path, conv, orig, verified, route, s, _ = realMember(t)
	if r, err = s.ReplaceOnMember("j1", path, conv, orig, verified, route); err != nil {
		t.Fatal(err)
	}
	p, err := s.Purge("p1", PurgeCandidate{Kind: PurgeReleasedOriginal, Job: "j1", Path: r.Retention, Identity: orig,
		Visible: path, VisibleIdentity: verified, Member: seenByPool(r.Member)})
	if err != nil || p.State != StateDone {
		t.Fatalf("purge: %v %+v", err, p)
	}
	gone(t, r.Retention)
	if get(t, path) != "A' converted" {
		t.Fatal("the purge reached the film")
	}
}

// The folder is renamed away and another takes its path while the pool is
// asked: the exchange stays inside the pinned folder or does not happen.
func TestMemberReplaceFolderSwappedOnARealPin(t *testing.T) {
	dir, path, conv, orig, verified, route, s, j := realMember(t)
	moved := dir + ".moved"
	t.Cleanup(func() { os.RemoveAll(moved) })
	s.Hooks.BeforeExchange = func() {
		if err := errors.Join(os.Rename(dir, moved), os.Mkdir(dir, 0o755)); err != nil {
			t.Fatal(err)
		}
		put(t, path, "another folder's film")
	}
	r, err := s.ReplaceOnMember("j1", path, conv, orig, verified, route)
	if err == nil || r.State != StateRefused || !r.Untouched || !strings.HasPrefix(r.Note, FolderChanged) {
		t.Fatalf("%v %+v", err, r)
	}
	if get(t, path) != "another folder's film" || get(t, filepath.Join(moved, filepath.Base(path))) != "A original" {
		t.Fatal("a file was renamed")
	}

	// A restart finds another folder at the path the journal recorded.
	open := j.recs[0]
	s.Hooks.BeforeExchange = nil
	if r, err = s.Resume(open); !errors.Is(err, ErrConflict) || !strings.HasPrefix(r.Note, FolderChanged) {
		t.Fatalf("%v %+v", err, r)
	}
	if get(t, path) != "another folder's film" {
		t.Fatal("the other folder was touched")
	}
}
