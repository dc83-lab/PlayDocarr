package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/libpath"
	"github.com/dc83-lab/playdocarr/internal/store"
)

const (
	hookSecret   = "hook-secret-0123456789"
	hookServer   = "/media/movies/Example Film (2020)/Example Film (2020).mkv" // as the media server names it
	hookOther    = "/media/movies/Other Film (2021)/Other Film (2021).mkv"
	hookDownload = `{"eventType":"Download","movie":{"id":7,"folderPath":"/movies/Example Film (2020)"},` +
		`"movieFile":{"id":70,"relativePath":"Example Film (2020).mkv"},"isUpgrade":false,"downloadId":"ABC"}`
)

// hookAnalyser is an Analyser that records what it is asked to queue and
// locates a media-server path under /srv the way the worker's path map would.
type hookAnalyser struct {
	mu     sync.Mutex
	on     bool
	queued []string
	locate func(string) (string, error) // nil = "/srv" + the path
}

func (a *hookAnalyser) Status() analysis.Status { return analysis.Status{On: a.on} }
func (a *hookAnalyser) Enqueue(ts []analysis.Target) (analysis.EnqueueResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, t := range ts {
		a.queued = append(a.queued, t.SourceID)
	}
	return analysis.EnqueueResult{Queued: len(ts), Refused: []analysis.Refused{}}, nil
}
func (a *hookAnalyser) Result(string) (analysis.Record, bool, error) {
	return analysis.Record{}, false, nil
}
func (a *hookAnalyser) Records() ([]analysis.Record, error) { return nil, nil }
func (a *hookAnalyser) Stop() (int, error)                  { return 0, nil }
func (a *hookAnalyser) Locate(p string) (string, error) {
	if a.locate != nil {
		return a.locate(p)
	}
	return "/srv" + p, nil
}
func (a *hookAnalyser) got() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.queued...)
}

// hookEnv is a server that requires a sign-in, with a default device, two
// profile 7 films in the library, a Radarr whose import hint is on and one
// whose hint is off. The re-read is armed by hand.
type hookEnv struct {
	api    *httptest.Server
	s      *Server
	an     *hookAnalyser
	arms   int
	reread func()
}

func newHookEnv(t *testing.T, analysisOn bool) *hookEnv {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.CreateDevice(store.Device{Name: "Living room", ProfileID: prof.ID}, time.Now()); err != nil {
		t.Fatal(err)
	}
	p7 := func(id, path string) diagnose.File {
		return diagnose.File{ItemID: "i" + id, SourceID: id, Title: id, Path: path, Container: "mkv",
			Video: &diagnose.Video{Codec: "hevc", DVProfile: 7}, Audio: []diagnose.Audio{{Codec: "ac3"}}}
	}
	e := &hookEnv{an: &hookAnalyser{on: analysisOn}}
	e.s = New(Config{Library: fakeLib{[]diagnose.File{p7("s-new", hookServer), p7("s-old", hookOther)}},
		Profiles: []diagnose.Profile{prof}, Token: "owner-token", LoginRequired: true, Version: "test",
		Devices: db, Settings: db, Prefs: db, Analysis: e.an})
	e.s.arrHints.after = func(d time.Duration, f func()) {
		if d != DefaultHookDelay {
			t.Errorf("re-read armed after %v", d)
		}
		e.arms++
		e.reread = f
	}
	if err := e.s.saveDoc(SettingConnections, Connections{Arr: []ArrConnection{
		{ID: "r1", Kind: arr.KindRadarr, Name: "Radarr", URL: "http://radarr:7878", APIKey: "rk",
			PathMap: "/movies=/srv/media/movies", ImportHint: true, WebhookSecret: hookSecret},
		{ID: "r2", Kind: arr.KindRadarr, Name: "Radarr 4K", URL: "http://radarr4k:7878", APIKey: "rk2",
			PathMap: "/movies=/srv/media/movies", WebhookSecret: hookSecret},
	}}); err != nil {
		t.Fatal(err)
	}
	e.api = httptest.NewServer(e.s.Handler())
	t.Cleanup(e.api.Close)
	return e
}

