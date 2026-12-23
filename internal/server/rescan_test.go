package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

const (
	rescanFilm = "/srv/media/movies/Example Film (2020)/Example Film (2020).mkv"
	rescanCopy = "/srv/media/movies/Example Film (2020)/Example Film (2020) - DV P8.mkv"
)

// rescanRadarr is a Radarr with one film; after a rescan the film's file is
// `after` (its own path, "" for none). It counts the commands it was sent.
type rescanRadarr struct {
	mu       sync.Mutex
	after    string
	size     int64          // the size it stores of that file; 0 = not told
	media    map[string]any // the mediaInfo it stores; nil = not told
	listed   string         // the film's file in the library list; "" = the original
	commands int
}

func (f *rescanRadarr) start(t *testing.T) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("X-Api-Key") != "rk" {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.URL.Path == "/api/v3/movie":
			listed := f.listed
			if listed == "" {
				listed = "/movies/Example Film (2020)/Example Film (2020).mkv"
			}
			b, _ := json.Marshal([]map[string]any{{"id": 7, "title": "Example Film", "path": "/movies/Example Film (2020)", "hasFile": true,
				"movieFile": map[string]any{"id": 70, "path": listed, "size": 1234}}})
			w.Write(b)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/command":
			f.commands++
			io.WriteString(w, `{"id":9,"name":"RescanMovie","status":"queued"}`)
		case r.URL.Path == "/api/v3/command/9":
			io.WriteString(w, `{"id":9,"name":"RescanMovie","status":"completed"}`)
		case r.URL.Path == "/api/v3/movie/7":
			m := map[string]any{"id": 7, "path": "/movies/Example Film (2020)", "hasFile": f.after != ""}
			if f.after != "" {
				mf := map[string]any{"id": 71, "path": f.after}
				if f.size != 0 {
					mf["size"] = f.size
				}
				if f.media != nil {
					mf["mediaInfo"] = f.media
				}
				m["movieFile"] = mf
			}
			b, _ := json.Marshal(m)
			w.Write(b)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func (f *rescanRadarr) sent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.commands
}

func rescanServer(t *testing.T, url string, rescanOn bool) *Server {
	t.Helper()
	s := New(Config{Library: fakeLib{[]diagnose.File{}}, Profiles: []diagnose.Profile{prof}, Version: "test"})
	s.arrRescanWait = arr.RescanWait{Max: 2 * time.Second, Every: time.Millisecond}
	s.saveDoc(SettingConnections, Connections{Arr: []ArrConnection{
		{ID: "r1", Kind: arr.KindRadarr, Name: "Radarr", URL: url, APIKey: "rk", PathMap: "/movies=/srv/media/movies", RescanAfterFix: rescanOn},
	}})
	return s
}

func TestRescanAfterAFixFindsTheOriginalOrTheCopyTaken(t *testing.T) {
	f := &rescanRadarr{after: "/movies/Example Film (2020)/Example Film (2020).mkv"}
	s := rescanServer(t, f.start(t), true)
	ask := fixqueue.RescanAsk{FixID: "f1", Title: "Example Film", Event: fixqueue.RescanAfterFix, Path: rescanFilm, Copy: rescanCopy}

	// No library read yet: the index is read for the question.
	got := s.RescanAfter(context.Background(), ask)
	if got == nil || got.State != arr.RescanOK || got.Connection != "r1" || got.Kind != arr.KindRadarr || got.ItemID != 7 ||
		got.Managed != rescanFilm || got.Expected != rescanFilm || got.Event != fixqueue.RescanAfterFix || got.Warning() {
		t.Fatalf("%+v", got)
	}
	if got.Note != "Radarr rescanned the film and still manages the original" || f.sent() != 1 {
		t.Fatalf("note %q, commands %d", got.Note, f.sent())
	}
	if c := s.connChecks.get("r1"); c == nil || !c.OK {
		t.Fatalf("check %+v", c)
	}

	f.mu.Lock()
	f.after = "/movies/Example Film (2020)/Example Film (2020) - DV P8.mkv"
	f.mu.Unlock()
	got = s.RescanAfter(context.Background(), ask)
	if got == nil || !got.Warning() || got.Code != arr.MismatchTookCopy || got.Managed != rescanCopy || f.sent() != 2 {
		t.Fatalf("%+v, commands %d", got, f.sent())
	}
	if !strings.Contains(got.Note, "Radarr took the copy as the film's file instead of the original") ||
		!strings.Contains(got.Note, "Nothing was changed in Radarr") {
		t.Fatalf("note %q", got.Note)
	}

	f.mu.Lock()
	f.after = ""
	f.mu.Unlock()
	ask.Event, ask.Copy = fixqueue.RescanAfterUndo, ""
	got = s.RescanAfter(context.Background(), ask)
	if got == nil || got.Code != arr.MismatchLostFile || got.Managed != "" || !strings.Contains(got.Note, "no longer has a file") {
		t.Fatalf("%+v", got)
	}
}

