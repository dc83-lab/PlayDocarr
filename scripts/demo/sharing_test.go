package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/share"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// Share results (E8): with the report run.sh asks for, the seeded yes to
// preparing shareable results and the two confirmed players, the page has a
// report of two players to preview, the form link for each and the JSON a
// person would post — none of it naming a title, device or path.
func TestSharingScreenHasTwoPlayers(t *testing.T) {
	dir := t.TempDir()
	if err := seed(dir); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	jf := httptest.NewServer(fakeHandler(t.Logf))
	defer jf.Close()
	raw, err := os.ReadFile(filepath.Join("..", "..", "profiles", profileID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var prof diagnose.Profile
	if err := json.Unmarshal(raw, &prof); err != nil {
		t.Fatal(err)
	}
	h := server.New(server.Config{Library: jellyfin.New(jf.URL, "demo-api-key"), Profiles: []diagnose.Profile{prof},
		Observed: db, Players: db, Captures: db, Devices: db, Prefs: db, Forecasts: db,
		Analysis: storedAnalyses{db: db}, Version: "0.1.0-dev"}).Handler()
	get := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "http://127.0.0.1:8787"+path, strings.NewReader(body)))
		return w
	}
	if w := get("POST", "/api/v1/reports", "{}"); w.Code != 201 {
		t.Fatalf("report: %d %s", w.Code, w.Body)
	}

	w := get("GET", "/api/v1/share/status?report=1", "")
	var st struct {
		Prepare       bool                   `json:"prepare"`
		Disagreements int                    `json:"disagreements"`
		Remind        bool                   `json:"remind"`
		Forms         []struct{ URL string } `json:"forms"`
		Report        *share.Report          `json:"report"`
		ReportError   string                 `json:"report_error"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &st) != nil {
		t.Fatalf("share status: %d %s", w.Code, w.Body)
	}
	if !st.Prepare || st.Report == nil || st.ReportError != "" || len(st.Report.Players) < 2 || len(st.Forms) != len(st.Report.Players) {
		t.Fatalf("share status: %s", w.Body)
	}
	apps := map[string]string{}
	for _, p := range st.Report.Players {
		if len(p.Rows) == 0 {
			t.Errorf("player %+v has no rows", p)
		}
		apps[p.App] = p.ProfileID
	}
	if apps[tvClient] != profileID || apps[tabletClient] != share.Unknown {
		t.Fatalf("players: %v", apps)
	}
	// The tablet's playback is not covered by a shipped profile: Home reminds.
	if st.Disagreements == 0 || !st.Remind {
		t.Errorf("no reminder: %d disagreements, remind %v", st.Disagreements, st.Remind)
	}

	// The JSON a person would post, as the page shows and downloads it.
	w = get("GET", "/api/v1/share/report", "")
	var rep share.Report
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rep) != nil || len(rep.Players) != len(st.Report.Players) {
		t.Fatalf("share report: %d %s", w.Code, w.Body)
	}
	body := w.Body.String()
	leaks := []string{tvDevice, tvDeviceID, tabletDevice, tabletDeviceID, serverMedia, deviceName, dir}
	for _, it := range library {
		leaks = append(leaks, it.Name, it.ID)
	}
	for _, s := range leaks {
		if strings.Contains(body, s) {
			t.Errorf("the shareable report names %q", s)
		}
	}
}
