package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/share"
	"github.com/dc83-lab/playdocarr/internal/store"
)

const (
	shareProfile = "google-tv-streamer-4k.jellyfin-androidtv"
	shareApp     = "Jellyfin for Android TV"
)

// shareWalk checks every string of an encoded report against the allow-list
// of the field it stands in; an array element counts as its array's field.
func shareWalk(t *testing.T, field string, v any) {
	t.Helper()
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			shareWalk(t, k, e)
		}
	case []any:
		for _, e := range x {
			shareWalk(t, field, e)
		}
	case string:
		if !share.AllowedValue(field, x) {
			t.Errorf("field %q carries %q, outside the allow-list", field, x)
		}
	case float64, bool, nil:
	default:
		t.Errorf("field %q: unexpected %T", field, v)
	}
}

// hostile is a file whose every text is something the report must never carry.
func hostile(item, container string) diagnose.File {
	return diagnose.File{ItemID: item, SourceID: "src-" + item, Title: `Robert"); DROP TABLE films;-- ` + strings.Repeat("Ω", 300),
		Path: `/srv/Family Smith/home videos/` + item + `.` + container, Container: container, Size: 1000, MTime: 7,
		Video: &diagnose.Video{Codec: "h264", Range: "SDR", BitDepth: 8}, Audio: []diagnose.Audio{{Codec: "aac", Default: true}}}
}

