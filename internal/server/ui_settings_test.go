package server

import (
	"regexp"
	"strings"
	"testing"
)

func settingsBlock(t *testing.T, js string) string {
	t.Helper()
	return slice(t, js, "// ---- Settings ----", "// ---- Help ----")
}

// Settings (design product-surface-v1 §2, §3) has the seven sections in order,
// and every link into Settings anywhere on the page names an anchor that exists.
func TestUISettingsSections(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"const SECTIONS = [['s-connections', 'Connections'], ['s-libraries', 'Libraries'], ['s-fixing', 'Fixing'], ['s-access', 'Agents & access'], ['s-cleanup', 'Cleanup'], ['s-sharing', 'Share results'], ['s-system', 'System']];")
	page := slice(t, js, "screens.settings = async v => {", "\n};\n")
	last := -1
	for _, id := range []string{"s-connections", "s-libraries", "s-fixing", "s-access", "s-cleanup", "s-sharing", "s-system"} {
		i := strings.Index(page, `<section id="`+id+`">`)
		if i < 0 {
			t.Errorf("Settings has no section %s", id)
			continue
		}
		if i < last {
			t.Errorf("section %s is out of order", id)
		}
		last = i
	}
	// The page's own links (index.html: the mode badge) count as much as app.js's.
	html := get(t, s.URL, "/")
	mustContain(t, "index.html", html, `<a id="mode" class="badge" href="#/settings?a=s-fixing"`)
	for name, src := range map[string]string{"app.js": js, "index.html": html} {
		for _, m := range regexp.MustCompile(`#/settings\?a=([a-z0-9-]+)`).FindAllStringSubmatch(src, -1) {
			if !strings.Contains(js, `id="`+m[1]+`"`) && !strings.Contains(html, `id="`+m[1]+`"`) {
				t.Errorf("%s links #/settings?a=%s, but no element has that id", name, m[1])
			}
		}
		for _, old := range []string{"s-work", "s-install", "Settings → Work", "Fix hours and limits"} {
			if strings.Contains(src, old) {
				t.Errorf("%s still names %q", name, old)
			}
		}
	}
	// Connections carries the media server, Radarr, Sonarr and qBittorrent, and notifications.
	mustContain(t, "Settings", page,
		"<section id=\"s-connections\"><h2>Connections</h2><div id=\"s-connover\">${connOverviewHTML(cv)}</div>${serverHTML()}<div id=\"s-arr\">${arrBox}</div><div id=\"s-notify\">",
		"api('/settings/connections')", "if (cv) wireConnections(cv);",
		"await drawAccess();\n  await drawCleanup(ov);\n  await drawSharing();")
	mustContain(t, "app.js", js, `<div id="s-server"><h3>Media server</h3>`)
	if strings.Contains(js, "Not offered in this version: the service does not connect to them yet") {
		t.Error("app.js still says Radarr, Sonarr and qBittorrent are not offered")
	}
}

// One "Show advanced" toggle, remembered in this browser, shows the rarely
// needed fields; hiding them is CSS only, so unsaved input survives a toggle.
func TestUISettingsAdvancedToggle(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	block := settingsBlock(t, js)
	mustContain(t, "Settings", block,
		"const ADVANCED = 'dpd_settings_advanced';",
		"adv = store.get(ADVANCED) === '1'",
		`<input type="checkbox" id="advtog" ${adv ? 'checked' : ''}> Show advanced`,
		"h += `<div id=\"settings\"${adv ? ' class=\"showadv\"' : ''}>`;",
		"tog.onchange = () => { store.set(ADVANCED, tog.checked ? '1' : ''); $('#settings').classList.toggle('showadv', tog.checked); };",
		// What it hides: the scratch reserve, the replace details, the container settings.
		`<div class="adv"><label for="wkfactor">`, `<details class="sect adv">`, `<div class="adv"><h3>Container settings</h3>`)
	if n := strings.Count(block, "store.set(ADVANCED"); n != 1 {
		t.Errorf("the toggle is stored %d times", n)
	}
	css := get(t, s.URL, "/app.css")
	if !strings.Contains(css, "#settings:not(.showadv) .adv{display:none}") {
		t.Error("app.css does not hide .adv while advanced is off")
	}
}

