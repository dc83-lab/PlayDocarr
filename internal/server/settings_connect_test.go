package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/emby"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/plex"
)

// The media-server test tells apart an address where nothing answers, a
// server that refuses the key, and something that is not this kind of media
// server, for every adapter, against a fake server; nothing is saved.
func TestMediaServerTestSaysWhichOfThreeThingsWentWrong(t *testing.T) {
	reg := mediaserver.Registry{jellyfin.Adapter, emby.Adapter, plex.Adapter}
	connect := func(ctx context.Context, kind, u, key string) (Library, string, error) {
		s, info, err := reg.Connect(ctx, kind, u, key)
		if err != nil {
			return nil, "", err
		}
		return s, info.String(), nil
	}
	saved := memSettings{}
	api := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}, Version: "test",
		Connect: connect, Settings: saved, Adapters: reg}).Handler())
	defer api.Close()

	fake := func(h http.HandlerFunc) string {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		return s.URL
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	gone := closed.URL
	closed.Close() // nothing listens there now: connection refused

	cases := []struct {
		name, url, code, words string
	}{
		{"nothing listens", gone, mediaserver.FailUnreachable, "could not reach the server at this address (the server refused the connection)"},
		{"401", fake(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }), mediaserver.FailKeyRefused, "refused this"},
		{"403", fake(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }), mediaserver.FailKeyRefused, "refused this"},
		{"404", fake(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }), mediaserver.FailNotThisKind, "it answered HTTP 404"},
		{"a web page", fake(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<!doctype html><title>Router</title>"))
		}), mediaserver.FailNotThisKind, "this does not look like a"},
		{"empty JSON", fake(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) }), mediaserver.FailNotThisKind, "this does not look like a"},
	}
	for _, kind := range []string{"jellyfin", "emby", "plex"} {
		a, _ := reg.Lookup(kind)
		for _, c := range cases {
			resp, body := do(t, "PUT", api.URL+"/api/v1/settings/media-server", "",
				`{"kind":"`+kind+`","url":"`+c.url+`","api_key":"k"}`)
			msg, _ := body["message"].(string)
			if resp.StatusCode != 422 || body["error"] != c.code || !strings.Contains(msg, c.words) {
				t.Errorf("%s, %s: %d %v", kind, c.name, resp.StatusCode, body)
				continue
			}
			if c.code != mediaserver.FailUnreachable && !strings.Contains(msg, a.Name) {
				t.Errorf("%s, %s: the message does not name %s: %q", kind, c.name, a.Name, msg)
			}
			if c.code == mediaserver.FailKeyRefused && !strings.Contains(msg, a.TokenName) {
				t.Errorf("%s, %s: the message does not name the %s: %q", kind, c.name, a.TokenName, msg)
			}
			for _, raw := range []string{kind + ":", "dial tcp", "127.0.0.1", "invalid character"} {
				if strings.Contains(msg, raw) {
					t.Errorf("%s, %s: the message carries %q: %q", kind, c.name, raw, msg)
				}
			}
		}
	}
	if len(saved) != 0 {
		t.Fatalf("a failed test saved something: %v", saved)
	}
}
