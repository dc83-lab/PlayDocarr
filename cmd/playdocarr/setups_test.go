package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

const (
	setupsBegin  = "<!-- setups:begin -->"
	setupsEnd    = "<!-- setups:end -->"
	setupsUpdate = "PLAYDOCARR_UPDATE_SETUPS=1 go test ./cmd/playdocarr -run TestSetupsTablesMatchProfiles"
)

// The tested-setups tables in README.md and profiles/README.md are generated
// from profiles/*.json through the loader the server uses, so they cannot say
// more than the profiles do. A difference fails with the command that
// rewrites them; with PLAYDOCARR_UPDATE_SETUPS=1 the test rewrites only the text
// between the markers.
func TestSetupsTablesMatchProfiles(t *testing.T) {
	ps, err := loadProfiles(filepath.Join("..", "..", "profiles"))
	if err != nil {
		t.Fatal(err)
	}
	rows := diagnose.Setups(ps)
	if len(rows) != len(ps) || len(rows) == 0 {
		t.Fatalf("%d rows for %d profiles", len(rows), len(ps))
	}
	update := os.Getenv("PLAYDOCARR_UPDATE_SETUPS") == "1"
	for _, c := range []struct {
		path       string
		withSource bool
	}{
		{filepath.Join("..", "..", "README.md"), false},
		{filepath.Join("..", "..", "profiles", "README.md"), true},
	} {
		raw, err := os.ReadFile(c.path)
		if err != nil {
			t.Fatal(err)
		}
		want := diagnose.SetupsMarkdown(rows, c.withSource)
		got, rewritten, err := replaceSetups(string(raw), want)
		if err != nil {
			t.Fatalf("%s: %v", c.path, err)
		}
		if got == want {
			continue
		}
		if !update {
			t.Errorf("%s: the tested-setups table differs from profiles/*.json; rewrite it with\n  %s\ngot:\n%s\nwant:\n%s",
				c.path, setupsUpdate, got, want)
			continue
		}
		if err := os.WriteFile(c.path, []byte(rewritten), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: rewrote the tested-setups table", c.path)
	}
}

// replaceSetups returns the table now between the markers and the document
// with table in its place; the text outside the markers is kept as it is.
func replaceSetups(doc, table string) (current, rewritten string, err error) {
	i := strings.Index(doc, setupsBegin)
	j := strings.Index(doc, setupsEnd)
	if i < 0 || j < i || strings.Count(doc, setupsBegin) != 1 || strings.Count(doc, setupsEnd) != 1 {
		return "", "", fmt.Errorf("needs exactly one %s … %s pair", setupsBegin, setupsEnd)
	}
	start := i + len(setupsBegin)
	current = strings.TrimPrefix(doc[start:j], "\n")
	return current, doc[:start] + "\n" + table + doc[j:], nil
}

// A hand edit between the markers is caught, and the rewrite puts the
// generated table back without touching the text around it.
func TestReplaceSetupsCatchesAHandEdit(t *testing.T) {
	table := diagnose.SetupsMarkdown([]diagnose.Setup{{Server: "jellyfin", Device: "Box", App: "App", Source: "s"}}, false)
	doc := "intro\n" + setupsBegin + "\n" + table + setupsEnd + "\noutro\n"
	cur, re, err := replaceSetups(doc, table)
	if err != nil || cur != table || re != doc {
		t.Fatalf("clean: %v %q", err, cur)
	}
	edited := strings.Replace(doc, "Tested on one device", "Verified", 1)
	cur, re, err = replaceSetups(edited, table)
	if err != nil || cur == table || re != doc {
		t.Errorf("hand edit not caught or not rewritten: %v\n%s", err, re)
	}
	for _, bad := range []string{"no markers", setupsEnd + setupsBegin, doc + setupsBegin} {
		if _, _, err := replaceSetups(bad, table); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
