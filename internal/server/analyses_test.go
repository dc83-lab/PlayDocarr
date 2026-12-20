package server

import (
	"bytes"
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

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/dovi"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/libpath"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// fakeReader stands in for the media tools: it answers by file name and
// records every path it was handed.
type fakeReader struct {
	mu    sync.Mutex
	paths []string
}

func (f *fakeReader) analyse(_ context.Context, media, _ string) (dovi.Summary, error) {
	f.mu.Lock()
	f.paths = append(f.paths, media)
	f.mu.Unlock()
	if strings.Contains(filepath.Base(media), "fel") {
		return dovi.Summary{Frames: 100, Profile: 7, Layer: dovi.LayerFEL}, nil
	}
	return dovi.Summary{Frames: 100, Profile: 7, Layer: dovi.LayerMEL}, nil
}

// hdr10Plus counts 120 HDR10+ messages in a file whose name has "plus" in
// it, none in any other.
func (f *fakeReader) hdr10Plus(_ context.Context, media string) (hevc.Digest, error) {
	f.mu.Lock()
	f.paths = append(f.paths, media)
	f.mu.Unlock()
	d := hevc.Digest{Units: 10, SEIMessages: 2}
	if strings.Contains(strings.ToLower(filepath.Base(media)), "plus") {
		d.HDR10Plus = 120
	}
	return d, nil
}

// remux probes a file for the remux fix: a file whose name has "data" in it
// carries a data stream the copy would drop; any other can be remuxed.
func (f *fakeReader) remux(_ context.Context, media string) (string, error) {
	f.mu.Lock()
	f.paths = append(f.paths, media)
	f.mu.Unlock()
	if strings.Contains(strings.ToLower(filepath.Base(media)), "data") {
		return "stream 2 is of type data; the copy would drop it", nil
	}
	return "", nil
}

// audio probes a file for the added audio track: a file whose name has
// "cover" in it carries a cover image the copy cannot keep; any other can
// take the track.
func (f *fakeReader) audio(_ context.Context, media string) (string, error) {
	f.mu.Lock()
	f.paths = append(f.paths, media)
	f.mu.Unlock()
	if strings.Contains(strings.ToLower(filepath.Base(media)), "cover") {
		return "stream 3 is a cover image; carrying one beside an added track is not proved in this version", nil
	}
	return "", nil
}

// subtitle probes a file for the SRT sidecar: a file whose name has "twice"
// in it has two styled tracks and none shown by default, so it needs a track
// named; any other can be converted.
func (f *fakeReader) subtitle(_ context.Context, media string, track *diagnose.SubtitleTrack) (string, error) {
	f.mu.Lock()
	f.paths = append(f.paths, media)
	f.mu.Unlock()
	if track == nil && strings.Contains(strings.ToLower(filepath.Base(media)), "twice") {
		return "the file has 2 ASS/SSA subtitle tracks and none is shown by default, so which one to convert is not known", nil
	}
	return "", nil
}

func (f *fakeReader) Paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

// rigMTime is the modification time of every file in a rig's library.
var rigMTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

type analysisRig struct {
	url    string
	root   string
	reader *fakeReader
	fixes  *fixqueue.Worker
	api    *Server
}

// newAnalysisRig serves the API with a real worker and database over a temp
// library: two profile 7 files inside the root, one outside it, one file
// that plays directly.
func newAnalysisRig(t *testing.T, token string) *analysisRig {
	t.Helper()
	return newRigWithFixes(t, token, nil)
}

// newRigWithFixes adds a fix worker that runs fixRun when fixRun is set; the
// work window is open all day so a test never waits for the night.
func newRigWithFixes(t *testing.T, token string, fixRun fixqueue.Runner, change ...func(*Config)) *analysisRig {
	t.Helper()
	return newRigWithFixWorker(t, token, fixRun, nil, change...)
}

// newRigWithFixWorker is newRigWithFixes with a change to the fix worker's
// configuration (a journal and a swapper, for example) before it starts.
func newRigWithFixWorker(t *testing.T, token string, fixRun fixqueue.Runner, fixChange func(*fixqueue.Config, *store.Store),
	change ...func(*Config)) *analysisRig {
	t.Helper()
	return newRigLayout(t, rigLayout{}, token, fixRun, fixChange, change...)
}

// rigLayout names a rig's directories and the media server's paths and
// titles; the zero value is the usual rig.
type rigLayout struct {
	dir    string                   // a directory under the test's own, holding everything ("" = none)
	prefix string                   // the media server's path of the library ("" = /srv/media)
	title  func(name string) string // the media server's title of a file (nil = its name)
}

// newRigLayout is newRigWithFixWorker over the named layout.
func newRigLayout(t *testing.T, layout rigLayout, token string, fixRun fixqueue.Runner, fixChange func(*fixqueue.Config, *store.Store),
	change ...func(*Config)) *analysisRig {
	t.Helper()
	dir := t.TempDir()
	if layout.dir != "" {
		dir = filepath.Join(dir, layout.dir)
	}
	prefix, outside := "/srv/media", "/other/disk"
	if layout.prefix != "" {
		prefix, outside = layout.prefix, layout.prefix+"-outside"
	}
	title := layout.title
	if title == nil {
		title = func(name string) string { return name }
	}
	root := filepath.Join(dir, "library")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"mel film.mkv", "fel film.mkv", "plain.mkv"} {
		if err := os.WriteFile(filepath.Join(root, n), []byte("media "+n), 0o644); err != nil {
			t.Fatal(err)
		}
		// A known modification time, part of a stored answer's key (saveAnswer).
		if err := os.Chtimes(filepath.Join(root, n), rigMTime, rigMTime); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(filepath.Join(dir, "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	pm, err := libpath.ParsePathMap(prefix + "=" + root)
	if err != nil {
		t.Fatal(err)
	}
	reader := &fakeReader{}
	w := analysis.New(analysis.Config{Store: db, Analyse: reader.analyse, AnalyseHDR10Plus: reader.hdr10Plus, AnalyseRemux: reader.remux,
		AnalyseAudio: reader.audio, AnalyseSubtitle: reader.subtitle,
		Playing: func(context.Context) ([]diagnose.Observation, error) { return nil, nil },
		PathMap: pm, Roots: []string{root}, Scratch: filepath.Join(dir, "scratch"), ToolsReady: true, Logf: t.Logf})
	if !w.On() {
		t.Fatalf("worker off: %+v", w.Status().Off)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); w.Run(ctx) }()

	p7 := func(id, name string) diagnose.File {
		return diagnose.File{ItemID: "i" + id, SourceID: id, Title: title(name), Path: prefix + "/" + name, Container: "mkv",
			Video: &diagnose.Video{Codec: "hevc", DVProfile: 7, DVEnhancementLayer: true}, Audio: []diagnose.Audio{{Codec: "ac3"}}}
	}
	lib := fakeLib{[]diagnose.File{
		p7("s-mel", "mel film.mkv"), p7("s-fel", "fel film.mkv"),
		{ItemID: "iout", SourceID: "s-out", Title: title("elsewhere"), Path: outside + "/elsewhere.mkv", Container: "mkv",
			Video: &diagnose.Video{Codec: "hevc", DVProfile: 7}, Audio: []diagnose.Audio{{Codec: "ac3"}}},
		{ItemID: "iplain", SourceID: "s-plain", Title: title("plain"), Path: prefix + "/plain.mkv", Container: "mkv",
			Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3"}}},
	}}
	cfg := Config{Library: lib, Profiles: []diagnose.Profile{prof}, Token: token, Version: "test", LibraryRoots: []string{root},
		Analysis: w, Forecasts: db, Tools: []tools.Status{{Name: "ffmpeg", Found: true, Path: "/opt/secret/ffmpeg", Version: "ffmpeg version 7.1"}}}
	var api *Server
	var fw *fixqueue.Worker
	fixStopped := make(chan struct{})
	if fixRun != nil {
		fc := fixqueue.Config{Store: db, Run: fixRun,
			Playing: func(context.Context) ([]diagnose.Observation, error) { return nil, nil },
			Locate:  w.Locate, Roots: []string{root}, Scratch: filepath.Join(dir, "scratch"),
			Work: func() (work.Settings, error) {
				ws, _, err := api.WorkSettings()
				return ws, err
			},
			Placement: func(r string) (placement.Settings, error) {
				ps, _, err := api.PlacementSettings(r)
				return ps, err
			},
			ToolsReady: true, RemuxOn: true, AudioOn: true, AudioEncoderReady: true, SRTOn: true, Logf: t.Logf}
		if fixChange != nil {
			fixChange(&fc, db)
		}
		fw = fixqueue.New(fc)
		cfg.Fixes = fw
		go func() { defer close(fixStopped); fw.Run(ctx) }()
	} else {
		close(fixStopped)
	}
	for _, c := range change {
		c(&cfg)
	}
	api = New(cfg)
	s := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		s.Close()
		cancel()
		<-stopped
		<-fixStopped
		db.Close()
	})
	return &analysisRig{url: s.URL, root: root, reader: reader, fixes: fw, api: api}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func mustString(v any) string { return string(mustJSON(v)) }

func remedies(t *testing.T, rep map[string]any) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, x := range rep["results"].([]any) {
		r := x.(map[string]any)
		id := r["file"].(map[string]any)["source_id"].(string)
		for _, f := range r["findings"].([]any) {
			if fm := f.(map[string]any); fm["code"] == "dv_profile_7" {
				out[id] = fm["remedy"].(string)
			}
		}
	}
	return out
}

func waitDone(t *testing.T, url string, n int) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, m := do(t, "GET", url+"/api/v1/analyses", "", "")
		if c, _ := m["counts"].(map[string]any); c != nil && c["done"] == float64(n) {
			return m
		}
		if time.Now().After(deadline) {
			t.Fatalf("analyses not done: %v", m)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAnalysisRoundTripSettlesTheReport(t *testing.T) {
	rig := newAnalysisRig(t, "")
	_, first := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	before := remedies(t, first)
	for _, id := range []string{"s-mel", "s-fel", "s-out"} {
		if before[id] != diagnose.RemedyNeedsCheck {
			t.Fatalf("%s before analysis: %v", id, before)
		}
	}
	firstID := first["id"].(string)

	resp, q := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+firstID+`"}`)
	if resp.StatusCode != 200 || q["queued"] != float64(2) || q["already_analysed"] != float64(0) || q["report_id"] != firstID {
		t.Fatalf("queue: %d %v", resp.StatusCode, q)
	}
	ref := q["refused"].([]any)
	if len(ref) != 1 || ref[0].(map[string]any)["source_id"] != "s-out" || ref[0].(map[string]any)["reason"] == "" {
		t.Fatalf("the file outside the library roots must be refused with a reason: %v", ref)
	}
	list := waitDone(t, rig.url, 2)
	if wk := list["worker"].(map[string]any); wk["on"] != true {
		t.Fatalf("worker: %v", wk)
	}
	realRoot, err := filepath.EvalSymlinks(rig.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range rig.reader.Paths() {
		if !strings.HasPrefix(p, realRoot+string(filepath.Separator)) {
			t.Fatalf("the analyser was handed a path outside the root: %s", p)
		}
	}

	// The earlier report is not rewritten; a new one carries the answers.
	_, old := do(t, "GET", rig.url+"/api/v1/reports/"+firstID, "", "")
	if remedies(t, old)["s-mel"] != diagnose.RemedyNeedsCheck {
		t.Fatal("an earlier report was rewritten")
	}
	_, second := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	after := remedies(t, second)
	if after["s-mel"] != diagnose.RemedyLossless || after["s-fel"] != diagnose.RemedyLossy || after["s-out"] != diagnose.RemedyNeedsCheck {
		t.Fatalf("remedies after analysis: %v", after)
	}
	br := second["summary"].(map[string]any)["by_remedy"].(map[string]any)
	if br["lossless"] != float64(1) || br["lossy_needs_approval"] != float64(1) || br["needs_analysis"] != float64(1) {
		t.Fatalf("summary does not follow: %v", br)
	}
	if !strings.Contains(string(mustJSON(second)), "carries picture data") {
		t.Fatal("the reason from the analysis is not in the report")
	}

	// Asking again finds the results; named files come from the latest report.
	_, again := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+firstID+`"}`)
	if again["queued"] != float64(0) || again["already_analysed"] != float64(2) {
		t.Fatalf("second queue: %v", again)
	}
	_, named := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"source_ids":["s-mel","s-mel","s-plain","nope"]}`)
	if named["queued"] != float64(0) || named["already_analysed"] != float64(1) || named["report_id"] != second["id"] {
		t.Fatalf("named: %v", named)
	}
	codes := []string{}
	for _, r := range named["refused"].([]any) {
		codes = append(codes, r.(map[string]any)["code"].(string))
	}
	if strings.Join(codes, ",") != RefuseNotAnalysable+","+RefuseNotInReport {
		t.Fatalf("refusals: %v", named["refused"])
	}

	resp, del := do(t, "DELETE", rig.url+"/api/v1/analyses/queue", "", "")
	if resp.StatusCode != 200 || del["dropped"] != float64(0) {
		t.Fatalf("delete: %d %v", resp.StatusCode, del)
	}
	if c := waitDone(t, rig.url, 2)["counts"].(map[string]any); c["done"] != float64(2) {
		t.Fatalf("emptying the queue must keep results: %v", c)
	}
}

func TestAnalysisNeverAcceptsAPath(t *testing.T) {
	rig := newAnalysisRig(t, "")
	do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	outside := filepath.Join(t.TempDir(), "secret.mkv")
	os.WriteFile(outside, []byte("x"), 0o644)
	for _, body := range []string{
		`{"path":"` + outside + `"}`,
		`{"report_id":"x","path":"` + outside + `"}`,
		`{"source_ids":["s-mel"],"paths":["` + outside + `"]}`,
		`{}`, `{"source_ids":[]}`, `not json`,
	} {
		if resp, m := do(t, "POST", rig.url+"/api/v1/analyses", "", body); resp.StatusCode != 400 {
			t.Fatalf("%s = %d %v, want 400", body, resp.StatusCode, m)
		}
	}
	// A path given where a source id belongs is only a lookup key: not in the report, refused.
	_, m := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"source_ids":["`+outside+`","/srv/media/mel film.mkv"]}`)
	if m["queued"] != float64(0) || len(m["refused"].([]any)) != 2 {
		t.Fatalf("a path as a source id: %v", m)
	}
	if p := rig.reader.Paths(); len(p) != 0 {
		t.Fatalf("something was read: %v", p)
	}
	if resp, _ := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"nope"}`); resp.StatusCode != 404 {
		t.Fatalf("unknown report = %d, want 404", resp.StatusCode)
	}
	if resp, _ := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"nope","source_ids":["s-mel"]}`); resp.StatusCode != 404 {
		t.Fatalf("source ids of an unknown report = %d, want 404", resp.StatusCode)
	}
}

