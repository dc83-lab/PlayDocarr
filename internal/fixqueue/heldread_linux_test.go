package fixqueue

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// heldOnDisk on a real filesystem: the journaled copy at the film's name is
// the copy; gone, a folder or another file is not; no identity is unknown.
func TestHeldOnDiskReadsTheFilmAndTheHeldName(t *testing.T) {
	dir := t.TempDir()
	film := filepath.Join(dir, "Film.mkv")
	held, _ := swap.Names(film, "f1-1")
	if err := os.WriteFile(film, []byte("the copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(held, []byte("the original"), 0o644); err != nil {
		t.Fatal(err)
	}
	id, err := fsops.Identify(film)
	if err != nil {
		t.Fatal(err)
	}
	pub := swap.Record{JobID: "f1-1", Op: swap.OpReplace, Path: film, Retention: held, NewFile: id, State: swap.StateDone}

	if got := heldOnDisk(pub); got.Visible != purge.VisibleCopy || got.Links != 1 {
		t.Fatalf("the copy: %+v", got)
	}
	if err := os.Link(held, held+"-seed"); err != nil {
		t.Fatal(err)
	}
	if got := heldOnDisk(pub); got.Links != 2 {
		t.Errorf("a second link to the original: %+v", got)
	}

	noID := pub
	noID.NewFile = fsops.Identity{}
	if got := heldOnDisk(noID); got.Visible != purge.VisibleUnknown || got.Why == "" {
		t.Errorf("no identity journaled: %+v", got)
	}

	// Another file under the film's name (an *arr upgrade).
	if err := os.Remove(film); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(film, []byte("an upgrade, a different release"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := heldOnDisk(pub); got.Visible != purge.VisibleNotCopy || got.Why == "" {
		t.Errorf("another file: %+v", got)
	}
	// The same bytes rewritten with a new time: another file too.
	if err := os.WriteFile(film, []byte("the copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(film, time.Now().Add(time.Hour), time.Now().Add(time.Hour))
	if got := heldOnDisk(pub); got.Visible != purge.VisibleNotCopy {
		t.Errorf("rewritten: %+v", got)
	}

	if err := os.Remove(film); err != nil {
		t.Fatal(err)
	}
	if got := heldOnDisk(pub); got.Visible != purge.VisibleNotCopy || got.Why == "" {
		t.Errorf("gone: %+v", got)
	}
	if err := os.Mkdir(film, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := heldOnDisk(pub); got.Visible != purge.VisibleNotCopy {
		t.Errorf("a folder: %+v", got)
	}
}

// After a replace on a member disk the names, and the links that hold a seeding
// original, are read on that disk; a name the pool has elsewhere stops the read.
func TestHeldReadOnMemberLinks(t *testing.T) {
	disk, pool := t.TempDir(), t.TempDir()
	film := filepath.Join(disk, "Film.mkv")
	held, _ := swap.Names(film, "f1-1")
	pub := swap.Record{JobID: "f1-1", Op: swap.OpReplace, Path: film, Retention: held, State: swap.StateDone}
	dirID, err := fsops.IdentifyDir(disk)
	if err != nil {
		t.Fatal(err)
	}
	pub.Member = &swap.MemberRoute{PoolDir: pool, Branch: disk, DirID: dirID}
	for p, body := range map[string]string{film: "the copy", held: "the original"} {
		// The pool's own files have other numbers and one link each.
		for _, name := range []string{p, swap.PoolName(pub, p)} {
			if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if pub.NewFile, err = fsops.Identify(film); err != nil {
		t.Fatal(err)
	}
	if pub.Original, err = fsops.Identify(held); err != nil {
		t.Fatal(err)
	}
	var refusal error
	guard := func(string, string) error { return refusal }
	if got := heldRead(pub, guard); got.Visible != purge.VisibleCopy || got.Links != 1 || got.HeldMoved != "" {
		t.Fatalf("in place: %+v", got)
	}
	if err := os.Link(held, held+"-seed"); err != nil {
		t.Fatal(err)
	}
	if got := heldRead(pub, guard); got.Visible != purge.VisibleCopy || got.Links != 2 {
		t.Errorf("a seeding link on the disk: %+v", got)
	}
	refusal = &fsops.BranchError{Name: "x", Reason: "mergerfs reports it on /disks/2"}
	if got := heldRead(pub, guard); !got.OtherDisk || got.HeldMoved == "" || got.Visible != purge.VisibleUnknown {
		t.Errorf("on another disk: %+v", got)
	}
	// Without a pool nothing about the disk is believed.
	if got := heldOnDisk(pub); got.Visible != purge.VisibleUnknown || got.Why == "" || got.OtherDisk {
		t.Errorf("no mergerfs pool: %+v", got)
	}
}

// The copy's content under journaled numbers that differ (a reboot that
// renumbered it) is not another file, but it is not the copy the purge would
// recognise either: renumbered, so the original is kept and nothing is
// marked. A held name whose numbers moved is reported too.
func TestHeldOnDiskReportsRenumberedNames(t *testing.T) {
	dir := t.TempDir()
	film := filepath.Join(dir, "Film.mkv")
	held, _ := swap.Names(film, "f1-1")
	for p, body := range map[string]string{film: "the copy", held: "the original"} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	copyID, err := fsops.Identify(film)
	if err != nil {
		t.Fatal(err)
	}
	origID, err := fsops.Identify(held)
	if err != nil {
		t.Fatal(err)
	}
	pub := swap.Record{JobID: "f1-1", Op: swap.OpReplace, Path: film, Retention: held, NewFile: copyID,
		Original: origID, State: swap.StateDone}
	if got := heldOnDisk(pub); got.Visible != purge.VisibleCopy || got.HeldMoved != "" {
		t.Fatalf("strict: %+v", got)
	}

	before := pub
	before.NewFile.Inode++ // journaled before a reboot renumbered the copy
	if got := heldOnDisk(before); got.Visible != purge.VisibleRenumbered || got.Why == "" {
		t.Errorf("renumbered copy: %+v", got)
	}
	before = pub
	before.Original.Inode++
	if got := heldOnDisk(before); got.Visible != purge.VisibleCopy || got.HeldMoved == "" {
		t.Errorf("renumbered held name: %+v", got)
	}
}