// After a replace the *arr's size and stream data are compared with the copy:
// the same is ok, anything else a warning naming both values and what to do
// there, and nothing but the one rescan is ever sent.
func TestRescanAfterAReplaceConfirmsTheStreamData(t *testing.T) {
	f := &rescanRadarr{after: "/movies/Example Film (2020)/Example Film (2020).mkv", size: 48000000000,
		media: map[string]any{"videoCodec": "x265", "videoDynamicRangeType": "HDR10", "audioCodec": "TrueHD Atmos", "audioChannels": 7.1}}
	s := rescanServer(t, f.start(t), true)
	ask := fixqueue.RescanAsk{FixID: "f1", Event: fixqueue.RescanAfterReplace, Path: rescanFilm,
		File: &fix.MediaFacts{Size: 48000000000, VideoCodec: "hevc", Range: "HDR10", HDR10PlusRead: true,
			Audio: []fix.AudioFacts{{Codec: "truehd", Channels: 8, Layout: "7.1"}}}}
	set := func(size int64, dynamicRange string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.size = size
		if f.media != nil {
			f.media["videoDynamicRangeType"] = dynamicRange
		}
	}
	check := func(state, code, data, note string, diffs ...fixqueue.ArrDifference) {
		t.Helper()
		got := s.RescanAfter(context.Background(), ask)
		if got == nil || got.State != state || got.Code != code || got.StreamData != data || got.Managed != rescanFilm ||
			got.Warning() != (code != "") || !slices.Equal(got.Differences, diffs) {
			t.Fatalf("%+v", got)
		}
		if got.Note != note {
			t.Fatalf("note %q\nwant %q", got.Note, note)
		}
	}
	const asBefore = "Radarr rescanned the film and manages the file in its place"
	check(arr.RescanOK, "", arr.StreamDataOK, asBefore+"; its stream data matches the file")
	set(50000000000, "HDR10Plus")
	check(arr.RescanMismatch, arr.MismatchNotReread, arr.StreamDataDiffers,
		"Radarr manages the right file but did not read it again: size 50.00 GB there, 48.00 GB in the file; "+
			"dynamic range HDR10Plus there, HDR10 in the file. Nothing was changed in Radarr; "+
			"use Refresh & Scan on the film there, or it keeps showing the old file's streams",
		fixqueue.ArrDifference{What: arr.DiffSize, Arr: "50.00 GB", File: "48.00 GB"},
		fixqueue.ArrDifference{What: arr.DiffDynamicRange, Arr: "HDR10Plus", File: "HDR10"})
	set(48000000000, "HDR10Plus")
	check(arr.RescanMismatch, arr.MismatchStaleMedia, arr.StreamDataDiffers,
		"Radarr manages the right file but describes another one: dynamic range HDR10Plus there, HDR10 in the file. "+
			"Nothing was changed in Radarr; it reads a file again only when its size changed, so Refresh & Scan may not clear this; "+
			"it shows the old file's streams until it reads the file again",
		fixqueue.ArrDifference{What: arr.DiffDynamicRange, Arr: "HDR10Plus", File: "HDR10"})
	f.mu.Lock()
	f.media = nil
	f.mu.Unlock()
	check(arr.RescanOK, "", arr.StreamDataNotTold, asBefore+"; there was no stream data of the film to compare")
	// A copy kept beside its original: the managed file is as it was.
	set(50000000000, "")
	ask.File = nil
	check(arr.RescanOK, "", "", asBefore)
	if f.sent() != 5 {
		t.Fatalf("%d commands for 5 rescans", f.sent())
	}
}