func shareServer(t *testing.T) (*httptest.Server, *store.Store) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	p := diagnose.Profile{ID: shareProfile, Name: "Example", Tier: diagnose.TierCommunityProfile, Source: "test",
		Containers: []string{"mkv", "mp4"}, VideoCodecs: []string{"hevc", "h264"}, AudioCodecs: []string{"eac3", "aac"}}
	lib := fakeLib{[]diagnose.File{hostile("a", "avi"), hostile("b", "avi"), hostile("c", "mov"), hostile("d", "mkv")}}
	s := httptest.NewServer(New(Config{Library: lib, Profiles: []diagnose.Profile{p}, Observed: db, Players: db,
		Forecasts: db, Prefs: db, Version: "0.1.0-dev"}).Handler())
	t.Cleanup(s.Close)
	if resp, m := do(t, "POST", s.URL+"/api/v1/reports", "", `{"profile_id":"`+shareProfile+`"}`); resp.StatusCode != 201 {
		t.Fatalf("report: %d %v", resp.StatusCode, m)
	}
	if err := db.SaveConfirmation(players.Confirmation{ID: players.ID("dev-1", shareApp), DeviceID: "dev-1", Client: shareApp,
		State: players.StateMine, OpensIn: players.OpensInApp, ProfileID: shareProfile, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return s, db
}

func played(t *testing.T, db *store.Store, item, method string) {
	t.Helper()
	if err := db.SaveObservation(diagnose.Observation{DeviceID: "dev-1", Device: `Grandma's "TV" at 192.168.1.20`,
		Client: shareApp, ClientVersion: "0.20.1", UserID: "user-77", ItemID: item, SourceID: "src-" + item, Method: method,
		LastSeen: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func raw(t *testing.T, method, u, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, u, strings.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// Off by default: the report is refused with a plain reason, Home has nothing
// to remind of; on, the report passes the allow-list walk and carries nothing
// of the hostile library, and the download is a file.
func TestShareReportOffThenOn(t *testing.T) {
	s, db := shareServer(t)
	played(t, db, "a", "DirectPlay") // avi played: contradicts the profile

	_, set := do(t, "GET", s.URL+"/api/v1/settings/sharing", "", "")
	if set["prepare"] != false || set["answered"] != false || set["question"] != SharePrepareQuestion || set["form_url"] != ShareFormURL {
		t.Fatalf("defaults: %v", set)
	}
	resp, m := do(t, "GET", s.URL+"/api/v1/share/report", "", "")
	if resp.StatusCode != 409 || m["error"] != "sharing_off" || !strings.Contains(m["message"].(string), "Settings → Share results") {
		t.Fatalf("off: %d %v", resp.StatusCode, m)
	}
	_, st := do(t, "GET", s.URL+"/api/v1/share/status", "", "")
	if st["prepare"] != false || st["remind"] != false || len(st["forms"].([]any)) != 0 {
		t.Fatalf("status while off: %v", st)
	}
	if resp, _ := do(t, "POST", s.URL+"/api/v1/share/seen", "", `{"hash":"x"}`); resp.StatusCode != 409 {
		t.Fatalf("seen while off: %d", resp.StatusCode)
	}

	for _, bad := range []string{`{}`, `{"prepare":"yes"}`, `{"prepare":true,"extra":1}`, `nope`} {
		if resp, _ := do(t, "PUT", s.URL+"/api/v1/settings/sharing", "", bad); resp.StatusCode != 400 {
			t.Fatalf("%s = %d", bad, resp.StatusCode)
		}
	}
	if resp, m := do(t, "PUT", s.URL+"/api/v1/settings/sharing", "", `{"prepare":true}`); resp.StatusCode != 200 || m["prepare"] != true || m["answered"] != true {
		t.Fatalf("on: %d %v", resp.StatusCode, m)
	}
	if v, _ := db.Setting(SettingSharePrepare); v != "on" {
		t.Fatalf("stored %q", v)
	}

	resp, body := raw(t, "GET", s.URL+"/api/v1/share/report", "")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Disposition") != "" {
		t.Fatalf("report: %d %s", resp.StatusCode, body)
	}
	var doc any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	shareWalk(t, "", doc)
	for _, leak := range []string{"DROP", "Ω", "Family", "/srv", "Grandma", "192.168", "user-77", "dev-1", "src-a"} {
		if strings.Contains(body, leak) {
			t.Errorf("the report carries %q", leak)
		}
	}
	var rep share.Report
	json.Unmarshal([]byte(body), &rep)
	if rep.Schema != 1 || rep.Service != "0.1.0-dev" || len(rep.Players) != 1 || rep.Players[0].ProfileID != shareProfile ||
		rep.Players[0].App != shareApp || rep.Players[0].Rows[0].Matches != share.MatchContradicts {
		t.Fatalf("report: %s", body)
	}

	resp, body2 := raw(t, "GET", s.URL+"/api/v1/share/report?download=1", "")
	if cd := resp.Header.Get("Content-Disposition"); resp.StatusCode != 200 || !strings.HasPrefix(cd, `attachment; filename="player-results-`) || body2 != body {
		t.Fatalf("download: %d %q", resp.StatusCode, cd)
	}
}

// The status with ?report=1 carries the report its hash and forms were built
// from — the same document as GET /share/report, still within the allow-list;
// without it, and while preparing is off, there is no report in it.
func TestShareStatusWithReport(t *testing.T) {
	s, db := shareServer(t)
	played(t, db, "a", "DirectPlay")
	if _, st := do(t, "GET", s.URL+"/api/v1/share/status?report=1", "", ""); st["prepare"] != false || st["report"] != nil {
		t.Fatalf("off: %v", st)
	}
	do(t, "PUT", s.URL+"/api/v1/settings/sharing", "", `{"prepare":true}`)
	_, plain := do(t, "GET", s.URL+"/api/v1/share/status", "", "")
	if _, has := plain["report"]; has {
		t.Fatalf("a report nobody asked for: %v", plain)
	}
	resp, st := do(t, "GET", s.URL+"/api/v1/share/status?report=1", "", "")
	if resp.StatusCode != 200 || st["hash"] != plain["hash"] || st["remind"] != true {
		t.Fatalf("with the report: %d %v", resp.StatusCode, st)
	}
	shareWalk(t, "", st["report"])
	_, rep := do(t, "GET", s.URL+"/api/v1/share/report", "", "")
	if !reflect.DeepEqual(st["report"], any(rep)) {
		t.Fatalf("the status's report %v is not the report %v", st["report"], rep)
	}
	list := rep["players"].([]any)
	forms := st["forms"].([]any)
	if len(list) != 1 || len(forms) != 1 || forms[0].(map[string]any)["profile_id"] != list[0].(map[string]any)["profile_id"] {
		t.Fatalf("forms %v for players %v", forms, list)
	}
	if resp, _ := do(t, "POST", s.URL+"/api/v1/share/seen", "", `{"hash":"`+st["hash"].(string)+`"}`); resp.StatusCode != 200 {
		t.Fatalf("seen with the shown report's hash: %d", resp.StatusCode)
	}
}

// Home reminds when a row that contradicts the profile or is not in it was
// not shown before; seeing it clears the reminder; more of the same playback
// does not bring it back, a new disagreement does.
func TestShareReminderRule(t *testing.T) {
	s, db := shareServer(t)
	played(t, db, "d", "DirectPlay") // mkv played: agrees — nothing to remind of
	do(t, "PUT", s.URL+"/api/v1/settings/sharing", "", `{"prepare":true}`)
	status := func() map[string]any { _, m := do(t, "GET", s.URL+"/api/v1/share/status", "", ""); return m }
	if st := status(); st["remind"] != false || st["disagreements"] != float64(0) {
		t.Fatalf("agreement only: %v", st)
	}

	played(t, db, "a", "DirectPlay") // avi played: contradicts
	st := status()
	if st["remind"] != true || st["new"] != float64(1) || st["disagreements"] != float64(1) {
		t.Fatalf("new contradiction: %v", st)
	}
	forms := st["forms"].([]any)
	if len(forms) != 1 {
		t.Fatalf("forms: %v", forms)
	}
	u := forms[0].(map[string]any)["url"].(string)
	if !strings.HasPrefix(u, ShareFormURL+"&") {
		t.Fatalf("form url %q", u)
	}
	pu, _ := url.Parse(u)
	for k := range pu.Query() {
		if k != "template" && k != "title" && k != "profile_id" && k != "app" && k != "app_version" {
			t.Errorf("the form url carries %q", k)
		}
	}
	if q := pu.Query(); q.Get("profile_id") != shareProfile || q.Get("app") != shareApp || q.Get("app_version") != "0.20.1" ||
		q.Get("template") != "player-results.yml" {
		t.Fatalf("form query %v", q)
	}

	if resp, m := do(t, "POST", s.URL+"/api/v1/share/seen", "", `{"hash":"stale"}`); resp.StatusCode != 409 || m["error"] != "report_changed" {
		t.Fatalf("stale hash: %d %v", resp.StatusCode, m)
	}
	if resp, _ := do(t, "POST", s.URL+"/api/v1/share/seen", "", `{}`); resp.StatusCode != 400 {
		t.Fatalf("no hash: %d", resp.StatusCode)
	}
	if resp, m := do(t, "POST", s.URL+"/api/v1/share/seen", "", `{"hash":"`+st["hash"].(string)+`"}`); resp.StatusCode != 200 || m["remind"] != false {
		t.Fatalf("seen: %d %v", resp.StatusCode, m)
	}
	if st := status(); st["remind"] != false || st["disagreements"] != float64(1) {
		t.Fatalf("after seen: %v", st)
	}

	played(t, db, "b", "DirectPlay") // another avi of the same kind: the count grows, nothing new
	if st := status(); st["remind"] != false {
		t.Fatalf("same kind again: %v", st)
	}
	played(t, db, "c", "DirectPlay") // mov played: a new contradiction
	if st := status(); st["remind"] != true || st["new"] != float64(1) || st["disagreements"] != float64(2) {
		t.Fatalf("second contradiction: %v", st)
	}

	// Turned off again: no reminder, the report refused.
	do(t, "PUT", s.URL+"/api/v1/settings/sharing", "", `{"prepare":false}`)
	if st := status(); st["remind"] != false || st["prepare"] != false || st["answered"] != true {
		t.Fatalf("off again: %v", st)
	}
	if resp, _ := do(t, "GET", s.URL+"/api/v1/share/report", "", ""); resp.StatusCode != 409 {
		t.Fatalf("report off again: %d", resp.StatusCode)
	}
}

// An answer counts only under the player's current key, as in the main report:
// once the media server is upgraded, or does not say its version, the old
// answer makes no row, no contradiction and no reminder.
func TestShareUsesOnlyCurrentForecasts(t *testing.T) {
	r := newForecastRig(t)
	r.cfg.Prefs = r.db
	r.cfg.Profiles = []diagnose.Profile{{ID: shareProfile, Name: "Example", Tier: diagnose.TierCommunityProfile, Source: "test",
		Containers: []string{"mkv"}, VideoCodecs: []string{"hevc"}, AudioCodecs: []string{"ac3"}}}
	r.api = New(r.cfg)
	if err := r.db.SaveConfirmation(players.Confirmation{ID: r.pid, DeviceID: "box", Client: capClient, ProfileID: shareProfile,
		State: players.StateMine, OpensIn: players.OpensInApp, UpdatedAt: r.now}); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(r.api.Handler())
	t.Cleanup(s.Close)
	r.now = r.now.Add(time.Minute)
	if resp, m := do(t, "POST", s.URL+"/api/v1/reports", "", `{"profile_id":"`+shareProfile+`"}`); resp.StatusCode != 201 {
		t.Fatalf("report: %d %v", resp.StatusCode, m)
	}
	do(t, "PUT", s.URL+"/api/v1/settings/sharing", "", `{"prepare":true}`)
	status := func() map[string]any {
		t.Helper()
		resp, m := do(t, "GET", s.URL+"/api/v1/share/status", "", "")
		if resp.StatusCode != 200 {
			t.Fatalf("status: %d %v", resp.StatusCode, m)
		}
		return m
	}
	rows := func() []share.Row {
		t.Helper()
		resp, body := raw(t, "GET", s.URL+"/api/v1/share/report", "")
		var rep share.Report
		if err := json.Unmarshal([]byte(body), &rep); resp.StatusCode != 200 || err != nil {
			t.Fatalf("report: %d %v %s", resp.StatusCode, err, body)
		}
		var out []share.Row
		for _, p := range rep.Players {
			out = append(out, p.Rows...)
		}
		return out
	}

	// The profile says i2 plays; the server says it does not.
	r.answer("i2", transcodes("VideoCodecNotSupported"))
	if x := rows(); len(x) != 1 || x[0].Matches != share.MatchContradicts || x[0].Forecast != share.ForecastTranscode {
		t.Fatalf("current answer: %+v", x)
	}
	if st := status(); st["remind"] != true || st["disagreements"] != float64(1) {
		t.Fatalf("current answer: %v", st)
	}
	for _, version := range []string{"12.5.0", ""} {
		r.jf.version = version
		if x := rows(); len(x) != 0 {
			t.Fatalf("server version %q: %+v", version, x)
		}
		if st := status(); st["remind"] != false || st["disagreements"] != float64(0) {
			t.Fatalf("server version %q: %v", version, st)
		}
	}

	// Playback contradicts the profile too. Once seen, the answer ageing
	// changes the row's forecast but brings no new reminder.
	r.jf.version = "12.4.0"
	if err := r.db.SaveObservation(diagnose.Observation{DeviceID: "box", Device: "Example", Client: capClient, ClientVersion: capVersion,
		ItemID: "i2", SourceID: "s-i2", Method: "Transcode", Reasons: []string{"VideoCodecNotSupported"}, LastSeen: r.now}); err != nil {
		t.Fatal(err)
	}
	hash := status()["hash"].(string)
	if resp, m := do(t, "POST", s.URL+"/api/v1/share/seen", "", `{"hash":"`+hash+`"}`); resp.StatusCode != 200 {
		t.Fatalf("seen: %d %v", resp.StatusCode, m)
	}
	r.jf.version = "12.5.0"
	if x := rows(); len(x) != 1 || x[0].Forecast != share.Unknown || x[0].Matches != share.MatchContradicts {
		t.Fatalf("aged answer beside playback: %+v", x)
	}
	if st := status(); st["remind"] != false || st["disagreements"] != float64(1) || st["hash"] != hash {
		t.Fatalf("aged answer beside playback: %v", st)
	}
}

// A read token reads the report and the status; only the owner changes the
// setting or marks the report seen.
func TestShareRoles(t *testing.T) {
	_, routes := New(Config{}).routes()
	want := map[string]string{"GET /api/v1/settings/sharing": roleRead, "PUT /api/v1/settings/sharing": roleOwner,
		"GET /api/v1/share/report": roleRead, "GET /api/v1/share/status": roleRead, "POST /api/v1/share/seen": roleOwner}
	for _, rt := range routes {
		if r, ok := want[rt.Pattern]; ok && rt.Role != r {
			t.Errorf("%s: role %s, want %s", rt.Pattern, rt.Role, r)
		}
		delete(want, rt.Pattern)
	}
	for p := range want {
		t.Errorf("%s is not registered", p)
	}
}

// The issue form the link opens has a required field for each value the
// link fills in (GitHub fills a field by its id), a required JSON box, an
// optional note and a required CC0 dedication; the manual form stays.
func TestShareIssueForm(t *testing.T) {
	dir := filepath.Join("..", "..", ".github", "ISSUE_TEMPLATE")
	if _, err := os.Stat(filepath.Join(dir, "device-result.yml")); err != nil {
		t.Fatalf("the manual form is gone: %v", err)
	}
	u, _ := url.Parse(ShareFormURL)
	b, err := os.ReadFile(filepath.Join(dir, u.Query().Get("template")))
	if err != nil {
		t.Fatalf("the form ShareFormURL names: %v", err)
	}
	fields := map[string]string{}
	for _, block := range strings.Split(string(b), "\n  - type: ")[1:] {
		kind, _, _ := strings.Cut(block, "\n")
		id := ""
		for _, line := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "id: "); ok {
				id = v
			}
		}
		fields[id] = kind + "\n" + block
	}
	required := func(id string) bool { return strings.Contains(fields[id], "required: true") }
	for _, id := range []string{"profile_id", "app", "app_version"} {
		if !strings.HasPrefix(fields[id], "input\n") || !required(id) {
			t.Errorf("field %s: not a required input", id)
		}
	}
	if f := fields["report"]; !strings.HasPrefix(f, "textarea\n") || !required("report") || !strings.Contains(f, "render: json") {
		t.Errorf("the report box: %q", f)
	}
	// The box is required, so a report attached in Note needs a word here.
	if f := fields["report"]; !strings.Contains(f, "If you attach the file in Note instead, write 'attached' here.") {
		t.Errorf("the report box does not say what to write when the file is attached: %q", f)
	}
	if f := fields["note"]; !strings.HasPrefix(f, "textarea\n") || required("note") || strings.Contains(f, "render:") {
		t.Errorf("the note: %q", f)
	}
	if f := fields["license"]; !strings.HasPrefix(f, "checkboxes\n") || !required("license") || !strings.Contains(f, "CC0-1.0") {
		t.Errorf("the CC0 dedication: %q", f)
	}
}
