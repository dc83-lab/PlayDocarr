package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/share"
)

func TestCLIShareReport(t *testing.T) {
	body := `{"schema":1,"service":"0.1.0","server":{"kind":"jellyfin","version":"10.11.0"},"players":[]}` + "\n"
	off := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v1/share/report" {
			http.NotFound(w, r)
			return
		}
		if off {
			w.WriteHeader(409)
			fmt.Fprint(w, `{"error":"sharing_off","message":"preparing shareable player results is off"}`)
			return
		}
		fmt.Fprint(w, body)
	}))
	defer api.Close()
	t.Setenv("PLAYDOCARR_SERVER", api.URL)

	var out bytes.Buffer
	if err := shareCmd([]string{"report"}, &out); err != nil || out.String() != body {
		t.Fatalf("stdout: %v %q", err, out.String())
	}
	file := filepath.Join(t.TempDir(), "results.json")
	out.Reset()
	if err := shareCmd([]string{"report", "--out", file}, &out); err != nil || out.Len() != 0 {
		t.Fatalf("--out: %v %q", err, out.String())
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != body {
		t.Fatalf("the file: %v %q", err, b)
	}
	off = true
	if err := shareCmd([]string{"report"}, &out); err == nil || !strings.Contains(err.Error(), "409") || !strings.Contains(err.Error(), "is off") {
		t.Fatalf("off: %v", err)
	}
	for _, bad := range [][]string{nil, {"post"}, {"report", "extra"}} {
		if err := shareCmd(bad, &out); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	if !strings.Contains(usage, "playdocarr share report [--out FILE]") {
		t.Error("playdocarr's usage does not name playdocarr share report")
	}
}

// playdocarr share triage reads a posted report offline against the shipped
// profiles and writes its rows to community-reports/; the same report from
// the same account again writes nothing.
func TestCLIShareTriage(t *testing.T) {
	t.Setenv("PLAYDOCARR_SERVER", "http://127.0.0.1:1") // triage must not call it
	dir := t.TempDir()
	out, ledger := filepath.Join(dir, "community-reports"), filepath.Join(dir, "maintainer", "ledger.json")
	report := `{"schema":1,"service":"0.4.0","server":{"kind":"jellyfin","version":"10.11.2"},"players":[
	 {"profile_id":"google-tv-streamer-4k.jellyfin-androidtv","app":"Jellyfin for Android TV","app_version":"0.20.1","rows":[
	  {"container":"mkv","video":"hevc","video_profile":"10bit","range":"HDR10","dv_profile":"none","audio":"eac3",
	   "subtitle":"unknown","forecast":"direct","forecast_reasons":[],"hdr_outcome":"kept","observed":"direct_play",
	   "matches":"agrees","count":4}]}]}`
	src := filepath.Join(dir, "issue-12.json")
	if err := os.WriteFile(src, []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"triage", src, "--account", "Example-User", "--issue", "12",
		"--profile-id", "google-tv-streamer-4k.jellyfin-androidtv", "--app", "Jellyfin for Android TV",
		"--app-version", "0.20.1", "--profiles", filepath.Join("..", "..", "profiles"), "--out", out, "--ledger", ledger}
	var w bytes.Buffer
	if err := shareCmd(args, &w); err != nil {
		t.Fatalf("triage: %v\n%s", err, w.String())
	}
	if !strings.Contains(w.String(), "accepted 1 of 1 rows") || !strings.Contains(w.String(), "No profile was changed") {
		t.Fatalf("output: %s", w.String())
	}
	b, err := os.ReadFile(filepath.Join(out, "google-tv-streamer-4k.jellyfin-androidtv", "12.json"))
	if err != nil || strings.Contains(strings.ToLower(string(b)), "example-user") || !strings.Contains(string(b), `"CC0-1.0"`) {
		t.Fatalf("written: %v %s", err, b)
	}
	// From stdin, as a new issue by the same account: a duplicate.
	w.Reset()
	args[1], args[5] = "-", "13"
	err = shareTriageCmd(args[1:], strings.NewReader(report), &w)
	if err == nil || !strings.Contains(err.Error(), "nothing written") || !strings.Contains(w.String(), "duplicate") {
		t.Fatalf("duplicate: %v\n%s", err, w.String())
	}
	// A malformed or oversized post is refused.
	for name, in := range map[string]string{"malformed": `{"schema":1,"title":"Invented Film"}`,
		"oversized": strings.Repeat(" ", share.MaxReportBytes) + report} {
		args[5] = "14"
		if err := shareTriageCmd(args[1:], strings.NewReader(in), &w); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, bad := range [][]string{{"triage"}, {"triage", "--account", "a"}, {"triage", src, "--issue", "1"},
		{"triage", src, "--account", "a"}, {"triage", src, "extra", "--account", "a", "--issue", "1"}} {
		if err := shareCmd(bad, &w); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	if !strings.Contains(usage, "playdocarr share triage FILE|-") {
		t.Error("playdocarr's usage does not name playdocarr share triage")
	}
}
