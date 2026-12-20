//go:build linux

package swap

// The provenance token (docs/decisions/2026-12-16-file-identity-across-reboots.md):
// a copy published with a token journals it with its identity, and an undo
// after a reboot renumbered the copy recognises it only while the very token
// is still on it.

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fsops"
)

// withToken gives the file at p a provenance token, as fix.ClaimPartial does;
// the test is skipped where the filesystem keeps no user attributes.
func withToken(t *testing.T, p string) string {
	t.Helper()
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tok, err := fsops.WriteToken(f)
	if err != nil {
		t.Skipf("this filesystem keeps no user attributes: %v", err)
	}
	return tok
}

func TestPublishSiblingJournalsTheToken(t *testing.T) {
	for _, route := range []string{"move", "link"} {
		t.Run(route, func(t *testing.T) {
			dir, _, conv, _ := lib(t)
			tok := withToken(t, conv)
			s := &Swapper{Journal: &memJournal{}}
			if route == "link" {
				s = linkOnly(&memJournal{})
			}
			const hash = "5d41402abc4b2a76b9719d911017c592ae7f9e7bc8a1f7a4a4e9d76b0c5e8f21"
			r, err := s.PublishSibling("j1", conv, dir+"/"+sibName, hash)
			if err != nil {
				t.Fatal(err)
			}
			if r.NewFile.Token != tok || tok == "" {
				t.Fatalf("journaled token %q, want %q", r.NewFile.Token, tok)
			}
			if r.NewFile.FullHash != hash {
				t.Fatalf("journaled full hash %q, want the caller's", r.NewFile.FullHash)
			}
		})
	}
}

// After a renumbering the undo needs the journaled token on the copy: the same
// token passes, another or none is a conflict that moves and unlinks nothing.
func TestUndoKeepBothAfterARenumberingChecksTheToken(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(t *testing.T, p string)
		why   string
	}{
		{"same token", func(*testing.T, string) {}, ""},
		{"another token", func(t *testing.T, p string) {
			if err := syscall.Setxattr(p, fsops.TokenAttr, []byte(strings.Repeat("x", 32)), 0); err != nil {
				t.Fatal(err)
			}
		}, "is not the journaled one"},
		{"no token", func(t *testing.T, p string) {
			if err := syscall.Removexattr(p, fsops.TokenAttr); err != nil {
				t.Fatal(err)
			}
		}, "carries no provenance token"},
	} {
		for _, route := range []string{"move", "link"} {
			t.Run(tc.name+"/"+route, func(t *testing.T) {
				dir, path, conv, _ := lib(t)
				withToken(t, conv)
				sib := dir + "/" + sibName
				pub := &Swapper{Journal: &memJournal{}}
				if route == "link" {
					pub = linkOnly(&memJournal{})
				}
				done, err := pub.PublishSibling("j1", conv, sib, "")
				if err != nil {
					t.Fatal(err)
				}
				done.NewFile = renumber(done.NewFile, true)
				tc.alter(t, sib)
				j := &memJournal{}
				s := &Swapper{Journal: j}
				if route == "link" {
					s = linkOnly(j)
				}
				audited(s)
				unlinks := 0
				countUnlinks(s, &unlinks)
				r, err := s.UndoKeepBoth("u1", done, path)
				if tc.why == "" {
					if err != nil {
						t.Fatalf("the copy with its token was refused: %v", err)
					}
					gone(t, sib)
					return
				}
				if !errors.Is(err, ErrConflict) || r.State != StateConflict || !strings.Contains(r.Note, tc.why) {
					t.Fatalf("want a conflict naming %q, got %v / %s: %q", tc.why, err, r.State, r.Note)
				}
				if get(t, sib) != "A' converted" || unlinks != 0 {
					t.Fatalf("the sibling changed (unlinks %d)", unlinks)
				}
				gone(t, UndoneName(sib, "j1"))
			})
		}
	}
}
