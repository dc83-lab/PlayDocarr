package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// fakeDryRun is a Jellyfin that answers its version, one item and the dry run.
type fakeDryRun struct {
	mu       sync.Mutex
	version  string
	strm     map[string]bool // these items may not be asked about
	broken   bool            // the dry run fails
	requests int
	posts    []string // item IDs, in order
	body     map[string]any
	// deviceReads counts reads of the server's device record.
	deviceReads int
	noDevice    bool // the server has no record of the device (HTTP 404)
}

func (f *fakeDryRun) asked() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.posts, ",")
}

func (f *fakeDryRun) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func (f *fakeDryRun) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	switch {
	case r.Method == "GET" && r.URL.Path == "/System/Info":
		fmt.Fprintf(w, `{"ServerName":"example","Version":%q}`, f.version)
	case r.Method == "GET" && r.URL.Path == "/Items" && r.URL.Query().Get("Ids") == "":
		// The library: i1 is Dolby Vision profile 7, i2 plays by the rules, i3 is an AVI.
		file := func(id, container, video string) string {
			return fmt.Sprintf(`{"Id":%q,"Name":"Sample Film %s (2020)","Type":"Movie","MediaSources":[{"Id":"s-%s","Path":"/media/%s.%s","Container":%q,
				"MediaStreams":[{"Type":"Video","Codec":"hevc"%s},{"Type":"Audio","Codec":"ac3"}]}]}`, id, id, id, id, container, container, video)
		}
		fmt.Fprintf(w, `{"Items":[%s,%s,%s],"TotalRecordCount":3}`,
			file("i1", "mkv", `,"VideoRangeType":"DOVIWithEL","DvProfile":7,"ElPresentFlag":1,"DvBlSignalCompatibilityId":6`),
			file("i2", "mkv", `,"VideoRangeType":"SDR"`), file("i3", "avi", `,"VideoRangeType":"SDR"`))
	case r.Method == "GET" && r.URL.Path == "/Items":
		id, ext := r.URL.Query().Get("Ids"), ".mkv"
		if f.strm[id] {
			ext = ".strm"
		}
		fmt.Fprintf(w, `{"Items":[{"Id":%q,"Type":"Movie","MediaType":"Video","LocationType":"FileSystem","Path":"/media/a%s",
			"MediaSources":[{"Id":"s-%s","Path":"/media/a%s","Protocol":"File","MediaStreams":[{"Type":"Video"}]}]}]}`, id, ext, id, ext)
	case r.Method == "GET" && r.URL.Path == "/Devices/Info" && r.URL.Query().Get("id") != "":
		// The user the server last saw on the device answers for it.
		f.deviceReads++
		if f.noDevice {
			w.WriteHeader(404)
			return
		}
		fmt.Fprintf(w, `{"Id":%q,"LastUserId":"user-of-%s"}`, r.URL.Query().Get("id"), r.URL.Query().Get("id"))
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/PlaybackInfo"):
		id := strings.Split(r.URL.Path, "/")[2]
		f.posts = append(f.posts, id)
		b, _ := io.ReadAll(r.Body)
		f.body = nil
		json.Unmarshal(b, &f.body)
		if f.broken {
			http.Error(w, "no", 500)
			return
		}
		fmt.Fprintf(w, `{"MediaSources":[{"Id":"s-%s","SupportsTranscoding":true,"TranscodeReasons":["VideoCodecNotSupported"],
			"TranscodingUrl":"/videos/x/master.m3u8?VideoCodec=h264&AudioCodec=aac"}]}`, id)
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, 404)
	}
}

// runningFixer is a fix worker of which only the status and the records are
// asked; it has fixed nothing unless a test gives it records.
type runningFixer struct {
	Fixer
	running *fixqueue.Running
	recs    []fixqueue.Record
}

func (f *runningFixer) Status() fixqueue.Status { return fixqueue.Status{On: true, Running: f.running} }

func (f *runningFixer) Records() ([]fixqueue.Record, error) { return f.recs, nil }

const forecastBitrate = 80_000_000

type forecastRig struct {
	t     *testing.T
	jf    *fakeDryRun
	db    *store.Store
	fixes *runningFixer
	cfg   Config
	api   *Server
	now   time.Time
	pid   string
}

