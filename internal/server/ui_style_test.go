package server

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// get returns the body the server sends for path.
func get(t *testing.T, base, path string) string {
	t.Helper()
	resp, err := http.Get(base + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d", path, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Home's library card says the numbers in words; its bar is decoration, in a fixed order.
func TestUIHomeLibraryCard(t *testing.T) {
	var out struct{ Some, None string }
	runUI(t, `
const rep = by => ({created_at: '2026-12-23T10:00:00Z', summary: {files: 19, by_verdict: by}});
out = {Some: libraryCard(rep({will_not_direct_play: 7, plays_with_reduced_quality: 2, unknown: 2, direct_play_expected: 8})), None: libraryCard(rep({direct_play_expected: 19}))};
`, &out)
	mustContain(t, "the card", out.Some, "9 of 19 files can't play directly", "2 not known", `aria-hidden="true"`, `href="#/library"`)
	last := -1
	for _, k := range []string{"cr-ok", "cr-low", "cr-no", "cr-unk"} {
		i := strings.Index(out.Some, k)
		if i <= last {
			t.Errorf("the bar's order is broken at %s:\n%s", k, out.Some)
		}
		last = i
	}
	mustContain(t, "nothing wrong", out.None, "Every file plays directly")
	mustNotContain(t, "nothing wrong", out.None, "not known", "cr-no")
	s := srv("")
	defer s.Close()
	mustContain(t, "app.css", get(t, s.URL, "/app.css"), ".vbar{display:flex;gap:2px;height:11px", ".cr-ok{background:var(--ok)}", ".cr-low{border:1px solid var(--ok)}",
		"repeating-linear-gradient(45deg,var(--accent)", "radial-gradient(circle,var(--text-3)")
}

// Work rows speak the state language (rail class + glyph + word), queued rows say
// what they wait for, a running fix shows "x of y" with a 2px bar, the canary's two
// answers are equal outlined buttons, and no timer anywhere changes a row.
func TestWorkStateLanguage(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	for _, want := range []string{
		"const STATE = {queued: ['wait', 'Waiting'], running: ['run', 'Running'], done: ['done', 'Done'], failed: ['fail', 'Failed'], refused: ['skip', 'Skipped'], undone: ['skip', 'Undone'], cancelled: ['skip', 'Cancelled']};",
		`<div class="st ${s[0]} wrow"><div class="wh"><span class="sw">${s[1]}</span>`,
		"waits ? ['need', 'Needs your check']",
		"waitsFor(wk, FIXWAIT, 'the file being copied now')", "waitLine(waitsFor(wk, WAIT, 'the file being read now'))",
		"${past + 1} of ${b.length} in this batch", `<div class="pbar" aria-hidden="true">`,
		"res = batchProgress(x, rows) + res;", "res = `<div class=\"bad\">${res}</div>`",
		`<div class="st need canary"><span class="sw">Needs you</span>`,
		`<button class="outline strong" data-confirm="${esc(x.id)}">It played directly — continue</button><button class="outline strong" data-reject="${esc(x.id)}">It did not play directly — stop and offer undo</button>`,
		// A confirmation that went through clears an error left by an earlier attempt.
		"await answerCanary(b.dataset.confirm, 'continue'); msg.className = 'mut small'; msg.textContent = ''; }",
		// Queued fixes of a batch whose first copy waits say they wait for the person, not the worker.
		"y.batch === x.batch && y.state === 'done' && y.canary_state === 'waiting'",
		"if (poll === true && h === WORKHTML) return;", "pollEvery(gen, () => draw(true), 10000);",
		// A late answer for an earlier tab or screen draws nothing and arms no timer (S14).
		"clearInterval(timer); timer = null; routeGen++;", "function pollEvery(gen, fn, ms) { if (gen === routeGen) timer = setInterval(() => { if (gen === routeGen) fn(); }, ms); }",
		"// Another tab (or screen) opened while this one was loading: its #wbody is not ours.\n    if (gen !== routeGen) return;",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	if strings.Contains(js, "setTimeout(") {
		t.Error("app.js uses setTimeout; no timer may change or collapse a row (WCAG 2.2.1)")
	}
	if strings.Contains(js, "<table class=\"tbl\">${TH}") {
		t.Error("Work still draws the old analysis/fix table")
	}
	css := get(t, s.URL, "/app.css")
	for _, want := range []string{
		".st.wait", ".st.run", ".st.fail", ".st.done", ".st.need", `.st.skip .sw::before{content:"–"}`,
		".pbar{height:2px", "button.outline.strong{border-width:1.5px}", ".pair button{flex:1 1 16rem}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css does not contain %q", want)
		}
	}
}

// An expanded file row on Files carries the well: four fixed lanes from
// lanesOf, every value escaped, a provenance line, and nothing for a file with
// no findings. Each finding code the diagnosis emits maps to its lane.
func TestFilesWell(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	for _, want := range []string{
		"function lanesOf(result)",
		"{label: 'Container'", "{label: 'Video · HDR'", "{label: 'Audio'", "{label: 'Subtitles', value: 'not checked', state: 'unchecked'}",
		"container: 0, video_codec: 1, hdr_range_type: 1, dv_fallback: 1, dv_range_type: 1, no_video_info: 1, audio_codec: 2, audio_default_track: 2",
		// The report's group heading for a Dolby Vision range type the app transcodes on a profile other than 7.
		"dv_range_type: 'The TV app does not play this variant of Dolby Vision',",
		// The player's bitrate cap is advice about the app, grouped under its own heading.
		"player_bitrate_cap: 'The bitrate is over a streaming limit — raise the app\\'s maximum bitrate (or, away from home, the server\\'s)'",
		"f.code.startsWith('dv_profile_') ? 1",
		"if (!x.findings || !x.findings.length) return '';",
		"f.code.startsWith('observed_')", "(x.evidence || {}).ground === 'observed'",
		// A withdrawn or unknown result never breaks a lane, and "the profile does not know" codes read as unchecked.
		"const BREAKING = {will_not_direct_play: true, plays_with_reduced_quality: true};",
		"c.startsWith('not_known_') || c === 'no_video_info' || c === 'dv_profile_unlisted'",
		"lanes[i].state = breaks && !UNKNOWN_CODE(f.code) ? 'breaks' : 'unchecked';",
		"if (fs.some(f => f.code === 'no_video_info')) lanes.forEach(l => { l.state = 'unchecked'; });",
		// Seen in playback also when the report's provenance is the device playing this very file.
		fmt.Sprintf("const TIER_OBSERVED_THIS_FILE = %d;", diagnose.TierObservedThisFile),
		"(x.provenance || {}).tier === TIER_OBSERVED_THIS_FILE",
		// The Files filter comes from the address; an unknown value is shown escaped.
		"' · ' + esc((VERDICT[want] || ['', want])[1])",
		"'seen in playback' : 'predicted from the device profile'",
		`<div class="lane ${l.state}"><b>${esc(l.label)}</b><span>${esc(l.value)}</span></div>`,
		`<div class="fd"><div class="path">${esc(x.file.path)}</div>${wellHTML(x)}`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	// The lanes never show a tick: neutral is plain text.
	if i := strings.Index(js, "function lanesOf"); i < 0 || strings.Contains(js[i:strings.Index(js, "// What the verdict rests on")], "✓") {
		t.Error("lanesOf or wellHTML shows a tick")
	}
	css := get(t, s.URL, "/app.css")
	for _, want := range []string{
		".well{", "background:var(--well)", ".lanes{display:grid;grid-template-columns:repeat(4,minmax(0,1fr))",
		// On phones nothing may keep a line wider than the screen: the browser would zoom out and push the bottom bar away.
		// Only the main nav becomes the phone's bottom bar; the Settings subnav stays in the page.
		"  #nav{position:fixed;", "  #nav a.on{border-top-color:var(--accent)}",
		".nw,label.nw{white-space:normal}", "select{max-width:100%;min-width:0", "label{min-width:0;max-width:100%}",
		".lane.breaks{border-top:2px solid var(--accent)", "font-weight:700", ".lane.unchecked span{font-style:italic",
		".prov.pred{border-top-style:dashed}", ".lanes{grid-template-columns:repeat(2,minmax(0,1fr))}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css does not contain %q", want)
		}
	}
}

