package swap

// Platform-independent parts of the purge of a renumbered copy
// (purge_drift.go): which names may take that route at all, and that every
// other one ends in a conflict with nothing unlinked. The removal itself runs
// on a real Linux filesystem (purge_drift_linux_test.go).

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// evidencedCopy is renumberedCopy as a new copy journals it: with its
// provenance token and full hash.
func evidencedCopy() fsops.Identity {
	c := renumberedCopy
	c.Links = 1
	c.Token, c.FullHash = "aa11", "ff00"
	return c
}

// driftedLive is evidencedCopy read after a reboot renumbered its device and
// inode.
func driftedLive() fsops.Identity {
	l := evidencedCopy()
	l.Device, l.Inode, l.FullHash = 2065, 91, ""
	return l
}

func TestCarriesJob(t *testing.T) {
	for _, tc := range []struct {
		path, job string
		want      bool
	}{
		{"/lib/F/.Film (2020) - compatible.mkv.dpd-undone-fx1-2", "fx1-2", true},
		{"/lib/F/.Film (2020) - compatible.mkv.fx1-2.dpd-partial", "fx1-2", true},
		{UndoneName("/lib/F/"+strings.Repeat("a", 300)+".mkv", "fx1-2"), "fx1-2", true},
		{"/lib/F/.Film (2020) - compatible.mkv.dpd-undone-fx1-3", "fx1-2", false},
		{"/lib/F/.Film (2020) - compatible.mkv.dpd-undone-fx1-2.bak", "fx1-2", false},
		{"/lib/F/Film (2020) - compatible.mkv.dpd-undone-fx1-2", "fx1-2", false},
		{"/lib/F/.Film (2020) - compatible.mkv.dpd-tmp-fx1-2", "fx1-2", false},
		{"/lib/F/.Film (2020).mkv.dpd-original-fx1-2", "fx1-2", false},
		{"/lib/F/.anything", "", false},
	} {
		if got := CarriesJob(tc.path, tc.job); got != tc.want {
			t.Errorf("CarriesJob(%q, %q) = %v, want %v", tc.path, tc.job, got, tc.want)
		}
	}
}

func TestDriftPurgeWhy(t *testing.T) {
	hidden := "/lib/F/.Film (2020) - compatible.mkv.dpd-undone-j1"
	partial := "/lib/F/.Film (2020) - compatible.mkv.j1.dpd-partial"
	ok := PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: evidencedCopy()}
	if why := driftPurgeWhy(ok, driftedLive()); why != "" {
		t.Fatalf("the renumbered undone copy was refused: %q", why)
	}
	linkOnly := ok
	linkOnly.Kind, linkOnly.Path = PurgeUndoneCopyLinkOnly, partial
	if why := driftPurgeWhy(linkOnly, driftedLive()); why != "" {
		t.Fatalf("the renumbered link-only copy was refused: %q", why)
	}
	legacy := ok
	legacy.Identity.Token, legacy.Identity.FullHash = "", ""
	for _, tc := range []struct {
		name string
		c    PurgeCandidate
		want string
	}{
		{"second name", func() PurgeCandidate {
			c := linkOnly
			c.Kind, c.Keep = PurgeSecondName, hidden
			return c
		}(), "not a second_name"},
		{"released original", func() PurgeCandidate { c := ok; c.Kind = PurgeReleasedOriginal; return c }(), "not a released_original"},
		{"a name without the fix's job", func() PurgeCandidate { c := ok; c.Path = "/lib/F/.Film (2020) - compatible.mkv"; return c }(), "does not carry"},
		{"another job's name", func() PurgeCandidate { c := ok; c.Job = "j2"; return c }(), "does not carry"},
		{"legacy record", legacy, "no provenance token and no full hash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if why := driftPurgeWhy(tc.c, driftedLive()); !strings.Contains(why, tc.want) {
				t.Fatalf("got %q, want %q", why, tc.want)
			}
		})
	}
}

// driftSwapper reads every name as live and counts both unlinks.
func driftSwapper(live fsops.Identity, unlinks *int) *Swapper {
	count := func() (fsops.Identity, error) { *unlinks++; return fsops.Identity{}, nil }
	return &Swapper{Journal: &purgeJournal{}, Audit: (&auditLog{}).write,
		identify: func(string) (fsops.Identity, error) { return live, nil },
		unlinkOwned: func(string, string, fsops.Identity, fsops.DirIdentity, string, string, fsops.Identity) (fsops.Identity, error) {
			return count()
		},
		unlinkRebound: func(context.Context, string, string, fsops.Identity, fsops.DirIdentity, func() string) (fsops.Identity, error) {
			return count()
		}}
}

// Every renumbered name the route does not cover is a conflict before
// anything is planned, and neither unlink is called.
func TestPurgeAfterADriftOutsideTheRouteIsAConflict(t *testing.T) {
	dir := t.TempDir()
	hidden := filepath.Join(dir, ".Film (2020) - compatible.mkv.dpd-undone-j1")
	legacy := evidencedCopy()
	legacy.Token, legacy.FullHash = "", ""
	noToken := driftedLive()
	noToken.Token = ""
	otherSize := driftedLive()
	otherSize.Size++
	for _, tc := range []struct {
		name string
		c    PurgeCandidate
		live fsops.Identity
		want string
	}{
		{"legacy record", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: legacy}, driftedLive(), "no provenance token"},
		{"non-fix-id name", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: filepath.Join(dir, ".Film (2020) - compatible.mkv.old"), Identity: evidencedCopy()}, driftedLive(), "does not carry"},
		{"no token on the file", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: evidencedCopy()}, noToken, "carries no provenance token"},
		{"another size", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: evidencedCopy()}, otherSize, "size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unlinks := 0
			s := driftSwapper(tc.live, &unlinks)
			r, err := s.Purge("p1", tc.c)
			if !errors.Is(err, ErrConflict) || r.State != StateConflict ||
				!strings.Contains(r.Note, "not recognised as renumbered") || !strings.Contains(r.Note, tc.want) {
				t.Fatalf("got %v / %s %q", err, r.State, r.Note)
			}
			if unlinks != 0 || len(r.Rebinds) != 0 {
				t.Fatalf("unlinks %d, rebind notes %d; want none", unlinks, len(r.Rebinds))
			}
		})
	}
}

// When the strict check holds, a journaled token must still be on the file.
func TestPurgeStrictNeedsTheJournaledToken(t *testing.T) {
	dir := t.TempDir()
	hidden := filepath.Join(dir, ".Film (2020) - compatible.mkv.dpd-undone-j1")
	live := evidencedCopy()
	live.Token = "bb22"
	unlinks := 0
	r, err := driftSwapper(live, &unlinks).Purge("p1", PurgeCandidate{Kind: PurgeUndoneCopy, Job: "j1", Path: hidden, Identity: evidencedCopy()})
	if !errors.Is(err, ErrConflict) || !strings.Contains(r.Note, "provenance token") || unlinks != 0 {
		t.Fatalf("got %v / %q, unlinks %d", err, r.Note, unlinks)
	}
}
