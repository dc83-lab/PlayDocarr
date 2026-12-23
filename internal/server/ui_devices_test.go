package server

import (
	"regexp"
	"strings"
	"testing"
)

// The page's device is held by the server: the one read of the old browser
// key is the one-time migration, which forgets it afterwards.
func TestUIDeviceFromTheServer(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	i := strings.Index(js, "async function migrateLocalDevice() {")
	if i < 0 {
		t.Fatal("app.js has no migrateLocalDevice")
	}
	j := i + strings.Index(js[i:], "\n}\n")
	mig := js[i:j]
	if strings.Count(js, "dpd_profile") != strings.Count(mig, "dpd_profile") {
		t.Error("dpd_profile is used outside the one-time migration")
	}
	if strings.Count(mig, "store.get('dpd_profile')") != 1 || !strings.Contains(mig, "store.del('dpd_profile')") {
		t.Error("the migration must read the old key once and remove it")
	}
	for _, want := range []string{
		"json: {name: 'My device', profile_id: old}", // the name the plan fixes
		"if (!canEditDevices()) return;",             // only an owner's page creates it
		"await migrateLocalDevice();",                // at load
		"localStorage.removeItem(k)",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	if strings.Contains(js, "store.set('dpd_profile'") {
		t.Error("the page still keeps its device in the browser")
	}
	// The device comes from GET /devices; the current one is the default; a
	// report is made for it by device_id.
	for _, want := range []string{
		"const r = await api('/devices');",
		"const device = () => S.devices.find(d => d.is_default) || null;",
		"json: d ? {device_id: d.id} : {profile_id: profileId()}",
		"const canEditDevices = () => S.me.role === 'owner' && S.devicesKept;",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
}

// The picker changes the server's device through the API, and only for an
// owner: every device write control is drawn only when canEditDevices().
func TestUIDevicePickerUsesTheAPI(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	for _, want := range []string{
		// "Make current" makes the device the default.
		"api(path(at(b)), {method: 'PUT', json: {default: true}})",
		// The profile picker sets the current device's profile, or makes "My device".
		"api('/devices/' + encodeURIComponent(d0.id), {method: 'PUT', json: {profile_id: b.dataset.pick}})",
		"api('/devices', {method: 'POST', json: {name: 'My device', profile_id: b.dataset.pick}})",
		"const pick = !edit || mine ? '' :",
		// Create, from a player, delete in two clicks.
		"api('/devices', {method: 'POST', json: {name: $('#dvname').value.trim(), profile_id: $('#dvprof').value}})",
		"json: {name: uniqueDevName(base), profile_id: p.profile_id, player_ids: [p.id]}",
		"api(path(at(b)), {method: 'DELETE'})",
		"'Delete now — players and reports stay'",
		// The rows and the add form exist only for an owner.
		"${edit ? `<span class=\"row\" style=\"margin-left:auto\">",
		"if (edit) h += `<div class=\"row\" style=\"margin-top:12px\"><input id=\"dvname\"",
		"if (!edit || p.state !== 'mine' || !p.profile_id) return '';",
		"if (edit && DEVUI.edit === d.id)",
		// Home and Library name the device, then its profile.
		"For <a href=\"#/devices\">${deviceWords()}</a>.",
		"rep.device_name ? `For ${esc(rep.device_name)} (${esc(rep.profile.name)})`",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	// Writes go through api() only.
	dev := devicesBlock(t, js)
	if strings.Contains(dev, "fetch(") || strings.Contains(dev, "localStorage") {
		t.Error("the Devices block calls fetch or localStorage directly")
	}
}

// Every device name, player name and profile name the page shows goes
// through esc().
func TestUIDeviceNamesEscaped(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	field := regexp.MustCompile(`\b(d|d0|o|other|others\[0\]|b|rep)\.(name|profile_name|device|client|device_name)\b(\s*(?:===|!==|\?|\.toLowerCase))?`)
	n := 0
	for _, line := range strings.Split(js, "\n") {
		if strings.Contains(line, "fitDevName(") { // a name sent to the API, not shown
			continue
		}
		for _, loc := range field.FindAllStringSubmatchIndex(line, -1) {
			if loc[6] >= 0 {
				continue
			}
			n++
			before := line[:loc[0]]
			at := strings.LastIndex(before, "esc(")
			if at < 0 || strings.Count(before[at:], "(") <= strings.Count(before[at:], ")") {
				t.Errorf("%s is shown without esc(): %s", line[loc[0]:loc[1]], strings.TrimSpace(line))
			}
		}
	}
	if n < 10 {
		t.Errorf("only %d device values found; the check reads the wrong names", n)
	}
}

func devicesBlock(t *testing.T, js string) string {
	t.Helper()
	i := strings.Index(js, "const DEVUI = {edit: '', del: ''};")
	j := strings.Index(js, "// The device-report window of each player")
	if i < 0 || j < i {
		t.Fatal("app.js has no Devices block")
	}
	return js[i:j]
}

// Revmux round 01: the page re-reads the current device before it shows or
// starts a check, names a device only from characters the server accepts,
// and tells a gone player by its last sighting, not by an empty name.
func TestUIDeviceFreshAndNamedLikeTheServer(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	for _, fn := range []string{"async function latestReport() {", "async function newReport() {"} {
		i := strings.Index(js, fn)
		if i < 0 {
			t.Fatalf("app.js has no %q", fn)
		}
		body := js[i : i+strings.Index(js[i:], "\n}\n")]
		if !strings.Contains(body, "await loadDevices();") {
			t.Errorf("%s does not re-read the devices", fn)
		}
	}
	if strings.Contains(js, `\p{N}\p{Mn}`) || !strings.Contains(js, `\p{Nd}\p{Mn}`) {
		t.Error(`fitDevName must keep decimal digits only (\p{Nd}), as the server does`)
	}
	words := slice(t, js, "const playerWords = b => {", "\n};\n")
	mustContain(t, "playerWords", words,
		"if (b.last_seen) return", // a seen player by its last sighting
		// one bound from the server's device list, not seen playing yet, is not "gone"
		"const k = b.known_to_server ? b : (S.known || []).find(x => x.id === b.id);",
		"return k ? knownWords(k) : `<span class=\"mut\">a player not seen any more</span>`;")
}

// Task 7 of the tour fixes: the players the media server already knows are
// offered on the device step and on Devices, bound like a seen player, with
// the profile the app suggests preselected; names stay text.
func TestUIKnownPlayersFromTheServer(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"const KNOWN_WORDS = 'Known to your server, not seen playing by this service yet';",
		"async function loadKnown() { try { S.known = (await api('/players/known')).players || []; } catch (e) { S.known = []; } }",
		"const unboundKnown = () => (S.known || []).filter(k => !deviceOf(k.id));",
		// Devices reads the list with the rest and lists it under the seen players.
		"api('/symptoms'), loadDevices(), loadKnown()]);",
		"h += knownPlayersHTML(edit);",
		// A known player's profile select is not one of a seen player's saved-on-change questions.
		"document.querySelectorAll('.player[data-id] select').forEach(sel => sel.onchange",
		// The edit form offers them as players to bind.
		"${fromServer.recent.map(k => box(k.id, knownWords(k), false, null)).join('')}", "${fromServer.older.map(k => box(",
		// Active in the last 30 days first; the older ones are behind a toggle, never dropped.
		"const KNOWN_DAYS = 30;", "return recent.length ? {recent, older} : {recent: older, older: []};",
		"group('Older devices', older, words)", "<summary>Show older devices (${older.length})</summary>",
	)
	known := slice(t, js, "function knownPlayersHTML(edit) {", "\n}\n")
	mustContain(t, "knownPlayersHTML", known,
		"if (!known.length) return '';", // Plex: nothing is drawn
		"profileOptions(k.suggested_profile || newProfile(profileId()))",
		"${esc(k.device || 'unnamed device')}", "esc(k.client)", "esc(k.last_user)", "esc(when(k.last_activity))",
		"(edit ? `", // only an owner gets the button
	)
	wire := slice(t, js, "function wireDevices() {", "\n}\n")
	mustContain(t, "wireDevices", wire,
		"document.querySelectorAll('button[data-fromknown]')",
		"json: {name: uniqueDevName(base), profile_id: b.parentElement.querySelector('[data-kprof]').value, player_ids: [k.id]}")
	step := slice(t, js, "async function wizDevice(st) {", "\n}\n")
	mustContain(t, "wizDevice", step,
		"await loadKnown();",
		"h += seen.length || known.length ?",
		"No player seen yet — that is fine.") // a server with no device list and nothing seen
	dev := slice(t, js, "function wireWizDevice() {", "\n}\n")
	mustContain(t, "wireWizDevice", dev,
		"group('Seen playing', seen,", "group(KNOWN_WORDS, recent,",
		"const g = document.createElement('optgroup'); g.label = label;",
		"const p = seen.find(x => x.id === sel.value) || known.find(x => x.id === sel.value);",
		"const pid = p.profile_id || p.suggested_profile;")
}

// Devices has a "Tested setups" section after the profile picker, from the
// same table the first run shows.
func TestUIDevicesTestedSetups(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"Add a profile</a> — contributions welcome.</div>`;\n  h += `<h2>Tested setups</h2><div class=\"card\">${setupsHTML()}</div>`;")
}
