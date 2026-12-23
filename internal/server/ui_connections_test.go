package server

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// connectionsBlock is the Radarr, Sonarr and qBittorrent part of Settings.
func connectionsBlock(t *testing.T, js string) string {
	t.Helper()
	return slice(t, js, "const ARRNAME = {radarr: 'Radarr', sonarr: 'Sonarr'};", "// Fixing: the kinds of fix this build runs.")
}

// Settings → Connections offers Radarr and Sonarr instances (add, edit,
// remove, Test and save, a path map with one example, the two switches, the
// webhook to paste) and one qBittorrent; each card says its last check.
func TestUIConnectionCards(t *testing.T) {
	s := srv("")
	defer s.Close()
	block := connectionsBlock(t, get(t, s.URL, "/app.js"))
	mustContain(t, "Connections", block,
		// Add one of each kind; a new card starts with the rescan on and the hint off.
		"data-addarr=\"${k}\"", ">Connect ${mine.length ? 'another ' : ''}${ARRNAME[k]}</button>", "arrCardHTML({kind: S.arrAdding, rescan_after_fix: true})",
		// Each app has its own block; a card's kind is fixed there and never switched on a saved entry.
		"const mine = list.filter(a => a.kind === k);", `data-kind="${esc(kind)}"`, "kind = card.dataset.kind",
		// Connected or not is said at a glance, and the answer lands on the card itself.
		"✓ Connected</span>", "Not answering</span>", "✓ Connected to ${nm}", "[data-arrnote]`]", "'#qnote'", "'Not saved. ' + e.message",
		`data-f="name"`, `data-f="url"`, `data-f="map"`,
		// The key is never shown back: a password field, empty, with "saved" said by the chip.
		`<input id="ay-${esc(key)}" data-f="key" type="password" autocomplete="new-password" placeholder="${a.api_key_set ? 'saved — leave empty to keep it' : 'paste it here'}">`,
		"Settings → General → Security.",
		// The path map with one example per kind.
		"['http://radarr:7878', '/movies=/library/films', 'film']", "['http://sonarr:8989', '/tv=/library/series', 'series']",
		"For example <code>${esc(ex[1])}</code>.",
		// The two switches, with their defaults said.
		`<input type="checkbox" data-f="rescan" ${a.rescan_after_fix ? 'checked' : ''}> Ask ${esc(nm)} to rescan the ${ex[2]} after a fix or an undo`,
		`<input type="checkbox" data-f="hint" ${a.import_hint ? 'checked' : ''}> Accept ${esc(nm)}'s "On Import" webhook`,
		"On by default.", "Off by default. A hint only", "It never starts a fix",
		// The webhook to paste, only for a saved instance whose hint is on.
		"if (a.id && a.import_hint) {", "Settings → Connect → + → Webhook. Tick <b>On Import</b> only, method POST",
		"URL <code>${esc(location.origin + (a.webhook_path || ''))}</code>", "Username <code>${esc(a.webhook_username || '')}</code>",
		"shown this once — copy it now", "data-newsecret", "new_webhook_secret: true",
		"S.arrFresh = null; // a new webhook password is shown once",
		// Test and save, Remove (asked twice), Cancel for a new one.
		">Test and save</button>", "data-arrdel", "data-arrcancel", "Remove — press again",
		// The last check: time, ok or the code; and the last import hint.
		"`Last check ${esc(when(c.at))}: `", "<span class=\"ok\">ok</span>", "esc(c.code || 'failed')",
		"Last import hint ${esc(when(h.at))}", "hintLine(a.last_hint)", "connRow(a.name || nm, a.last_check, a.url)", "connRow('qBittorrent', q.last_check, q.url)",
		// qBittorrent: address, the way it signs in, hold while seeding; read only.
		`<input id="qurl" autocomplete="off" placeholder="http://qbittorrent:8080"`, `<select id="qauth">`,
		`<div data-qauth="password">`, `<div data-qauth="api_key">`, `<input id="qpass" type="password" autocomplete="new-password"`,
		`<input type="checkbox" id="qhold" ${d.hold_while_seeding ? 'checked' : ''}> Hold while seeding`,
		// A qBittorrent that cannot be read falls back to the links, as the seeding decision says.
		`If qBittorrent cannot be read, the answer is "not known", never "not seeding", and the links to the file on disk decide`,
		"It never pauses, deletes, rechecks or moves a torrent.",
		"put({qbittorrent: null}", "put({retest: true}",
		// One API: every change is a PUT of the connections document.
		"api('/settings/connections', {method: 'PUT', json})",
		// Saving one card sends the others by id alone, so their saved fields stay.
		"(cv.arr || []).map(a => a.id === id ? Object.assign({id}, form()) : {id: a.id})",
	)
	if strings.Contains(block, `data-f="kind"`) {
		t.Error("a card can switch between Radarr and Sonarr again")
	}
	// Only the owner changes them, as the media-server card.
	if n := strings.Count(block, "off = settingsOff()"); n < 3 {
		t.Errorf("settingsOff() rules %d of the connection cards, want 3", n)
	}
	// A secret is never written into the page as a value.
	if m := regexp.MustCompile(`type="password"[^>]*value=`).FindString(block); m != "" {
		t.Errorf("a password field is filled in: %s", m)
	}
	// The connections are drawn from the API and wired on Settings.
	mustContain(t, "Connections", block, "const box = $('#s-arr'); if (!box) return;")
}

