package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/profilereport"
	"github.com/dc83-lab/playdocarr/internal/store"
)

const (
	capClient  = "Jellyfin for Android TV"
	capVersion = "0.20.1"
	capModel   = "Example TV Box"
)

// fakeLogs is a Jellyfin that has only a log folder.
type fakeLogs struct {
	mu       sync.Mutex
	files    []mediaserver.LogFile
	body     map[string]string
	broken   map[string]bool // reading this file fails
	requests int
	onList   func()
}

func (f *fakeLogs) put(name, body string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lf := mediaserver.LogFile{Name: name, Created: at, Modified: at, Size: int64(len(body))}
	f.body[name] = body
	for i := range f.files {
		if f.files[i].Name == name {
			lf.Created = f.files[i].Created
			f.files[i] = lf
			return
		}
	}
	f.files = append(f.files, lf)
}

func (f *fakeLogs) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func (f *fakeLogs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	switch {
	case r.Method == "GET" && r.URL.Path == "/System/Logs":
		rows := []map[string]any{}
		for _, x := range f.files {
			rows = append(rows, map[string]any{"Name": x.Name, "DateCreated": x.Created, "DateModified": x.Modified, "Size": x.Size})
		}
		json.NewEncoder(w).Encode(rows)
		if f.onList != nil {
			f.onList()
		}
	case r.Method == "GET" && r.URL.Path == "/System/Logs/Log" && !f.broken[r.URL.Query().Get("name")]:
		w.Write([]byte(f.body[r.URL.Query().Get("name")]))
	default:
		http.Error(w, "no", 500)
	}
}

type captureRig struct {
	t    *testing.T
	logs *fakeLogs
	db   *store.Store
	api  *Server
	url  string // the player's capture endpoint
	now  time.Time
	pid  string
}

