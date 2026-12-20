package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/store"
)

type fakeLib struct{ files []diagnose.File }

func (f fakeLib) Files(context.Context) ([]diagnose.File, error) { return f.files, nil }

// Forecast makes the fake a server with a dry run (as Jellyfin), so the
// forecast switch weighs on its reports; it answers nothing: a rig that wants
// answers stores them, or uses a fake that gives them.
func (f fakeLib) Forecast(context.Context, mediaserver.ForecastRequest) (mediaserver.Forecast, error) {
	return mediaserver.Forecast{}, errors.New("this test library answers no forecast")
}

var prof = diagnose.Profile{ID: "p", Name: "P", Tier: 4, Source: "test", Containers: []string{"mkv"},
	VideoCodecs: []string{"hevc"}, DVProfiles: []int{8}, AudioCodecs: []string{"ac3"}}

func srv(token string) *httptest.Server {
	lib := fakeLib{[]diagnose.File{
		{Title: "ok", Container: "mkv", Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3"}}},
		{Title: "p7", Container: "mkv", Video: &diagnose.Video{Codec: "hevc", DVProfile: 7}},
	}}
	return httptest.NewServer(New(Config{Library: lib, Profiles: []diagnose.Profile{prof},
		LibraryRoots: []string{"/library"}, Token: token, Version: "test"}).Handler())
}

func do(t *testing.T, method, url, token, body string) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, url, bytes.NewBufferString(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	json.NewDecoder(resp.Body).Decode(&m)
	return resp, m
}

func TestReportRoundTrip(t *testing.T) {
	s := srv("")
	defer s.Close()
	resp, m := do(t, "POST", s.URL+"/api/v1/reports", "", `{"profile_id":"p"}`)
	if resp.StatusCode != 201 {
		t.Fatalf("status %d %v", resp.StatusCode, m)
	}
	results := m["results"].([]any)
	if results[0].(map[string]any)["file"].(map[string]any)["title"] != "p7" {
		t.Fatal("problem files must come first")
	}
	resp, got := do(t, "GET", s.URL+"/api/v1/reports/"+m["id"].(string), "", "")
	if resp.StatusCode != 200 || got["id"] != m["id"] {
		t.Fatal("stored report not returned")
	}
}

func TestReportsSurviveARestartWithTheDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	lib := fakeLib{[]diagnose.File{{Title: "p7", Container: "mkv", Video: &diagnose.Video{Codec: "hevc", DVProfile: 7}}}}
	start := func() (*httptest.Server, *store.Store) {
		db, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return httptest.NewServer(New(Config{Library: lib, Profiles: []diagnose.Profile{prof}, Reports: SQLReports{db}}).Handler()), db
	}
	s, db := start()
	_, m := do(t, "POST", s.URL+"/api/v1/reports", "", `{"profile_id":"p"}`)
	id := m["id"].(string)
	s.Close()
	db.Close()

	s, db = start()
	defer s.Close()
	defer db.Close()
	resp, got := do(t, "GET", s.URL+"/api/v1/reports/"+id, "", "")
	if resp.StatusCode != 200 || got["id"] != id || len(got["results"].([]any)) != 1 {
		t.Fatalf("report lost across restart: %d %v", resp.StatusCode, got)
	}
	_, list := do(t, "GET", s.URL+"/api/v1/reports", "", "")
	if len(list["reports"].([]any)) != 1 {
		t.Fatalf("%v", list)
	}
}