// The fields the cards send are the ones PUT /settings/connections takes
// (it refuses unknown fields), so the page and the API cannot drift apart.
func TestUIConnectionFieldsMatchAPI(t *testing.T) {
	s := srv("")
	defer s.Close()
	block := connectionsBlock(t, get(t, s.URL, "/app.js"))
	tags := func(v any) map[string]bool {
		m := map[string]bool{}
		rt := reflect.TypeOf(v)
		for i := 0; i < rt.NumField(); i++ {
			m[strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]] = true
		}
		return m
	}
	arrTags, qTags := tags(arrUpdate{}), tags(qbitUpdate{})
	form := slice(t, block, "const form = () => ({", "});")
	for _, f := range regexp.MustCompile(`(\w+): `).FindAllStringSubmatch(form, -1) {
		if !arrTags[f[1]] {
			t.Errorf("the Radarr/Sonarr card sends %q, which the API does not take", f[1])
		}
	}
	q := strings.TrimPrefix(slice(t, block, "const json = {qbittorrent: {", "}};"), "const json = {qbittorrent: {")
	for _, f := range regexp.MustCompile(`(\w+): `).FindAllStringSubmatch(q, -1) {
		if !qTags[f[1]] {
			t.Errorf("the qBittorrent card sends %q, which the API does not take", f[1])
		}
	}
	if !arrTags["new_webhook_secret"] || !arrTags["id"] {
		t.Error("the API no longer takes id or new_webhook_secret, which the cards send")
	}
}

// The set-up wizard points to the cards, optional, right after the device; Help says what each connection does and does not do.
func TestUIConnectionsWizardAndHelp(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	dev := slice(t, js, "async function wizDevice(st) {", "\n}\n")
	mustContain(t, "wizDevice", dev, "${WIZ_ARR}")
	mustContain(t, "app.js", js,
		"Optional: if you use Radarr, Sonarr or qBittorrent, connect them in <a href=\"#/settings?a=s-arr\">Settings → Connections</a>, now or later.",
		// Read by the owner only, for Home's prompt.
		"owner ? api('/settings/connections') : null", "conns: val(cn)",
	)
	help := slice(t, js, "screens.help = async v => {", "\n};\n")
	mustContain(t, "Help", help,
		`<div class="card" id="h-arr"><h3>Radarr, Sonarr and qBittorrent</h3>`,
		"never deletes, moves, renames, monitors or searches anything there; the rescan is the only thing it asks.",
		"<b>qBittorrent.</b> Read only", "never \"not seeding\"", "It never pauses, deletes, rechecks or moves a torrent.",
		"never starts a fix and never skips your fix hours")
	if !strings.Contains(js, `href="#/help?a=h-arr"`) {
		t.Error("the connection cards do not link to their help")
	}
}
