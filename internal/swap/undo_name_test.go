package swap

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

func TestUndoneNameFitsTheNameLimit(t *testing.T) {
	long := strings.Repeat("é", 120) + " - direct play.mkv" // 258 bytes
	got := filepath.Base(UndoneName(filepath.Join("/lib", "Film", long), "fix-0123456789abcdef"))
	if len(got) > 255 || !utf8.ValidString(got) || !strings.HasPrefix(got, ".") || !strings.HasSuffix(got, ".dpd-undone-fix-0123456789abcdef") {
		t.Fatalf("%d bytes: %q", len(got), got)
	}
	short := filepath.Base(UndoneName("/lib/Film/Film - direct play.mkv", "j1"))
	if short != ".Film - direct play.mkv.dpd-undone-j1" {
		t.Fatalf("short name changed: %q", short)
	}
}

// The remove-by-hand advice of a refused link-only undo never says to remove
// a name through a pool.
func TestHandAdvice(t *testing.T) {
	p := "/pool/Film/Film - copy.mkv"
	for name, c := range map[string]struct {
		kind       fsops.UnionKind
		kindErr    error
		members    []string
		membersErr error
		want, not  []string
	}{
		"plain": {fsops.UnionNone, nil, nil, nil, []string{"a person may remove " + p + " by hand"}, []string{"through the pool", "member disk"}},
		"mergerfs, one member": {fsops.UnionMergerfs, nil, []string{"/srv/member-b/Film/Film - copy.mkv"}, nil,
			[]string{"do not remove " + p + " through the pool", "every member disk", "on the member disk that holds it, /srv/member-b/Film/Film - copy.mkv"},
			[]string{"a person may remove " + p}},
		"mergerfs, unreadable": {fsops.UnionMergerfs, nil, nil, errors.New("no data available"),
			[]string{"do not remove " + p + " through the pool", "could not be read (no data available)", "only after checking each member disk"},
			[]string{"member disk that holds it"}},
		"mergerfs, two members": {fsops.UnionMergerfs, nil, []string{"/srv/member-a/f", "/srv/member-b/f"}, nil,
			[]string{"do not remove " + p + " through the pool", "2 member disks (/srv/member-a/f, /srv/member-b/f)", "only after checking each member disk"},
			[]string{"member disk that holds it"}},
		"uncountable union": {fsops.UnionUncountable, nil, nil, nil,
			[]string{"do not remove " + p + " through the pool", "cannot be counted", "only after checking the member disks"},
			[]string{"a person may remove"}},
		"unknown type": {fsops.UnionNone, errors.New("no mount table"), nil, nil,
			[]string{"do not remove " + p + " before checking", "unknown (no mount table)", "only after checking the member disks"},
			[]string{"a person may remove"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := handAdvice(p, c.kind, "fuse.shfs", c.kindErr, c.members, c.membersErr)
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Fatalf("%q lacks %q", got, w)
				}
			}
			for _, w := range c.not {
				if strings.Contains(got, w) {
					t.Fatalf("%q has %q", got, w)
				}
			}
		})
	}
}
