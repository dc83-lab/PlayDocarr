package server

import (
	"regexp"
	"strings"
	"testing"
)

// The v1 shell: wordmark, mode badge, the server-held device switcher, the five
// tabs Home · Library · Activity · Devices · Settings, then Help and Log out
// (behind "⋯" on phones, where the five tabs become the bottom bar).
func TestUIShellNav(t *testing.T) {
	s := srv("")
	defer s.Close()
	page := get(t, s.URL, "/")
	nav := slice(t, page, `<nav id="nav" aria-label="Main">`, "</nav>")
	tabs := regexp.MustCompile(`<a href="#/([a-z]+)">([A-Za-z]+)</a>`).FindAllStringSubmatch(nav, -1)
	var got []string
	for _, m := range tabs {
		got = append(got, m[1]+"="+m[2])
	}
	if want := "home=Home library=Library activity=Activity devices=Devices settings=Settings"; strings.Join(got, " ") != want {
		t.Errorf("nav tabs = %q, want %q", strings.Join(got, " "), want)
	}
	aux := slice(t, page, `<span id="aux">`, "</span>")
	for _, want := range []string{`<a href="#/help">Help</a>`, `id="logout"`} {
		if !strings.Contains(aux, want) {
			t.Errorf("Help / Log out area lacks %q", want)
		}
	}
	for _, want := range []string{
		`<a class="brand" href="#/home">`, `<a id="mode" class="badge"`,
		`<select id="devsel" class="hide" aria-label="Device you watch on" aria-describedby="devwhy">`,
		`<a id="devpick" class="hide" href="#/devices">Choose your device</a>`,
		`<button id="more" class="ghost" type="button" aria-expanded="false" aria-controls="aux"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html does not contain %q", want)
		}
	}
	// Order in the bar: wordmark, badge, switcher, tabs, then Help and Log out.
	order := []string{`class="brand"`, `id="mode"`, `id="devsw"`, `id="nav"`, `id="more"`, `id="aux"`}
	for i := 1; i < len(order); i++ {
		if strings.Index(page, order[i-1]) > strings.Index(page, order[i]) {
			t.Errorf("%s comes after %s in the header", order[i-1], order[i])
		}
	}
	for _, old := range []string{"#/overview", "#/files", "#/work"} {
		if strings.Contains(page, old) {
			t.Errorf("index.html still links %s", old)
		}
	}

	css := get(t, s.URL, "/app.css")
	for _, want := range []string{
		// Phones: the five tabs are the bottom bar; Help and Log out open from "⋯".
		"  #nav{position:fixed;", "#more{display:none;", "  #more{display:inline-block}",
		"  #aux{display:none;position:absolute;", "  #aux.open{display:flex}",
		".sr{position:absolute;width:1px;height:1px;overflow:hidden;",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css does not contain %q", want)
		}
	}
}

// Old routes redirect, keeping their query and path, because sent
// notifications and bookmarks link to them; every screen a notification links
// to exists; sub-screens light their parent tab.
func TestUIShellRoutes(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	for _, want := range []string{
		"const MOVED = {overview: 'home', files: 'library', work: 'activity'};",
		"const TAB_OF = {plans: 'activity', decisions: 'home', report: 'home', setup: 'home'};",
		"const m = /^#\\/?([^/?]*)(.*)$/.exec(hash || '');",
		"return m && MOVED[m[1]] ? '#/' + MOVED[m[1]] + m[2] : null;",
		// Rewritten in place: no extra history entry, so Back does not bounce.
		"if (moved) history.replaceState(history.state, '', moved);",
		"const name = screens[name1] ? name1 : 'home';",
		"const tab = '#/' + (TAB_OF[name] || name);",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	for _, name := range []string{"home", "library", "activity", "devices", "settings", "help", "plans", "decisions", "report"} {
		if !strings.Contains(js, "\nscreens."+name+" = async ") {
			t.Errorf("app.js has no screen %q", name)
		}
	}
	for _, old := range []string{"overview", "files", "work"} {
		if strings.Contains(js, "\nscreens."+old+" = ") {
			t.Errorf("app.js still defines the old screen %q", old)
		}
		if strings.Contains(js, `href="#/`+old) || strings.Contains(js, "'#/"+old) {
			t.Errorf("app.js still links #/%s", old)
		}
	}
	// What notifications link to: the new names, each a screen of the page.
	for _, screen := range []string{"library", "activity", "settings"} {
		if got := uiLink("https://dpd.example", screen); got != "https://dpd.example/#/"+screen {
			t.Errorf("uiLink(%q) = %q", screen, got)
		}
	}
}

// The device switcher shows the server's current device; switching is the
// owner's PUT, the names are set as text, and anyone else sees it disabled
// with the reason said.
func TestUIShellDeviceSwitch(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	sw := slice(t, js, "function drawDeviceSwitch() {", "\n}\n")
	for _, want := range []string{
		"sel.classList.toggle('hide', !has); pick.classList.toggle('hide', has || !S.devicesKept);",
		"if (!d) sel.append(new Option('Choose a device', '', true, true));",
		"sel.append(new Option(x.name, x.id, false, !!d && x.id === d.id));",
		"const off = !canEditDevices() ? 'Only the owner changes the current device.' : '';",
		"sel.disabled = !!off; sel.title = off || 'The device every screen reports for'; why.textContent = off;",
	} {
		if !strings.Contains(sw, want) {
			t.Errorf("drawDeviceSwitch does not contain %q", want)
		}
	}
	if strings.Contains(sw, "innerHTML") {
		t.Error("drawDeviceSwitch writes HTML; device names are untrusted")
	}
	change := slice(t, js, "$('#devsel').onchange = async ev => {", "\n};\n")
	for _, want := range []string{
		"if (!id || (d && d.id === id) || !canEditDevices()) { drawDeviceSwitch(); return; }",
		"await api('/devices/' + encodeURIComponent(id), {method: 'PUT', json: {default: true}});",
		"S.report = null; await loadDevices(); route();",
		"catch (e) { drawDeviceSwitch(); alertCard(e); }",
	} {
		if !strings.Contains(change, want) {
			t.Errorf("the switcher's change does not contain %q", want)
		}
	}
	for _, want := range []string{
		// Every route and every device read redraws it: another client may have switched.
		"  closeMore();\n  // Set-up is a focused flow: one small card per step, no navigation around it.\n  document.body.classList.toggle('onb', name === 'setup');\n  drawDeviceSwitch();\n  const v = $('#view');",
		"drawDeviceSwitch(); // another browser, the CLI or an agent may have switched it",
		// "⋯" opens Help and Log out; Escape and a click elsewhere close it.
		"$('#more').setAttribute('aria-expanded', String(open));",
		"if (e.key === 'Escape' && $('#aux').classList.contains('open')) { closeMore(); $('#more').focus(); }",
		"if (!e.target.closest('#more, #aux')) closeMore();",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
}