// A disabled control always says why (design §2): every disabled attribute the
// Settings code writes sits next to its reason, and every save is the owner's,
// off with the reason for anyone else (agents never write settings).
func TestUISettingsDisabledSaysWhy(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	block := settingsBlock(t, js)
	attr := regexp.MustCompile(`'disabled'|\sdisabled[\s>]`)
	n := 0
	for _, line := range strings.Split(block, "\n") {
		if !attr.MatchString(line) {
			continue
		}
		n++
		if !strings.Contains(line, "disabledHint(") && !strings.Contains(line, "not available: ") {
			t.Errorf("a disabled control without its reason: %s", strings.TrimSpace(line))
		}
	}
	if n < 8 {
		t.Errorf("only %d disabled controls found; the check reads the wrong block", n)
	}
	mustContain(t, "Settings", block,
		"const settingsOff = () => S.me.role === 'owner' ? '' : 'Only the owner changes settings'",
		"const saveButton = (attr, label) => { const off = settingsOff(); return `<button ${attr} ${off ? 'disabled' : ''}>${label}</button>${disabledHint(off)}`; };",
		"if (off) h += `<div class=\"card banner small\">${off} Everything here shows what is in force.</div>`;",
		"const mOff = m.editable === false ? 'This server takes its connection from the container settings only.' : settingsOff();",
		// The kinds of fix are not switches here, and each says why.
		"<input type=\"checkbox\" disabled ${on ? 'checked' : ''}> ${esc(FIXNAME[k][0])}</label> ${disabledHint(why)}",
		// The remux is on by default, and Fixing says how to turn it off.
		"k === 'remux_to_mkv' ? 'On. Not changed here: PLAYDOCARR_REMUX_FIX=off in the container settings turns it off.'",
		"'Not changed here: fixes are off on this server.'", "a container setting; change it there and restart.")
	for _, save := range []string{`saveButton('id="wksave"'`, `saveButton('id="nsave"'`, "saveButton(`data-psave=", "saveButton(`data-osave=", `saveButton('id="agsave"'`} {
		if !strings.Contains(block, save) {
			t.Errorf("Settings does not make %s through saveButton", save)
		}
	}
	for _, raw := range []string{`<button id="wksave">`, `<button id="nsave">`, `<button data-psave=`} {
		if strings.Contains(block, raw) {
			t.Errorf("a save button is written without its owner rule: %s", raw)
		}
	}
}

// The originals choice per library (decision 2026-12-07): keep both, or replace
// with the days the original is kept (at once, 3, 14, any) and the consent
// sentence; while the gate is shut, replace is off with the server's reason.
func TestUISettingsOriginalsChoice(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	block := settingsBlock(t, js)
	mustContain(t, "Settings", block,
		"api('/settings/originals')",
		"const KEEPDAYS = [0, 3, 14];",
		"${originalsChoiceHTML(origs[l.id], (ov || {}).suggested_keep_days, {report: true, kbOff})}",
		"<legend>What happens to the original of a fixed film</legend>",
		"value=\"report_only\" ${c.choice === 'report_only' ? 'checked' : ''}> Report only</label>",
		"value=\"keep_both\" ${c.choice === 'keep_both' ? 'checked' : ''} ${kbOff ? 'disabled' : ''}> Keep both</label>",
		"value=\"replace\" ${c.choice === 'replace' ? 'checked' : ''} ${rOff ? 'disabled' : ''}> Replace the original with the copy</label> ${disabledHint(rOff)}",
		"const rOff = o.replace_enabled ? '' : REPLACE_LATER, kbOff = c.choice === 'keep_both' ? '' : opts.kbOff || '';",
		"${n === 0 ? 'delete at once' : plural(n, 'day')}",
		`data-odays value="${custom ? esc(days) : ''}"`,
		"By choosing replace you agree that the service deletes the original by itself, without asking again, once this time is up and the copy has played directly on your device with nobody reporting a problem. Until then it stays and takes its space.",
		"A film still seeding keeps its original until seeding ends. A deleted original cannot come back.",
		"This library only reports now. Saving a choice says what happens to an original; it starts nothing by itself.",
		"api('/settings/originals/' + encodeURIComponent(id), {method: 'PUT', json})",
		"json.keep_original_days = +(d === 'custom' ? n.value : d);",
		"'Choose how long to keep the original.'",
	)
	// The first run asks keep both or replace only: its own button is the report-only answer.
	mustContain(t, "app.js", js, "originalsChoiceHTML(l, (st.o || {}).suggested_keep_days, {first: true})")
	// The page's call is the owner's route, and replace is refused while the gate is shut.
	spec := get(t, s.URL, "/api/v1/openapi.yaml")
	i := strings.Index(spec, "  /settings/originals/{root}:")
	if i < 0 || !strings.Contains(spec[i:i+1200], "x-dpd-role: owner") || !strings.Contains(spec[i:], "replace_gate_closed") {
		t.Error("PUT /settings/originals/{root} is not documented as the owner's with the gate refusal")
	}
}

// Cleanup has the automatic purge per library — on only by the person's choice
// to replace, changed only in Libraries — and the purge list with its run.
func TestUISettingsCleanup(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	block := settingsBlock(t, js)
	mustContain(t, "Settings", block,
		"<code>${esc(l.root)}</code> — ${o.auto_purge",
		"by your choice to replace originals",
		"only a run you start below deletes anything",
		"Changed only in Libraries, by the owner in person. An agent can never start or allow a purge.",
		"Nothing to clean up: this server runs without fixes, so it keeps no hidden copies.")
}

