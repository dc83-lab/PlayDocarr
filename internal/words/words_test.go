package words

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// No text a person reads — API answers, decisions, notifications, the CLI —
// writes "(s)": it uses Count. Only the service's own log lines (Logf) may.
func TestNoParenPluralInTexts(t *testing.T) {
	re := regexp.MustCompile(`[a-z]\((s|es|ies)\) [a-z]`)
	for _, root := range []string{"..", "../../cmd"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(b), "\n") {
				if re.MatchString(line) && !strings.Contains(line, "Logf(") && !strings.HasPrefix(strings.TrimSpace(line), "//") {
					t.Errorf("%s:%d writes a (s) plural: %s", p, i+1, strings.TrimSpace(line))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestCount(t *testing.T) {
	for _, c := range []struct {
		n         int
		one, many string
		want      string
	}{
		{0, "film", "", "0 films"},
		{1, "film", "", "1 film"},
		{2, "film", "", "2 films"},
		{1, "fix", "fixes", "1 fix"},
		{3, "fix", "fixes", "3 fixes"},
		{1, "copy", "copies", "1 copy"},
		{2, "copy", "copies", "2 copies"},
	} {
		if got := Count(c.n, c.one, c.many); got != c.want {
			t.Errorf("Count(%d, %q, %q) = %q, want %q", c.n, c.one, c.many, got, c.want)
		}
	}
	if got := Count(int64(5), "message", ""); got != "5 messages" {
		t.Errorf("Count(int64) = %q", got)
	}
	if got := Count(-1, "day", ""); got != "-1 days" {
		t.Errorf("Count(-1) = %q", got)
	}
	if got := Noun(1, "day", ""); got != "day" {
		t.Errorf("Noun(1) = %q", got)
	}
	if got := Noun(7, "day", ""); got != "days" {
		t.Errorf("Noun(7) = %q", got)
	}
}