// An undo after the *arr took the copy: the index knows the item only by the
// copy's path, and the rescan still goes out, looked up by it.
func TestRescanAfterAnUndoFindsTheItemByTheCopyTaken(t *testing.T) {
	f := &rescanRadarr{after: "/movies/Example Film (2020)/Example Film (2020).mkv"}
	url := f.start(t)
	s := rescanServer(t, url, true)
	f.mu.Lock()
	f.listed = "/movies/Example Film (2020)/Example Film (2020) - DV P8.mkv" // the library read after it took the copy
	f.mu.Unlock()
	s.readArr(context.Background())
	if _, ok := s.ArrIndex().Lookup(rescanFilm); ok {
		t.Fatal("the index knows the original")
	}
	ask := fixqueue.RescanAsk{FixID: "f1", Event: fixqueue.RescanAfterUndo, Path: rescanFilm}
	if got := s.RescanAfter(context.Background(), ask); got != nil || f.sent() != 0 {
		t.Fatalf("without the copy's path: %+v, commands %d", got, f.sent())
	}
	ask.FormerCopy = rescanCopy
	got := s.RescanAfter(context.Background(), ask)
	if got == nil || got.State != arr.RescanOK || got.ItemID != 7 || got.Managed != rescanFilm || f.sent() != 1 {
		t.Fatalf("%+v, commands %d", got, f.sent())
	}
}

// The switch off, a file no *arr manages, or no *arr at all: nothing is sent
// and nothing recorded.
func TestRescanSendsNothingWhenOffOrUnmanaged(t *testing.T) {
	f := &rescanRadarr{after: "/movies/Example Film (2020)/Example Film (2020).mkv"}
	url := f.start(t)
	off := rescanServer(t, url, false)
	ask := fixqueue.RescanAsk{FixID: "f1", Event: fixqueue.RescanAfterFix, Path: rescanFilm}
	if got := off.RescanAfter(context.Background(), ask); got != nil || f.sent() != 0 {
		t.Fatalf("switch off: %+v, commands %d", got, f.sent())
	}
	on := rescanServer(t, url, true)
	ask.Path = "/srv/media/movies/Another Film (2021)/Another Film (2021).mkv"
	if got := on.RescanAfter(context.Background(), ask); got != nil || f.sent() != 0 {
		t.Fatalf("unmanaged: %+v, commands %d", got, f.sent())
	}
	none := New(Config{Library: fakeLib{[]diagnose.File{}}, Profiles: []diagnose.Profile{prof}, Version: "test"})
	if got := none.RescanAfter(context.Background(), fixqueue.RescanAsk{Path: rescanFilm}); got != nil {
		t.Fatalf("no *arr: %+v", got)
	}
}

// An *arr that went away after the library read: a code, the fix is
// unaffected, and the connection's last check says so.
func TestRescanOfAnArrThatIsDownIsACode(t *testing.T) {
	f := &rescanRadarr{}
	url := f.start(t)
	s := rescanServer(t, url, true)
	s.readArr(context.Background())
	closed := httptest.NewServer(http.NotFoundHandler())
	gone := closed.URL
	closed.Close()
	s.saveDoc(SettingConnections, Connections{Arr: []ArrConnection{
		{ID: "r1", Kind: arr.KindRadarr, Name: "Radarr", URL: gone, APIKey: "rk", PathMap: "/movies=/srv/media/movies", RescanAfterFix: true},
	}})
	got := s.RescanAfter(context.Background(), fixqueue.RescanAsk{FixID: "f1", Event: fixqueue.RescanAfterReplace, Path: rescanFilm})
	if got == nil || got.State != arr.RescanFailed || got.Code != arr.FailUnreachable || got.Warning() {
		t.Fatalf("%+v", got)
	}
	if got.Note != "Radarr could not be asked to rescan: unreachable; the fix is unaffected" {
		t.Fatalf("note %q", got.Note)
	}
	if c := s.connChecks.get("r1"); c == nil || c.OK || c.Code != arr.FailUnreachable {
		t.Fatalf("check %+v", c)
	}
}