// newForecastRig is a server inside the default work window (01:00-07:00) with
// one forecast-ready player and a report of the items i1 and i2.
func newForecastRig(t *testing.T) *forecastRig {
	t.Helper()
	r := &forecastRig{t: t, now: time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC), pid: players.ID("box", capClient),
		jf: &fakeDryRun{version: "12.4.0", strm: map[string]bool{}}, fixes: &runningFixer{}}
	jf := httptest.NewServer(r.jf)
	t.Cleanup(jf.Close)
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r.db = db
	r.seen(capVersion)
	if err := db.SaveConfirmation(players.Confirmation{ID: r.pid, DeviceID: "box", Client: capClient,
		State: players.StateMine, OpensIn: players.OpensInApp, UpdatedAt: r.now}); err != nil {
		t.Fatal(err)
	}
	r.bind(capVersion, "a", "mkv")
	media := &Media{}
	media.Set(jellyfin.New(jf.URL, "k"), "jellyfin", jf.URL, "k", SourceSaved)
	r.cfg = Config{Media: media, Observed: db, Players: db, Forecasts: db, Reports: SQLReports{DB: db}, Fixes: r.fixes,
		ForecastEnv: "on", ForecastGap: 5 * time.Second, Now: func() time.Time { return r.now }}
	r.api = New(r.cfg)
	r.report("i1", "i2")
	return r
}

// seen records a play by this version of the app.
func (r *forecastRig) seen(version string) {
	r.t.Helper()
	if err := r.db.SaveObservation(diagnose.Observation{DeviceID: "box", Device: "Example", Client: capClient, ClientVersion: version,
		ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: r.now}); err != nil {
		r.t.Fatal(err)
	}
}

// bind binds a device report to the player, as a confirmed capture does.
func (r *forecastRig) bind(version, name, container string) players.ClientProfile {
	r.t.Helper()
	raw := fmt.Sprintf(`{"Name":%q,"MaxStreamingBitrate":%d,"DirectPlayProfiles":[{"Type":"Video","Container":%q}]}`, name, forecastBitrate, container)
	cp, ok := players.NewClientProfile("box", "Example", capClient, version, json.RawMessage(raw), r.now)
	if !ok {
		r.t.Fatal("no profile")
	}
	cp.Origin, cp.PlayerID, cp.Captured = players.OriginClientReport, r.pid, r.now
	r.save(cp)
	return cp
}

func (r *forecastRig) save(cp players.ClientProfile) {
	r.t.Helper()
	if err := r.db.SaveClientProfile(cp); err != nil {
		r.t.Fatal(err)
	}
}

func (r *forecastRig) report(items ...string) {
	r.t.Helper()
	rep := Report{ID: "r-" + strings.Join(items, "-"), CreatedAt: r.now}
	for _, id := range items {
		rep.Results = append(rep.Results, diagnose.Result{File: diagnose.File{ItemID: id, SourceID: "s-" + id, Title: "Sample Film (2020)"}})
	}
	if err := r.cfg.Reports.SaveReport(rep); err != nil {
		r.t.Fatal(err)
	}
}

