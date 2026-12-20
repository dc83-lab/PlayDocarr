package jellyfin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const page1 = `{"TotalRecordCount":1,"Items":[{"Id":"i1","Name":"Example Film","Type":"Movie",
"MediaSources":[{"Id":"s1","Path":"/media/movies/Example Film (2020)/film.mkv","Container":"mkv","Size":1000,
"MediaStreams":[
 {"Type":"Video","Codec":"hevc","VideoRangeType":"DOVIWithEL","DvProfile":7,"ElPresentFlag":1,"DvBlSignalCompatibilityId":6,"Width":3840,"Height":2160,"BitDepth":10,"Index":0},
 {"Type":"Audio","Codec":"truehd","Profile":"Dolby TrueHD + Dolby Atmos","Channels":8,"IsDefault":true,"Index":1,"Language":"eng"},
 {"Type":"Audio","Codec":"ac3","Channels":6,"Index":2,"Language":"eng"},
 {"Type":"Subtitle","Codec":"subrip","Index":3}]}]}]}`

func TestFilesParsesStreamsAndSendsKeyInHeaderOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != `MediaBrowser Token="k"` {
			t.Errorf("missing auth header")
		}
		if r.URL.Query().Get("api_key") != "" || r.URL.Query().Get("ApiKey") != "" {
			t.Errorf("the key must never travel in the URL")
		}
		if r.URL.Path == "/Users" {
			w.Write([]byte(`[{"Id":"u1","Policy":{"IsAdministrator":true,"EnableAllFolders":true}}]`))
			return
		}
		w.Write([]byte(page1))
	}))
	defer srv.Close()
	files, err := New(srv.URL+"/", "k").Files(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("got %d files", len(files))
	}
	f := files[0]
	if f.Kind != "movie" {
		t.Fatalf("kind %q", f.Kind)
	}
	if f.Video == nil || f.Video.DVProfile != 7 || !f.Video.DVEnhancementLayer || f.Video.DVCompatID != 6 {
		t.Fatalf("video not parsed: %+v", f.Video)
	}
	if len(f.Audio) != 2 || f.Audio[0].Codec != "truehd" || !f.Audio[0].Default {
		t.Fatalf("audio not parsed: %+v", f.Audio)
	}
}

// Versions keep the server's own order: the first is the one it plays by
// default.
func TestConvertKeepsTheOrderOfVersions(t *testing.T) {
	var it item
	it.ID, it.Type = "i1", "Movie"
	for _, id := range []string{"b", "a", "c"} {
		it.MediaSources = append(it.MediaSources, struct {
			ID           string   `json:"Id"`
			Path         string   `json:"Path"`
			Container    string   `json:"Container"`
			Size         int64    `json:"Size"`
			MediaStreams []stream `json:"MediaStreams"`
		}{ID: id, Path: "/media/" + id + ".mkv"})
	}
	files := convert(it)
	for i, want := range []string{"b", "a", "c"} {
		if files[i].SourceID != want || files[i].SourceOrder != i {
			t.Fatalf("%d: %+v", i, files[i])
		}
	}
}

// The library is listed as a user: on Jellyfin 12.4 a listing without one
// missed files every user sees.
func TestFilesListsAsAUserWhoSeesEveryFolder(t *testing.T) {
	film := func(id string) string {
		return `{"Id":"` + id + `","Name":"Film ` + id + `","Type":"Movie","MediaSources":[{"Id":"` + id + `","Path":"/media/` + id + `.mkv","Container":"mkv"}]}`
	}
	// each user sees the shared film and one of their own
	sees := map[string]string{"": film("s"), "u1": film("s") + "," + film("a"), "u2": film("s") + "," + film("b"), "u3": film("s") + "," + film("c")}
	cases := []struct {
		name, users string
		asked, got  string
	}{
		{"an administrator who sees every folder", `[{"Id":"u0","Policy":{"IsAdministrator":true,"EnableAllFolders":true,"IsDisabled":true}},
			{"Id":"u1","Policy":{"EnableAllFolders":true}},{"Id":"u2","Policy":{"IsAdministrator":true,"EnableAllFolders":true}}]`, "u2", "s,b"},
		{"any user who sees every folder", `[{"Id":"u1","Policy":{"IsAdministrator":true}},{"Id":"u3","Policy":{"EnableAllFolders":true}}]`, "u3", "s,c"},
		{"every enabled user when none sees all", `[{"Id":"u1","Policy":{}},{"Id":"u2","Policy":{"IsDisabled":true}},{"Id":"u3","Policy":{}}]`, "u1,u3", "s,a,c"},
		{"no user list on this server", "", "", "s"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var asked []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/Users":
					if c.users == "" {
						http.NotFound(w, r)
						return
					}
					w.Write([]byte(c.users))
				case "/Items":
					u := r.URL.Query().Get("UserId")
					asked = append(asked, u)
					n := strings.Count(sees[u], `"Type"`)
					fmt.Fprintf(w, `{"TotalRecordCount":%d,"Items":[%s]}`, n, sees[u])
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			files, err := New(srv.URL, "k").Files(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, f := range files {
				got = append(got, f.ItemID)
			}
			if strings.Join(asked, ",") != c.asked || strings.Join(got, ",") != c.got {
				t.Fatalf("asked as %q, got %q; want %q and %q", asked, got, c.asked, c.got)
			}
		})
	}
}

func TestHTTPErrorIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer srv.Close()
	if _, err := New(srv.URL, "bad").Files(context.Background()); err == nil {
		t.Fatal("want an error on HTTP 401")
	}
}

const sessions = `[
 {"DeviceId":"d1","UserId":"u1","DeviceName":"box","Client":"Example TV App","ApplicationVersion":"1.2",
  "LastPlaybackCheckIn":"2026-12-07T20:00:05.1234567Z",
  "NowPlayingItem":{"Id":"i1","MediaType":"Video","MediaStreams":[{"Type":"Subtitle","Index":0,"IsExternal":true},
   {"Type":"Video","Index":1},{"Type":"Audio","Index":2},{"Type":"Subtitle","Index":3}]},
  "PlayState":{"PlayMethod":"Transcode","MediaSourceId":"s1","IsPaused":true,"PositionTicks":600000000,"SubtitleStreamIndex":3},
  "TranscodingInfo":{"IsVideoDirect":true,"IsAudioDirect":false,"TranscodeReasons":["AudioCodecNotSupported"]}},
 {"DeviceId":"d2","DeviceName":"phone","Client":"Example App","ApplicationVersion":"2.0",
  "LastPlaybackCheckIn":"0001-01-01T00:00:00.0000000Z",
  "NowPlayingItem":{"Id":"i2","MediaType":"Video"},"PlayState":{"PlayMethod":"DirectPlay","SubtitleStreamIndex":-1}},
 {"DeviceId":"d3","DeviceName":"idle","Client":"Example Web","ApplicationVersion":"3","PlayState":{}},
 {"DeviceId":"d4","DeviceName":"speaker","Client":"Example Music","ApplicationVersion":"1",
  "NowPlayingItem":{"Id":"a1","MediaType":"Audio"},"PlayState":{"PlayMethod":"DirectPlay"}}]`

func TestPlayingReadsHowEachVideoIsDelivered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Sessions" || r.Method != http.MethodGet {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Write([]byte(sessions))
	}))
	defer srv.Close()
	obs, err := New(srv.URL, "k").Playing(context.Background())
	if err != nil || len(obs) != 2 {
		t.Fatalf("%v %+v", err, obs)
	}
	a, b := obs[0], obs[1]
	if a.Method != "Transcode" || !a.VideoDirect || a.AudioDirect || a.Reasons[0] != "AudioCodecNotSupported" || a.SourceID != "s1" || a.Client != "Example TV App" || a.UserID != "u1" ||
		!a.Paused || a.Position != time.Minute || obs[1].Paused {
		t.Fatalf("%+v", a)
	}
	if b.Method != "DirectPlay" || !b.VideoDirect || !b.AudioDirect || b.SourceID != "i2" {
		t.Fatalf("%+v", b)
	}
	// The subtitle track that was on, by its number inside the film (a file
	// beside it is listed first); -1 is off.
	if a.SubtitleIndex == nil || *a.SubtitleIndex != 2 || b.SubtitleIndex != nil {
		t.Fatalf("subtitles on: %v %v", a.SubtitleIndex, b.SubtitleIndex)
	}
	// The app's own last report; the zero date Jellyfin sends for "never" is none.
	if want := time.Date(2026, 12, 7, 20, 0, 5, 123456700, time.UTC); !a.CheckIn.Equal(want) || !b.CheckIn.IsZero() {
		t.Fatalf("check-ins: %v %v", a.CheckIn, b.CheckIn)
	}
}

// The video-only list would call a server that plays music "idle"; background
// work must see every open item.
func TestBusyCountsEveryOpenItemNotOnlyVideo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(sessions))
	}))
	defer srv.Close()
	obs, err := New(srv.URL, "k").Busy(context.Background())
	if err != nil || len(obs) != 3 {
		t.Fatalf("two videos and one music session are open: %v %+v", err, obs)
	}
	if obs[2].ItemID != "a1" || obs[2].Device != "speaker" {
		t.Fatalf("the music session is missing: %+v", obs[2])
	}
}

func TestSessionsCarryTheDeviceProfileTheAppReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"DeviceId":"d1","DeviceName":"tv","Client":"Example TV App","ApplicationVersion":"1.0",
		  "Capabilities":{"DeviceProfile":{"Name":"tv profile","DirectPlayProfiles":[{"Container":"mkv"}]}}},
		 {"DeviceId":"d2","DeviceName":"web","Client":"Example Web","Capabilities":{}}]`))
	}))
	defer srv.Close()
	s, err := New(srv.URL, "k").Sessions(context.Background())
	if err != nil || len(s.Profiles) != 1 {
		t.Fatalf("%v %+v", err, s.Profiles)
	}
	p := s.Profiles[0]
	if p.DeviceID != "d1" || p.Client != "Example TV App" || !strings.Contains(string(p.Profile), "tv profile") {
		t.Fatalf("%+v", p)
	}
}
