package notify

import (
	"strings"
	"testing"
)

func TestPurgeSummary(t *testing.T) {
	cases := []struct {
		removed  int
		freed    int64
		conflict bool
		title    string
		text     []string
	}{
		{0, 0, false, "Retention purge: 0 hidden names deleted", []string{"0 bytes freed.", "No conflict."}},
		{1, 4_200_000_000, false, "Retention purge: 1 hidden name deleted", []string{"4.2 GB freed.", "No conflict."}},
		{3, 12_500_000, true, "Retention purge: 3 hidden names deleted, stopped at a conflict",
			[]string{"12.5 MB freed.", "stopped at a name", "was not removed"}},
		{2, 999, false, "Retention purge: 2 hidden names deleted", []string{"999 bytes freed."}},
		{2, 1500, false, "Retention purge: 2 hidden names deleted", []string{"1.5 kB freed."}},
		{2, -5, false, "Retention purge: 2 hidden names deleted", []string{"0 bytes freed."}},
	}
	for _, c := range cases {
		e := PurgeSummary(c.removed, c.freed, c.conflict, "https://dpd.example/#/work")
		e.ID = "e1"
		if err := e.Validate(); err != nil {
			t.Fatalf("%+v: %v", c, err)
		}
		if e.Kind != KindPurge || e.Title != c.title || e.Link != "https://dpd.example/#/work" || len(e.Keyboard) != 0 {
			t.Fatalf("%+v: %+v", c, e)
		}
		for _, want := range c.text {
			if !strings.Contains(e.Text, want) {
				t.Fatalf("%+v: text %q lacks %q", c, e.Text, want)
			}
		}
		if strings.Contains(e.Text, "/") || strings.Contains(e.Title, "/") {
			t.Fatalf("%+v: a path-like character in %+v", c, e)
		}
		if !c.conflict && strings.Contains(e.Title, "conflict") {
			t.Fatalf("%+v: %q", c, e.Title)
		}
	}
}
