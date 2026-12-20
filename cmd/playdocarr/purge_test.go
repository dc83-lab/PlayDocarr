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

const purgeListJSON = `{"on":true,"off_reasons":[],
	"last_run":{"id":1,"at":"2026-01-20T03:00:00Z","who":"web","removed":2,"freed_bytes":9000000000,"conflict":false},
	"items":[
	 {"kind":"second_name","fix_id":"f1","job_id":"f1-1","name":"/m/A/.A - direct play.mkv.dpd-partial","keep":"/m/A/.A - direct play.mkv.dpd-undone-f1-1",
	  "size":4200000000,"state":"eligible","reason":"kept 14 days after the undo"},
	 {"kind":"undone_copy","fix_id":"f1","job_id":"f1-1","name":"/m/A/.A - direct play.mkv.dpd-undone-f1-1","size":4200000000,
	  "state":"eligible","reason":"kept 14 days after the undo"},
	 {"kind":"undone_copy","fix_id":"f2","job_id":"f2-1","name":"/m/B/.B - direct play.mkv.dpd-undone-f2-1","size":3000000000,
	  "eligible_at":"2026-02-01T12:00:00Z","state":"waiting","reason":"kept until the retention days have passed"},
	 {"kind":"held_original","job_id":"r1","name":"/m/C/.C.mkv.dpd-held-r1","size":1,"state":"kept","reason":"decided with the replace gate"}]}`

func TestCLIPurgeListsAndRuns(t *testing.T) {
	var bodies []string
	var labels []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		labels = append(labels, r.Header.Get("X-DPD-Client"))
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/purge":
			fmt.Fprint(w, purgeListJSON)
		case r.Method == "POST" && r.URL.Path == "/api/v1/purge/runs":
			b, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(b))
			if strings.Contains(string(b), `"dry_run":true`) {
				fmt.Fprint(w, `{"run":null,"items":[{"kind":"undone_copy","fix_id":"f1","job_id":"f1-1","name":"/m/A/x","size":7,"state":"eligible","reason":"r"}]}`)
				return
			}
			fmt.Fprint(w, `{"run":{"at":"2026-01-21T03:00:00Z","removed":1,"freed_bytes":4200000000,"conflict":true,
				"stopped":"the next name holds a different file",
				"acted":[{"item":{"kind":"undone_copy","name":"/m/A/x","state":"eligible"},"purge_job_id":"f1-1-purge-a","outcome":"removed"},
				         {"item":{"kind":"undone_copy","name":"/m/B/y","state":"eligible"},"purge_job_id":"f2-1-purge-a","outcome":"conflict","note":"nothing was removed"}]},
				"items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)

	var out bytes.Buffer
	if err := purgeCmd(nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"retention purge: on — started only by a person", "by web — 2 deleted, 9.0 GB freed, no conflict",
		"4 hidden names listed; 2 eligible now (4.2 GB)", "[eligible] undone copy of fix f1, 4.2 GB", "/m/A/.A - direct play.mkv.dpd-undone-f1-1",
		"kept 14 days after the undo", "[waiting] undone copy of fix f2, 3.0 GB, eligible from 2026-02-01", "[kept] held original",
		"decided with the replace gate"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	if len(bodies) != 0 {
		t.Fatalf("the list posted: %v", bodies)
	}

	out.Reset()
	if err := purgeCmd([]string{"run", "--dry-run"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "dry run: nothing was deleted") || !strings.Contains(out.String(), "1 eligible now (7 bytes)") {
		t.Fatalf("dry run:\n%s", out.String())
	}

	out.Reset()
	if err := purgeCmd([]string{"run"}, &out); err == nil || !strings.Contains(err.Error(), "--plan") {
		t.Fatalf("a run without the plan it acts on: %v", err)
	}
	if err := purgeCmd([]string{"run", "--plan", "abc"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"purge run: 1 hidden name deleted, 4.2 GB freed, stopped at a conflict",
		"stopped: the next name holds a different file", "[removed] /m/A/x  journal f1-1-purge-a",
		"[conflict] /m/B/y  journal f2-1-purge-a — nothing was removed", "0 hidden names listed"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	if len(bodies) != 2 || bodies[0] != `{"dry_run":true}` || bodies[1] != `{"dry_run":false,"plan_hash":"abc"}` {
		t.Fatalf("bodies %v", bodies)
	}
	for _, l := range labels {
		if l != "cli" {
			t.Fatalf("client label %q", l)
		}
	}

	out.Reset()
	if err := purgeCmd([]string{"run", "--plan", "abc", "--json"}, &out); err != nil || !strings.HasPrefix(out.String(), `{"run":`) {
		t.Fatalf("json: %v %s", err, out.String())
	}
	if err := purgeCmd([]string{"--dry-run"}, &out); err == nil {
		t.Fatal("--dry-run belongs to run only")
	}
	if err := purgeCmd([]string{"run", "now"}, &out); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("an extra word: %v", err)
	}
	if !strings.Contains(usage, "playdocarr purge run --plan HASH") || !strings.Contains(usage, "playdocarr purge [--json]") {
		t.Fatal("playdocarr purge missing from the help")
	}
}

func TestCLIPurgeRefusalsAreTheServers(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		fmt.Fprint(w, `{"error":"waiting_idle","message":"purge: waiting: something is playing"}`)
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)
	var out bytes.Buffer
	err := purgeCmd([]string{"run", "--plan", "abc"}, &out)
	if err == nil || !strings.Contains(err.Error(), "server answered 409: purge: waiting: something is playing") || out.Len() != 0 {
		t.Fatalf("%v %q", err, out.String())
	}
}

func TestPurgeWordsNameTheDays(t *testing.T) {
	for days, want := range map[int]string{-1: "the library's retention days after the undo", 0: "as soon as the undo is done",
		1: "1 day after the undo", 14: "14 days after the undo"} {
		if got := purgeWords(days, false); !strings.Contains(got, want) || !strings.Contains(got, "a person starts") ||
			strings.Contains(got, "deletes nothing") {
			t.Fatalf("%d: %q", days, got)
		}
	}
	// A library with the purge consent deletes the undone copy by itself:
	// the words never say nothing does.
	for days, want := range map[int]string{0: "at the first quiet moment after the undo", 1: "1 day after the undo",
		14: "14 days after the undo"} {
		if got := purgeWords(days, true); !strings.Contains(got, want) || !strings.Contains(got, "automatic purge") ||
			strings.Contains(got, "nothing deletes it") {
			t.Fatalf("auto %d: %q", days, got)
		}
	}
	// A library not known here: both ways are named.
	if got := purgeWords(-1, false); !strings.Contains(got, "automatic purge") || strings.Contains(got, "nothing deletes it") {
		t.Fatalf("unknown library: %q", got)
	}
}
