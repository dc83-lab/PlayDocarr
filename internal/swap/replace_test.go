package swap

// Platform-independent part of Replace: the check of both names right before
// a replace is journaled, and the checks of both names after the exchange.
// Identities and the exchange are stood in for (Swapper.identify,
// Swapper.exchangeNames), so it runs where fsops has neither; the real
// exchange is tested on a real Linux filesystem (swap_linux_test.go).

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// replaceDir is a library folder with the original and the verified copy on
// disk, and the identities the caller recorded for both.
func replaceDir(t *testing.T) (dir, path, conv string, orig, copyID fsops.Identity) {
	t.Helper()
	dir = t.TempDir()
	path, conv = filepath.Join(dir, "Film (2020).mkv"), filepath.Join(dir, ".Film (2020).mkv.a1.dpd-partial")
	for p, s := range map[string]string{path: "A original", conv: "A' converted"} {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig = fsops.Identity{Device: 1, Inode: 10, Size: 10, MTimeNanos: 100, SampleHash: "a"}
	copyID = fsops.Identity{Device: 1, Inode: 11, Size: 12, MTimeNanos: 200, SampleHash: "a'"}
	return
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// Between the copy's verification and the exchange, the library name or the
// copy changed: the replace is journaled as a conflict and nothing is renamed
// (the copy is not even moved to quarantine). A name that cannot be read is
// refused without a journal entry; an unchanged pair goes on to the exchange.
func TestReplaceChecksBothNamesBeforeAnythingMoves(t *testing.T) {
	_, _, _, orig, copyID := replaceDir(t)
	other := fsops.Identity{Device: 1, Inode: 99, Size: 10, MTimeNanos: 100, SampleHash: "b"}
	rewritten := copyID
	rewritten.Size, rewritten.SampleHash = 13, "tampered"
	secondLink := orig
	secondLink.Links = 2
	type read struct {
		id  fsops.Identity
		err error
	}
	for name, tc := range map[string]struct {
		atPath, atCopy read
		noOrig, noCopy bool
		want           string // "" = goes on to the exchange
		conflict       bool
	}{
		"foreign file at the library name": {atPath: read{id: other}, atCopy: read{id: copyID}, want: OriginalNotVerified, conflict: true},
		"library name gone":                {atPath: read{err: os.ErrNotExist}, atCopy: read{id: copyID}, want: OriginalNotVerified, conflict: true},
		"copy rewritten":                   {atPath: read{id: orig}, atCopy: read{id: rewritten}, want: CopyNotVerified, conflict: true},
		"copy replaced":                    {atPath: read{id: orig}, atCopy: read{id: other}, want: CopyNotVerified, conflict: true},
		"copy gone":                        {atPath: read{id: orig}, atCopy: read{err: os.ErrNotExist}, want: CopyNotVerified, conflict: true},
		"original unrecorded":              {atPath: read{id: orig}, atCopy: read{id: copyID}, noOrig: true, want: "not recorded", conflict: true},
		"copy unrecorded":                  {atPath: read{id: orig}, atCopy: read{id: copyID}, noCopy: true, want: "not recorded", conflict: true},
		"library name unreadable":          {atPath: read{err: os.ErrPermission}, atCopy: read{id: copyID}, want: "could not be read"},
		"copy unreadable":                  {atPath: read{id: orig}, atCopy: read{err: os.ErrPermission}, want: "converted file"},
		"no identities here":               {atPath: read{err: fsops.ErrUnsupported}, atCopy: read{id: copyID}, want: "cannot read"},
		"unchanged":                        {atPath: read{id: orig}, atCopy: read{id: copyID}},
		"original gained a link":           {atPath: read{id: secondLink}, atCopy: read{id: copyID}},
	} {
		t.Run(name, func(t *testing.T) {
			dir, path, conv, o, c := replaceDir(t)
			if tc.noOrig {
				o = fsops.Identity{}
			}
			if tc.noCopy {
				c = fsops.Identity{}
			}
			s := &Swapper{Journal: &purgeJournal{}, identify: func(p string) (fsops.Identity, error) {
				switch p {
				case path:
					return tc.atPath.id, tc.atPath.err
				case conv:
					return tc.atCopy.id, tc.atCopy.err
				}
				t.Fatalf("read %s", p)
				return fsops.Identity{}, nil
			}}
			why, conflict := s.replaceCheck(path, conv, o, c)
			if tc.want == "" {
				if why != "" {
					t.Fatalf("refused an unchanged pair: %s", why)
				}
				return
			}
			if !strings.Contains(why, tc.want) || conflict != tc.conflict {
				t.Fatalf("got %q conflict=%v, want %q conflict=%v", why, conflict, tc.want, tc.conflict)
			}

			// Through Replace: the same answer, and nothing renamed.
			before := dirNames(t, dir)
			j := s.Journal.(*purgeJournal)
			r, err := s.Replace("a1", path, conv, o, c)
			if err == nil {
				t.Fatal("replaced")
			}
			if after := dirNames(t, dir); !slices.Equal(before, after) {
				t.Fatalf("names changed: %v → %v", before, after)
			}
			switch {
			case tc.conflict && (!errors.Is(err, ErrConflict) || len(j.recs) != 1 || j.recs[0].State != StateConflict ||
				j.recs[0].Note != why || r.Original != o || r.NewFile != c):
				t.Fatalf("want one journaled conflict, got %v %+v", err, j.recs)
			case !tc.conflict && (errors.Is(err, ErrConflict) || len(j.recs) != 0 || r.JobID != ""):
				t.Fatalf("want a refusal with nothing journaled, got %v %+v", err, j.recs)
			}
			for p, s := range map[string]string{path: "A original", conv: "A' converted"} {
				if b, _ := os.ReadFile(p); string(b) != s {
					t.Fatalf("%s holds %q", p, b)
				}
			}
		})
	}
}
