package server

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/emby"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/plex"
)

// The words on Devices and in the media-server form follow the facts each
// adapter declares: only Jellyfin reads an app's device report; all three were
// tested on a live server (Emby and Plex on 2026-12-09).
func TestAdaptersDeclareWhatTheWordsRestOn(t *testing.T) {
	for _, c := range []struct {
		a        mediaserver.Adapter
		profiles bool
		verified string
	}{{jellyfin.Adapter, true, "live"}, {emby.Adapter, false, "live"}, {plex.Adapter, false, "live"}} {
		if c.a.Capabilities.ClientProfiles != c.profiles || c.a.Capabilities.Verified != c.verified {
			t.Errorf("%s: client_profiles=%v verified=%q, want %v %q", c.a.Kind,
				c.a.Capabilities.ClientProfiles, c.a.Capabilities.Verified, c.profiles, c.verified)
		}
	}
}

// GET /players carries the connected kind and its capabilities, which the
// Devices screen reads to choose its line and to hide the device-report button.
func TestPlayersCarryTheKindAndItsCapabilities(t *testing.T) {
	reg := mediaserver.Registry{jellyfin.Adapter, emby.Adapter, plex.Adapter}
	for _, kind := range []string{"jellyfin", "emby", "plex"} {
		media := &Media{}
		media.Set(fakeLib{}, kind, "http://media:8096", "k", "saved")
		s := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}, Media: media, Adapters: reg}).Handler())
		resp, m := do(t, "GET", s.URL+"/api/v1/players", "", "")
		s.Close()
		caps, _ := m["capabilities"].(map[string]any)
		if resp.StatusCode != 200 || m["media_server_kind"] != kind || caps == nil {
			t.Fatalf("%s: %d %v", kind, resp.StatusCode, m)
		}
		if got, want := caps["client_profiles"], kind == "jellyfin"; got != want {
			t.Errorf("%s: client_profiles = %v, want %v", kind, got, want)
		}
	}
}

// Devices: the Jellyfin-only line shows only for Jellyfin, a kind that reads
// no app report says so by name, and the device-report button is not offered
// there; the capture steps name the Jellyfin menu path only for Jellyfin.
func TestUIDevicesWordsFollowTheServerKind(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	dev := slice(t, js, "screens.devices = async v => {", "\n};\n")
	mustContain(t, "devices screen", dev,
		"reportLine(pl.media_server_kind, pl.capabilities);",
		"p.opens_in === 'in_app' && caps.client_profiles !== false ?",
		`data-kind="${esc(pl.media_server_kind || '')}"`)
	if containsAny(dev, "Jellyfin 12", "Advanced playback preferences") {
		t.Error("the Devices screen writes a Jellyfin-only line for every kind of server")
	}
	line := slice(t, js, "function reportLine(kind, caps) {", "\n}\n")
	mustContain(t, "reportLine", line,
		"if (!caps) return '';",
		"if (caps.client_profiles === false) return line(`Doctor does not read an app's device report from ${esc(kindName(kind))}",
		"if (kind === 'jellyfin') return line(\"Jellyfin 12 no longer passes an app's device profile in its session")
	mustContain(t, "app.js", js,
		"const CAPTUREHOW = {jellyfin: ' (in Jellyfin for Android TV: Settings › Playback › Advanced playback preferences › Troubleshooting)'};",
		"function captureHTML(c, kind) {", "in its settings${CAPTUREHOW[kind] || ''}.", "const h = captureHTML(c, el.dataset.kind);")
}

// First run and Settings share one media-server form: every kind the server
// lists is offered in the picker, none marked experimental (Emby and Plex were
// tested live on 2026-12-09).
func TestUIServerKindsAllOffered(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	// The first-run step draws the same form.
	mustContain(t, "app.js", js, "${serverFields('Connect')}`")
	form := slice(t, js, "function serverFields(button, off = '') {", "\n}\n")
	mustContain(t, "serverHTML", form,
		"const kinds = (S.settings || {}).media_server_kinds || [], kind",
		"${esc(k.name)}</option>")
	if containsAny(js, "experimental", "EXPERIMENTAL", "preview: not yet tested") {
		t.Error("the page still marks a media server kind experimental")
	}
	// The settings answer lists all three kinds, each tested live.
	media := &Media{}
	media.Set(fakeLib{}, "jellyfin", "http://media:8096", "k", "saved")
	reg := mediaserver.Registry{jellyfin.Adapter, emby.Adapter, plex.Adapter}
	ss := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}, Media: media, Adapters: reg}).Handler())
	defer ss.Close()
	resp, m := do(t, "GET", ss.URL+"/api/v1/settings", "", "")
	kinds, _ := m["media_server_kinds"].([]any)
	if resp.StatusCode != 200 {
		t.Fatalf("settings: %d", resp.StatusCode)
	}
	got := map[string]string{}
	for _, k := range kinds {
		km, _ := k.(map[string]any)
		caps, _ := km["capabilities"].(map[string]any)
		kind, _ := km["kind"].(string)
		got[kind], _ = caps["verified"].(string)
	}
	for _, kind := range []string{"jellyfin", "emby", "plex"} {
		if got[kind] != "live" {
			t.Errorf("settings: %s verified = %q, want live (all kinds: %v)", kind, got[kind], got)
		}
	}
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}