// The page uses the system's own type and needs nothing from the network: the
// stylesheet stays small, the light theme and reduced motion are honoured, and
// no file names a CDN or font host.
func TestUIAssetsSelfContained(t *testing.T) {
	s := srv("")
	defer s.Close()
	css := get(t, s.URL, "/app.css")
	// 16 KB until the focused set-up flow (2026-12-21) took the last of it.
	if len(css) > 20*1024 {
		t.Errorf("app.css is %d bytes, over 20 KB", len(css))
	}
	for _, want := range []string{
		"prefers-color-scheme: light", "prefers-reduced-motion",
		"--sans:system-ui",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css does not contain %q", want)
		}
	}
	for _, bad := range []string{"http:", "https:", "//", "@import"} {
		if strings.Contains(css, bad) {
			t.Errorf("app.css contains %q; the page must make no external request", bad)
		}
	}
	for _, m := range regexp.MustCompile(`url\(([^)]*)\)`).FindAllStringSubmatch(css, -1) {
		if u := strings.Trim(m[1], `"' `); strings.Contains(u, ":") || strings.HasPrefix(u, "/") {
			t.Errorf("app.css url(%s) is not a relative path inside the binary", m[1])
		}
	}
	hosts := []string{"fonts.googleapis", "fonts.gstatic", "use.typekit", "fonts.bunny", "cdn.", "unpkg.com",
		"jsdelivr", "cdnjs", "googletagmanager", "google-analytics"}
	attr := regexp.MustCompile("(?i)(src|href)\\s*=\\s*[\"'`]?\\s*(https?:|//)")
	for _, p := range []string{"/", "/app.js"} {
		body := get(t, s.URL, p)
		for _, h := range hosts {
			if strings.Contains(body, h) {
				t.Errorf("%s names %q", p, h)
			}
		}
		if m := attr.FindString(body); m != "" {
			t.Errorf("%s loads from an external URL: %q", p, m)
		}
	}
	if html := get(t, s.URL, "/"); strings.Contains(html, "http:") || strings.Contains(html, "https:") {
		t.Error("index.html contains an absolute URL")
	}
}