// step takes one step and checks which items have been asked about since the start.
func (r *forecastRig) step(asked string) time.Duration {
	r.t.Helper()
	wait, err := r.api.ForecastStep(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	if got := r.jf.asked(); got != asked {
		r.t.Fatalf("asked about %q, want %q", got, asked)
	}
	return wait
}

// later moves the clock past the least time between two questions.
func (r *forecastRig) later() { r.now = r.now.Add(5 * time.Second) }

func (r *forecastRig) status() ForecastStatus {
	r.t.Helper()
	w := httptest.NewRecorder()
	r.api.Handler().ServeHTTP(w, localRequest("GET", "/api/v1/forecast/status", nil))
	var st ForecastStatus
	if err := json.Unmarshal(w.Body.Bytes(), &st); w.Code != 200 || err != nil {
		r.t.Fatalf("%d %s", w.Code, w.Body)
	}
	return st
}

func (r *forecastRig) waits(reason string) {
	r.t.Helper()
	if st := r.status(); st.Waiting == nil || st.Waiting.Reason != reason {
		r.t.Fatalf("waiting = %+v, want %s", st.Waiting, reason)
	}
}

func (r *forecastRig) stored() []diagnose.Forecast {
	r.t.Helper()
	all, err := r.db.Forecasts()
	if err != nil {
		r.t.Fatal(err)
	}
	return all
}

func TestForecastOffAsksNothing(t *testing.T) {
	r := newForecastRig(t)
	for name, change := range map[string]func(*Config){
		"off":      func(c *Config) { c.ForecastEnv = "off" },
		"no store": func(c *Config) { c.Forecasts = nil },
	} {
		cfg := r.cfg
		change(&cfg)
		r.api = New(cfg)
		r.step("")
		r.api.RunForecasts(context.Background(), t.Logf) // returns at once
		if n := r.jf.total(); n != 0 {
			t.Fatalf("%s: %d requests to the media server", name, n)
		}
		r.waits("off")
	}
}

func TestForecastOutsideTheWindowAsksNothing(t *testing.T) {
	r := newForecastRig(t)
	r.now = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	r.step("")
	if n := r.jf.total(); n != 0 {
		t.Fatalf("%d requests to the media server", n)
	}
	r.waits("outside_window")
	if next := r.status().Waiting.Next; next == nil || !next.Equal(time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("next = %v", next)
	}
}

func TestForecastStopsAtTheEndOfTheWindow(t *testing.T) {
	r := newForecastRig(t)
	r.now = time.Date(2026, 11, 30, 6, 59, 58, 0, time.UTC)
	r.step("i1")
	r.later()
	r.step("i1")
	r.waits("outside_window")
	r.now = time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	r.step("i1,i2")
}

func TestForecastPausesWhileAFixRuns(t *testing.T) {
	r := newForecastRig(t)
	r.fixes.running = &fixqueue.Running{ID: "x", Since: r.now}
	r.step("")
	if n := r.jf.total(); n != 0 {
		t.Fatalf("%d requests to the media server", n)
	}
	r.waits("fix_running")
	r.fixes.running = nil
	r.step("i1")
}

func TestForecastHonoursTheRateLimit(t *testing.T) {
	r := newForecastRig(t)
	if wait := r.step("i1"); wait != 5*time.Second {
		t.Fatalf("wait %v", wait)
	}
	before := r.jf.total()
	r.now = r.now.Add(3 * time.Second)
	if wait := r.step("i1"); wait != 2*time.Second || r.jf.total() != before {
		t.Fatalf("wait %v, %d more requests", wait, r.jf.total()-before)
	}
	r.now = r.now.Add(2 * time.Second)
	r.step("i1,i2")
}

func TestForecastSkipsWhatMayNotBeAsked(t *testing.T) {
	r := newForecastRig(t)
	r.jf.strm["i1"] = true
	r.step("")
	st := r.status()
	if st.Calls != 0 || st.Errors != 0 || len(st.Refused) != 1 || st.Refused[".strm items are probed remotely when asked about"] != 1 {
		t.Fatalf("%+v", st)
	}
	r.later()
	r.step("i2")
	// Left alone for the rest of the night, looked at again the next one.
	r.later()
	r.step("i2")
	r.waits("nothing_to_ask")
	r.now = r.now.Add(24 * time.Hour)
	r.jf.strm["i1"] = false
	r.step("i2,i1")
}

// The device id a session reports need not be the one the server filed the
// device under (an app may log in under one and play under another), so the
// user seen playing is asked as first, and the device record is not read.
func TestForecastAsksAsTheUserSeenPlaying(t *testing.T) {
	r := newForecastRig(t)
	if err := r.db.SaveObservation(diagnose.Observation{DeviceID: "box", UserID: "u-seen", Device: "Example", Client: capClient,
		ClientVersion: capVersion, ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: r.now}); err != nil {
		t.Fatal(err)
	}
	r.step("i1")
	if r.jf.body["UserId"] != "u-seen" || r.jf.deviceReads != 0 {
		t.Fatalf("asked as %v after %d device reads", r.jf.body["UserId"], r.jf.deviceReads)
	}
}

// A queue built before anyone was seen playing still asks as the user seen
// since: the user is read at each step, not when the job was queued.
func TestForecastAsksAsTheUserSeenSinceTheQueueWasBuilt(t *testing.T) {
	r := newForecastRig(t)
	r.step("i1")
	if r.jf.body["UserId"] != "user-of-box" {
		t.Fatalf("first ask: %v", r.jf.body["UserId"])
	}
	if err := r.db.SaveObservation(diagnose.Observation{DeviceID: "box", UserID: "u-later", Device: "Example", Client: capClient,
		ClientVersion: capVersion, ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: r.now}); err != nil {
		t.Fatal(err)
	}
	r.later()
	r.step("i1,i2")
	if r.jf.body["UserId"] != "u-later" {
		t.Fatalf("second ask: %v", r.jf.body["UserId"])
	}
}

// A player seen before plays named their user (an upgrade from a version that
// did not keep it), whose device the server has no record of: every file would
// fail the same way, so the runner asks about none of them, says a play is
// needed, and asks as the user named by the next play.
func TestForecastWaitsForAPlayWhenNoUserIsKnown(t *testing.T) {
	r := newForecastRig(t)
	r.jf.noDevice = true
	r.step("")
	r.waits("no_user")
	if st := r.status(); st.Pending != 0 || st.Calls != 0 || st.Errors != 0 || !strings.Contains(st.Waiting.Detail, "play anything") {
		t.Fatalf("%+v %+v", st, st.Waiting)
	}
	r.later()
	r.step("")
	r.waits("no_user")
	if r.jf.deviceReads != 1 {
		t.Fatalf("%d device reads, want 1: the other file was asked about too", r.jf.deviceReads)
	}
	if err := r.db.SaveObservation(diagnose.Observation{DeviceID: "box", UserID: "u-new", Device: "Example", Client: capClient,
		ClientVersion: capVersion, ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: r.now}); err != nil {
		t.Fatal(err)
	}
	r.later()
	r.step("i1")
	if r.jf.body["UserId"] != "u-new" {
		t.Fatalf("asked as %v", r.jf.body["UserId"])
	}
	r.later()
	r.step("i1,i2")
}

func TestForecastKeepsTheAnswerWithItsScenario(t *testing.T) {
	r := newForecastRig(t)
	r.step("i1")
	if r.jf.body["MaxStreamingBitrate"] != float64(forecastBitrate) || r.jf.body["AutoOpenLiveStream"] != false ||
		r.jf.body["UserId"] != "user-of-box" {
		t.Fatalf("body %v", r.jf.body)
	}
	all := r.stored()
	if len(all) != 1 {
		t.Fatalf("%+v", all)
	}
	f := all[0]
	want := diagnose.ForecastKey{ItemID: "i1", SourceID: "s-i1", PlayerID: r.pid, ProfileFingerprint: f.ProfileFingerprint,
		ClientVersion: capVersion, ServerVersion: "12.4.0", Scenario: "bitrate=80000000;lan=true"}
	if f.ForecastKey != want || f.ProfileFingerprint == "" || !f.Transcode || f.VideoCodec != "h264" || f.HDROutcome != diagnose.HDRSDR ||
		len(f.Reasons) != 1 || !f.Checked.Equal(r.now) {
		t.Fatalf("%+v", f)
	}
	st := r.status()
	if !st.On || st.EverySeconds != 5 || st.Waiting != nil || st.Pending != 1 || st.Calls != 1 || st.LastRun == nil || !st.LastRun.Equal(r.now) {
		t.Fatalf("%+v", st)
	}
	// A restart does not ask again for what is stored.
	r.api = New(r.cfg)
	r.later()
	r.step("i1,i2")
	r.later()
	r.step("i1,i2")
	r.waits("nothing_to_ask")
	// A newer report is taken up.
	r.now = r.now.Add(time.Minute)
	r.report("i2", "i3")
	r.step("i1,i2,i3")
}

func TestForecastFailureIsCountedAndNotRepeatedTheSameNight(t *testing.T) {
	r := newForecastRig(t)
	r.report("i1")
	r.now = r.now.Add(time.Minute)
	r.report("i9")
	r.jf.broken = true
	if _, err := r.api.ForecastStep(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	if st := r.status(); st.Calls != 1 || st.Errors != 1 || st.LastError == "" || len(r.stored()) != 0 {
		t.Fatalf("%+v", st)
	}
	r.later()
	r.step("i9")
	r.now = r.now.Add(24 * time.Hour)
	r.jf.broken = false
	r.step("i9,i9")
}

// A new profile, app version or server version makes new keys; the old
// answers stay stored and are used no more.
func TestForecastKeyChangesAreAskedAgain(t *testing.T) {
	for name, change := range map[string]func(r *forecastRig){
		"profile":        func(r *forecastRig) { r.bind(capVersion, "b", "mkv,mp4") },
		"app version":    func(r *forecastRig) { r.seen("0.21.0"); r.bind("0.21.0", "a", "mkv") },
		"server version": func(r *forecastRig) { r.jf.version = "12.5.0" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newForecastRig(t)
			r.step("i1")
			r.now = r.now.Add(time.Minute)
			change(r)
			r.step("i1,i1")
			r.later()
			r.step("i1,i1,i2")
			r.later()
			r.step("i1,i1,i2")
			_, url, _, _ := r.cfg.Media.snapshot()
			targets, err := r.api.forecastTargets(r.jf.version, url)
			if err != nil || len(targets) != 1 {
				t.Fatalf("%v %v", targets, err)
			}
			all := r.stored()
			now := currentForecasts(all, targets)
			if len(all) != 3 || len(now) != 2 {
				t.Fatalf("%d stored, %d current", len(all), len(now))
			}
			for _, f := range now {
				if f.ForecastKey != targets[0].keyFor(diagnose.File{ItemID: f.ItemID, SourceID: f.SourceID}) {
					t.Fatalf("%+v is not current", f)
				}
			}
		})
	}
}

// A file replaced under the same name keeps its ids: the new report's size
// makes it a new question, and the old answer is kept but no longer current.
func TestForecastAsksAgainAboutAReplacedFile(t *testing.T) {
	r := newForecastRig(t)
	r.step("i1")
	r.now = r.now.Add(time.Minute)
	rep := Report{ID: "r-replaced", CreatedAt: r.now}
	for _, f := range []diagnose.File{{ItemID: "i1", SourceID: "s-i1", Size: 2_000}, {ItemID: "i2", SourceID: "s-i2"}} {
		f.Title = "Sample Film (2020)"
		rep.Results = append(rep.Results, diagnose.Result{File: f})
	}
	if err := r.cfg.Reports.SaveReport(rep); err != nil {
		t.Fatal(err)
	}
	r.step("i1,i1")
	sizes := map[int64]bool{}
	for _, f := range r.stored() {
		if f.ItemID == "i1" {
			sizes[f.FileSize] = true
		}
	}
	if !sizes[0] || !sizes[2_000] || len(sizes) != 2 {
		t.Fatalf("answers for i1 by size: %v", sizes)
	}
}

// A file replaced by another of exactly the same size differs in its
// modification time: a new question, the old answer no longer current. The
// same file at the same time is never asked twice.
func TestForecastAsksAgainAboutASameSizeReplacement(t *testing.T) {
	r := newForecastRig(t)
	saveReport := func(id string, mtime int64) {
		t.Helper()
		rep := Report{ID: id, CreatedAt: r.now}
		for _, f := range []diagnose.File{{ItemID: "i1", SourceID: "s-i1", Size: 2_000, MTime: mtime}, {ItemID: "i2", SourceID: "s-i2"}} {
			f.Title = "Sample Film (2020)"
			rep.Results = append(rep.Results, diagnose.Result{File: f})
		}
		if err := r.cfg.Reports.SaveReport(rep); err != nil {
			t.Fatal(err)
		}
	}
	saveReport("r-first", 1_700_000_000)
	r.step("i1")
	r.later()
	r.step("i1,i2")
	// The same file at the same time, in a newer report: answered already.
	r.now = r.now.Add(time.Minute)
	saveReport("r-same", 1_700_000_000)
	r.step("i1,i2")
	// Replaced by a file of the same size: asked again.
	r.now = r.now.Add(time.Minute)
	saveReport("r-replaced", 1_700_000_500)
	r.step("i1,i2,i1")
	r.later()
	r.step("i1,i2,i1")

	times := map[int64]bool{}
	for _, f := range r.stored() {
		if f.ItemID == "i1" {
			times[f.FileMTime] = true
		}
	}
	if !times[1_700_000_000] || !times[1_700_000_500] || len(times) != 2 {
		t.Fatalf("answers for i1 by time: %v", times)
	}
	// Each answer is stored under its own file's key.
	_, url, _, _ := r.cfg.Media.snapshot()
	targets, err := r.api.forecastTargets(r.jf.version, url)
	if err != nil || len(targets) != 1 {
		t.Fatalf("%v %v", targets, err)
	}
	for _, mtime := range []int64{1_700_000_000, 1_700_000_500} {
		k := targets[0].keyFor(diagnose.File{ItemID: "i1", SourceID: "s-i1", Size: 2_000, MTime: mtime})
		if _, err := r.db.ForecastFor(k); err != nil {
			t.Fatalf("no answer under %+v: %v", k, err)
		}
	}
}

// The service reads each file's modification time itself, through the
// library root; a file the path rules refuse keeps 0 (matched on size alone,
// as before the time was part of the key).
func TestStampMTimesReadsTheFileThroughTheLibraryRoot(t *testing.T) {
	rig := newAnalysisRig(t, "")
	files := []diagnose.File{
		{ItemID: "i1", SourceID: "s1", Path: "/srv/media/mel film.mkv"},
		{ItemID: "i2", SourceID: "s2", Path: "/other/disk/elsewhere.mkv", MTime: 99}, // refused: outside the roots
		{ItemID: "i3", SourceID: "s3", Path: "/srv/media/gone.mkv"},                  // not there
		{ItemID: "i4", SourceID: "s4"},                                               // no path
	}
	rig.api.stampMTimes(files)
	if files[0].MTime != rigMTime.Unix() || files[1].MTime != 0 || files[2].MTime != 0 || files[3].MTime != 0 {
		t.Fatalf("%+v", files)
	}
	// Without a path rule nothing is read.
	(&Server{}).stampMTimes(files[3:])
	if files[3].MTime != 0 {
		t.Fatalf("%+v", files[3])
	}
}

func TestForecastIsNotAskedWithAProfileThatDoesNotDescribeThePlayer(t *testing.T) {
	for name, change := range map[string]func(r *forecastRig){
		"newer app": func(r *forecastRig) { r.seen("0.21.0") },
		"stale": func(r *forecastRig) {
			cp := r.bind(capVersion, "a", "mkv")
			cp.StaleReason = "a newer app version was observed"
			r.save(cp)
		},
		"accepts every file": func(r *forecastRig) { r.bind(capVersion, "open", "") },
		"not mine": func(r *forecastRig) {
			r.db.SaveConfirmation(players.Confirmation{ID: r.pid, DeviceID: "box", Client: capClient,
				State: players.StateNotMine, OpensIn: players.OpensInApp, UpdatedAt: r.now})
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newForecastRig(t)
			r.now = r.now.Add(time.Minute)
			change(r)
			r.step("")
			if n := r.jf.total(); n != 0 {
				t.Fatalf("%d requests to the media server", n)
			}
			r.waits("no_player")
		})
	}
}