// A report stored before choices existed is served with every row's choice,
// computed on the way out: the same as diagnose.Choose of the stored row. A
// new report is answered with it too.
func TestReportRowsAreServedWithTheChoice(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p7 := diagnose.File{SourceID: "p7", Title: "p7", Container: "mkv", Video: &diagnose.Video{Codec: "hevc", DVProfile: 7},
		Audio: []diagnose.Audio{{Codec: "truehd"}}}
	ok := diagnose.File{SourceID: "ok", Title: "ok", Container: "mkv", Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3"}}}
	res, sum := diagnose.Report([]diagnose.File{p7, ok}, prof)
	if err := (SQLReports{db}).SaveReport(Report{ID: "old", CreatedAt: time.Now().UTC(), Profile: prof, Summary: sum, Results: res}); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(New(Config{Library: fakeLib{[]diagnose.File{p7, ok}}, Profiles: []diagnose.Profile{prof},
		Reports: SQLReports{db}}).Handler())
	defer s.Close()

	check := func(what string, m map[string]any, stored []diagnose.Result) {
		t.Helper()
		rows := m["results"].([]any)
		if len(rows) != len(stored) {
			t.Fatalf("%s: %d rows, stored %d", what, len(rows), len(stored))
		}
		for i, row := range rows {
			raw, _ := json.Marshal(row.(map[string]any)["choice"])
			var c diagnose.Choice
			if err := json.Unmarshal(raw, &c); err != nil {
				t.Fatal(err)
			}
			got, _ := json.Marshal(c)
			want, _ := json.Marshal(diagnose.Choose(stored[i]))
			if string(got) != string(want) {
				t.Errorf("%s row %d: choice %s, want %s", what, i, got, want)
			}
		}
	}
	resp, old := do(t, "GET", s.URL+"/api/v1/reports/old", "", "")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	check("stored report", old, res)
	first := old["results"].([]any)[0].(map[string]any)["choice"].(map[string]any)
	if rec := first["recommended"].(map[string]any); rec["class"] != diagnose.RouteNeedsAnalysis ||
		first["alternative"].(map[string]any)["class"] != diagnose.RouteKeep || len(first["also"].([]any)) != 1 {
		t.Fatalf("profile 7 with an unplayable audio track: %v", first)
	}

	resp, m := do(t, "POST", s.URL+"/api/v1/reports", "", `{"profile_id":"p"}`)
	if resp.StatusCode != 201 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	saved, err := (SQLReports{db}).Report(m["id"].(string))
	if err != nil || saved == nil {
		t.Fatal(err)
	}
	check("new report", m, saved.Results)
}

func TestUnknownProfileAndAuth(t *testing.T) {
	s := srv("secret")
	defer s.Close()
	if resp, _ := do(t, "POST", s.URL+"/api/v1/reports", "", `{"profile_id":"p"}`); resp.StatusCode != 401 {
		t.Fatalf("no token: want 401, got %d", resp.StatusCode)
	}
	if resp, _ := do(t, "POST", s.URL+"/api/v1/reports", "secret", `{"profile_id":"nope"}`); resp.StatusCode != 404 {
		t.Fatalf("want 404, got %d", resp.StatusCode)
	}
	if resp, _ := do(t, "GET", s.URL+"/api/v1/health", "", ""); resp.StatusCode != 200 {
		t.Fatal("health must not need a token")
	}
}

func TestProbeRefusesAnythingButALibraryRoot(t *testing.T) {
	s := srv("")
	defer s.Close()
	for _, dir := range []string{"/", "/etc", "/library/..", "/library/sub"} {
		if resp, _ := do(t, "POST", s.URL+"/api/v1/filesystem-probes", "", `{"dir":"`+dir+`"}`); resp.StatusCode != 403 {
			t.Fatalf("%s: want 403, got %d", dir, resp.StatusCode)
		}
	}
}

func TestHealthSaysWritesAreOff(t *testing.T) {
	s := srv("")
	defer s.Close()
	_, m := do(t, "GET", s.URL+"/api/v1/health", "", "")
	if m["writes_enabled"] != false || m["mode"] != "report-only" {
		t.Fatalf("%v", m)
	}
}

func TestUIAndSpecAreServed(t *testing.T) {
	s := srv("")
	defer s.Close()
	for path, want := range map[string]string{"/": "PlayDocarr", "/api/v1/openapi.yaml": "openapi: 3.1.0"} {
		resp, err := http.Get(s.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		buf := new(bytes.Buffer)
		buf.ReadFrom(resp.Body)
		resp.Body.Close()
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("%s does not contain %q", path, want)
		}
	}
}

type memObserved struct{ list []diagnose.Observation }

func (m *memObserved) SaveObservation(o diagnose.Observation) error {
	m.list = append(m.list, o)
	return nil
}
func (m *memObserved) Observations() ([]diagnose.Observation, error) { return m.list, nil }

type fakeWatcher struct{ obs []diagnose.Observation }

type fakeSessions mediaserver.Snapshot

func (f fakeSessions) Sessions(context.Context) (mediaserver.Snapshot, error) {
	return mediaserver.Snapshot(f), nil
}

func (f fakeWatcher) Playing(context.Context) ([]diagnose.Observation, error) { return f.obs, nil }

type fakeBusy struct {
	fakeLib
	fakeWatcher
	open []diagnose.Observation
}

func (f fakeBusy) Busy(context.Context) ([]diagnose.Observation, error) { return f.open, nil }

// Music is not in the video list, yet the server is in use.
func TestNowPlayingAsksForEveryOpenItemWhenTheServerCanTell(t *testing.T) {
	m := &Media{}
	m.Set(fakeBusy{open: []diagnose.Observation{{ItemID: "song"}}}, "", "u", "k", SourceSaved)
	if obs, err := m.NowPlaying(context.Background()); err != nil || len(obs) != 1 || obs[0].ItemID != "song" {
		t.Fatalf("an open music session must count as playing: %v %+v", err, obs)
	}
}

func TestNowPlayingIsAnErrorWhenTheServerCannotBeAsked(t *testing.T) {
	ctx := context.Background()
	m := &Media{}
	if _, err := m.NowPlaying(ctx); !errors.Is(err, ErrNoMediaServer) {
		t.Fatalf("no connection: %v", err)
	}
	if obs, err := m.Playing(ctx); err != nil || obs != nil {
		t.Fatalf("Playing keeps its lenient meaning: %v %v", obs, err)
	}
	m.Set(fakeLib{}, "", "u", "k", SourceSaved)
	if _, err := m.NowPlaying(ctx); !errors.Is(err, ErrCannotWatch) {
		t.Fatalf("a library that cannot report sessions: %v", err)
	}
	m.Set(struct {
		fakeLib
		fakeWatcher
	}{fakeWatcher: fakeWatcher{[]diagnose.Observation{{ItemID: "i"}}}}, "", "u", "k", SourceSaved)
	if obs, err := m.NowPlaying(ctx); err != nil || len(obs) != 1 {
		t.Fatalf("%v %v", obs, err)
	}
}

func TestObservedPlaybackOverridesTheForecastInAReport(t *testing.T) {
	lib := fakeLib{[]diagnose.File{{ItemID: "i", SourceID: "s", Title: "p7", Container: "mkv",
		Video: &diagnose.Video{Codec: "hevc", DVProfile: 7}}}}
	p := prof
	p.MatchClients = []string{"App"}
	mem := &memObserved{}
	// The watcher records one pass and stops with its context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var told []diagnose.Observation
	Watch(ctx, fakeSessions{Playing: []diagnose.Observation{
		{Client: "App", ClientVersion: "1", ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: time.Now()},
		{Client: "Another App", ClientVersion: "1", ItemID: "i", SourceID: "s", Method: "Transcode", LastSeen: time.Now()},
	}}, mem, time.Hour, t.Logf, func(o []diagnose.Observation) { told = o })
	if len(told) != 2 {
		t.Fatalf("the pass was not handed on: %v", told)
	}
	s := httptest.NewServer(New(Config{Library: lib, Profiles: []diagnose.Profile{p}, Observed: mem}).Handler())
	defer s.Close()
	_, m := do(t, "POST", s.URL+"/api/v1/reports", "", `{"profile_id":"p"}`)
	r := m["results"].([]any)[0].(map[string]any)
	if r["verdict"] != "unknown" {
		t.Fatalf("a file seen playing against the forecast must become unknown: %v", r)
	}
	for _, f := range r["findings"].([]any) {
		if a, _ := f.(map[string]any)["action"].(string); a != "" {
			t.Fatalf("an action survived: %v", f)
		}
	}
	resp, o := do(t, "GET", s.URL+"/api/v1/observations", "", "")
	if resp.StatusCode != 200 || o["watching"] != true || len(o["observations"].([]any)) != 2 {
		t.Fatalf("%d %v", resp.StatusCode, o)
	}
}

type memSettings map[string]string

func (m memSettings) SetSettings(kv map[string]string) error {
	for k, v := range kv {
		m[k] = v
	}
	return nil
}

func TestMediaServerCanBeSetFromTheAPIAndTheKeyIsNeverReturned(t *testing.T) {
	saved := memSettings{}
	connect := func(_ context.Context, kind, u, key string) (Library, string, error) {
		if key != "good-key" {
			return nil, "", errors.New("HTTP 401")
		}
		return fakeLib{[]diagnose.File{{Title: "one", Container: "mkv"}}}, "Home 10.0", nil
	}
	s := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}, Version: "test",
		Connect: connect, Settings: saved}).Handler())
	defer s.Close()

	// Nothing configured: the report says so, the settings say "none".
	if resp, _ := do(t, "POST", s.URL+"/api/v1/reports", "", `{"profile_id":"p"}`); resp.StatusCode != 503 {
		t.Fatalf("report without a media server = %d, want 503", resp.StatusCode)
	}
	_, m := do(t, "GET", s.URL+"/api/v1/settings", "", "")
	if ms := m["media_server"].(map[string]any); ms["source"] != SourceNone || ms["api_key_set"] != false {
		t.Fatalf("fresh settings = %v", ms)
	}

	// A refused key changes nothing and stores nothing.
	if resp, _ := do(t, "PUT", s.URL+"/api/v1/settings/media-server", "", `{"url":"http://media:8096","api_key":"bad"}`); resp.StatusCode != 422 {
		t.Fatalf("bad key = %d, want 422", resp.StatusCode)
	}
	if len(saved) != 0 {
		t.Fatalf("a refused key was stored: %v", saved)
	}
	for _, bad := range []string{`{"url":"media:8096","api_key":"good-key"}`, `{"url":"http://media:8096","api_key":""}`} {
		if resp, _ := do(t, "PUT", s.URL+"/api/v1/settings/media-server", "", bad); resp.StatusCode != 400 {
			t.Fatalf("%s = %d, want 400", bad, resp.StatusCode)
		}
	}

	// A good pair is stored, takes effect at once, and the key never comes back.
	resp, body := do(t, "PUT", s.URL+"/api/v1/settings/media-server", "", `{"url":"http://media:8096/","api_key":" good-key "}`)
	if resp.StatusCode != 200 || body["connected_to"] != "Home 10.0" {
		t.Fatalf("good key = %d %v", resp.StatusCode, body)
	}
	if saved[SettingMediaURL] != "http://media:8096" || saved[SettingMediaKey] != "good-key" {
		t.Fatalf("stored = %v", saved)
	}
	raw, _ := json.Marshal(body)
	_, m = do(t, "GET", s.URL+"/api/v1/settings", "", "")
	raw2, _ := json.Marshal(m)
	if strings.Contains(string(raw)+string(raw2), "good-key") {
		t.Fatal("the API returned the key")
	}
	if ms := m["media_server"].(map[string]any); ms["source"] != SourceSaved || ms["api_key_set"] != true {
		t.Fatalf("settings after save = %v", ms)
	}
	if resp, _ := do(t, "POST", s.URL+"/api/v1/reports", "", `{"profile_id":"p"}`); resp.StatusCode != 201 {
		t.Fatalf("report after connecting = %d, want 201", resp.StatusCode)
	}

	// An empty key keeps the saved one (changing only the address).
	if resp, _ := do(t, "PUT", s.URL+"/api/v1/settings/media-server", "", `{"url":"http://other:8096","api_key":""}`); resp.StatusCode != 200 {
		t.Fatalf("address-only change = %d, want 200", resp.StatusCode)
	}
	if saved[SettingMediaURL] != "http://other:8096" || saved[SettingMediaKey] != "good-key" {
		t.Fatalf("stored after address-only change = %v", saved)
	}
}

