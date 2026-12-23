package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/emby"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/plex"
)

// fakePlexKeys is a Plex server on which the server's own token reads the
// library but gets 403 on /status/sessions, and the account token gets 200
// (as measured on Plex Media Server 1.43.6). serverSees flips the server
// token to 200; down makes the sessions read fail with a 500.
type fakePlexKeys struct {
	serverSees, down atomic.Bool
}

func (f *fakePlexKeys) start(t *testing.T) string {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get("X-Plex-Token")
		if tok != "server-tok" && tok != "account-tok" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/":
			w.Write([]byte(`{"MediaContainer":{"friendlyName":"home","version":"1.43.6"}}`))
		case "/status/sessions":
			if f.down.Load() {
				w.WriteHeader(500)
				return
			}
			if tok == "server-tok" && !f.serverSees.Load() {
				w.WriteHeader(403)
				return
			}
			w.Write([]byte(`{"MediaContainer":{"size":0}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

type noObservations struct{}

func (noObservations) SaveObservation(diagnose.Observation) error    { return nil }
func (noObservations) Observations() ([]diagnose.Observation, error) { return nil, nil }

func plexConnect(reg mediaserver.Registry) Connect {
	return func(ctx context.Context, kind, u, key string) (Library, string, error) {
		s, info, err := reg.Connect(ctx, kind, u, key)
		if err != nil {
			return nil, "", err
		}
		return s, info.String(), nil
	}
}

func sessionsRefusedIn(t *testing.T, m map[string]any) (bool, string) {
	t.Helper()
	ms, _ := m["media_server"].(map[string]any)
	if ms == nil {
		t.Fatalf("no media_server in %v", m)
	}
	refused, ok := ms["sessions_refused"].(bool)
	if !ok {
		t.Fatalf("media_server.sessions_refused is not a boolean: %v", ms)
	}
	help, _ := ms["sessions_refused_help"].(string)
	return refused, help
}

// "Test and save" with the Plex server's own token: the key is saved (it
// reads the library), the answer warns, and settings and health keep the
// state; saving the account token clears it.
func TestPlexKeyThatCannotSeePlaybackIsSavedWithAWarning(t *testing.T) {
	var fp fakePlexKeys
	plexURL := fp.start(t)
	reg := mediaserver.Registry{jellyfin.Adapter, emby.Adapter, plex.Adapter}
	saved := memSettings{}
	media := &Media{}
	api := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}, Version: "test", Media: media,
		Connect: plexConnect(reg), Settings: saved, Adapters: reg}).Handler())
	defer api.Close()

	resp, body := do(t, "PUT", api.URL+"/api/v1/settings/media-server", "",
		`{"kind":"plex","url":"`+plexURL+`","api_key":"server-tok"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("server token: %d %v; a key that reads the library is saved", resp.StatusCode, body)
	}
	if saved[SettingMediaKey] != "server-tok" {
		t.Fatalf("the key was not saved: %v", saved)
	}
	refused, help := sessionsRefusedIn(t, body)
	if !refused || help != plex.Adapter.SessionsRefusedHelp {
		t.Fatalf("PUT answer: sessions_refused %v, help %q", refused, help)
	}
	for _, want := range []string{"This Plex key cannot see what is playing.", "account token", "X-Plex-Token"} {
		if !strings.Contains(help, want) {
			t.Errorf("help %q lacks %q", help, want)
		}
	}
	_, set := do(t, "GET", api.URL+"/api/v1/settings", "", "")
	if r, _ := sessionsRefusedIn(t, set); !r {
		t.Errorf("GET /settings does not keep the state: %v", set["media_server"])
	}
	_, h := do(t, "GET", api.URL+"/api/v1/health", "", "")
	if r, _ := sessionsRefusedIn(t, h); !r {
		t.Errorf("GET /health does not report it: %v", h["media_server"])
	}

	// The account token sees playback: saving it clears the state.
	resp, body = do(t, "PUT", api.URL+"/api/v1/settings/media-server", "",
		`{"kind":"plex","url":"`+plexURL+`","api_key":"account-tok"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("account token: %d %v", resp.StatusCode, body)
	}
	if r, help := sessionsRefusedIn(t, body); r || help != "" {
		t.Errorf("account token: sessions_refused %v, help %q; want cleared", r, help)
	}
	_, h = do(t, "GET", api.URL+"/api/v1/health", "", "")
	if r, _ := sessionsRefusedIn(t, h); r {
		t.Errorf("health after a working key: %v", h["media_server"])
	}
}

// The watcher's sessions read records the state, not only a log line: a 403
// sets it, a read that works clears it, an outage says nothing about the key.
func TestWatcherRecordsAPlexKeyThatCannotSeePlayback(t *testing.T) {
	var fp fakePlexKeys
	plexURL := fp.start(t)
	media := &Media{}
	media.Set(plex.New(plexURL, "server-tok"), "plex", plexURL, "server-tok", SourceEnvironment)
	if media.SessionsRefused() {
		t.Fatal("refused before anything was asked")
	}
	// One watcher pass on the Media, the way the service runs it (the next
	// tick is an hour away).
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		Watch(ctx, media, noObservations{}, time.Hour, func(string, ...any) {}, nil)
		close(done)
	}()
	for i := 0; i < 500 && !media.SessionsRefused(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if !media.SessionsRefused() {
		t.Fatal("the watcher's 403 was not recorded")
	}

	fp.down.Store(true)
	if _, err := media.Sessions(context.Background()); err == nil {
		t.Fatal("want the 500")
	}
	if !media.SessionsRefused() {
		t.Error("an outage cleared the state; it says nothing about the key")
	}
	fp.down.Store(false)
	fp.serverSees.Store(true)
	if _, err := media.Sessions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if media.SessionsRefused() {
		t.Error("a sessions read that works did not clear the state")
	}
}

// A read that began before another key was saved does not mark the new key.
func TestSessionsRefusalOfAReplacedKeyIsDropped(t *testing.T) {
	media := &Media{}
	media.Set(fakeLib{}, "plex", "http://a", "old", SourceSaved)
	media.mu.RLock()
	gen := media.gen
	media.mu.RUnlock()
	media.Set(fakeLib{}, "plex", "http://a", "new", SourceSaved)
	media.noteSessions(gen, &mediaserver.StatusError{Kind: "plex", Method: "GET", Path: "/status/sessions", Code: 403})
	if media.SessionsRefused() {
		t.Error("the old key's 403 marked the new key")
	}
	media.noteSessions(gen+1, &mediaserver.StatusError{Kind: "plex", Method: "GET", Path: "/status/sessions", Code: 403})
	if !media.SessionsRefused() {
		t.Error("the current key's 403 was not recorded")
	}
	media.Set(fakeLib{}, "plex", "http://a", "newer", SourceSaved)
	if media.SessionsRefused() {
		t.Error("saving another key did not clear it")
	}
}

// A server without its own sentence gets a general one naming it.
func TestSessionsRefusedHelpFallsBackToTheServersName(t *testing.T) {
	s := New(Config{Profiles: []diagnose.Profile{prof}, Adapters: mediaserver.Registry{jellyfin.Adapter, plex.Adapter}})
	if got := s.sessionsRefusedHelp("jellyfin"); !strings.Contains(got, "Jellyfin") || !strings.Contains(got, "cannot see what is playing") {
		t.Errorf("jellyfin: %q", got)
	}
	if got := s.sessionsRefusedHelp("plex"); got != plex.Adapter.SessionsRefusedHelp {
		t.Errorf("plex: %q", got)
	}
}

// The page: the media server card (Settings and the first run) and Devices
// show the sentence; "Test and save" warns and still says it saved.
func TestUISessionsRefusedShownOnTheCardAndDevices(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"ms.source !== 'none' && ms.sessions_refused ? ms.sessions_refused_help",
		"msg.className = refused ? 'banner warn small' : 'banner ok small'",
		"'. Saved.' + (refused ? ' ' + ((r.media_server || {}).sessions_refused_help")
	card := slice(t, js, "function serverHTML() {", "\n}\n")
	if strings.Count(card, "sessionsRefusedNote('ms-sessions-refused')") != 1 {
		t.Error("the media server card does not show the note once")
	}
	dev := slice(t, js, "screens.devices = async v => {", "\n};\n")
	if strings.Count(dev, "sessionsRefusedNote('dev-sessions-refused')") != 1 {
		t.Error("Devices does not show the note once")
	}
}
