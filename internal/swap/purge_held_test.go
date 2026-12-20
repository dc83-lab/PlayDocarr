package swap

// The re-proof of the copy before a held original goes (decision 2026-12-18):
// the platform-independent parts. purge_held_linux_test.go reads real files.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// withHeldUnlink turns the swap's held-original switch on for one test.
func withHeldUnlink(t *testing.T) {
	t.Helper()
	was := heldOriginalUnlinkOn
	heldOriginalUnlinkOn = true
	t.Cleanup(func() { heldOriginalUnlinkOn = was })
}

// The unlink of a held original is off in this build. Turning it on is a
// decision of its own, together with the planner's switch in internal/purge
// (docs/decisions/2026-12-18-held-original-purge-evidence.md, item 6): this
// test changes only with it.
func TestTheHeldOriginalUnlinkSwitchIsOff(t *testing.T) {
	if heldOriginalUnlinkOn {
		t.Fatal("heldOriginalUnlinkOn is on")
	}
}

func heldCandidate(dir string) PurgeCandidate {
	return PurgeCandidate{Kind: PurgeHeldOriginal, Job: "j1-replace",
		Path:    filepath.Join(dir, ".Film (2020).mkv.dpd-original-j1-replace"),
		Visible: filepath.Join(dir, "Film (2020).mkv"),
		VisibleIdentity: fsops.Identity{Device: 1, Inode: 2, Size: 3, MTimeNanos: 4, SampleHash: "s",
			FullHash: "full"}}
}

// Off (every release of part 1), a held original is never handed to the
// unlink, whatever its shape; on, only under a held original's name.
func TestPurgeCheckHeldOriginalFollowsTheSwitch(t *testing.T) {
	dir := t.TempDir()
	c := heldCandidate(dir)
	if why := purgeCheck("p1", c); !strings.Contains(why, "listed only") {
		t.Fatalf("switch off: %q", why)
	}
	withHeldUnlink(t)
	if why := purgeCheck("p1", c); why != "" {
		t.Fatalf("switch on, a well-formed held original was refused: %s", why)
	}
	notHeld := c
	notHeld.Path = filepath.Join(dir, ".Film (2020).mkv.dpd-undone-j1")
	if why := purgeCheck("p1", notHeld); why == "" {
		t.Fatal("a held original under another hidden name was accepted")
	}
	noVisible := c
	noVisible.Visible, noVisible.VisibleIdentity = "", fsops.Identity{}
	if why := purgeCheck("p1", noVisible); why == "" {
		t.Fatal("a held original without the copy's name was accepted")
	}
	if why := purgeCheck("p1", PurgeCandidate{Kind: PurgeUndoneReplace, Job: "j1", Path: notHeld.Path}); why == "" {
		t.Fatal("the switch must not open an undone replace")
	}
}

// What the full read of the copy decides: equal hash passes; no journaled
// hash, a mismatch, a read error, another file or a gone name is a conflict;
// a stop or an unsupported platform only refuses.
func TestVisibleHashCheck(t *testing.T) {
	c := heldCandidate("/lib/Film (2020)")
	for name, tc := range map[string]struct {
		noHash   bool
		sum      string
		err      error
		want     string
		conflict bool
	}{
		"equal":          {sum: "full"},
		"no hash":        {noHash: true, want: CopyHashNotJournaled, conflict: true},
		"one byte off":   {sum: "other", want: CopyHashMismatch, conflict: true},
		"read error":     {err: errors.New("input/output error"), want: "could not be read whole", conflict: true},
		"gone":           {err: os.ErrNotExist, want: VisibleNotCopy, conflict: true},
		"another file":   {err: &fsops.MismatchError{Name: "x", Reason: "is not the file"}, want: VisibleNotCopy, conflict: true},
		"stopped":        {err: context.Canceled, want: "stopped while the copy"},
		"unsupported os": {err: fsops.ErrUnsupported, want: "cannot remove a name safely"},
	} {
		cc := c
		if tc.noHash {
			cc.VisibleIdentity.FullHash = ""
		}
		read := false
		s := &Swapper{hashVisible: func(_ context.Context, p string, want fsops.Identity) (string, error) {
			read = true
			if p != c.Visible || !want.Same(c.VisibleIdentity) {
				t.Fatalf("%s: read %s %+v, not the copy at the film's name", name, p, want)
			}
			return tc.sum, tc.err
		}}
		why, conflict := s.visibleHashCheck(cc)
		switch {
		case tc.want == "" && why != "":
			t.Errorf("%s: kept the original: %s", name, why)
		case tc.want != "" && (!strings.Contains(why, tc.want) || conflict != tc.conflict):
			t.Errorf("%s: got %q conflict=%v", name, why, conflict)
		case tc.noHash && read:
			t.Errorf("%s: read the copy although nothing could be compared", name)
		}
	}
}

// The read is given the purge's own context, so a stop reaches it.
func TestVisibleHashCheckUsesTheCandidateContext(t *testing.T) {
	c := heldCandidate("/lib/Film (2020)")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Ctx = ctx
	s := &Swapper{hashVisible: func(got context.Context, _ string, _ fsops.Identity) (string, error) {
		return "", got.Err()
	}}
	if why, conflict := s.visibleHashCheck(c); conflict || !strings.Contains(why, "stopped") {
		t.Fatalf("got %q conflict=%v", why, conflict)
	}
}

// Every conflict the re-proof of the copy reports is recognised as one about
// the copy (CopyConflict), so no caller words it as the hidden name holding
// the wrong file; a conflict on the hidden name is not.
func TestCopyConflictCoversEveryReproofConflict(t *testing.T) {
	c := heldCandidate("/lib/Film (2020)")
	for name, ret := range map[string]struct {
		sum string
		err error
	}{
		"mismatch":   {sum: "other"},
		"read error": {err: errors.New("input/output error")},
		"gone":       {err: os.ErrNotExist},
		"another":    {err: &fsops.MismatchError{Name: "x", Reason: "is not the file"}},
	} {
		s := &Swapper{hashVisible: func(context.Context, string, fsops.Identity) (string, error) { return ret.sum, ret.err }}
		why, conflict := s.visibleHashCheck(c)
		if !conflict || !CopyConflict(why) {
			t.Errorf("%s: %q not recognised as the copy's conflict", name, why)
		}
	}
	noHash := c
	noHash.VisibleIdentity.FullHash = ""
	if why, _ := (&Swapper{}).visibleHashCheck(noHash); !CopyConflict(why) {
		t.Errorf("no hash: %q", why)
	}
	if CopyConflict("the name /lib/x no longer holds the file the journal recorded") {
		t.Error("a conflict on the hidden name was taken for the copy's")
	}
}
