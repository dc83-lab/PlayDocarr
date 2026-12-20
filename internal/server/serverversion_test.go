package server

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/agentview"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

// versionLib is a library that says its version; set changes it, as an
// upgrade of the media server would.
type versionLib struct {
	fakeLib
	mu      sync.Mutex
	version string
	err     error
}

func (l *versionLib) Info(context.Context) (mediaserver.Info, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return mediaserver.Info{Kind: "jellyfin", Name: "Jellyfin", Version: l.version}, l.err
}

func (l *versionLib) set(v string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.version, l.err = v, err
}

// newVersionRig is the fix rig over a Jellyfin that says version v.
func newVersionRig(t *testing.T, v string, allow bool) (*analysisRig, *versionLib) {
	t.Helper()
	var lib *versionLib
	rig := newRigWithFixes(t, "", (&fakeFixer{}).run, func(c *Config) {
		lib = &versionLib{fakeLib: c.Library.(fakeLib), version: v}
		c.Library, c.Adapters, c.AllowUntestedServer = lib, mediaserver.Registry{jellyfin.Adapter}, allow
	})
	if resp, _ := do(t, "PUT", rig.url+"/api/v1/settings/work", "",
		openWork()); resp.StatusCode != 200 {
		t.Fatalf("work settings: %d", resp.StatusCode)
	}
	do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	return rig, lib
}

func TestFixesAreRefusedOnAnUntestedServerVersion(t *testing.T) {
	rig, lib := newVersionRig(t, "10.10.7", false)
	// An untested minor: the fix is refused with the code, the message names
	// the version and the tested ones.
	resp, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
	msg, _ := m["message"].(string)
	if resp.StatusCode != 409 || m["error"] != RefuseServerVersionUntested ||
		!strings.Contains(msg, "Jellyfin 10.10.7") || !strings.Contains(msg, "10.11, 12.4") || !strings.Contains(msg, EnvAllowUntestedServer) {
		t.Fatalf("untested minor: %d %v", resp.StatusCode, m)
	}
	// Reports still run.
	if resp, _ := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`); resp.StatusCode != 201 {
		t.Fatalf("report on an untested server: %d", resp.StatusCode)
	}
	_, s := do(t, "GET", rig.url+"/api/v1/settings", "", "")
	ms := s["media_server"].(map[string]any)
	if ms["version"] != "10.10.7" || ms["version_known"] != true || ms["version_tested"] != false ||
		mustString(ms["tested_versions"]) != `["10.11","12.4"]` || ms["untested_allowed"] != false {
		t.Fatalf("settings: %v", ms)
	}

	// A tested minor at any patch: the request goes through (nothing is
	// analysed yet, so it is refused per file, not as a whole).
	lib.set("10.11.5", nil)
	resp, m = do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
	if resp.StatusCode != 200 || refusalCodes(m) != RefuseNotLossless {
		t.Fatalf("tested patch: %d %v", resp.StatusCode, m)
	}
	_, s = do(t, "GET", rig.url+"/api/v1/settings", "", "")
	if ms := s["media_server"].(map[string]any); ms["version"] != "10.11.5" || ms["version_tested"] != true {
		t.Fatalf("settings after the upgrade: %v", ms)
	}

	// The server cannot be asked now: the version it said last decides.
	lib.set("", errors.New("connection refused"))
	if resp, _ := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`); resp.StatusCode == 409 {
		t.Fatal("a tested server that did not answer once was refused")
	}
	// An empty or unparsable version is untested.
	for _, v := range []string{"", "nightly"} {
		lib.set(v, nil)
		if resp, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`); resp.StatusCode != 409 || m["error"] != RefuseServerVersionUntested {
			t.Fatalf("version %q: %d %v", v, resp.StatusCode, m)
		}
	}
}

func TestTheOverrideAllowsFixesOnAnUntestedServer(t *testing.T) {
	rig, _ := newVersionRig(t, "10.10.7", true)
	resp, m := do(t, "POST", rig.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
	if resp.StatusCode != 200 || refusalCodes(m) != RefuseNotLossless {
		t.Fatalf("override: %d %v", resp.StatusCode, m)
	}
	if err := rig.api.FixGate(context.Background()); err != nil {
		t.Fatalf("gate with the override: %v", err)
	}
	_, s := do(t, "GET", rig.url+"/api/v1/settings", "", "")
	if ms := s["media_server"].(map[string]any); ms["version_tested"] != false || ms["untested_allowed"] != true {
		t.Fatalf("settings: %v", ms)
	}
}

// A plan approval refused by the gate answers with the same code; an agent
// gets its static error of that code.
func TestAnUntestedServerRefusalReadsTheSameOnEveryRoute(t *testing.T) {
	s := New(Config{})
	err := error(&UntestedServerError{Name: "Emby", Version: "4.9.1", Tested: []string{"4.10"}})
	w := httptest.NewRecorder()
	s.planError(w, err, "no such plan")
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"error":"`+RefuseServerVersionUntested+`"`) ||
		!strings.Contains(w.Body.String(), "Emby 4.9.1 has not been tested") {
		t.Fatalf("plan route: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	s.agentFail(w, err)
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"code":"`+agentview.ErrServerVersionUntested+`"`) ||
		strings.Contains(w.Body.String(), "4.9.1") {
		t.Fatalf("agent route: %d %s", w.Code, w.Body)
	}
	if got := (&UntestedServerError{Name: "Plex Media Server"}).Error(); !strings.Contains(got, "could not be read") ||
		!strings.Contains(got, "tested: none") {
		t.Fatalf("unknown version: %s", got)
	}
}

// The Home page says it in one line, from the settings it already reads.
func TestUIUntestedServerVersionLine(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"if (ms.source === 'none' || !ms.version_known || ms.version_tested) return '';",
		"has not been tested with this release: ${ms.untested_allowed",
		"`reports only (tested: ${esc(tested)}).`",
		"server_version_untested: 'the media server runs a version this release was not tested with",
		// Settings → Media server names the version either way.
		"${sessionsRefusedNote('ms-sessions-refused')}${serverVersionLine(m)}",
		"Version ${esc(m.version)}, tested with this release.")
	if body := slice(t, js, "screens.home = async v => {", "\n};\n"); strings.Count(body, "versionUntestedNote()") != 1 {
		t.Error("Home does not show the untested-version line once")
	}
}