// Named files are judged against the report named with them (the one Library
// has open), not the server's latest.
func TestAnalysisSourceIDsOfANamedReport(t *testing.T) {
	rig := newAnalysisRig(t, "")
	_, first := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	_, latest := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	if first["id"] == latest["id"] {
		t.Fatalf("two reports, one id: %v", first["id"])
	}
	_, m := do(t, "POST", rig.url+"/api/v1/analyses", "", `{"report_id":"`+first["id"].(string)+`","source_ids":["s-mel","nope"]}`)
	if m["report_id"] != first["id"] || m["queued"] != float64(1) || len(m["refused"].([]any)) != 1 {
		t.Fatalf("judged against %v (want %v): %v", m["report_id"], first["id"], m)
	}
}

func TestAnalysisRoutesNeedTheToken(t *testing.T) {
	rig := newAnalysisRig(t, "secret")
	for _, c := range [][2]string{{"POST", "/api/v1/analyses"}, {"GET", "/api/v1/analyses"}, {"DELETE", "/api/v1/analyses/queue"}} {
		if resp, _ := do(t, c[0], rig.url+c[1], "", `{"report_id":"x"}`); resp.StatusCode != 401 {
			t.Fatalf("%s %s without a token = %d, want 401", c[0], c[1], resp.StatusCode)
		}
		if resp, _ := do(t, c[0], rig.url+c[1], "secret", `{"report_id":"x"}`); resp.StatusCode == 401 {
			t.Fatalf("%s %s with the token = 401", c[0], c[1])
		}
	}
}