func (e *hookEnv) post(t *testing.T, instance, user, pass, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", e.api.URL+"/api/v1/hooks/arr/"+instance, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if user != "" || pass != "" {
		req.SetBasicAuth(user, pass)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func (e *hookEnv) reports(t *testing.T) int {
	t.Helper()
	list, err := e.s.cfg.Reports.Reports(50)
	if err != nil {
		t.Fatal(err)
	}
	return len(list)
}

// The webhook needs the instance's own password, not a token; it answers 404
// while the hint is off or the instance is unknown, and 401 for a wrong
// username or password, which is the instance's last hint.
func TestArrWebhookAuthentication(t *testing.T) {
	e := newHookEnv(t, true)
	for _, c := range []struct {
		name, instance, user, pass string
		want                       int
	}{
		{"hint off", "r2", WebhookUsername, hookSecret, 404},
		{"unknown instance", "nope", WebhookUsername, hookSecret, 404},
		{"no credentials", "r1", "", "", 401},
		{"wrong password", "r1", WebhookUsername, hookSecret + "x", 401},
		{"wrong username", "r1", "admin", hookSecret, 401},
	} {
		resp := e.post(t, c.instance, c.user, c.pass, hookDownload)
		if resp.StatusCode != c.want {
			t.Errorf("%s: status %d, want %d", c.name, resp.StatusCode, c.want)
		}
		if c.want == 401 && !strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Basic ") {
			t.Errorf("%s: WWW-Authenticate %q", c.name, resp.Header.Get("WWW-Authenticate"))
		}
	}
	if h := e.s.arrHints.get("r1"); h == nil || h.OK || h.Code != HookWrongSecret || h.Event != "" {
		t.Fatalf("last hint %+v", h)
	}
	if e.s.arrHints.get("r2") != nil || e.arms != 0 {
		t.Fatalf("a refused call recorded a hint or armed a re-read: %+v, arms %d", e.s.arrHints.get("r2"), e.arms)
	}
	// The Basic password reaches nothing else.
	req, _ := http.NewRequest("GET", e.api.URL+"/api/v1/settings/connections", nil)
	req.SetBasicAuth(WebhookUsername, hookSecret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("the webhook password opened another route: %d", resp.StatusCode)
	}
	// Only the webhook address with one segment is open.
	for p, want := range map[string]bool{"/api/v1/hooks/arr/r1": true, "/api/v1/hooks/arr/": false,
		"/api/v1/hooks/arr/r1/x": false, "/api/v1/hooks/other/r1": false} {
		if hookPath(p) != want {
			t.Errorf("hookPath(%q) = %v", p, !want)
		}
	}
}

// Test answers 204 and is recorded; an event that is not a hint answers 204
// and does nothing; a body that is not JSON is 400.
func TestArrWebhookTestAndOtherEvents(t *testing.T) {
	e := newHookEnv(t, true)
	if resp := e.post(t, "r1", WebhookUsername, hookSecret, `{"eventType":"Test","movie":{"id":1}}`); resp.StatusCode != 204 {
		t.Fatalf("Test: status %d", resp.StatusCode)
	}
	h := e.s.arrHints.get("r1")
	if h == nil || !h.OK || h.Event != HookEventTest {
		t.Fatalf("last hint %+v", h)
	}
	at := h.At
	for _, ev := range []string{"Grab", "Rename", "MovieDelete", "Health", ""} {
		if resp := e.post(t, "r1", WebhookUsername, hookSecret, `{"eventType":"`+ev+`"}`); resp.StatusCode != 204 {
			t.Errorf("%q: status %d", ev, resp.StatusCode)
		}
	}
	if h := e.s.arrHints.get("r1"); h == nil || h.Event != HookEventTest || !h.At.Equal(at) || e.arms != 0 {
		t.Fatalf("an event that is not a hint was recorded or armed a re-read: %+v, arms %d", h, e.arms)
	}
	if resp := e.post(t, "r1", WebhookUsername, hookSecret, `not json`); resp.StatusCode != 400 {
		t.Fatalf("bad body: status %d", resp.StatusCode)
	}
	if h := e.s.arrHints.get("r1"); h == nil || h.OK || h.Code != HookBadRequest {
		t.Fatalf("last hint %+v", h)
	}
	big := `{"eventType":"Download","pad":"` + strings.Repeat("x", hookBodyMax) + `"}`
	if resp := e.post(t, "r1", WebhookUsername, hookSecret, big); resp.StatusCode != 413 {
		t.Fatalf("large body: status %d", resp.StatusCode)
	}
	if e.reports(t) != 0 || e.arms != 0 {
		t.Fatalf("reports %d, arms %d", e.reports(t), e.arms)
	}
}

