package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// fakeRadarrLibrary is a Radarr with one film and its file; it counts the
// library reads.
func fakeRadarrLibrary(t *testing.T, key string, reads *atomic.Int32) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != key {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/v3/movie":
			reads.Add(1)
			io.WriteString(w, `[{"id":7,"title":"Example Film","path":"/movies/Example Film (2020)","hasFile":true,
				"movieFile":{"id":70,"path":"/movies/Example Film (2020)/Example Film (2020).mkv","relativePath":"Example Film (2020).mkv","size":1234}}]`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func reportServer(t *testing.T) *Server {
	t.Helper()
	lib := fakeLib{[]diagnose.File{{Title: "ok", Container: "mkv", Path: "/srv/media/movies/Example Film (2020)/Example Film (2020).mkv",
		Video: &diagnose.Video{Codec: "hevc"}, Audio: []diagnose.Audio{{Codec: "ac3"}}}}}
	return New(Config{Library: lib, Profiles: []diagnose.Profile{prof}, Version: "test"})
}

func TestAReportWithNoArrIsAsBefore(t *testing.T) {
	s := reportServer(t)
	rep, err := s.makeReport(context.Background(), &prof, nil)
	if err != nil || rep.ConnectionNotes != nil || s.ArrIndex() != nil {
		t.Fatalf("%v notes %v index %v", err, rep.ConnectionNotes, s.ArrIndex())
	}
	b, _ := json.Marshal(rep)
	if strings.Contains(string(b), "connection_notes") {
		t.Fatalf("a report without connectors names them: %s", b)
	}
}

func TestAReportReadsTheArrIndexAndNamesAnArrThatDidNotAnswer(t *testing.T) {
	s := reportServer(t)
	var reads atomic.Int32
	radarr := fakeRadarrLibrary(t, "rk", &reads)
	closed := httptest.NewServer(http.NotFoundHandler())
	gone := closed.URL
	closed.Close()
	s.saveDoc(SettingConnections, Connections{Arr: []ArrConnection{
		{ID: "r1", Kind: arr.KindRadarr, Name: "Radarr", URL: radarr, APIKey: "rk", PathMap: "/movies=/srv/media/movies"},
		{ID: "s1", Kind: arr.KindSonarr, Name: "Sonarr", URL: gone, APIKey: "sk"},
		{ID: "r2", Kind: arr.KindRadarr, Name: "Radarr 4K", URL: radarr, APIKey: "rk", PathMap: "relative=nope"},
	}})
	s.connChecks.set("r1", ConnectionCheck{OK: true, Version: "5.14.0"})

	rep, err := s.makeReport(context.Background(), &prof, nil)
	if err != nil {
		t.Fatalf("an *arr that does not answer failed the report: %v", err)
	}
	want := []ConnectionNote{
		{Connection: "r2", Kind: arr.KindRadarr, Code: CodeBadPathMap, Message: "Radarr (Radarr 4K) could not be read: bad_path_map"},
		{Connection: "s1", Kind: arr.KindSonarr, Code: arr.FailUnreachable, Message: "Sonarr could not be read: unreachable"},
	}
	if len(rep.ConnectionNotes) != 2 || rep.ConnectionNotes[0] != want[0] || rep.ConnectionNotes[1] != want[1] {
		t.Fatalf("notes %+v", rep.ConnectionNotes)
	}
	ix := s.ArrIndex()
	e, ok := ix.Lookup("/srv/media/movies/Example Film (2020)/Example Film (2020).mkv")
	if !ok || e.Instance != "r1" || e.ItemID != 7 || e.FileID != 70 || ix.Len() != 1 || reads.Load() != 1 {
		t.Fatalf("index %+v %v len %d reads %d", e, ok, ix.Len(), reads.Load())
	}
	// The last check of each connection says how the read went; a check
	// that answered keeps the version the last test read.
	if c := s.connChecks.get("r1"); c == nil || !c.OK || c.Version != "5.14.0" {
		t.Errorf("r1 check %+v", c)
	}
	if c := s.connChecks.get("s1"); c == nil || c.OK || c.Code != arr.FailUnreachable {
		t.Errorf("s1 check %+v", c)
	}
	if c := s.connChecks.get("r2"); c == nil || c.OK || c.Code != CodeBadPathMap {
		t.Errorf("r2 check %+v", c)
	}

	// The next read replaces the index; with every *arr removed it is gone.
	s.saveDoc(SettingConnections, Connections{})
	rep, err = s.makeReport(context.Background(), &prof, nil)
	if err != nil || rep.ConnectionNotes != nil || s.ArrIndex() != nil {
		t.Fatalf("%v %v %v", err, rep.ConnectionNotes, s.ArrIndex())
	}
}

func TestTheReportAPICarriesConnectionNotes(t *testing.T) {
	s := reportServer(t)
	s.saveDoc(SettingConnections, Connections{Arr: []ArrConnection{
		{ID: "r1", Kind: arr.KindRadarr, Name: "Radarr", URL: fakeRadarrLibrary(t, "rk", new(atomic.Int32)), APIKey: "wrong"},
	}})
	api := httptest.NewServer(s.Handler())
	defer api.Close()
	resp, m := do(t, "POST", api.URL+"/api/v1/reports", "", `{"profile_id":"p"}`)
	if resp.StatusCode != 201 {
		t.Fatalf("status %d %v", resp.StatusCode, m)
	}
	notes, _ := m["connection_notes"].([]any)
	if len(notes) != 1 || notes[0].(map[string]any)["message"] != "Radarr could not be read: key_refused" {
		t.Fatalf("notes %v", m["connection_notes"])
	}
}

// A Radarr or Sonarr the report could not read is said once on the report
// screen and once above the library list, from the report's own notes.
func TestUIShowsConnectionNotes(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js, "(rep.connection_notes || []).map(n => `<div class=\"card small mut conn-note\">${esc(n.message)}</div>`)")
	report := slice(t, js, "screens.report = async v => {", "\n};\n")
	if n := strings.Count(report, "connNotes(rep)"); n != 1 {
		t.Errorf("report screen: connNotes(rep) appears %d times, want once", n)
	}
	files := slice(t, js, "function renderFiles(rep, d) {", "\n}\n")
	if n := strings.Count(files, "connNotes(rep)"); n != 1 {
		t.Errorf("library list: connNotes(rep) appears %d times, want once", n)
	}
}

const showEpisode = "/srv/media/tv/Example Show/Season 01/Example Show - S01E01.mkv"

// sonarrModes of a fakeSonarr.
const (
	sonarrGood = iota
	sonarrSlow // the series list waits for release
	sonarrDown // every read answers 500
)

// fakeSonarr is a Sonarr with one series and one episode file whose answers
// the test switches.
type fakeSonarr struct {
	mode    atomic.Int32
	release chan struct{}
	url     string
}

func newFakeSonarr(t *testing.T) *fakeSonarr {
	t.Helper()
	f := &fakeSonarr{release: make(chan struct{})}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch f.mode.Load() {
		case sonarrSlow:
			<-f.release
		case sonarrDown:
			w.WriteHeader(500)
			return
		}
		switch r.URL.Path {
		case "/api/v3/system/status":
			io.WriteString(w, `{"appName":"Sonarr","version":"4.0.11"}`)
		case "/api/v3/series":
			io.WriteString(w, `[{"id":3,"title":"Example Show","path":"/tv/Example Show"}]`)
		case "/api/v3/episodefile":
			io.WriteString(w, `[{"id":30,"seriesId":3,"relativePath":"Season 01/Example Show - S01E01.mkv","size":1}]`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	t.Cleanup(func() { close(f.release) }) // before the server closes: it waits for its handlers
	f.url = s.URL
	return f
}

// waitArrReads waits for every background *arr read to end.
func waitArrReads(t *testing.T, s *Server) {
	t.Helper()
	s.arrIndex.mu.Lock()
	var reads []*arrRead
	for _, r := range s.arrIndex.reads {
		reads = append(reads, r)
	}
	s.arrIndex.mu.Unlock()
	for _, r := range reads {
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			t.Fatal("an *arr read did not end")
		}
	}
}

// A Sonarr that takes long does not hold the report: the report says it is
// still being read, and the Radarr that answered is in the index at once.
func TestASlowArrDoesNotDelayTheReport(t *testing.T) {
	s := reportServer(t)
	s.arrIndex.wait = time.Second // the slow read never ends in it
	son := newFakeSonarr(t)
	son.mode.Store(sonarrSlow)
	s.saveDoc(SettingConnections, Connections{Arr: []ArrConnection{
		{ID: "r1", Kind: arr.KindRadarr, Name: "Radarr", URL: fakeRadarrLibrary(t, "rk", new(atomic.Int32)), APIKey: "rk", PathMap: "/movies=/srv/media/movies"},
		{ID: "s1", Kind: arr.KindSonarr, Name: "Sonarr", URL: son.url, APIKey: "sk", PathMap: "/tv=/srv/media/tv"},
	}})
	start := time.Now()
	rep, err := s.makeReport(context.Background(), &prof, nil)
	if took := time.Since(start); err != nil || took > 4*time.Second {
		t.Fatalf("report: %v after %v", err, took)
	}
	want := ConnectionNote{Connection: "s1", Kind: arr.KindSonarr, Code: CodeStillReading,
		Message: "Sonarr is still being read; the files it manages are not known yet"}
	if len(rep.ConnectionNotes) != 1 || rep.ConnectionNotes[0] != want {
		t.Fatalf("notes %+v", rep.ConnectionNotes)
	}
	if _, ok := s.ArrIndex().Lookup("/srv/media/movies/Example Film (2020)/Example Film (2020).mkv"); !ok {
		t.Fatal("the Radarr that answered is not in the index")
	}
	// A second report while the read runs starts no second read of it.
	s.makeReport(context.Background(), &prof, nil)
	son.mode.Store(sonarrGood)
	son.release <- struct{}{}
	waitArrReads(t, s)
	if _, ok := s.ArrIndex().Lookup(showEpisode); !ok {
		t.Fatal("the slow Sonarr's list did not reach the index when its read ended")
	}
}

// Each instance keeps its last good list: while a newer read runs, and when
// it fails; the report says so once.
func TestTheLastGoodArrListIsKept(t *testing.T) {
	s := reportServer(t)
	son := newFakeSonarr(t)
	s.saveDoc(SettingConnections, Connections{Arr: []ArrConnection{
		{ID: "s1", Kind: arr.KindSonarr, Name: "Sonarr", URL: son.url, APIKey: "sk", PathMap: "/tv=/srv/media/tv"},
	}})
	if rep, err := s.makeReport(context.Background(), &prof, nil); err != nil || rep.ConnectionNotes != nil {
		t.Fatalf("%v %+v", err, rep.ConnectionNotes)
	}
	if _, ok := s.ArrIndex().Lookup(showEpisode); !ok {
		t.Fatal("first read not in the index")
	}

	son.mode.Store(sonarrSlow)
	s.arrIndex.wait = 50 * time.Millisecond
	rep, _ := s.makeReport(context.Background(), &prof, nil)
	if len(rep.ConnectionNotes) != 1 || rep.ConnectionNotes[0].Message != "Sonarr is still being read; its last list is used" {
		t.Fatalf("notes %+v", rep.ConnectionNotes)
	}
	if _, ok := s.ArrIndex().Lookup(showEpisode); !ok {
		t.Fatal("the last list was dropped while a read runs")
	}
	son.mode.Store(sonarrDown)
	son.release <- struct{}{}
	waitArrReads(t, s)
	s.arrIndex.wait = 0 // the failing read ends well inside the default wait

	rep, _ = s.makeReport(context.Background(), &prof, nil)
	if len(rep.ConnectionNotes) != 1 || rep.ConnectionNotes[0].Code != arr.FailNotThisKind ||
		rep.ConnectionNotes[0].Message != "Sonarr could not be read: not_this_kind; its last list is used" {
		t.Fatalf("notes %+v", rep.ConnectionNotes)
	}
	if _, ok := s.ArrIndex().Lookup(showEpisode); !ok {
		t.Fatal("the last list was dropped after a failed read")
	}
}

// Editing an instance's address (or key or path map) or removing it drops its
// list at once; a read of the old settings still running stores nothing.
func TestAnEditedOrRemovedArrLeavesTheIndexAtOnce(t *testing.T) {
	s := reportServer(t)
	api := httptest.NewServer(s.Handler())
	defer api.Close()
	son := newFakeSonarr(t)
	s.saveDoc(SettingConnections, Connections{Arr: []ArrConnection{
		{ID: "r1", Kind: arr.KindRadarr, Name: "Radarr", URL: fakeRadarrLibrary(t, "rk", new(atomic.Int32)), APIKey: "rk", PathMap: "/movies=/srv/media/movies"},
		{ID: "s1", Kind: arr.KindSonarr, Name: "Sonarr", URL: son.url, APIKey: "sk", PathMap: "/tv=/srv/media/tv"},
	}})
	s.makeReport(context.Background(), &prof, nil)
	const film = "/srv/media/movies/Example Film (2020)/Example Film (2020).mkv"
	if e, ok := s.ArrIndex().Lookup(film); !ok || e.Instance != "r1" {
		t.Fatalf("%+v %v", e, ok)
	}
	son.mode.Store(sonarrSlow)
	s.arrIndex.wait = 50 * time.Millisecond
	s.makeReport(context.Background(), &prof, nil) // a read of s1 runs now

	// r1 now points at another Radarr; s1 is removed.
	other := fakeArr(t, "Radarr", "rk2", nil)
	resp, m := do(t, "PUT", api.URL+"/api/v1/settings/connections", "",
		`{"arr":[{"id":"r1","url":"`+other+`","api_key":"rk2"}]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("put: %d %v", resp.StatusCode, m)
	}
	// The save read the new Radarr, whose library is empty: nothing of the old lists is left.
	if ix := s.ArrIndex(); ix.Len() != 0 {
		t.Fatalf("index after the edit: %d files", ix.Len())
	}
	if _, ok := s.ArrIndex().Instance("s1"); ok {
		t.Fatal("the removed instance is still in use")
	}
	son.mode.Store(sonarrGood)
	son.release <- struct{}{}
	waitArrReads(t, s)
	if _, ok := s.ArrIndex().Lookup(showEpisode); ok {
		t.Fatal("a removed instance's read reached the index")
	}
}
