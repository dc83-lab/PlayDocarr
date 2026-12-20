package plex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakePlex answers in Plex's JSON shapes (Accept: application/json) and fails
// the test on anything but a read, or on a metadata read without skipRefresh.
func fakePlex(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "tok" {
			w.WriteHeader(401)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("adapter sent %s %s; it only reads", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-Plex-Client-Identifier") == "" {
			t.Errorf("no client identifier on %s", r.URL.Path)
		}
		q := r.URL.Query()
		body := ""
		switch p := r.URL.Path; {
		case p == "/":
			body = `{"friendlyName":"home","version":"1.41.0"}`
		case p == "/library/sections":
			body = `{"Directory":[{"key":"1","type":"movie"},{"key":"2","type":"show"},{"key":"3","type":"artist"}]}`
		case p == "/library/sections/1/all":
			if q.Get("type") != "1" {
				t.Errorf("movie section asked with type %q", q.Get("type"))
			}
			body = `{"totalSize":1,"Metadata":[{"ratingKey":"10","type":"movie","title":"A Film"}]}`
		case p == "/library/sections/2/all":
			if q.Get("X-Plex-Container-Start") != "0" {
				body = `{"totalSize":1,"Metadata":[]}`
				break
			}
			body = `{"totalSize":1,"Metadata":[{"ratingKey":"20","type":"episode","title":"Pilot","grandparentTitle":"A Show"}]}`
		case strings.HasPrefix(p, "/library/metadata/"):
			if q.Get("skipRefresh") != "1" {
				t.Errorf("%s read without skipRefresh=1: Plex could start an analysis", p)
			}
			switch p {
			case "/library/metadata/10":
				body = `{"Metadata":[{"ratingKey":"10","type":"movie","title":"A Film","Media":[{"id":101,"container":"mkv","Part":[{"id":1001,"file":"/data/a.mkv","size":100,"container":"mkv",
				  "Stream":[{"streamType":1,"codec":"hevc","width":3840,"height":2160,"bitDepth":10,"colorTrc":"smpte2084","DOVIPresent":true,"DOVIProfile":7,"DOVIBLCompatID":6,"DOVIELPresent":"1"},
				   {"streamType":2,"index":1,"codec":"truehd","channels":8,"languageCode":"eng","default":true},{"streamType":3,"codec":"srt"}]}]}]}]}`
			case "/library/metadata/20":
				body = `{"Metadata":[{"ratingKey":"20","type":"episode","title":"Pilot","grandparentTitle":"A Show","Media":[{"id":201,"container":"mp4","Part":[{"id":2001,"file":"/data/s/e1.mp4",
				  "Stream":[{"streamType":1,"codec":"h264","colorTrc":"bt709"}]}]}]}]}`
			}
		case p == "/status/sessions":
			body = `{"size":3,"Metadata":[
			  {"ratingKey":"10","type":"movie","Media":[{"id":101,"Part":[{"decision":"transcode","Stream":[{"streamType":2,"index":1,"codec":"truehd","selected":true},
			    {"streamType":3,"index":2,"codec":"ass"},{"streamType":3,"index":3,"codec":"ass","selected":true}]}]}],
			   "Player":{"machineIdentifier":"tv-1","title":"Living room","product":"Plex for Android (TV)","version":"10.1","state":"playing"},
			   "TranscodeSession":{"videoDecision":"transcode","audioDecision":"copy"}},
			  {"ratingKey":"20","type":"episode","viewOffset":90000,"Media":[{"id":201,"Part":[{"id":2001}]}],
			   "Player":{"machineIdentifier":"ph","title":"Phone","product":"Plex for iOS","state":"paused"}},
			  {"ratingKey":"99","type":"track","Player":{"machineIdentifier":"sp","title":"Speaker","product":"Plexamp"}}]}`
		}
		if body == "" {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"MediaContainer":` + body + `}`))
	}))
}

func TestPlexReadsLibrarySessionsAndInfo(t *testing.T) {
	s := fakePlex(t)
	defer s.Close()
	c := New(s.URL, "tok")
	ctx := context.Background()
	info, err := c.Info(ctx)
	if err != nil || info.String() != "home 1.41.0" {
		t.Fatalf("%v %v", info, err)
	}
	files, err := c.Files(ctx)
	if err != nil || len(files) != 2 {
		t.Fatalf("%+v %v", files, err)
	}
	a, e := files[0], files[1]
	if a.ItemID != "10" || a.SourceID != "101" || a.Path != "/data/a.mkv" || a.Video.DVProfile != 7 || a.Video.DVCompatID != 6 ||
		!a.Video.DVEnhancementLayer || a.Video.Range != "DOVIWithEL" || len(a.Audio) != 1 || a.Audio[0].Language != "eng" {
		t.Fatalf("%+v %+v", a, a.Video)
	}
	if a.Kind != "movie" || e.Kind != "episode" {
		t.Fatalf("kinds %q %q", a.Kind, e.Kind)
	}
	if e.Title != "A Show — Pilot" || e.Video.DVProfile != 0 || e.Video.Range != "SDR" || e.Container != "mp4" {
		t.Fatalf("%+v %+v", e, e.Video)
	}
	snap, err := c.Sessions(ctx)
	if err != nil || len(snap.Busy) != 3 || len(snap.Playing) != 2 || len(snap.Profiles) != 0 {
		t.Fatalf("%+v %v", snap, err)
	}
	tv, ph := snap.Playing[0], snap.Playing[1]
	if tv.Method != "Transcode" || tv.VideoDirect || !tv.AudioDirect || tv.SourceID != "101" || tv.Client != "Plex for Android (TV)" || tv.DeviceID != "tv-1" {
		t.Fatalf("%+v", tv)
	}
	if ph.Method != "DirectPlay" || !ph.VideoDirect || !ph.Paused || ph.Position != 90*time.Second || tv.Paused {
		t.Fatalf("%+v", ph)
	}
	if tv.SubtitleIndex == nil || *tv.SubtitleIndex != 3 || ph.SubtitleIndex != nil {
		t.Fatalf("subtitles on: %v %v", tv.SubtitleIndex, ph.SubtitleIndex)
	}
	// Plex does not tell subtitles off from a separate file: never known.
	if tv.Selection != "" || ph.Selection != "" {
		t.Fatalf("selection: %q %q", tv.Selection, ph.Selection)
	}
	if _, err := New(s.URL, "wrong").Info(ctx); err == nil {
		t.Fatal("a wrong token was accepted")
	}
}

// The track a session has on is named by the index the library lists it
// under: its place in the file. A separate file has none, and neither has a
// session with subtitles off.
func TestPlexSubtitleOn(t *testing.T) {
	for name, c := range map[string]struct {
		streams string
		want    int // 0 = none
	}{
		"the second of two":     {`{"streamType":3,"index":2,"codec":"ass"},{"streamType":3,"index":3,"codec":"ass","selected":true}`, 3},
		"written as a string":   {`{"streamType":3,"index":2,"codec":"ass","selected":"1"}`, 2},
		"off":                   {`{"streamType":2,"index":1,"codec":"ac3","selected":true},{"streamType":3,"index":2,"codec":"ass"}`, 0},
		"a separate file":       {`{"streamType":3,"key":"/library/streams/7","codec":"srt","selected":true}`, 0},
		"said not selected":     {`{"streamType":3,"index":2,"codec":"ass","selected":false}`, 0},
		"no stream list at all": {``, 0},
	} {
		var m metadata
		if err := json.Unmarshal([]byte(`{"Media":[{"Part":[{"Stream":[`+c.streams+`]}]}]}`), &m); err != nil {
			t.Fatal(err)
		}
		got := subtitleOn(m)
		if (got != nil) != (c.want != 0) || (got != nil && *got != c.want) {
			t.Errorf("%s: %v, want %d", name, got, c.want)
		}
	}
	if got := subtitleOn(metadata{}); got != nil {
		t.Errorf("no media: %d", *got)
	}
}

func TestPlexDeliveryMethod(t *testing.T) {
	for _, c := range []struct {
		part, video, audio string
		noTranscode        bool
		want               string
	}{
		{part: "directplay", want: "DirectPlay"},
		{part: "copy", want: "DirectStream"},
		{noTranscode: true, want: "DirectPlay"},
		{video: "copy", audio: "transcode", want: "Transcode"},
		{video: "copy", audio: "copy", want: "DirectStream"},
	} {
		m := metadata{Media: []media{{Part: []part{{Decision: c.part}}}}}
		if !c.noTranscode && c.part == "" {
			m.TranscodeSession = &struct {
				VideoDecision string `json:"videoDecision"`
				AudioDecision string `json:"audioDecision"`
			}{c.video, c.audio}
		}
		if got := method(m); got != c.want {
			t.Errorf("%+v = %s, want %s", c, got, c.want)
		}
	}
}
