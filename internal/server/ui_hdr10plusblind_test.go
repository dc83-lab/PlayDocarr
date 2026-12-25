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

// Jellyfin and Plex tell an HDR10+ stream from HDR10; Emby 4.10 does not.
func TestAdaptersDeclareWhetherTheyReportHDR10Plus(t *testing.T) {
	for _, c := range []struct {
		a    mediaserver.Adapter
		want bool
	}{{jellyfin.Adapter, true}, {emby.Adapter, false}, {plex.Adapter, true}} {
		if got := c.a.Capabilities.ReportsHDR10Plus; got != c.want {
			t.Errorf("%s: reports_hdr10plus = %v, want %v", c.a.Kind, got, c.want)
		}
	}
}

// GET /settings carries the connected kind's capabilities, so the page reads
// reports_hdr10plus without matching kinds; GET /players carries it too.
func TestSettingsCarryTheConnectedKindsHDR10PlusCapability(t *testing.T) {
	reg := mediaserver.Registry{jellyfin.Adapter, emby.Adapter, plex.Adapter}
	for _, kind := range []string{"jellyfin", "emby", "plex"} {
		media := &Media{}
		media.Set(fakeLib{}, kind, "http://media:8096", "k", "saved")
		s := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}, Media: media, Adapters: reg}).Handler())
		resp, m := do(t, "GET", s.URL+"/api/v1/settings", "", "")
		_, pl := do(t, "GET", s.URL+"/api/v1/players", "", "")
		s.Close()
		ms, _ := m["media_server"].(map[string]any)
		caps, _ := ms["capabilities"].(map[string]any)
		if resp.StatusCode != 200 || caps == nil {
			t.Fatalf("%s: %d %v", kind, resp.StatusCode, m)
		}
		want := kind != "emby"
		if caps["reports_hdr10plus"] != want {
			t.Errorf("%s: settings reports_hdr10plus = %v, want %v", kind, caps["reports_hdr10plus"], want)
		}
		if pc, _ := pl["capabilities"].(map[string]any); pc == nil || pc["reports_hdr10plus"] != want {
			t.Errorf("%s: players capabilities = %v, want reports_hdr10plus %v", kind, pl["capabilities"], want)
		}
	}
	// A kind this build does not list has no capabilities: the page then says nothing.
	media := &Media{}
	media.Set(fakeLib{}, "other", "http://media:8096", "k", "saved")
	s := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}, Media: media, Adapters: reg}).Handler())
	defer s.Close()
	_, m := do(t, "GET", s.URL+"/api/v1/settings", "", "")
	if ms, _ := m["media_server"].(map[string]any); ms == nil || ms["capabilities"] != nil {
		t.Errorf("unlisted kind: media_server = %v, want capabilities null", m["media_server"])
	}
}

// The one line about HDR10+ on Emby: read from the connected server's
// capability, said once in the Library, the report and Devices, and on Help.
func TestUIHDR10PlusBlindServerSaidOnce(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	const words = "does not tell HDR10+ from HDR10, so files that only fail because of HDR10+ are not found."
	mustContain(t, "app.js", js,
		"ms.source !== 'none' && !!ms.capabilities && ms.capabilities.reports_hdr10plus === false",
		"${esc(cap1(kindName(S.settings.media_server.kind)))} "+words,
		"Emby "+words)
	for _, sc := range []struct{ name, start string }{
		{"library", "function renderFiles(rep, d) {"},
		{"report", "screens.report = async v => {"},
		{"devices", "screens.devices = async v => {"},
	} {
		end := "\n};\n"
		if strings.HasPrefix(sc.start, "function") {
			end = "\n}\n"
		}
		body := slice(t, js, sc.start, end)
		if n := strings.Count(body, "hdr10PlusNote()"); n != 1 {
			t.Errorf("%s screen: hdr10PlusNote() appears %d times, want once", sc.name, n)
		}
	}
	help := slice(t, js, "screens.help = async v => {", "\n};\n")
	mustContain(t, "help screen", help, "Emby "+words)
}
