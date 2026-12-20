package swap

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// The held and quarantine names keep their dot and their whole tail, and fit
// the name limit whatever the film's name is.
func TestNamesFitTheNameLimit(t *testing.T) {
	const job = "fix-0123456789abcdef-12-replace"
	dir := "/lib/Film"
	for name, base := range map[string]string{
		"short":              "Film (2020).mkv",
		"240 bytes":          strings.Repeat("a", 236) + ".mkv",
		"two-byte letters":   strings.Repeat("é", 125) + ".mkv",
		"shifted by one":     "a" + strings.Repeat("é", 125) + ".mkv",
		"three-byte letters": strings.Repeat("語", 83) + ".mkv",
		"four-byte letters":  "ab" + strings.Repeat("🎬", 62) + ".mkv",
	} {
		t.Run(name, func(t *testing.T) {
			held, quar := Names(filepath.Join(dir, base), job)
			for tail, got := range map[string]string{".dpd-original-" + job: held, ".dpd-quarantine-" + job: quar} {
				b := filepath.Base(got)
				stem, ok := strings.CutSuffix(b, tail)
				if filepath.Dir(got) != dir || len(b) > 255 || !utf8.ValidString(b) || !ok || !strings.HasPrefix(b, ".") ||
					!strings.HasPrefix(base, stem[1:]) {
					t.Fatalf("%d bytes: %q", len(b), got)
				}
				// Cut only when it must be, and by no more than one character too many.
				if whole := 1 + len(base) + len(tail); whole <= 255 && stem[1:] != base || whole > 255 && len(b) <= 255-utf8.UTFMax {
					t.Fatalf("cut to %d bytes: %q", len(b), got)
				}
			}
			if h, q := Names(filepath.Join(dir, base), job); h != held || q != quar {
				t.Fatal("not the same names when derived again")
			}
		})
	}
	if held, _ := Names("/lib/Film/Film (2020).mkv", "j1"); held != "/lib/Film/.Film (2020).mkv.dpd-original-j1" {
		t.Fatalf("short name changed: %q", held)
	}
	if held, quar := Names("/lib/Film/Film.mkv", strings.Repeat("j", 250)); held != "" || quar != "" {
		t.Fatalf("a job id with no room left: %q %q", held, quar)
	}
}

// longLib is a fakeLib whose film has a 240-byte name.
func longLib(t *testing.T) *fakeLib {
	t.Helper()
	l := newFakeLib(t)
	long := filepath.Join(l.dir, strings.Repeat("a", 236)+".mkv")
	if err := os.Rename(l.path, long); err != nil {
		t.Fatal(err)
	}
	l.path = long
	l.held, l.quar = Names(long, "a1")
	return l
}

// A 240-byte film name: the original is parked, the job ends done, and the
// journaled name is the one Names derives.
func TestReplaceParksAnOriginalWithALongName(t *testing.T) {
	l := longLib(t)
	r, err := l.replace()
	if err != nil || r.State != StateDone || r.Retention != l.held {
		t.Fatalf("%v %s %q", err, r.State, r.Note)
	}
	l.holds(map[string]string{l.path: bytesC, l.held: bytesA})
}

// No hidden name fits: refused and journaled as such before the exchange, with
// every file where it was.
func TestReplaceIsRefusedWhenNoHiddenNameFits(t *testing.T) {
	l := longLib(t)
	before := dirNames(t, l.dir)
	l.s.exchangeNames = func(a, b string) error {
		t.Error("exchanged")
		return errors.New("not expected")
	}
	r, err := l.s.Replace(strings.Repeat("j", 250), l.path, l.conv, l.orig, l.copyID)
	if err == nil || errors.Is(err, ErrConflict) || r.State != StateRefused || r.Note != NoHiddenName || !r.ExchangedAt.IsZero() {
		t.Fatalf("%v %s %q", err, r.State, r.Note)
	}
	if len(l.j.recs) != 1 || l.j.recs[0].State != StateRefused {
		t.Fatalf("journal %+v", l.j.recs)
	}
	if after := dirNames(t, l.dir); !slices.Equal(before, after) {
		t.Fatalf("names changed: %v → %v", before, after)
	}
	l.holds(map[string]string{l.path: bytesA, l.conv: bytesC})
}

// The folder's own filesystem has the last word on what is too long.
func TestNamesFitAsksTheFilesystem(t *testing.T) {
	dir := t.TempDir()
	ok, long := filepath.Join(dir, ".ok"), filepath.Join(dir, "."+strings.Repeat("a", 1000))
	for _, c := range []struct {
		held, quar string
		want       bool
	}{{ok, ok, true}, {long, ok, false}, {ok, long, false}, {"", ok, false}, {ok, "", false}} {
		if got := namesFit(Record{Retention: c.held, Quarantine: c.quar}); got != c.want {
			t.Errorf("held %d bytes, quarantine %d bytes: %v", len(c.held), len(c.quar), got)
		}
	}
}
