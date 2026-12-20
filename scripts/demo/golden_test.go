package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// storedAnalyses answers only what a report asks: the stored result of a file.
type storedAnalyses struct {
	server.Analyser
	db *store.Store
}

func (a storedAnalyses) Result(id string) (analysis.Record, bool, error) {
	r, ok, err := a.db.Analysis(id)
	return r, ok && r.State == analysis.StateDone, err
}

// demoReport is the demo's report with forecasts off, with everything that
// depends on the clock or on chance replaced.
func demoReport(t *testing.T, change func(*server.Config)) []byte {
	t.Helper()
	dir := t.TempDir()
	if err := seed(dir); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var out bytes.Buffer
	if err := json.Indent(&out, postReport(t, db, change), "", " "); err != nil {
		t.Fatal(err)
	}
	b := out.Bytes()
	b = regexp.MustCompile(`(?m)^ "id": "[0-9a-f]+"`).ReplaceAll(b, []byte(` "id": "ID"`))
	b = regexp.MustCompile(`"created_at": "[^"]+"`).ReplaceAll(b, []byte(`"created_at": "TIME"`))
	return regexp.MustCompile(`\d{4}-\d{2}-\d{2}`).ReplaceAll(b, []byte("DATE"))
}

// postReport makes a report for the demo TV's profile against the fake media
// server, over the seeded database db, and returns the stored report.
func postReport(t *testing.T, db *store.Store, change func(*server.Config)) []byte {
	t.Helper()
	return postReportFrom(t, db, listedLibrary(), change)
}

// postReportFrom is postReport against a fake that lists lib.
func postReportFrom(t *testing.T, db *store.Store, lib fakeLibrary, change func(*server.Config)) []byte {
	t.Helper()
	jf := httptest.NewServer(fakeHandlerOf(t.Logf, lib))
	defer jf.Close()
	raw, err := os.ReadFile(filepath.Join("..", "..", "profiles", profileID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var prof diagnose.Profile
	if err := json.Unmarshal(raw, &prof); err != nil {
		t.Fatal(err)
	}
	cfg := server.Config{Library: jellyfin.New(jf.URL, "demo-api-key"), Profiles: []diagnose.Profile{prof},
		Observed: db, Players: db, Captures: db, Analysis: storedAnalyses{db: db}}
	if change != nil {
		change(&cfg)
	}
	w := httptest.NewRecorder()
	server.New(cfg).Handler().ServeHTTP(w, httptest.NewRequest("POST", "http://127.0.0.1:8787/api/v1/reports",
		strings.NewReader(`{"profile_id":"`+profileID+`"}`)))
	if w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Body.Bytes()
}

// The forecast work must not change a report while PLAYDOCARR_FORECAST is off: this
// golden file was written by the code before it.
func TestReportWithForecastsOffIsUnchanged(t *testing.T) {
	path := filepath.Join("testdata", "report-forecast-off.golden.json")
	got := demoReport(t, nil)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the report changed:\n%s", got)
	}
}
