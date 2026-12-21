package server

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// The first run (design product-surface-v1 §4) as the page walks it, through
// the server beyond loopback: 0) the setup code signs the owner in, 1) the
// media server is tested and saved, 2) a device is named from the catalogue
// with no viewing history, 3) the first report is made for it, and set-up may
// stop there with every library still report-only, 4) the originals question
// per library: replace is refused while the gate is shut, keep both is
// accepted. Each step is server state, so a later visit resumes where it was.
func TestFirstRunThroughTheServer(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	files := []diagnose.File{
		{ItemID: "1", SourceID: "a", Title: "Under the folder", Path: "/library/films/a.mkv", Container: "mkv", Size: 1e9,
			Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3"}}},
		{ItemID: "2", SourceID: "b", Title: "Elsewhere", Path: "/data/films/b.avi", Container: "avi", Size: 2e9,
			Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3"}}},
	}
	connect := func(_ context.Context, kind, u, key string) (Library, string, error) {
		if key != "good-key" {
			return nil, "", errors.New("HTTP 401")
		}
		return fakeLib{files}, "Home 10.0", nil
	}
	api := New(Config{Profiles: []diagnose.Profile{prof}, LibraryRoots: []string{"/library"}, LoginRequired: true,
		Tokens: db, Audit: db, Devices: db, Players: db, Observed: db, Reports: SQLReports{db}, Prefs: db,
		Connect: connect, Settings: memSettings{}, Version: "test", Now: time.Now})
	s := httptest.NewServer(api.Handler())
	t.Cleanup(s.Close)
	u := s.URL + "/api/v1"

	// 0) Beyond loopback nothing answers without a credential; the setup code is waiting.
	if resp, m := sreq(t, "GET", u+"/settings", "", "", ""); resp.StatusCode != 401 {
		t.Fatalf("settings before sign-in: %d %v", resp.StatusCode, m)
	}
	code, _, ok, err := api.IssueSetupCode() // at start, printed to the log
	if err != nil || !ok {
		t.Fatalf("no setup code: %v %v", ok, err)
	}
	if _, m := sreq(t, "GET", u+"/session", "", "", ""); m["setup_code_waiting"] != true || m["login_required"] != true {
		t.Fatalf("session before sign-in: %v", m)
	}
	ck, csrf := signIn(t, s.URL, code)
	if _, m := sreq(t, "GET", u+"/whoami", ck, "", ""); m["role"] != "owner" {
		t.Fatalf("the setup code did not sign in the owner: %v", m)
	}

	// 1) The media server: nothing yet; a write without the CSRF token and a refused key change nothing.
	if _, m := sreq(t, "GET", u+"/settings", ck, "", ""); sub(m, "media_server")["source"] != SourceNone {
		t.Fatalf("fresh settings: %v", m)
	}
	if resp, m := sreq(t, "PUT", u+"/settings/media-server", ck, "", `{"url":"http://media:8096","api_key":"good-key"}`); resp.StatusCode != 403 || m["error"] != "csrf_failed" {
		t.Fatalf("write without CSRF: %d %v", resp.StatusCode, m)
	}
	if resp, _ := sreq(t, "PUT", u+"/settings/media-server", ck, csrf, `{"url":"http://media:8096","api_key":"bad"}`); resp.StatusCode != 422 {
		t.Fatalf("refused key: %d", resp.StatusCode)
	}
	if resp, m := sreq(t, "PUT", u+"/settings/media-server", ck, csrf, `{"url":"http://media:8096","api_key":"good-key"}`); resp.StatusCode != 200 || m["connected_to"] != "Home 10.0" {
		t.Fatalf("test and save: %d %v", resp.StatusCode, m)
	}

	// 2) No player was ever seen: the device comes straight from the catalogue and becomes the current one.
	if _, m := sreq(t, "GET", u+"/players", ck, "", ""); len(m["players"].([]any)) != 0 {
		t.Fatalf("players on a fresh server: %v", m)
	}
	resp, dev := sreq(t, "POST", u+"/devices", ck, csrf, `{"name":"Living-room TV","profile_id":"p"}`)
	if resp.StatusCode != 201 || dev["is_default"] != true {
		t.Fatalf("name the device: %d %v", resp.StatusCode, dev)
	}

	// 3) The forecast question waits for an answer; "Not now" is one, so a later visit does not ask again.
	if _, m := sreq(t, "GET", u+"/settings/forecast", ck, "", ""); m["answered"] != false || m["enabled"] != false || m["set_by"] != "settings" {
		t.Fatalf("forecast before the question: %v", m)
	}
	if resp, m := sreq(t, "PUT", u+"/settings/forecast", ck, csrf, `{"enabled":false}`); resp.StatusCode != 200 || m["answered"] != true || m["enabled"] != false {
		t.Fatalf("forecast, not now: %d %v", resp.StatusCode, m)
	}

	// 4) The first report, for that device, with the paths the page compares with the library folders.
	resp, rep := sreq(t, "POST", u+"/reports", ck, csrf, `{"device_id":"`+dev["id"].(string)+`"}`)
	if resp.StatusCode != 201 || rep["device_id"] != dev["id"] {
		t.Fatalf("first report: %d %v", resp.StatusCode, rep)
	}
	var paths []string
	for _, r := range rep["results"].([]any) {
		paths = append(paths, sub(r.(map[string]any), "file")["path"].(string))
	}
	if strings.Join(paths, " ") != "/library/films/a.mkv /data/films/b.avi" && strings.Join(paths, " ") != "/data/films/b.avi /library/films/a.mkv" {
		t.Fatalf("report paths: %v", paths)
	}

	// Stopping here is report-only: the library is still unanswered and only reports.
	_, ov := sreq(t, "GET", u+"/settings/originals", ck, "", "")
	libs := ov["libraries"].([]any)
	lib := libs[0].(map[string]any)
	if len(libs) != 1 || sub(lib, "originals")["choice"] != "report_only" || lib["preset"] != "report_only" || ov["replace_enabled"] != false {
		t.Fatalf("originals before the question: %v", ov)
	}

	// A later visit resumes from what the server holds: each earlier step is still done.
	if _, m := sreq(t, "GET", u+"/settings", ck, "", ""); sub(m, "media_server")["source"] != SourceSaved {
		t.Fatalf("media server after a new visit: %v", m)
	}
	if _, m := sreq(t, "GET", u+"/devices", ck, "", ""); len(m["devices"].([]any)) != 1 {
		t.Fatalf("devices after a new visit: %v", m)
	}
	if _, m := sreq(t, "GET", u+"/reports", ck, "", ""); len(m["reports"].([]any)) != 1 {
		t.Fatalf("reports after a new visit: %v", m)
	}

	// 5) The originals question: replace is not offered in this version; keep both is the answer.
	id := lib["id"].(string)
	if resp, m := sreq(t, "PUT", u+"/settings/originals/"+id, ck, csrf, `{"choice":"replace","keep_original_days":0}`); resp.StatusCode != 409 || m["error"] != "replace_gate_closed" {
		t.Fatalf("replace while the gate is shut: %d %v", resp.StatusCode, m)
	}
	if resp, m := sreq(t, "PUT", u+"/settings/originals/"+id, ck, csrf, `{"choice":"keep_both"}`); resp.StatusCode != 200 || sub(m, "originals")["choice"] != "keep_both" {
		t.Fatalf("keep both: %d %v", resp.StatusCode, m)
	}
	// 6) Home's checklist reads the answer from the placement settings: this library now keeps copies.
	_, pl := sreq(t, "GET", u+"/settings/placement", ck, "", "")
	if p := sub(pl["libraries"].([]any)[0].(map[string]any), "settings")["preset"]; p != "side_by_side" {
		t.Fatalf("preset after keep both: %v", p)
	}
}

// The page's side of the first run: where it starts, how it resumes and
// stops, what each step calls, and that untrusted names never become HTML.
func TestUIFirstRunWizard(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"const WSTEPS = ['Your account', 'Media server', 'Your device', 'Forecast', 'What we found', 'Originals', 'All set'];",
		// Only the owner's very first visit, with no media server and set-up never put off, starts here.
		"const firstRunDue = ms => !!S.settings && S.me.role === 'owner' && ms.source === 'none' && ms.editable !== false && !store.get(SETUP_KEY);",
		"if (firstRunDue(ms)) { history.replaceState(history.state, '', '#/setup'); return route(); }",
		// Home keeps "Continue set-up" until the wizard's steps are behind the owner (decided before the
		// card may hide), the optional rows after it until done or hidden.
		"const steps = setupSteps(c, rep), wizard = wizardDone(c, rep);\n  if (steps.every(s => s[0])) return '';\n  if (wizard && steps.every(s => s[0] || s[4]) && store.get(SETUPLIST_KEY) === 'hidden') return '';",
		"const resume = S.me.role === 'owner' && !wizard ? `<div class=\"small\"><a href=\"#/setup\">Continue set-up →</a></div>` : '';",
		"store.set(SETUPLIST_KEY, 'hidden'); route();",
		"'Originals choice'", "'Radarr, Sonarr, qBittorrent'",
		"The lossless consent means: a fix may make a verified copy",
	)
	page := slice(t, js, "screens.setup = async v => {", "\n};\n")
	mustContain(t, "screens.setup", page,
		// Resumes at the first step not done; a later step cannot be opened early.
		"first = st.done.findIndex(x => !x), open = first < 0 ? 6 : first;", "if (at > 0 && at < 6)",
		"Math.max(0, Math.min(Math.floor(+q.get('s')) || 0, open))",
		// Someone else sees the steps and why they cannot act.
		"if (S.me.role !== 'owner') {", "${settingsOff()} Setting up is the owner's",
		// Putting it off leaves the server report-only; Home stops sending the owner here.
		"if (!store.get(SETUP_KEY)) store.set(SETUP_KEY, 'later'); location.hash = '#/home';",
	)
	state := slice(t, js, "async function wizardState() {", "\n}\n")
	mustContain(t, "wizardState", state,
		"const done = [true, ms.source !== 'none', deviceStepDone(), forecastDone, !!rep, !!libs && libs.every(l => (l.originals || {}).choice !== 'report_only'), false];",
		"api('/settings/originals')", "api('/filesystem-probes')", "rep = await latestReport();")
	mustContain(t, "app.js", js,
		// 1) the same "Test and save" as Settings; on success the next step.
		"1: v => wireServer(() => screens.setup(v), () => wizardNext()),",
		"const r = await api('/settings/media-server', {method: 'PUT', json: {kind: ($('#mkind') || {}).value, url: $('#murl').value, api_key: $('#mkey').value}});",
		"wireServer(() => screens.settings(v));",
		// 2) a player seen, or the catalogue; posted as a named device.
		"try { await api('/devices', {method: 'POST', json}); S.report = null; await loadDevices(); wizardNext(); }",
		"if (sel && sel.value) json.player_ids = [sel.value];",
		// 4) here is what we found; stop here report-only; the path map only when paths do not match.
		// The check stays on step 4, so the report, the path check and "Stop here" are read first.
		"4: wireWizReport,", "nx.onclick = () => { location.hash = '#/setup?s=5'; };",
		"try { await newReport(); wizardAt(4); }", "const wizardAt = n => { const h = '#/setup?s=' + n;", "Stop here — report only",
		"function wireWizReport(v, st) {", "  wireWizStop(st);\n}",
		"find(x => x.env === 'PLAYDOCARR_PATH_MAP')", // Only paths are compared: the line does not claim the files are there.
		"if (!out.length) return `<div class=\"card small ok\">✓ Every file the media server names lies under your library folders. Whether each file is really there is checked when it is analysed",
		// 5) the originals choice of Settings, moving on once saved.
		"${st.done[5] ? '<a class=\"btn\" href=\"#/setup\">Continue →</a>' : ''}<button id=\"wstop\"",
		"5: (v, st) => { wireOriginalsChoice(v, async () => wizardNext()); wireWizStop(st); },",
		"originalsChoiceHTML(l, (st.o || {}).suggested_keep_days)",
		"function wireOriginalsChoice(v, after = async () => { await screens.settings(v); $('#s-libraries').scrollIntoView(); }) {",
	)
	// Player and app names are untrusted: the device step sets them as text only.
	dev := slice(t, js, "function wireWizDevice() {", "\n}\n")
	mustContain(t, "wireWizDevice", dev, "for (const p of list) g.append(new Option(words(p), p.id));",
		"p => `${p.device || 'unnamed device'}", "k => `${k.device || 'unnamed device'}")
	if strings.Contains(dev, "innerHTML") {
		t.Error("the device step writes player names as HTML")
	}
	// Every path the page shows is escaped.
	paths := slice(t, js, "function pathCheckHTML(rep, roots) {", "\n}\n")
	mustContain(t, "pathCheckHTML", paths, "<code>${esc(out[0])}</code>", "<code>${esc(r)}</code>")
}

// The first run's server step shows the tested-setups table, built from the
// setups GET /profiles serves; profile text is data and goes through esc.
func TestUIFirstRunTestedSetups(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"S.setups = p.value.setups || [];",
		"const SETUPS_WORDS = 'A row tested on one device is a forecast for yours until playback there confirms it.';")
	step := slice(t, js, "function wizServer(st) {", "\n}\n")
	mustContain(t, "wizServer", step, "<summary>Which servers and devices are tested?</summary>${setupsHTML()}")
	tbl := slice(t, js, "function setupsHTML() {", "\n}\n")
	mustContain(t, "setupsHTML", tbl,
		"const rows = S.setups || [];",
		"<th>Server</th><th>Device</th><th>App</th><th>Status</th>",
		"<td>${esc(r.server)}</td><td>${esc(r.device)}</td><td>${esc(r.app)}${r.app_version ? ' ' + esc(r.app_version) : ''}</td>",
		"'<span class=\"warn\">Tested on one device</span>'",
		"Verified${r.checked_on ? ' (checked ' + esc(r.checked_on) + ')' : ''}",
		"${SETUPS_WORDS}")
	if strings.Contains(tbl, "S.profiles") {
		t.Error("the setups table reads the profiles itself instead of the server's setups")
	}
}