func TestHealthReportsToolsAndWhyAnalysisIsOff(t *testing.T) {
	// No worker at all.
	s := srv("")
	defer s.Close()
	_, h := do(t, "GET", s.URL+"/api/v1/health", "", "")
	if a := h["analysis"].(map[string]any); a["on"] != false || mustString(a["off"]) != `["not_configured"]` {
		t.Fatalf("no worker: %v", a)
	}
	if h["writes_enabled"] != false || h["mode"] != "report-only" {
		t.Fatalf("%v", h)
	}
	if resp, _ := do(t, "POST", s.URL+"/api/v1/analyses", "", `{"report_id":"x"}`); resp.StatusCode != 503 {
		t.Fatalf("queue without a worker = %d, want 503", resp.StatusCode)
	}

	// A worker kept off by its configuration says every reason.
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	w := analysis.New(analysis.Config{Store: db, Disabled: true, Scratch: filepath.Join(dir, "scratch")})
	s2 := httptest.NewServer(New(Config{Library: fakeLib{}, Profiles: []diagnose.Profile{prof}, Analysis: w,
		Tools: []tools.Status{{Name: "ffmpeg", Path: "/opt/hidden/ffmpeg", Error: "ffmpeg not found"}, {Name: "dovi_tool", Found: true, Path: "/opt/hidden/dovi_tool", Version: "dovi_tool 2.3.4"}}}).Handler())
	defer s2.Close()
	_, h = do(t, "GET", s2.URL+"/api/v1/health", "", "")
	if a := h["analysis"].(map[string]any); a["on"] != false || mustString(a["off"]) != `["disabled","tools_missing","no_library_roots"]` {
		t.Fatalf("off reasons: %v", a)
	}
	raw := mustString(h)
	if !strings.Contains(raw, `"version":"dovi_tool 2.3.4"`) || !strings.Contains(raw, `"found":false`) {
		t.Fatalf("tools: %s", raw)
	}
	if strings.Contains(raw, "/opt/hidden") {
		t.Fatalf("the unauthenticated health answer names a path: %s", raw)
	}
	if h["writes_enabled"] != false || h["mode"] != "report-only" {
		t.Fatalf("%v", h)
	}
	_, l := do(t, "GET", s2.URL+"/api/v1/analyses", "", "")
	if wk := l["worker"].(map[string]any); wk["on"] != false || len(wk["off_reasons"].([]any)) != 3 {
		t.Fatalf("GET /analyses worker: %v", wk)
	}
	resp, m := do(t, "POST", s2.URL+"/api/v1/analyses", "", `{"report_id":"x"}`)
	if resp.StatusCode != 409 || m["error"] != "analysis_off" || len(m["off_reasons"].([]any)) != 3 {
		t.Fatalf("queue while off = %d %v, want 409 with reasons", resp.StatusCode, m)
	}
}

