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

// The first run asks about the forecast once, between the device and the
// report: Yes or Not now, saved through the API; the server's answered flag,
// not the browser, remembers that it was asked.
func TestUIFirstRunForecastQuestion(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	// The words of the decision, once in the page: both places read the same two constants.
	mustContain(t, "app.js", js,
		"const FORECAST_QUESTION = 'Ask Jellyfin how each file would play on your player?';",
		`const FORECAST_ABOUT = "The service asks Jellyfin's own dry run, inside the work window, one question every few seconds; no film is streamed. `+
			`It is the stronger evidence: with it on, a fix for a player waits for Jellyfin's answer or for the film being played there.";`,
		"const WIZARD = [wizSignIn, wizServer, wizDevice, wizForecast, wizReport, wizOriginals, wizConsent, wizAlert];",
		"3: wireWizForecast,")
	mustContain(t, "wizardState", slice(t, js, "async function wizardState() {", "\n}\n"),
		"api('/settings/forecast')",
		"const forecastDone = !fc || fc.answered || !!forecastLocked(fc);")
	step := slice(t, js, "function wizForecast(st) {", "\n}\n")
	mustContain(t, "wizForecast", step,
		"<h2>${FORECAST_QUESTION}</h2>", "${FORECAST_ABOUT}",
		`<button id="wfcyes">Yes</button><button id="wfcno" class="outline strong">Not now</button>`,
		`<a href="#/settings?a=s-forecast">Settings → Fixing</a> changes it at any time.`,
		// Another server: skipped, with the reason. The environment: the value in force, no buttons.
		`if (noDryRun()) return h + `+"`"+`<div class="small" id="wfcskip">Skipped. ${locked}</div>${next}`+"`;",
		`if (locked) return h + `+"`"+`<div class="small" id="wfcenv" style="margin-top:8px"><b>${fc.enabled ? 'On' : 'Off'}.</b> ${locked}</div>${next}`+"`;")
	if strings.Index(step, `id="wfcyes"`) < strings.Index(step, `id="wfcenv"`) {
		t.Error("the buttons are drawn before the environment is looked at")
	}
	mustContain(t, "wireWizForecast", slice(t, js, "function wireWizForecast() {", "\n}\n"),
		"try { await api('/settings/forecast', {method: 'PUT', json: {enabled}}); wizardNext(); }",
		"yes.onclick = () => answer(true);", "no.onclick = () => answer(false);",
		"msg.textContent = e.message; yes.disabled = no.disabled = false;")
	// The wizard passes over a question nobody can answer here; the report step says it did, and why.
	mustContain(t, "app.js", js, "The forecast question was skipped. ${why}", "<h2>Here is what we found</h2>${forecastNote(st.fc)}")
}

// Settings → Fixing has the same switch in the same words: the owner saves it
// on its own; fixed by the environment it is read-only, with the variable named.
func TestUISettingsForecastSwitch(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "Settings", slice(t, js, "screens.settings = async v => {", "\n};\n"),
		"api('/settings/forecast')", "${forecastHTML(val(fcR))}${fixTypesHTML()}</section>", "wireForecast();")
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