// A mismatch is always told, whatever event kinds are chosen; the paths only
// when paths are allowed. An ok or failed rescan is not news.
func TestNotifyArrRescanWarning(t *testing.T) {
	r := newNotifyRig(t, "")
	rc := newReceiver(t)
	r.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":[],"external_base_url":"https://dpd.example"}`)
	warn := &fixqueue.ArrRescan{Kind: arr.KindSonarr, State: arr.RescanMismatch, Code: arr.MismatchTookCopy,
		Expected: "/lib/a.mkv", Managed: "/lib/a - DV P8.mkv", Note: "Sonarr took the copy as the episode's file instead of the original"}
	r.n.ArrRescanWarning(fixqueue.Record{Title: "Example Show S01E01", ArrRescan: &fixqueue.ArrRescan{State: arr.RescanOK}})
	r.n.ArrRescanWarning(fixqueue.Record{Title: "Example Show S01E01", ArrRescan: &fixqueue.ArrRescan{State: arr.RescanFailed, Code: "timeout"}})
	r.n.ArrRescanWarning(fixqueue.Record{Title: "Example Show S01E01", ArrRescan: warn})
	eventuallyTrue(t, "one event", func() bool { return len(rc.got()) == 1 })
	got := rc.got()[0]
	if got["title"] != "Check Sonarr: Example Show S01E01" || got["kind"] != "arr_warning" || got["link"] != "https://dpd.example/#/activity?t=history" {
		t.Fatalf("%v", got)
	}
	if text := got["text"].(string); !strings.Contains(text, "took the copy") || strings.Contains(text, "/lib/") {
		t.Fatalf("text %q", text)
	}
	r.put(`{"include_paths":true}`)
	r.n.ArrRescanWarning(fixqueue.Record{Title: "Example Show S01E01", ArrRescan: warn})
	eventuallyTrue(t, "two events", func() bool { return len(rc.got()) == 2 })
	if text := rc.got()[1]["text"].(string); !strings.Contains(text, "Sonarr manages: /lib/a - DV P8.mkv") || !strings.Contains(text, "Expected: /lib/a.mkv") {
		t.Fatalf("text %q", text)
	}
	// The right file with old stream data: told once by its place, not as an
	// expected and a managed file that read the same.
	r.n.ArrRescanWarning(fixqueue.Record{Title: "Example Show S01E01", ArrRescan: &fixqueue.ArrRescan{Kind: arr.KindSonarr,
		State: arr.RescanMismatch, Code: arr.MismatchNotReread, StreamData: arr.StreamDataDiffers, Expected: "/lib/a.mkv", Managed: "/lib/a.mkv",
		Note: "Sonarr manages the right file but did not read it again: size 2.00 GB there, 1.90 GB in the file"}})
	eventuallyTrue(t, "three events", func() bool { return len(rc.got()) == 3 })
	if text := rc.got()[2]["text"].(string); !strings.Contains(text, "size 2.00 GB there, 1.90 GB in the file") ||
		strings.Count(text, "/lib/a.mkv") != 1 || rc.got()[2]["kind"] != "arr_warning" {
		t.Fatalf("text %q", text)
	}
	time.Sleep(20 * time.Millisecond)
	if n := len(rc.got()); n != 3 {
		t.Fatalf("%d events", n)
	}
}

// After a restart one *arr's list may be there while the one that manages the
// file has none (it was still starting): the rescan reads that one before it
// says that no *arr manages the file.
func TestRescanReadsAnArrThatHasNoListYet(t *testing.T) {
	var starting atomic.Bool
	starting.Store(true)
	f := &rescanRadarr{after: "/movies/Example Film (2020)/Example Film (2020).mkv"}
	real := f.start(t)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if starting.Load() {
			w.WriteHeader(503)
			return
		}
		req, _ := http.NewRequest(r.Method, real+r.URL.RequestURI(), r.Body)
		req.Header = r.Header
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	defer proxy.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "[]") }))
	defer other.Close()
	s := rescanServer(t, proxy.URL, true)
	conns, err := s.Connections()
	if err != nil {
		t.Fatal(err)
	}
	conns.Arr = append(conns.Arr, ArrConnection{ID: "r2", Kind: arr.KindRadarr, Name: "Radarr 4K", URL: other.URL, APIKey: "rk", PathMap: "/movies=/srv/media/movies4k"})
	s.saveDoc(SettingConnections, conns)
	s.readUnreadArr(context.Background(), conns.Arr)
	if ix := s.ArrIndex(); ix == nil {
		t.Fatal("the *arr that answers has no list")
	}
	starting.Store(false)
	got := s.RescanAfter(context.Background(), fixqueue.RescanAsk{FixID: "f1", Event: fixqueue.RescanAfterFix, Path: rescanFilm})
	if got == nil || got.State != arr.RescanOK || got.Connection != "r1" || f.sent() != 1 {
		t.Fatalf("%+v, commands %d", got, f.sent())
	}
}
