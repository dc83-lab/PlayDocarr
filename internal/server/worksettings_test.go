package server

import (
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/store"
)

var _ PrefsStore = (*store.Store)(nil)

// prefsRig is a server over a real database file, restartable, with a clock.
type prefsRig struct {
	t     *testing.T
	path  string
	roots []string
	now   time.Time
	srv   *httptest.Server
	db    *store.Store
	api   *Server
	caps  fsops.Capabilities // what a probe of any root answers (probe)
}

func newPrefsRig(t *testing.T, roots ...string) *prefsRig {
	r := &prefsRig{t: t, path: filepath.Join(t.TempDir(), "dpd.db"), roots: roots,
		now: time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)} // a Monday noon
	r.start()
	t.Cleanup(r.stop)
	return r
}

func (r *prefsRig) start() {
	db, err := store.Open(r.path)
	if err != nil {
		r.t.Fatal(err)
	}
	r.db = db
	r.api = New(Config{Profiles: []diagnose.Profile{prof}, LibraryRoots: r.roots,
		Prefs: db, Now: func() time.Time { return r.now },
		ProbeFS: func(string) (fsops.Capabilities, error) { return r.caps, nil }})
	r.srv = httptest.NewServer(r.api.Handler())
}

// probe has the server probe root through the API, with caps as the answer.
func (r *prefsRig) probe(root string, caps fsops.Capabilities) {
	r.t.Helper()
	r.caps = caps
	if code, m := r.call("POST", "/filesystem-probes", `{"dir":"`+root+`"}`); code != 200 {
		r.t.Fatalf("probe %s: %d %v", root, code, m)
	}
}

func (r *prefsRig) stop() {
	if r.srv != nil {
		r.srv.Close()
		r.db.Close()
		r.srv = nil
	}
}

func (r *prefsRig) restart() { r.stop(); r.start() }

func (r *prefsRig) call(method, path, body string) (int, map[string]any) {
	r.t.Helper()
	resp, m := do(r.t, method, r.srv.URL+"/api/v1"+path, "", body)
	return resp.StatusCode, m
}

func fieldsOf(m map[string]any) []any { f, _ := m["fields"].([]any); return f }

func TestWorkSettingsRoundTripAndSurviveARestart(t *testing.T) {
	r := newPrefsRig(t)
	code, m := r.call("GET", "/settings/work", "")
	ws := sub(m, "settings")
	if code != 200 || m["saved"] != false || ws["window_start"] != "01:00" || ws["window_end"] != "07:00" ||
		ws["nightly_rewrite_limit_bytes"] != 500e9 || ws["scratch_reserve_factor"] != 1.75 ||
		ws["library_free_floor_bytes"] != 50e9 || ws["agent_may_approve_lossy"] != false || ws["agent_may_undo"] != true ||
		sub(ws, "lossless_consent")["granted"] != false || len(ws["blackouts"].([]any)) != 0 {
		t.Fatalf("defaults: %d %v", code, m)
	}
	st := sub(m, "status")
	if st["open"] != false || st["next_open"] != "2026-01-06T01:00:00Z" || st["reason"] == "" {
		t.Fatalf("status at noon: %v", st)
	}

	code, m = r.call("PUT", "/settings/work", `{"window_start":"22:00","window_end":"06:00",
		"blackouts":[{"days":["SUN","sat"],"start":"23:00","end":"02:00"}],"nightly_rewrite_limit_bytes":200000000000}`)
	ws = sub(m, "settings")
	if code != 200 || m["saved"] != true || ws["window_start"] != "22:00" || ws["nightly_rewrite_limit_bytes"] != 2e11 ||
		ws["scratch_reserve_factor"] != 1.75 {
		t.Fatalf("put: %d %v", code, m)
	}
	if b := ws["blackouts"].([]any)[0].(map[string]any); b["days"].([]any)[0] != "sat" || b["days"].([]any)[1] != "sun" {
		t.Fatalf("days are lower-cased and in week order: %v", b)
	}
	if st := sub(m, "status"); st["next_open"] != "2026-01-05T22:00:00Z" {
		t.Fatalf("status after put: %v", st)
	}

	// A change that does not name agent_may_undo keeps it on (the default);
	// switched off, it stays off.
	if ws["agent_may_undo"] != true {
		t.Fatalf("agent_may_undo after a put without it: %v", ws)
	}
	if code, m = r.call("PUT", "/settings/work", `{"agent_may_undo":false}`); code != 200 || sub(m, "settings")["agent_may_undo"] != false {
		t.Fatalf("switch agent undo off: %d %v", code, m)
	}

	r.restart()
	_, m = r.call("GET", "/settings/work", "")
	if m["saved"] != true || sub(m, "settings")["window_end"] != "06:00" || len(sub(m, "settings")["blackouts"].([]any)) != 1 ||
		sub(m, "settings")["agent_may_undo"] != false {
		t.Fatalf("lost across restart: %v", m)
	}
}