// Share results (E8): the question word for word as the server has it, the
// privacy text, the report from the API shown whole as text, Copy, Download
// with its warning word for word, and the form link without a Referer; the
// page itself sends the report nowhere.
func TestUISettingsShareResults(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"const SHARE_QUESTION = '"+SharePrepareQuestion+"';",
		`const SHARE_DOWNLOAD = "Downloading saves the report on this computer. Attaching it in GitHub uploads it at once, even if you close the form without posting, and anyone with the attachment's link can read it.";`)
	privacy := slice(t, js, "const SHARE_PRIVACY = [", "\n];\n")
	for _, want := range []string{"What it holds: this service\\'s version, the media server\\'s kind and version, and for each of your own players",
		"Never a film title, file name, folder, address, user name, or a device or server id.",
		"Posting needs a GitHub account. A posted report is public, under your GitHub account.",
		"GitHub sees your browser\\'s IP address", "This service itself sends nothing.", "(CC0-1.0)",
		"the maintainer can delete the issue", "Copies others made before then may persist.",
		`rel="noreferrer noopener"`} {
		if !strings.Contains(privacy, want) {
			t.Errorf("the privacy text lacks %q", want)
		}
	}
	draw := slice(t, js, "async function drawSharing() {", "\n}\n")
	mustContain(t, "drawSharing", draw,
		// One answer carries the report, its form links and its hash.
		"st = await api('/share/status?report=1');",
		"${esc(SHARE_QUESTION)}</label>",
		"<ul class=\"small\">${SHARE_PRIVACY.map(p => `<li>${p}</li>`).join('')}</ul>",
		"readonly aria-label=\"The report, exactly as you would post it\"",
		"const text = JSON.stringify(st.report, null, 2), long = text.length > SHARE_FIELD_MAX,",
		"ta.value = text;",
		// A report the form's field cannot take is attached instead, and the page says so.
		"if (long) h += `<div class=\"warn small\"",
		"the form's Report field takes ${num(SHARE_FIELD_MAX)}. Download it, attach the file in the form's Note field instead, and write \"attached\" in the Report field.",
		"${long ? 'Attach the downloaded file in the form' : 'Paste the report into the form'}; it opens on GitHub in a new tab.",
		"if (st.report_error) {",
		"navigator.clipboard.writeText(ta.value)",
		// Download saves the text on the screen, never a new request.
		"<a id=\"sharedl\" class=\"btn ghost\" download=\"player-results-${new Date().toISOString().slice(0, 10)}.json\">Download</a>",
		"$('#sharedl').href = URL.createObjectURL(new Blob([ta.value], {type: 'application/json'}));",
		"<div class=\"mut small\">${SHARE_DOWNLOAD}</div>",
		"<a href=\"${esc(f.url)}\" target=\"_blank\" rel=\"noreferrer noopener\">Open the report form</a>",
		"if (st.remind && S.me.role === 'owner') seenWhenReached(st.hash);")
	if strings.Contains(draw, "innerHTML = JSON") || strings.Contains(draw, "fetch(") || strings.Contains(draw, "github.com") {
		t.Error("the report is written as HTML, or the page sends it somewhere itself")
	}
	mustContain(t, "app.js", js, "const SHARE_FIELD_MAX = 65536;")
	// A second read of the report could differ from the one shown.
	if strings.Contains(js, "/share/report'") || strings.Contains(js, "/share/report?") {
		t.Error("the page asks for the report a second time")
	}
	// Seen only once the section is on the screen, never by drawing Settings.
	mustContain(t, "seenWhenReached", slice(t, js, "function seenWhenReached(hash) {", "\n}\n"),
		"if (!seen.some(x => x.isIntersecting)) return;\n    io.disconnect();\n    api('/share/seen', {method: 'POST', json: {hash}})",
		"}, {threshold: 0.5});", "io.observe($('#sharejson'));")
	if n := strings.Count(js, "api('/share/seen'"); n != 1 {
		t.Errorf("the page marks the report seen in %d places, want 1", n)
	}
	wire := slice(t, js, "function wireSharing() {", "\n}\n")
	mustContain(t, "wireSharing", wire, "api('/settings/sharing', {method: 'PUT', json: {prepare: $('#shareon').checked}})")
	for _, old := range []string{"Share my device results", "sharePayload", "there is no collector yet"} {
		if strings.Contains(js, old) {
			t.Errorf("app.js still says %q", old)
		}
	}
}

// Settings → Notifications names every switchable event kind in words, the
// seeding notice (E5) included, and draws a checkbox per kind the server lists.
func TestUISettingsNotificationKinds(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	kinds := slice(t, js, "const KIND = {", "};")
	for _, k := range EventKinds {
		if !strings.Contains(kinds, string(k)+": '") {
			t.Errorf("KIND has no words for the event kind %q", k)
		}
	}
	mustContain(t, "KIND", kinds, "seeding: 'Copies waiting for seeding to end, and waits that ended — batched, at most one message an hour'")
	mustContain(t, "app.js", js,
		"<input type=\"checkbox\" data-kind=\"${esc(k)}\" ${ev.includes(k) ? 'checked' : ''}> ${esc(KIND[k] || k)}${k === 'seeding' && !replaceOn() ? ' (not sent in this version: copies never replace originals yet)' : ''}</label>")
}
