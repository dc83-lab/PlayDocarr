package server

import (
	"net/http/httptest"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/emby"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/plex"
)

// Settings → Schedule & storage has the same switch in the same words: the owner saves it
// on its own; fixed by the environment it is read-only, with the variable named.
func TestUISettingsForecastSwitch(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "Settings", slice(t, js, "screens.settings = async v => {", "\n};\n"),
		"api('/settings/forecast')", "forecastHTML(val(fcR)) + fixTypesHTML()", "wireForecast();")
	mustContain(t, "forecastHTML", slice(t, js, "function forecastHTML(fc) {", "\n}\n"),
		`<div id="s-forecast">`,
		"const off = forecastLocked(fc) || settingsOff();",
		`<input type="checkbox" id="fcon" ${fc.enabled ? 'checked' : ''} ${off ? 'disabled' : ''}> ${FORECAST_QUESTION}</label> ${disabledHint(off)}`,
		"${FORECAST_ABOUT}",
		`${off ? '' : `+"`"+`<div class="row savebar">${saveButton('id="fcsave"', 'Save the forecast setting')}`)
	mustContain(t, "wireForecast", slice(t, js, "function wireForecast() {", "\n}\n"),
		"api('/settings/forecast', {method: 'PUT', json: {enabled: $('#fcon').checked}})",
		"msg.textContent = e.message; b.disabled = false;")
	mustContain(t, "forecastLocked", slice(t, js, "const forecastLocked = fc => [", ".join(' ');"),
		"fc.set_by === '"+ForecastSetByEnvironment+"' ? ",
		"Set by the environment: <code>"+EnvForecast+"=${fc.enabled ? 'on' : 'off'}</code> decides this. Remove the variable and restart the service to change it here.",
		"noDryRun() ? ", "${esc(kindName(S.settings.media_server.kind))} is never asked.")
}

// The page tells Jellyfin from the others by the capability the settings
// carry, so only an adapter with a dry run may declare one.
func TestSettingsSayWhichServerHasADryRun(t *testing.T) {
	js := func() string { s := srv(""); defer s.Close(); return get(t, s.URL, "/app.js") }()
	mustContain(t, "app.js", js, "return ms.source !== 'none' && !!ms.capabilities && ms.capabilities.dry_run === false; };")
	reg := mediaserver.Registry{jellyfin.Adapter, emby.Adapter, plex.Adapter}
	for _, kind := range []string{"jellyfin", "emby", "plex"} {
		media := &Media{}
		media.Set(fakeLib{}, kind, "http://media:8096", "k", "saved")
		s := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}, Media: media, Adapters: reg}).Handler())
		resp, m := do(t, "GET", s.URL+"/api/v1/settings", "", "")
		s.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d %v", kind, resp.StatusCode, m)
		}
		if got, want := sub(sub(m, "media_server"), "capabilities")["dry_run"], kind == "jellyfin"; got != want {
			t.Errorf("%s: dry_run = %v, want %v", kind, got, want)
		}
	}
}