// Two quick imports arm one re-read; it makes one report and queues the
// analysis of the imported file alone — the other profile 7 film waits for a
// person. Nothing reads the library before the wait ends.
func TestArrWebhookImportsScheduleOneRereadAndQueueTheImport(t *testing.T) {
	e := newHookEnv(t, true)
	second := `{"eventType":"Download","movie":{"id":7},"movieFile":{"id":71,` +
		`"path":"/movies/Example Film (2020)/Example Film (2020).mkv"},"isUpgrade":true}`
	for _, body := range []string{hookDownload, second} {
		if resp := e.post(t, "r1", WebhookUsername, hookSecret, body); resp.StatusCode != 202 {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	if e.arms != 1 || e.reports(t) != 0 {
		t.Fatalf("arms %d, reports %d before the wait ended", e.arms, e.reports(t))
	}
	if h := e.s.arrHints.get("r1"); h == nil || !h.OK || h.Event != HookEventDownload {
		t.Fatalf("last hint %+v", h)
	}
	e.reread()
	if n := e.reports(t); n != 1 {
		t.Fatalf("reports %d", n)
	}
	if got := e.an.got(); len(got) != 1 || got[0] != "s-new" {
		t.Fatalf("queued %v", got)
	}
	// The next import arms a new re-read.
	e.post(t, "r1", WebhookUsername, hookSecret, hookDownload)
	if e.arms != 2 {
		t.Fatalf("arms %d", e.arms)
	}

	// The settings page sees the last hint; no secret is in the answer.
	view, _ := json.Marshal(e.s.connectionsView(mustConns(t, e.s)))
	if !strings.Contains(string(view), `"last_hint":{"at":`) || !strings.Contains(string(view), `"event":"Download","ok":true`) ||
		strings.Contains(string(view), hookSecret) {
		t.Fatalf("%s", view)
	}
}

// With file analysis off the re-read still happens and nothing is queued; an
// import naming no file still reads the library again.
func TestArrWebhookQueuesNoAnalysisWhenItIsOff(t *testing.T) {
	e := newHookEnv(t, false)
	if resp := e.post(t, "r1", WebhookUsername, hookSecret, hookDownload); resp.StatusCode != 202 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	e.reread()
	if e.reports(t) != 1 || len(e.an.got()) != 0 {
		t.Fatalf("reports %d, queued %v", e.reports(t), e.an.got())
	}
	if resp := e.post(t, "r1", WebhookUsername, hookSecret, `{"eventType":"Download","movie":{"id":7}}`); resp.StatusCode != 202 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if h := e.s.arrHints.get("r1"); h == nil || h.OK || h.Code != HookNoFile || e.arms != 2 {
		t.Fatalf("last hint %+v, arms %d", h, e.arms)
	}
}

// The *arr's file: its full path, or its folder and relative path; Sonarr's
// episode file the same way, a Windows *arr with its own separator.
func TestArrWebhookFilePath(t *testing.T) {
	for body, want := range map[string]string{
		hookDownload: "/movies/Example Film (2020)/Example Film (2020).mkv",
		`{"series":{"path":"/tv/Show"},"episodeFile":{"relativePath":"Season 01/Show - S01E01.mkv"}}`:  "/tv/Show/Season 01/Show - S01E01.mkv",
		`{"series":{"path":"/tv/Show"},"episodeFile":{"path":"/tv/Show/Season 01/Show - S01E02.mkv"}}`: "/tv/Show/Season 01/Show - S01E02.mkv",
		`{"movie":{"folderPath":"D:\\Films\\Example\\"},"movieFile":{"relativePath":"Example.mkv"}}`:   `D:\Films\Example\Example.mkv`,
		`{"movie":{"folderPath":"/movies/Example"}}`:                                                   "",
		`{"series":{"path":"/tv/Show"},"episodeFile":{}}`:                                              "",
	} {
		var b hookBody
		if err := json.Unmarshal([]byte(body), &b); err != nil {
			t.Fatal(err)
		}
		if got := b.arrPath(); got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
}

// A library root reached through a symlink: the webhook's path and the
// re-read's path (the analysis worker's rule, libpath.Resolve) are the same
// resolved file, so the import is matched.
func TestArrWebhookPathMatchesThroughASymlinkedRoot(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "disk", "movies", "Example Film (2020)")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Example Film (2020).mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(base, "lib")
	if err := os.Symlink(filepath.Join(base, "disk"), lib); err != nil {
		t.Fatal(err)
	}
	e := newHookEnv(t, false)
	e.an.locate = func(p string) (string, error) {
		return libpath.Resolve(lib+strings.TrimPrefix(p, "/media"), []string{lib})
	}
	conns := mustConns(t, e.s)
	conns.Arr[0].PathMap = "/movies=" + lib + "/movies"
	if err := e.s.saveDoc(SettingConnections, conns); err != nil {
		t.Fatal(err)
	}
	if resp := e.post(t, "r1", WebhookUsername, hookSecret, hookDownload); resp.StatusCode != 202 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	pending := e.s.arrHints.take()
	local := e.s.localOf(hookServer)
	if local == "" || !pending[local] || len(pending) != 1 {
		t.Fatalf("pending %v, the re-read looks for %q", pending, local)
	}
}

func mustConns(t *testing.T, s *Server) Connections {
	t.Helper()
	c, err := s.Connections()
	if err != nil {
		t.Fatal(err)
	}
	return c
}