func TestPageAndSpecCarryFileAnalysis(t *testing.T) {
	s := srv("")
	defer s.Close()
	for path, wants := range map[string][]string{
		"/": {"app.js", "icon.svg", "#/activity", "#/devices", "#/settings"},
		"/app.js": {"Lossless fix", "Lossy — needs your approval", "/analyses/queue", "someone is watching", "await loadJobs(); if (gen === routeGen) panels();", "fixPanel(rep)", "/filesystem-probes", "Check again", "Read-only mode", "How to turn it on", "/observations", "installation", "/fixes/queue", "/confirm", "It played directly", "read-write",
			"evidenceHTML(x.evidence)", "Jellyfin's forecast", "Seen on your device", "General rules only", "HDR drops to SDR", "regressionHTML(x.regression, undoable(x))", "Copy plays worse",
			"Jellyfin 12 no longer passes an app's device profile in its session, so Doctor reads the report the app itself sends.",
			"Read this app's device report", "Yes, use this report", "await captureBoxes();", "/profile-capture", "'/confirm', {method: 'POST', json: {model:",
			"'/fixes/preview?source_id='", "previewHTML(", "Copy name:", "Plays by default:", "scanHTML(x)", "x.tile_note",
			"Undo this fix", "'/undo', {method: 'POST'}", "Yes, undo this fix", "Keep the copy", "The original is untouched", "until a retention purge you start deletes it",
			"${x.regression ? undoHTML(x) : ''}", "+ undoHTML(x) + origHTML(x) + origClosed(x) + problemHTML(x);", "wireUndo(FIXROWS, again)", "Copy undone"},
		// Dark is the default theme since the v1 visual system; light is the media-query override.
		"/app.css":  {"prefers-color-scheme: light", "--base:", "Instrument Serif"},
		"/icon.svg": {"<svg", "CC0-1.0"},
		"/api/v1/openapi.yaml": {"/analyses:", "/analyses/queue:", "lossy_needs_approval", "A path is never", "/fixes:", "/fixes/{id}/confirm:", "/fixes/preview:",
			"    Evidence:\n", "    Regression:\n", "copy_format_not_supported", "#/components/schemas/Evidence", "#/components/schemas/Regression", "tile_note:", "grouping_forecast:", "source_order"},
	} {
		resp, err := http.Get(s.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		buf := new(bytes.Buffer)
		buf.ReadFrom(resp.Body)
		resp.Body.Close()
		for _, want := range wants {
			if !strings.Contains(buf.String(), want) {
				t.Fatalf("%s does not contain %q", path, want)
			}
		}
	}
}
