package swap

// Platform-independent parts of the purge: the shape checks, the list-only
// kinds, the refusal on a platform that cannot remove a name safely, and the
// replay of a purge left planned. The Linux tests (purge_linux_test.go) cover
// the removals themselves.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

type purgeJournal struct{ recs []Record }

func (j *purgeJournal) Save(r Record) error { j.recs = append(j.recs, r); return nil }

func TestPurgeCheckRefusesWhatIsNotARemovableName(t *testing.T) {
	dir := t.TempDir()
	hidden := filepath.Join(dir, ".Film (2020).mkv.dpd-undone-j1")
	ok := PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden}
	if why := purgeCheck("p1", ok); why != "" {
		t.Fatalf("a well-formed candidate was refused: %s", why)
	}
	second := PurgeCandidate{Kind: PurgeSecondName, Job: "j1", Path: filepath.Join(dir, ".Film (2020).mkv.dpd-partial-j1"), Keep: hidden}
	if why := purgeCheck("p1", second); why != "" {
		t.Fatalf("a second name with its kept name was refused: %s", why)
	}
	visible := filepath.Join(dir, "Film (2020).mkv")
	copyID := fsops.Identity{Device: 1, Inode: 2, Size: 3}
	released := PurgeCandidate{Kind: PurgeReleasedOriginal, Job: "j1-replace", Path: filepath.Join(dir, ".Film (2020).mkv.dpd-original-j1-replace"),
		Visible: visible, VisibleIdentity: copyID}
	if why := purgeCheck("p1", released); why != "" {
		t.Fatalf("an original a person asked to delete was refused under its held name: %s", why)
	}
	withVisible := func(c PurgeCandidate, v string, id fsops.Identity) PurgeCandidate {
		c.Visible, c.VisibleIdentity = v, id
		return c
	}
	cases := map[string]struct {
		id string
		c  PurgeCandidate
	}{
		"released, not a held name":   {"p1", PurgeCandidate{Kind: PurgeReleasedOriginal, Job: "j1", Path: hidden}},
		"released, visible name":      {"p1", PurgeCandidate{Kind: PurgeReleasedOriginal, Job: "j1", Path: filepath.Join(dir, "Film (2020).mkv")}},
		"released, with a kept name":  {"p1", withVisible(PurgeCandidate{Kind: PurgeReleasedOriginal, Job: "j1-replace", Path: released.Path, Keep: hidden}, visible, copyID)},
		"released, no visible name":   {"p1", withVisible(released, "", copyID)},
		"released, no copy identity":  {"p1", withVisible(released, visible, fsops.Identity{})},
		"released, visible elsewhere": {"p1", withVisible(released, filepath.Join(dir, "sub", "Film (2020).mkv"), copyID)},
		"released, visible unclean":   {"p1", withVisible(released, dir+"/sub/../Film (2020).mkv", copyID)},
		"released, visible hidden":    {"p1", withVisible(released, hidden, copyID)},
		"released, visible is itself": {"p1", withVisible(released, released.Path, copyID)},
		"copy with a visible name":    {"p1", withVisible(ok, visible, copyID)},
		"unknown kind":                {"p1", PurgeCandidate{Kind: "whatever", Job: "j1", Path: hidden}},
		"undone replace, no visible":  {"p1", PurgeCandidate{Kind: PurgeUndoneReplace, Job: "j1", Path: hidden}},
		"held original":               {"p1", PurgeCandidate{Kind: PurgeHeldOriginal, Job: "j1", Path: hidden}},
		"no purge id":                 {"", ok},
		"no source job":               {"p1", PurgeCandidate{Kind: PurgeUndoneCopy, Path: hidden}},
		"own id is the source's":      {"j1", ok},
		"relative path":               {"p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: ".x.dpd-undone-j1"}},
		"unclean path":                {"p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: dir + "/sub/../" + filepath.Base(hidden)}},
		"visible name":                {"p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: filepath.Join(dir, "Film (2020).mkv")}},
		"held original's name":        {"p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: filepath.Join(dir, ".Film (2020).mkv.dpd-original-j1")}},
		"second name, no keep":        {"p1", PurgeCandidate{Kind: PurgeSecondName, Job: "j1", Path: hidden}},
		"last name with a keep":       {"p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Keep: second.Path}},
		"keep in another folder":      {"p1", PurgeCandidate{Kind: PurgeSecondName, Job: "j1", Path: second.Path, Keep: filepath.Join(dir, "sub", filepath.Base(hidden))}},
		"keep is the name itself":     {"p1", PurgeCandidate{Kind: PurgeSecondName, Job: "j1", Path: hidden, Keep: hidden}},
	}
	for name, tc := range cases {
		if why := purgeCheck(tc.id, tc.c); why == "" {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The last read before a held original goes: the film's visible name must
// hold the verified copy. Gone or another file is a conflict a person
// decides; a failed read only refuses.
func TestVisibleCopyCheck(t *testing.T) {
	visible := "/lib/Film (2020)/Film (2020).mkv"
	copyID := fsops.Identity{Device: 1, Inode: 2, Size: 3, MTimeNanos: 4, SampleHash: "h"}
	c := PurgeCandidate{Kind: PurgeReleasedOriginal, Visible: visible, VisibleIdentity: copyID}
	for name, tc := range map[string]struct {
		id       fsops.Identity
		err      error
		want     string
		conflict bool
	}{
		"unchanged":         {id: copyID},
		"another link only": {id: func() fsops.Identity { i := copyID; i.Links = 2; return i }()},
		"removed":           {err: os.ErrNotExist, want: VisibleNotCopy, conflict: true},
		"replaced":          {id: fsops.Identity{Device: 1, Inode: 9, Size: 3, MTimeNanos: 4, SampleHash: "h"}, want: VisibleNotCopy, conflict: true},
		"rewritten":         {id: func() fsops.Identity { i := copyID; i.Size = 7; return i }(), want: VisibleNotCopy, conflict: true},
		"unreadable":        {err: os.ErrPermission, want: "could not be read"},
		"unsupported":       {err: fsops.ErrUnsupported, want: "cannot remove a name safely"},
	} {
		s := &Swapper{identify: func(p string) (fsops.Identity, error) {
			if p != visible {
				t.Fatalf("%s: read %s, not the visible name", name, p)
			}
			return tc.id, tc.err
		}}
		why, conflict := s.visibleCopyCheck(c)
		switch {
		case tc.want == "" && why != "":
			t.Errorf("%s: kept the original: %s", name, why)
		case tc.want != "" && (!strings.Contains(why, tc.want) || conflict != tc.conflict):
			t.Errorf("%s: got %q conflict=%v", name, why, conflict)
		}
	}
}

// A refused shape journals nothing and touches nothing, on every platform.
func TestPurgeListOnlyKindsJournalNothing(t *testing.T) {
	withoutHeldUnlink(t)
	dir := t.TempDir()
	held := filepath.Join(dir, ".Film (2020).mkv.dpd-undone-j1")
	if err := os.WriteFile(held, []byte("A' converted"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, k := range []PurgeKind{PurgeUndoneReplace, PurgeHeldOriginal} {
		j := &purgeJournal{}
		_, err := (&Swapper{Journal: j}).Purge("p1", PurgeCandidate{Kind: k, Job: "j1", Path: held})
		if !errors.Is(err, ErrNotPurgeable) || len(j.recs) != 0 {
			t.Fatalf("%s: err %v, journal %d records", k, err, len(j.recs))
		}
		if _, err := os.Stat(held); err != nil {
			t.Fatalf("%s: the name was touched: %v", k, err)
		}
	}
}

func TestPurgeRefusesOnAPlatformWithoutSafeRemoval(t *testing.T) {
	dir := t.TempDir()
	hidden := filepath.Join(dir, ".Film (2020).mkv.dpd-undone-j1")
	if err := os.WriteFile(hidden, []byte("A' converted"), 0o644); err != nil {
		t.Fatal(err)
	}
	j := &purgeJournal{}
	s := &Swapper{Journal: j, identify: func(string) (fsops.Identity, error) { return fsops.Identity{}, fsops.ErrUnsupported }}
	r, err := s.Purge("p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden})
	if !errors.Is(err, ErrPurgeRefused) || errors.Is(err, ErrConflict) {
		t.Fatalf("want a refusal, got %v", err)
	}
	if len(j.recs) != 1 || r.State != StateRefused || r.Op != OpPurge || r.Purges != "j1" || !strings.Contains(r.Note, "nothing removed") {
		t.Fatalf("journal %+v", j.recs)
	}
	if _, err := os.Stat(hidden); err != nil {
		t.Fatalf("the name was touched: %v", err)
	}
}

// A replay never performs the unlink: a name still present ends refused, a
// name already gone ends done.
func TestResumePurgeNeverUnlinks(t *testing.T) {
	dir := t.TempDir()
	hidden := filepath.Join(dir, ".Film (2020).mkv.dpd-undone-j1")
	if err := os.WriteFile(hidden, []byte("A' converted"), 0o644); err != nil {
		t.Fatal(err)
	}
	planned := Record{JobID: "p1", Op: OpPurge, Purges: "j1", Kind: PurgeUndoneCopy, Path: hidden, State: StatePlanned}
	called := false
	s := &Swapper{Journal: &purgeJournal{}, unlinkOwned: func(string, string, fsops.Identity, fsops.DirIdentity, string, string, fsops.Identity) (fsops.Identity, error) {
		called = true
		return fsops.Identity{}, nil
	}}
	out, err := s.Resume(planned)
	if !errors.Is(err, ErrPurgeRefused) || out.State != StateRefused ||
		!strings.Contains(out.Note, "interrupted before the unlink; nothing removed; the next run decides again") {
		t.Fatalf("present: %s %v %q", out.State, err, out.Note)
	}
	if _, err := os.Stat(hidden); err != nil || called {
		t.Fatalf("the replay touched the name (unlink called %v): %v", called, err)
	}
	if err := os.Remove(hidden); err != nil {
		t.Fatal(err)
	}
	out, err = s.Resume(planned)
	if err != nil || out.State != StateDone || !strings.Contains(out.Note, "recovered") {
		t.Fatalf("gone: %s %v %q", out.State, err, out.Note)
	}
}
