package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCLIOriginalsListsAndDeletes(t *testing.T) {
	var posts []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/originals":
			fmt.Fprint(w, `{"items":[{"fix_id":"f1","title":"A","source_id":"s","original":"/m/A/A.mkv","copy":"/m/A/A - fixed.mkv",
				"frees_bytes":4200000000,"eligible":true,"confirm_token":"t1"}],
				"waiting":[{"fix_id":"f2","title":"B","source_id":"s2","original":"/m/B/B.mkv","copy":"/m/B/B - fixed.mkv","frees_bytes":0,
				"eligible":false,"reason":"the original has 2 links, probably still seeding"}],
				"frees_bytes":4200000000,"list_token":"L1","max_per_request":20}`)
		case r.Method == "POST":
			b, _ := io.ReadAll(r.Body)
			posts = append(posts, r.URL.Path+" "+string(b))
			fmt.Fprint(w, `{"run":{"at":"2026-01-21T03:00:00Z","removed":1,"freed_bytes":4200000000,
				"films":[{"fix_id":"f1","title":"A","outcome":"deleted","note":"the copy took the original's name and the original was deleted"}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)

	var out bytes.Buffer
	if err := originalsCmd(nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"2 films kept as both; 1 original may be deleted now (frees 4.2 GB)",
		"[eligible] A — frees 4.2 GB   playdocarr originals delete f1 --token t1", "[not now] B (fix f2)", "probably still seeding",
		"playdocarr originals delete --all --list L1"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	if len(posts) != 0 {
		t.Fatal("the list posted")
	}

	for _, bad := range [][]string{{"delete"}, {"delete", "f1"}, {"delete", "--all"}, {"delete", "f1", "--all", "--list", "L1"},
		{"delete", "--all", "--list", "L1", "--token", "t1"}} {
		if err := originalsCmd(bad, &out); err == nil {
			t.Errorf("%v: accepted", bad)
		}
	}
	if len(posts) != 0 {
		t.Fatalf("a refused command posted: %v", posts)
	}

	out.Reset()
	if err := originalsCmd([]string{"delete", "f1", "--token", "t1"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := originalsCmd([]string{"delete", "--all", "--list", "L1"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(posts) != 2 || posts[0] != `/api/v1/fixes/f1/delete-original {"confirm_token":"t1"}` || posts[1] != `/api/v1/originals {"list_token":"L1"}` {
		t.Fatalf("posts %v", posts)
	}
	if !strings.Contains(out.String(), "1 original deleted, 4.2 GB freed") || !strings.Contains(out.String(), "[deleted] A") {
		t.Fatalf("run:\n%s", out.String())
	}
}
