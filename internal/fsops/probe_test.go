package fsops

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProbeLeavesNothingBehindOnAnyPlatform(t *testing.T) {
	d := t.TempDir()
	c, err := Probe(d)
	if err != nil {
		t.Fatal(err)
	}
	if c.LeftoverWarning != "" {
		t.Fatal(c.LeftoverWarning)
	}
	if left, _ := os.ReadDir(d); len(left) != 0 {
		t.Fatalf("probe left %d entries behind", len(left))
	}
}

func TestProbeOfAMissingDirectoryFails(t *testing.T) {
	c, err := Probe(filepath.Join(t.TempDir(), "missing"))
	if err == nil || c.KeepBothAllowed() || c.ReplaceAllowed() {
		t.Fatalf("want an error and nothing allowed: %+v %v", c, err)
	}
}

func TestCapabilityRulesAgreeWithSwap(t *testing.T) {
	for _, c := range []struct {
		caps                    Capabilities
		keepBoth, replace, seed bool
	}{
		{Capabilities{}, false, false, false},
		{Capabilities{Exchange: true, ExchangeDpd: true}, false, false, false}, // nowhere to park the original
		{Capabilities{LinkNoReplace: true}, true, false, false},
		{Capabilities{MoveNoReplace: true}, true, false, false},
		{Capabilities{Exchange: true, LinkNoReplace: true}, true, true, true}, // swap.park falls back to link(2)
		{Capabilities{Exchange: true, MoveNoReplace: true, ExchangeDpd: true}, true, true, true},
		{Capabilities{LinkNoReplace: true, ExchangeDpd: true}, true, false, false}, // .dpd/ decides nothing (O8)
	} {
		if c.caps.KeepBothAllowed() != c.keepBoth || c.caps.ReplaceAllowed() != c.replace || c.caps.ReplaceKeepSeedingAllowed() != c.seed {
			t.Errorf("%+v: keep-both %v replace %v seed %v", c.caps, c.caps.KeepBothAllowed(), c.caps.ReplaceAllowed(), c.caps.ReplaceKeepSeedingAllowed())
		}
	}
}

// leftover builds a probe scratch directory as an interrupted probe leaves it.
func leftover(t *testing.T, root, name string, files ...string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Join(dir, ".dpd"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	os.Chtimes(dir, old, old)
	return dir
}

func TestLeftoversAreRemovedOnlyWhenTheyHoldProbeFiles(t *testing.T) {
	root := t.TempDir()
	clean := leftover(t, root, ProbePrefix+"1", "a", "b", "c", ".dpd/f")
	foreign := leftover(t, root, ProbePrefix+"2", "a", "film.mkv")
	foreignSub := leftover(t, root, ProbePrefix+"3", "e", ".dpd/film.mkv")
	recent := leftover(t, root, ProbePrefix+"4", "a")
	now := time.Now()
	os.Chtimes(recent, now, now)
	lookalike := filepath.Join(root, ".dpd-probe") // no suffix: not a probe directory
	os.Mkdir(lookalike, 0o700)
	notDir := filepath.Join(root, ProbePrefix+"5")
	os.WriteFile(notDir, []byte("x"), 0o600)

	got, err := CleanProbeLeftovers(root, time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	removed := map[string]bool{}
	for _, l := range got {
		removed[l.Path] = l.Removed
		if !l.Removed && l.Reason == "" {
			t.Errorf("%s kept without a reason", l.Path)
		}
	}
	if len(got) != 4 || !removed[clean] || removed[foreign] || removed[foreignSub] || removed[recent] {
		t.Fatalf("%+v", got)
	}
	for _, p := range []string{foreign, filepath.Join(foreign, "film.mkv"), filepath.Join(foreignSub, ".dpd", "film.mkv"),
		filepath.Join(foreignSub, "e"), recent, lookalike, notDir} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s must stay: %v", p, err)
		}
	}
	if _, err := os.Lstat(clean); !os.IsNotExist(err) {
		t.Fatalf("clean leftover still there: %v", err)
	}
}

func TestLeftoverWithASymlinkIsLeftAlone(t *testing.T) {
	root := t.TempDir()
	dir := leftover(t, root, ProbePrefix+"1", "a")
	target := filepath.Join(t.TempDir(), "elsewhere")
	os.WriteFile(target, []byte("keep"), 0o600)
	if err := os.Symlink(target, filepath.Join(dir, "b")); err != nil {
		t.Skip("no symlinks here")
	}
	got, _ := CleanProbeLeftovers(root, 0, time.Now())
	if len(got) != 1 || got[0].Removed {
		t.Fatalf("%+v", got)
	}
	if readString(target) != "keep" || readString(filepath.Join(dir, "a")) != "x" {
		t.Fatal("touched")
	}
}