func newCaptureRig(t *testing.T) *captureRig {
	t.Helper()
	r := &captureRig{t: t, now: time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC),
		logs: &fakeLogs{body: map[string]string{}, broken: map[string]bool{}}}
	// An upload from before the window, and the server's own log.
	r.logs.put("upload_old.log", report(t), r.now.Add(-time.Hour))
	r.logs.put("log_20261130.log", "server log", r.now)
	jf := httptest.NewServer(r.logs)
	t.Cleanup(jf.Close)
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r.db = db
	for _, dev := range []string{"box", "other"} {
		if err := db.SaveObservation(diagnose.Observation{DeviceID: dev, Device: "Example", Client: capClient, ClientVersion: capVersion,
			ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: r.now.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		r.confirm(dev, players.StateMine, players.OpensInApp)
	}
	r.pid = players.ID("box", capClient)
	media := &Media{}
	media.Set(jellyfin.New(jf.URL, "k"), "jellyfin", jf.URL, "k", SourceSaved)
	r.api = New(Config{Media: media, Observed: db, Players: db, Captures: db, Now: func() time.Time { return r.now }})
	s := httptest.NewServer(r.api.Handler())
	t.Cleanup(s.Close)
	r.url = s.URL + "/api/v1/players/" + r.pid + "/profile-capture"
	return r
}

func (r *captureRig) confirm(dev, state, opens string) {
	r.t.Helper()
	if err := r.db.SaveConfirmation(players.Confirmation{ID: players.ID(dev, capClient), DeviceID: dev, Client: capClient,
		State: state, OpensIn: opens, UpdatedAt: r.now}); err != nil {
		r.t.Fatal(err)
	}
}

func report(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../profilereport/testdata/report.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (r *captureRig) want(method, url, body string, code int, key, val string) map[string]any {
	r.t.Helper()
	resp, m := do(r.t, method, url, "", body)
	if resp.StatusCode != code || m[key] != val {
		r.t.Fatalf("%s %s = %d %v, want %d with %s=%s", method, url, resp.StatusCode, m, code, key, val)
	}
	return m
}

func (r *captureRig) open() {
	r.t.Helper()
	r.want("POST", r.url, "", 201, "state", "waiting")
}

// upload puts a file in the log folder a little later and lets serve look.
func (r *captureRig) upload(name, body string) {
	r.t.Helper()
	r.now = r.now.Add(15 * time.Second)
	r.logs.put(name, body, r.now)
	r.poll()
}

func (r *captureRig) poll() {
	r.t.Helper()
	if err := r.api.PollCaptures(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *captureRig) state(want, note string) map[string]any {
	r.t.Helper()
	m := r.want("GET", r.url, "", 200, "state", want)
	if !strings.Contains(m["note"].(string), note) {
		r.t.Fatalf("note %q, want it to say %q", m["note"], note)
	}
	return m
}

func (r *captureRig) bound() []players.ClientProfile {
	r.t.Helper()
	cps, err := r.db.ClientProfiles(true)
	if err != nil {
		r.t.Fatal(err)
	}
	return cps
}

func TestCaptureOneReportIsFoundAndConfirmed(t *testing.T) {
	r := newCaptureRig(t)
	r.want("GET", r.url, "", 404, "error", "no_capture")
	r.open()
	r.want("POST", r.url, "", 409, "error", "capture_open")
	r.want("POST", strings.Replace(r.url, r.pid, players.ID("other", capClient), 1), "", 409, "error", "capture_open")
	r.poll()
	r.state("waiting", "") // the upload from before the window does not count
	r.want("POST", r.url+"/confirm", `{"model":"`+capModel+`"}`, 409, "error", "not_found_yet")

	r.upload("upload_new.log", report(t))
	m := r.state("found", "")
	if m["model"] != capModel || m["client_version"] != capVersion || m["candidate_file"] != "upload_new.log" || m["baseline"] != nil {
		t.Fatalf("%v", m)
	}
	for _, bad := range []string{`{"model":"Another Box"}`, `{}`} {
		r.want("POST", r.url+"/confirm", bad, 409, "error", "wrong_model")
	}
	r.want("POST", r.url+"/confirm", `nope`, 400, "error", "bad_request")
	if len(r.bound()) != 0 {
		t.Fatal("a profile was stored without a confirmation")
	}
	r.want("POST", r.url+"/confirm", `{"model":"`+capModel+`"}`, 200, "state", "confirmed")

	rep, err := profilereport.Parse([]byte(report(t)))
	if err != nil {
		t.Fatal(err)
	}
	cps := r.bound()
	if len(cps) != 1 {
		t.Fatalf("%+v", cps)
	}
	cp := cps[0]
	if cp.Origin != players.OriginClientReport || cp.PlayerID != r.pid || cp.Model != capModel || cp.ServerCompat != rep.ServerCompat ||
		cp.Hash != rep.Fingerprint || string(cp.Profile) != string(rep.Profile) || !cp.Captured.Equal(r.now) || cp.ClientVersion != capVersion || cp.DeviceID != "box" {
		t.Fatalf("%+v", cp)
	}
	r.want("DELETE", r.url, "", 409, "error", "not_open")
	r.open() // a finished window makes room for the next
}

func TestCaptureTwoReportsAreAmbiguous(t *testing.T) {
	r := newCaptureRig(t)
	r.open()
	r.upload("upload_a.log", report(t))
	r.state("found", "")
	// The second arrives between two looks: confirming looks again first.
	r.logs.put("upload_b.log", report(t), r.now)
	r.want("POST", r.url+"/confirm", `{"model":"`+capModel+`"}`, 409, "error", "not_found_yet")
	r.state("ambiguous", "2 device reports")
	if len(r.bound()) != 0 {
		t.Fatal("an ambiguous window stored a profile")
	}
}

func TestCaptureRefusesFilesThatAreNotThisPlayersReport(t *testing.T) {
	full := report(t)
	for name, c := range map[string]struct{ body, note string }{
		"another document": {"just a log\n", profilereport.ErrNotAReport.Error()},
		"over the cap":     {strings.Repeat("a", mediaserver.MaxLogRead+1), "larger than"},
		"another app":      {strings.Replace(full, "client: "+capClient, "client: Another App", 1), "from Another App"},
		"another version":  {strings.Replace(full, "client_version: "+capVersion, "client_version: 0.21.0", 1), "0.21.0"},
		"no model":         {strings.Replace(full, "***Device model***", "***Device shape***", 1), "does not name the device model"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCaptureRig(t)
			r.open()
			r.upload("upload_x.log", c.body)
			r.state("invalid", c.note)
			r.want("POST", r.url+"/confirm", `{"model":"`+capModel+`"}`, 409, "error", "not_found_yet")
			// A good report still counts while the window is open.
			r.upload("upload_y.log", full)
			if m := r.state("found", ""); m["candidate_file"] != "upload_y.log" {
				t.Fatalf("%v", m)
			}
		})
	}
}

func TestCaptureReadsAFileAgainOnlyWhenItChanged(t *testing.T) {
	r := newCaptureRig(t)
	r.open()
	r.upload("upload_old.log", "half a rep") // the old name, written again
	r.state("invalid", "")
	n := r.logs.count()
	r.poll()
	if got := r.logs.count() - n; got != 1 {
		t.Fatalf("%d requests for an unchanged folder, want the listing only", got)
	}
	r.upload("upload_old.log", report(t))
	r.state("found", "")
}

func TestCaptureWithAnUnreadFileStaysAsItWas(t *testing.T) {
	r := newCaptureRig(t)
	r.open()
	r.logs.broken["upload_a.log"] = true
	r.logs.put("upload_a.log", report(t), r.now)
	r.logs.put("upload_b.log", report(t), r.now)
	if err := r.api.PollCaptures(context.Background()); err == nil {
		t.Fatal("want the read error")
	}
	r.state("waiting", "")
}

func TestCaptureExpiresAndThenAsksTheServerNothing(t *testing.T) {
	r := newCaptureRig(t)
	r.poll()
	if n := r.logs.count(); n != 0 {
		t.Fatalf("%d requests with no window open", n)
	}
	r.open()
	r.now = r.now.Add(captureWindow - time.Second)
	r.poll()
	r.state("waiting", "")
	r.now = r.now.Add(time.Second)
	n := r.logs.count()
	r.poll()
	r.state("expired", "Allow client log upload")
	if r.logs.count() != n {
		t.Fatal("the folder was read after the window closed")
	}
	r.want("DELETE", r.url, "", 409, "error", "not_open")
	// Without a poll the state is right as well.
	r.open()
	r.now = r.now.Add(captureWindow)
	r.state("expired", "no report arrived")
}

func TestCaptureCancelWinsOverALookInProgress(t *testing.T) {
	r := newCaptureRig(t)
	r.open()
	r.logs.put("upload_a.log", report(t), r.now)
	c, err := r.db.LatestCapture(r.pid)
	if err != nil {
		t.Fatal(err)
	}
	r.logs.onList = func() { // the user cancels while the listing is on its way
		c.State = players.CaptureCancelled
		if err := r.db.SaveCapture(c); err != nil {
			t.Error(err)
		}
	}
	r.poll()
	r.state("cancelled", "")

	r.logs.onList = nil
	r.now = r.now.Add(time.Second)
	r.open()
	r.want("DELETE", r.url, "", 200, "state", "cancelled")
	n := r.logs.count()
	r.poll()
	if r.logs.count() != n {
		t.Fatal("a cancelled window was polled")
	}
}

func TestCaptureOnlyForAConfirmedPlayerWhoseFilmsOpenInTheApp(t *testing.T) {
	r := newCaptureRig(t)
	r.want("POST", strings.Replace(r.url, r.pid, "nobody", 1), "", 404, "error", "not_found")
	for _, st := range []string{players.StateUnasked, players.StateNotMine} {
		r.confirm("box", st, players.OpensInApp)
		r.want("POST", r.url, "", 409, "error", "not_confirmed")
	}
	for _, o := range []string{players.OpensUnasked, players.OpensOtherApp, players.OpensVaries, players.OpensUnknown} {
		r.confirm("box", players.StateMine, o)
		r.want("POST", r.url, "", 409, "error", "not_in_app")
	}
	if n := r.logs.count(); n != 0 {
		t.Fatalf("%d requests for a refused window", n)
	}
	// A player that stops being the user's cannot be bound any more.
	r.confirm("box", players.StateMine, players.OpensInApp)
	r.open()
	r.upload("upload_a.log", report(t))
	r.confirm("box", players.StateNotMine, players.OpensInApp)
	r.want("POST", r.url+"/confirm", `{"model":"`+capModel+`"}`, 409, "error", "not_confirmed")
}

func TestCaptureNeedsTheSameServerWithAReadableLogFolder(t *testing.T) {
	r := newCaptureRig(t)
	r.open()
	lib, _, _, _ := r.api.cfg.Media.snapshot()
	r.api.cfg.Media.Set(lib, "jellyfin", "http://elsewhere.invalid", "k", SourceSaved)
	r.poll()
	r.state("cancelled", "connection changed")

	r.api.cfg.Media.Set(fakeLib{}, "plex", "", "k", SourceSaved)
	m := r.want("POST", r.url, "", 409, "error", "not_supported")
	if !strings.Contains(m["message"].(string), "not supported by this media server") {
		t.Fatalf("%v", m)
	}
	r.api.cfg.Media.Set(nil, "jellyfin", "", "", SourceNone)
	r.want("POST", r.url, "", 503, "error", "no_media_server")

	bare := httptest.NewServer(New(Config{Library: fakeLib{}}).Handler())
	defer bare.Close()
	r.want("POST", bare.URL+"/api/v1/players/x/profile-capture", "", 503, "error", "no_store")
}

func TestCaptureFoundReportIsNotTakenFromAnotherServerLater(t *testing.T) {
	r := newCaptureRig(t)
	r.open()
	r.upload("upload_a.log", report(t))
	r.now = r.now.Add(captureWindow)
	r.state("found", "")
	lib, url, _, _ := r.api.cfg.Media.snapshot()
	r.api.cfg.Media.Set(lib, "jellyfin", "http://elsewhere.invalid", "k", SourceSaved)
	r.want("POST", r.url+"/confirm", `{"model":"`+capModel+`"}`, 409, "error", "media_server_changed")
	r.api.cfg.Media.Set(lib, "jellyfin", url, "k", SourceSaved)
	r.logs.put("upload_a.log", strings.Replace(report(t), "`"+capModel+"`", "`Another Box`", 1), r.now)
	r.want("POST", r.url+"/confirm", `{"model":"`+capModel+`"}`, 409, "error", "report_changed")
	if len(r.bound()) != 0 {
		t.Fatal("a profile was stored")
	}
}