// The fix hours are the wall clock of the server's zone (TZ): the same
// instant is inside 01:00–07:00 in Paris and outside it in UTC, and the page
// is told the zone and the server's clock to show next to the hours.
func TestWorkWindowIsReadInTheServersZone(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	r := newPrefsRig(t)
	instant := time.Date(2026, 1, 5, 0, 30, 0, 0, time.UTC)
	r.now = instant.In(paris)
	_, m := r.call("GET", "/settings/work", "")
	st := sub(m, "status")
	if st["open"] != true || st["time_zone_name"] != "Europe/Paris" || st["time_zone"] != "CET" || st["server_clock"] != "01:30" {
		t.Fatalf("in Paris: %v", st)
	}
	r.now = instant
	_, m = r.call("GET", "/settings/work", "")
	st = sub(m, "status")
	if st["open"] != false || st["next_open"] != "2026-01-05T01:00:00Z" || st["time_zone_name"] != "UTC" || st["server_clock"] != "00:30" {
		t.Fatalf("in UTC: %v", st)
	}
	if zoneName(time.Local) != "" && time.Local.String() == "Local" {
		t.Fatal("a zone with no name must show none")
	}
}

func TestWorkSettingsRefuseWhatDoesNotValidate(t *testing.T) {
	r := newPrefsRig(t)
	for _, c := range []struct{ body, field string }{
		{`{"window_start":"03:00","window_end":"03:00"}`, "window"},
		{`{"window_end":"7:00"}`, "window.end"},
		{`{"blackouts":[{"days":["someday"],"start":"01:00","end":"02:00"}]}`, "blackouts[0].days"},
		{`{"nightly_rewrite_limit_bytes":0}`, "nightly_rewrite_limit_bytes"},
		{`{"scratch_reserve_factor":0.5}`, "scratch_reserve_factor"},
		{`{"library_free_floor_bytes":-5}`, "library_free_floor_bytes"},
	} {
		code, m := r.call("PUT", "/settings/work", c.body)
		if f := fieldsOf(m); code != 400 || m["error"] != "invalid_settings" || len(f) != 1 || f[0] != c.field {
			t.Errorf("%s: %d %v, want 400 on %s", c.body, code, m, c.field)
		}
	}
	// The consent's time is the server's to set; unknown fields are refused.
	for _, body := range []string{`{"lossless_consent":{"granted":true,"at":"2020-01-01T00:00:00Z"}}`, `{"window":"01:00-07:00"}`, `[]`} {
		if code, m := r.call("PUT", "/settings/work", body); code != 400 || m["error"] != "bad_request" {
			t.Errorf("%s: %d %v", body, code, m)
		}
	}
	if _, m := r.call("GET", "/settings/work", ""); m["saved"] != false {
		t.Fatalf("a refused change must save nothing: %v", m)
	}
}

func TestLosslessConsentRecordsWhenItWasGiven(t *testing.T) {
	r := newPrefsRig(t)
	_, m := r.call("PUT", "/settings/work", `{"lossless_consent":{"granted":true,"note":" agreed after reading the plan "}}`)
	c := sub(sub(m, "settings"), "lossless_consent")
	if c["granted"] != true || c["at"] != "2026-01-05T12:00:00Z" || c["note"] != "agreed after reading the plan" {
		t.Fatalf("grant: %v", m)
	}
	// Granting again, or changing another field, keeps the original time.
	r.now = r.now.Add(48 * time.Hour)
	_, m = r.call("PUT", "/settings/work", `{"lossless_consent":{"granted":true},"agent_may_approve_lossy":true}`)
	if c := sub(sub(m, "settings"), "lossless_consent"); c["at"] != "2026-01-05T12:00:00Z" || sub(m, "settings")["agent_may_approve_lossy"] != true {
		t.Fatalf("regrant: %v", m)
	}
	_, m = r.call("PUT", "/settings/work", `{"lossless_consent":{"granted":false}}`)
	if c := sub(sub(m, "settings"), "lossless_consent"); c["granted"] != false || c["at"] != nil {
		t.Fatalf("revoke: %v", m)
	}
}

