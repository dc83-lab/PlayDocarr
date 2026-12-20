package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/server"
)

// The fake media server answers a version this release is tested with, so
// fixes are not refused for an untested server and Settings shows no "not
// tested" warning — the state a real tested install shows.
func TestFakeServerIsATestedVersion(t *testing.T) {
	if !mediaserver.VersionTested("jellyfin", serverVersion) {
		t.Fatalf("fake server version %s is not in the tested list %v", serverVersion, mediaserver.Tested("jellyfin"))
	}
	jf := httptest.NewServer(fakeHandler(t.Logf))
	defer jf.Close()
	s := server.New(server.Config{Library: jellyfin.New(jf.URL, "demo-api-key")})

	// The gate every fix passes (queue, approve, each start) asks the server
	// its version now: no untested-server reason.
	if err := s.FixGate(context.Background()); err != nil {
		t.Fatalf("fix gate refuses the demo server: %v", err)
	}

	rw := httptest.NewRecorder()
	s.Handler().ServeHTTP(rw, httptest.NewRequest("GET", "http://127.0.0.1:8787/api/v1/settings", nil))
	var got struct {
		MediaServer struct {
			Version         string `json:"version"`
			VersionKnown    bool   `json:"version_known"`
			VersionTested   bool   `json:"version_tested"`
			UntestedAllowed bool   `json:"untested_allowed"`
		} `json:"media_server"`
	}
	if rw.Code != 200 || json.Unmarshal(rw.Body.Bytes(), &got) != nil {
		t.Fatalf("settings: %d %s", rw.Code, rw.Body)
	}
	ms := got.MediaServer
	if ms.Version != serverVersion || !ms.VersionKnown || !ms.VersionTested || ms.UntestedAllowed {
		t.Fatalf("Settings shows the media server as %+v, want version %s known and tested without the override", ms, serverVersion)
	}

	// The web client the fake lists runs the server's own version.
	for _, sess := range sessions() {
		if sess["DeviceId"] == webDeviceID && sess["ApplicationVersion"] != serverVersion {
			t.Fatalf("web client version %v, want %s", sess["ApplicationVersion"], serverVersion)
		}
	}
}
