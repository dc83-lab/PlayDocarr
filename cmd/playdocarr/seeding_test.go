package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCLISeedingLists(t *testing.T) {
	body := `{"replace_enabled":true,
		"waiting":[{"fix_id":"f1","title":"A","source_id":"s1","since":"2026-01-20T01:00:00Z","links":2,
			"seeding":{"state":"seeding","source":"qbittorrent","reason":"qBittorrent says it still seeds"},
			"note":"qBittorrent says it still seeds; the copy stays side by side"}],
		"ended":[{"fix_id":"f2","title":"B","ended_at":"2026-01-21T03:00:00Z","replaced":true,"stopped":false},
			{"fix_id":"f3","title":"","ended_at":"2026-01-21T02:00:00Z","replaced":false,"stopped":false},
			{"fix_id":"f4","title":"D","ended_at":"2026-01-21T01:00:00Z","replaced":false,"stopped":true,"original_away":false,
				"where":"the copy did not take the film's name; the replace left no file moved"},
			{"fix_id":"f5","title":"E","ended_at":"2026-01-21T00:30:00Z","replaced":true,"stopped":true,"original_away":true,
				"where":"the copy has the film's name; its original is at /m/.held"},
			{"fix_id":"f6","title":"F","ended_at":"2026-01-21T00:20:00Z","replaced":true,"stopped":false,"original_away":true,
				"where":"the copy has the film's name; its original may be at /m/.held"}]}`
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v1/seeding" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)

	var out bytes.Buffer
	if err := seedingCmd(nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"1 copy waiting for seeding to end (each film takes twice its space until then)",
		"[waiting] A (fix f1) — since ", "      qBittorrent says it still seeds; the copy stays side by side",
		"5 waits ended in the last 7 days",
		"[ended] B (fix f2) — ", "the copy replaced its original",
		"[ended] f3 (fix f3) — ", "it replaces its original when nothing plays, or once its test is answered",
		"[stopped] D (fix f4) — ", "no longer waiting: the copy did not take the film's name; the replace left no file moved (see playdocarr fixes)",
		"[stopped] E (fix f5) — ", "no longer waiting: the copy has the film's name; its original is at /m/.held (see playdocarr fixes)",
		"[ended] F (fix f6) — ", "the replace did not end cleanly: the copy has the film's name; its original may be at /m/.held (see playdocarr fixes)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}

	out.Reset()
	if err := seedingCmd([]string{"--json"}, &out); err != nil || out.String() != body {
		t.Fatalf("--json: %v %q", err, out.String())
	}
	if err := seedingCmd([]string{"extra"}, &out); err == nil {
		t.Fatal("an argument was taken")
	}

	// The gate shut: one plain line.
	body = `{"replace_enabled":false,"waiting":[],"ended":[]}`
	out.Reset()
	if err := seedingCmd(nil, &out); err != nil || !strings.Contains(out.String(), "copies never replace their originals") {
		t.Fatalf("gate shut: %v %q", err, out.String())
	}
}
