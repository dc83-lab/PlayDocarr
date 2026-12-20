//go:build linux

package fsops

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestExchangeSwapsAndKeepsBoth(t *testing.T) {
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, "b")
	write(t, a, "one")
	write(t, b, "two")
	ia, _ := Identify(a)
	if err := Exchange(a, b); err != nil {
		t.Fatal(err)
	}
	if readString(a) != "two" || readString(b) != "one" {
		t.Fatal("contents did not swap")
	}
	ib, _ := Identify(b)
	if !ia.Same(ib) {
		t.Fatal("identity must follow the content to its new name")
	}
}

func TestExchangeNeedsBothNames(t *testing.T) {
	d := t.TempDir()
	a := filepath.Join(d, "a")
	write(t, a, "one")
	if err := Exchange(a, filepath.Join(d, "missing")); err == nil {
		t.Fatal("exchange with a missing name must fail")
	}
	if readString(a) != "one" {
		t.Fatal("file changed")
	}
}

func TestMoveNoReplaceRefusesExisting(t *testing.T) {
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, "b")
	write(t, a, "one")
	write(t, b, "two")
	if err := MoveNoReplace(a, b); !errors.Is(err, ErrExists) {
		t.Fatalf("want ErrExists, got %v", err)
	}
	if readString(a) != "one" || readString(b) != "two" {
		t.Fatal("a refused move must change nothing")
	}
	if err := MoveNoReplace(a, filepath.Join(d, "c")); err != nil {
		t.Fatal(err)
	}
}

func TestLinkNoReplaceRefusesExisting(t *testing.T) {
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, "b")
	write(t, a, "one")
	write(t, b, "two")
	if err := LinkNoReplace(a, b); !errors.Is(err, ErrExists) {
		t.Fatalf("want ErrExists, got %v", err)
	}
	if readString(b) != "two" {
		t.Fatal("target changed")
	}
}

func TestIdentityDetectsRewriteAndReplacement(t *testing.T) {
	d := t.TempDir()
	a := filepath.Join(d, "a")
	write(t, a, "one")
	before, _ := Identify(a)
	write(t, a, "ONE") // same size, same inode, different bytes
	after, _ := Identify(a)
	if before.Same(after) {
		t.Fatal("in-place rewrite not detected")
	}
}

func TestProbeOnOrdinaryFilesystem(t *testing.T) {
	d := t.TempDir()
	c, err := Probe(d)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Exchange || !c.MoveNoReplace || !c.LinkNoReplace || !c.ExchangeDpd {
		t.Fatalf("expected full support on the test filesystem: %+v", c)
	}
	if c.FSType == "" {
		t.Fatal("no filesystem type reported")
	}
	left, _ := os.ReadDir(d)
	if len(left) != 0 {
		t.Fatalf("probe left %d entries behind", len(left))
	}
}

// tmpfsDir is a fresh directory on a tmpfs mount (/dev/shm in a container,
// often the user's runtime directory too), or a skip where none is writable.
func tmpfsDir(t *testing.T) string {
	t.Helper()
	for _, base := range []string{"/dev/shm", os.Getenv("XDG_RUNTIME_DIR")} {
		if base == "" || fsType(base) != "tmpfs" {
			continue
		}
		d, err := os.MkdirTemp(base, "dpd-test-")
		if err != nil {
			continue
		}
		t.Cleanup(func() { os.RemoveAll(d) })
		return d
	}
	t.Skip("no writable tmpfs mount")
	return ""
}

func TestProbeOnTmpfsTriesTheDpdExchangeSeparately(t *testing.T) {
	d := tmpfsDir(t)
	c, err := Probe(d)
	if err != nil {
		t.Fatal(err)
	}
	if c.FSType != "tmpfs" {
		t.Fatalf("fs type %q", c.FSType)
	}
	if !c.Exchange || !c.ExchangeDpd || !c.MoveNoReplace || !c.LinkNoReplace || c.ExchangeDpdError != "" {
		t.Fatalf("tmpfs supports every trial: %+v", c)
	}
	if !c.ReplaceAllowed() || !c.ReplaceKeepSeedingAllowed() || c.LeftoverWarning != "" {
		t.Fatalf("%+v", c)
	}
	if left, _ := os.ReadDir(d); len(left) != 0 {
		t.Fatalf("probe left %d entries behind", len(left))
	}
}

func TestDpdExchangeSwapsAcrossTheTwoFolders(t *testing.T) {
	d := tmpfsDir(t)
	ok, why := probeDpdExchange(d)
	if !ok {
		t.Fatal(why)
	}
	if readString(filepath.Join(d, "e")) != "FFFF" || readString(filepath.Join(d, ".dpd", "f")) != "EEEE" {
		t.Fatal("contents did not swap across the folders")
	}
	if err := removeProbeDir(d); err != nil {
		t.Fatal(err)
	}
}

func TestDpdExchangeFailureIsReportedNotFatal(t *testing.T) {
	d := t.TempDir()
	// A file where the .dpd folder must go: the trial cannot run.
	write(t, filepath.Join(d, ".dpd"), "x")
	if ok, why := probeDpdExchange(d); ok || why == "" {
		t.Fatalf("want a reported failure, got %v %q", ok, why)
	}
}