func TestForecastWaitsForAReportAndAMediaServer(t *testing.T) {
	r := newForecastRig(t)
	r.cfg.Reports = nil // the empty in-memory store
	r.api = New(r.cfg)
	r.waits("starting")
	r.step("")
	r.waits("no_report")
	r.cfg.Media = &Media{}
	r.api = New(r.cfg)
	r.step("")
	r.waits("no_media_server")
}

func TestRunForecastsStopsWithItsContext(t *testing.T) {
	r := newForecastRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.api.RunForecasts(ctx, t.Logf); close(done) }()
	for end := time.Now().Add(5 * time.Second); r.jf.asked() == ""; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nothing was asked")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
}

func TestForecastEnv(t *testing.T) {
	for _, c := range []struct {
		on, every string
		want      string
		gap       time.Duration
		bad       bool
	}{
		{"", "", "", 5 * time.Second, false},
		{"off", "", "off", 5 * time.Second, false},
		{"on", "1s", "on", time.Second, false},
		{"on", "2m", "on", 2 * time.Minute, false},
		{"on", "999ms", "", 0, true},
		{"on", "5", "", 0, true},
		{"off", "-5s", "", 0, true},
		{"yes", "", "", 0, true},
		{"ON", "", "", 0, true},
	} {
		fixed, gap, err := ForecastEnv(func(k string) string {
			return map[string]string{EnvForecast: c.on, EnvForecastEvery: c.every}[k]
		})
		if fixed != c.want || gap != c.gap || (err != nil) != c.bad {
			t.Errorf("%q %q: %v %v %v", c.on, c.every, fixed, gap, err)
		}
	}
}

func TestLocalAddress(t *testing.T) {
	for addr, want := range map[string]bool{
		"http://192.0.2.10:8096":          false, // a documentation address: not private
		"http://10.0.0.5:8096":            true,
		"http://127.0.0.1:8096":           true,
		"http://[fd00::5]:8096":           true,
		"http://jellyfin:8096":            true,
		"http://media.local:8096":         true,
		"http://media.home.arpa":          true,
		"https://media.example.com":       false,
		"https://local.example.com/media": false,
		"":                                false,
		"http://%zz":                      false,
	} {
		if got := localAddress(addr); got != want {
			t.Errorf("%q: %v", addr, got)
		}
	}
}