func TestSettingsNeedTheTokenAndAFixedConnectionIsNotEditable(t *testing.T) {
	s := srv("secret")
	defer s.Close()
	if resp, _ := do(t, "GET", s.URL+"/api/v1/settings", "", ""); resp.StatusCode != 401 {
		t.Fatalf("settings without a token = %d, want 401", resp.StatusCode)
	}
	if resp, _ := do(t, "PUT", s.URL+"/api/v1/settings/media-server", "secret", `{"url":"http://m:1","api_key":"k"}`); resp.StatusCode != 409 {
		t.Fatalf("PUT on a fixed connection = %d, want 409", resp.StatusCode)
	}
}

func TestSettingsListTheInstallationAndAnEmptyListIsNotNull(t *testing.T) {
	s := srv("")
	defer s.Close()
	if _, m := do(t, "GET", s.URL+"/api/v1/settings", "", ""); m["installation"] == nil {
		t.Fatalf("installation = null, want [] when nothing is configured: %v", m)
	}
	rows := []InstallSetting{{Env: "PLAYDOCARR_API_TOKEN", Secret: true, IsSet: true}, {Env: "PLAYDOCARR_LISTEN", Value: ":8080", Default: ":8080"}}
	s2 := httptest.NewServer(New(Config{Library: fakeLib{}, Profiles: []diagnose.Profile{prof}, Installation: rows, Version: "test"}).Handler())
	defer s2.Close()
	_, m := do(t, "GET", s2.URL+"/api/v1/settings", "", "")
	got, _ := m["installation"].([]any)
	if len(got) != 2 || got[0].(map[string]any)["secret"] != true || got[1].(map[string]any)["value"] != ":8080" {
		t.Fatalf("installation = %v", m["installation"])
	}
}