func TestPlacementSettingsPerLibraryRoot(t *testing.T) {
	shutGate(t) // the settings alone; with the gate open a preset also needs this root's probe
	r := newPrefsRig(t, "/library/films", "/library/films/", "", "/library/series")
	code, m := r.call("GET", "/settings/placement", "")
	libs, _ := m["libraries"].([]any)
	if code != 200 || len(libs) != 2 || m["replace_enabled"] != false || len(m["presets"].([]any)) != 4 {
		t.Fatalf("list: %d %v", code, m)
	}
	films := libs[0].(map[string]any)
	ps := sub(films, "settings")
	if films["root"] != "/library/films" || films["id"] != LibraryID("/library/films/") || films["saved"] != false ||
		films["recommended"] != "side_by_side" || ps["preset"] != "report_only" || ps["shared_path"] != nil ||
		ps["hold_while_linked"] != true || ps["label"] != "direct play" || ps["retention_days"] != 14.0 {
		t.Fatalf("defaults: %v", films)
	}
	id := films["id"].(string)
	if len(id) != 12 {
		t.Fatalf("id %q", id)
	}

	if code, m := r.call("PUT", "/settings/placement/000000000000", `{"preset":"side_by_side"}`); code != 404 || m["error"] != "unknown_library" {
		t.Fatalf("unknown root: %d %v", code, m)
	}
	for _, c := range []struct{ body, field string }{
		{`{"preset":"replace_keep_seeding"}`, "shared_path"},
		{`{"preset":"move_everything"}`, "preset"},
		{`{"retention_days":-1}`, "retention_days"},
		{`{"retention_days":36501}`, "retention_days"},
		{`{"label":"   "}`, "label"},
		{`{"floor_bytes":-1}`, "floor_bytes"},
	} {
		code, m := r.call("PUT", "/settings/placement/"+id, c.body)
		if f := fieldsOf(m); code != 400 || m["error"] != "invalid_settings" || len(f) != 1 || f[0] != c.field {
			t.Errorf("%s: %d %v, want 400 on %s", c.body, code, m, c.field)
		}
	}
	if code, _ := r.call("PUT", "/settings/placement/"+id, `{"preset":"side_by_side","colour":"blue"}`); code != 400 {
		t.Fatalf("unknown field: %d", code)
	}

	code, m = r.call("PUT", "/settings/placement/"+id, `{"preset":"wait_for_one_link","shared_path":false,"floor_bytes":100000000000}`)
	ps = sub(m, "settings")
	if code != 200 || m["saved"] != true || ps["preset"] != "wait_for_one_link" || ps["shared_path"] != false ||
		ps["floor_bytes"] != 1e11 || ps["label"] != "direct play" || m["recommended"] != "side_by_side" {
		t.Fatalf("put: %d %v", code, m)
	}
	// shared_path: null makes it unanswered again, which a replace preset refuses.
	if code, m := r.call("PUT", "/settings/placement/"+id, `{"shared_path":null}`); code != 400 || fieldsOf(m)[0] != "shared_path" {
		t.Fatalf("unanswering under a replace preset: %d %v", code, m)
	}

	r.restart()
	_, m = r.call("GET", "/settings/placement", "")
	libs = m["libraries"].([]any)
	if a, b := libs[0].(map[string]any), libs[1].(map[string]any); a["saved"] != true || sub(a, "settings")["preset"] != "wait_for_one_link" ||
		b["saved"] != false || sub(b, "settings")["preset"] != "report_only" {
		t.Fatalf("after restart: %v", m)
	}
}

func TestWithoutLibraryRootsThereIsNothingToPlace(t *testing.T) {
	s := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}}).Handler())
	defer s.Close()
	resp, m := do(t, "GET", s.URL+"/api/v1/settings/placement", "", "")
	if resp.StatusCode != 200 || len(m["libraries"].([]any)) != 0 {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	// Without a database the settings are kept in memory.
	if resp, _ := do(t, "PUT", s.URL+"/api/v1/settings/work", "", `{"window_end":"08:00"}`); resp.StatusCode != 200 {
		t.Fatalf("put without a store: %d", resp.StatusCode)
	}
	if _, m := do(t, "GET", s.URL+"/api/v1/settings/work", "", ""); sub(m, "settings")["window_end"] != "08:00" {
		t.Fatalf("%v", m)
	}
}