// themeVars returns the #RRGGBB custom properties declared in the first block
// after marker in css (the dark :root, or the :root inside the light query).
func themeVars(t *testing.T, css, marker string) map[string]string {
	t.Helper()
	i := strings.Index(css, marker)
	if i < 0 {
		t.Fatalf("app.css has no %q", marker)
	}
	block := css[i+len(marker):]
	if j := strings.Index(block, "}"); j >= 0 {
		block = block[:j]
	}
	vars := map[string]string{}
	for _, m := range regexp.MustCompile(`--([a-z0-9-]+):\s*(#[0-9A-Fa-f]{6})\b`).FindAllStringSubmatch(block, -1) {
		vars[m[1]] = m[2]
	}
	return vars
}

// luminance is the WCAG 2.x relative luminance of a #RRGGBB colour.
func luminance(t *testing.T, hex string) float64 {
	t.Helper()
	var l [3]float64
	for k := range l {
		v, err := strconv.ParseUint(hex[1+2*k:3+2*k], 16, 8)
		if err != nil {
			t.Fatalf("bad colour %q", hex)
		}
		c := float64(v) / 255
		if c <= 0.03928 {
			l[k] = c / 12.92
		} else {
			l[k] = math.Pow((c+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*l[0] + 0.7152*l[1] + 0.0722*l[2]
}

// contrast is the WCAG contrast ratio of two #RRGGBB colours.
func contrast(t *testing.T, a, b string) float64 {
	t.Helper()
	la, lb := luminance(t, a), luminance(t, b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// Both themes meet WCAG AA: every text level on every background, the accent's
// ink on the accent, the accent and state colours used as text, and the control
// border as a non-text UI boundary. The pairs are named, so a palette change that
// breaks one fails here with its name.
func TestUIThemeContrast(t *testing.T) {
	s := srv("")
	defer s.Close()
	css := get(t, s.URL, "/app.css")
	themes := map[string]map[string]string{
		"dark":  themeVars(t, css, ":root{"),
		"light": themeVars(t, css, "@media (prefers-color-scheme: light){:root{"),
	}
	type pair struct {
		fg, bg string
		min    float64
	}
	var pairs []pair
	for _, fg := range []string{"text", "text-2", "text-3"} {
		for _, bg := range []string{"base", "surface", "well"} {
			pairs = append(pairs, pair{fg, bg, 4.5})
		}
	}
	pairs = append(pairs, pair{"accent-ink", "accent", 4.5},
		pair{"accent", "base", 4.5}, pair{"ok", "base", 4.5}, pair{"failed", "base", 4.5},
		pair{"control", "base", 3})
	for name, vars := range themes {
		for _, p := range pairs {
			fg, bg := vars[p.fg], vars[p.bg]
			if fg == "" || bg == "" {
				t.Errorf("%s theme: --%s or --%s is not a #RRGGBB value", name, p.fg, p.bg)
				continue
			}
			if r := contrast(t, fg, bg); r < p.min {
				t.Errorf("%s theme: --%s %s on --%s %s is %.2f:1, needs %.1f:1", name, p.fg, fg, p.bg, bg, r, p.min)
			}
		}
	}
}
