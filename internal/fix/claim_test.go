package fix

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

func TestClaimPartial(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ".F.mkv.j1.dpd-partial")
	c, err := ClaimPartial(p, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Check(); err != nil {
		t.Fatalf("fresh claim: %v", err)
	}
	// A writer filling the same inode keeps the claim valid.
	if err := os.WriteFile(p, []byte("mux output"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.Check(); err != nil {
		t.Fatalf("after writing: %v", err)
	}
	// The name already exists: a second claim (a retry reusing it) is refused.
	if _, err := ClaimPartial(p, 0o644); !errors.Is(err, os.ErrExist) {
		t.Fatalf("second claim: %v", err)
	}
}

func TestClaimAfterLinkPublishIsNeverWritable(t *testing.T) {
	// The council's scenario: published by link(2), so the partial name is
	// a second name of the published copy; then the job is retried.
	dir := t.TempDir()
	p := filepath.Join(dir, ".F - direct play.mkv.j1.dpd-partial")
	c, err := ClaimPartial(p, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p, []byte("verified copy"), 0o644)
	sibling := filepath.Join(dir, "F - direct play.mkv")
	if err := os.Link(p, sibling); err != nil {
		t.Fatal(err)
	}
	if err := c.Check(); !errors.Is(err, ErrClaimChanged) {
		t.Fatalf("a partial with a second name must fail the check: %v", err)
	}
	if _, err := ClaimPartial(p, 0o644); !errors.Is(err, os.ErrExist) {
		t.Fatalf("the retry must not get the old partial: %v", err)
	}
	if err := c.Discard(); !errors.Is(err, ErrClaimChanged) {
		t.Fatalf("discarding a published copy's second name: %v", err)
	}
	if b, _ := os.ReadFile(sibling); string(b) != "verified copy" {
		t.Fatalf("published copy changed: %q", b)
	}
}

func TestClaimDetectsReplacementAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.dpd-partial")
	c, _ := ClaimPartial(p, 0o644)
	other := filepath.Join(dir, "other")
	os.WriteFile(other, nil, 0o644)
	if err := os.Rename(other, p); err != nil {
		t.Fatal(err)
	}
	if err := c.Check(); !errors.Is(err, ErrClaimChanged) {
		t.Fatalf("a replaced file passed: %v", err)
	}
	link := filepath.Join(dir, "link.dpd-partial")
	os.Symlink(filepath.Join(dir, "target"), link)
	if _, err := ClaimPartial(link, 0o644); err == nil {
		t.Fatal("claimed through a dangling symlink")
	}
	if _, err := os.Stat(filepath.Join(dir, "target")); !os.IsNotExist(err) {
		t.Fatal("the claim followed the symlink")
	}
}

func TestDiscardRemovesOnlyTheClaimedFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.dpd-partial")
	c, err := ClaimPartial(p, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Discard(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatal("still there")
	}
}

// refuseBranches makes the branch guard refuse every name, as on a mergerfs
// pool whose name sits on two member disks, and records what it was asked.
func refuseBranches(t *testing.T) *[]string {
	t.Helper()
	var asked []string
	old := checkUnlinkBranches
	checkUnlinkBranches = func(names ...string) error {
		asked = append(asked, names...)
		return fmt.Errorf("%w: %s is on two member disks", fsops.ErrBranches, names[0])
	}
	t.Cleanup(func() { checkUnlinkBranches = old })
	return &asked
}

func TestDiscardLeftoverRefusedByTheBranchGuard(t *testing.T) {
	asked := refuseBranches(t)
	p := filepath.Join(t.TempDir(), ".F.mkv.j1.dpd-partial")
	if err := os.WriteFile(p, []byte("half a copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err := DiscardLeftover(p)
	if removed || !errors.Is(err, fsops.ErrBranches) {
		t.Fatalf("removed %v, err %v; want a branch refusal", removed, err)
	}
	if b, rerr := os.ReadFile(p); rerr != nil || string(b) != "half a copy" {
		t.Fatalf("the partial was touched: %q %v", b, rerr)
	}
	if len(*asked) != 1 || (*asked)[0] != p {
		t.Fatalf("the guard was asked %v", *asked)
	}
}

func TestClaimDiscardRefusedByTheBranchGuard(t *testing.T) {
	asked := refuseBranches(t)
	p := filepath.Join(t.TempDir(), ".F.mkv.j1.dpd-partial")
	c, err := ClaimPartial(p, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Discard(); !errors.Is(err, fsops.ErrBranches) {
		t.Fatalf("want a branch refusal, got %v", err)
	}
	if err := c.Check(); err != nil {
		t.Fatalf("the claimed partial is gone or changed: %v", err)
	}
	if len(*asked) != 1 || (*asked)[0] != p {
		t.Fatalf("the guard was asked %v", *asked)
	}
}

// A name the guard lets pass is checked again after it: a partial that
// gained a second name while the guard read is not removed.
func TestDiscardLeftoverChecksAgainAfterTheBranchGuard(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".F.mkv.j1.dpd-partial")
	if err := os.WriteFile(p, []byte("copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := checkUnlinkBranches
	checkUnlinkBranches = func(...string) error { return os.Link(p, p+".published") }
	t.Cleanup(func() { checkUnlinkBranches = old })
	if removed, err := DiscardLeftover(p); removed || !errors.Is(err, ErrClaimChanged) {
		t.Fatalf("removed %v, err %v; want ErrClaimChanged", removed, err)
	}
	if _, err := os.Lstat(p); err != nil {
		t.Fatalf("the partial was removed: %v", err)
	}
}

func TestClaimDiscardChecksAgainAfterTheBranchGuard(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".F.mkv.j1.dpd-partial")
	c, err := ClaimPartial(p, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	old := checkUnlinkBranches
	checkUnlinkBranches = func(...string) error { return os.Link(p, p+".published") }
	t.Cleanup(func() { checkUnlinkBranches = old })
	if err := c.Discard(); !errors.Is(err, ErrClaimChanged) {
		t.Fatalf("want ErrClaimChanged, got %v", err)
	}
	if _, err := os.Lstat(p); err != nil {
		t.Fatalf("the partial was removed: %v", err)
	}
}
