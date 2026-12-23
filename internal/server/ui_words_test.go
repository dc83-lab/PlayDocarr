package server

import (
	"regexp"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// The page's words stay honest: no "(s)" plural, no promise of a feature this
// version does not have, no repository path, and "you" for the person reading.
func TestUIWordsHonest(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	// A word, "(s)", then the next word: text, not a call such as querySelector(s).
	if m := regexp.MustCompile(`[a-z]\((s|es|ies)\) [a-z]`).FindAllString(js, -1); len(m) > 0 {
		t.Errorf("app.js still writes (s) plurals: %v", m)
	}
	for _, gone := range []string{"Similar files observed", "Adds a track, removes nothing", "<code>docs/product-spec.md</code>"} {
		if strings.Contains(js, gone) {
			t.Errorf("app.js still says %q", gone)
		}
	}
	// The fix-type filter and the legend list REMEDY: a finding the server
	// marks additive is an offered added audio track (the server makes it
	// report only whenever it does not offer it): its library is approved, so
	// it reads as needing no yes of its own.
	if !strings.Contains(slice(t, js, "const REMEDY = {", "};"),
		"additive: ['ok', 'Adds an audio track',") {
		t.Error("REMEDY does not name the added audio track")
	}
	// Every wait reason the plans and the fix queue send has words.
	fixwait := slice(t, js, "const FIXWAIT = ", "});")
	for _, k := range []string{"test:", "journal_replay:", "decision:", "when_now:", "library_not_approved:", "purge_reading:", "no_space:", "start_recovery:"} {
		if !strings.Contains(fixwait, k) {
			t.Errorf("FIXWAIT has no %s", k)
		}
	}
	// Settings → System links the spec on the project page.
	if !strings.Contains(js, "${PROJECT}/blob/main/docs/product-spec.md#3-settings") {
		t.Error("Settings → System does not link the spec on the project page")
	}
	// Settings → System offers the owner the diagnostics file, and says in
	// plain words what is and is not in it.
	sys := slice(t, js, "function systemHTML(inst) {", "\n}\n")
	if !strings.Contains(sys, `if (S.me.role === 'owner') h += `) ||
		!strings.Contains(sys, `<a href="/api/v1/diagnostics" download>Download diagnostics</a>`) {
		t.Error("Settings → System has no owner-only Download diagnostics link")
	}
	help := slice(t, js, "const DIAG_HELP = ", ";\n")
	for _, w := range []string{"report a problem", "the last 50 failures", "paths, addresses, keys, film titles and your device names are left out",
		"Read it before you share it"} {
		if !strings.Contains(help, w) {
			t.Errorf("the diagnostics help does not say %q", w)
		}
	}
	// "Proposed by you (web page)": the page's own sign-in is "you", the client in words.
	who := slice(t, js, "const byWho = a => {", "\n};")
	if !strings.Contains(who, "a.token_name === S.me.name) return 'you'") || !strings.Contains(js, "web: 'web page'") {
		t.Error("byWho does not name the reader as you, or the web client as web page")
	}
	// The Not known line lists only what changes the verdict: never the subtitles lane.
	unk := slice(t, js, "function unknownsOf(x) {", "\n}\n")
	if !strings.Contains(unk, "x.verdict === 'unknown'") || !strings.Contains(unk, "l.label !== 'Subtitles'") {
		t.Error("the Not known line still lists every unchecked lane")
	}
	if strings.Contains(js, "'nothing'}</div>") {
		t.Error("the Not known line is still drawn when nothing is unknown")
	}
	// A refused request in the audit journal is grey "refused", a failure red "failed".
	if !strings.Contains(js, "refused: ['mut', 'refused'], error: ['bad', 'failed']") {
		t.Error("the audit journal does not show refused in grey")
	}
}

// The remux to MKV has words wherever the page names a fix: its name and what
// its copy keeps (FIXNAME, by the remedy code the server sends), its kind
// (FIXKIND, by its recipe, which a container finding's action maps to), why it
// is off (REMOFF, by remedy, since each fix has its own switch), the fix
// panel's off line, the analysis result, and one Help paragraph: what changes,
// what is proved, keep-both only, off by default.
func TestUIRemuxWords(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	fixname := slice(t, js, "const FIXNAME = {", "\n};")
	for _, r := range []string{fixqueue.RemedyHDR10PlusToHDR10, fixqueue.RemedyP7MELToP81, fixqueue.RemedyP7FELToP81, fixqueue.RemedyRemuxToMKV} {
		if !strings.Contains(fixname, "  "+r+": [") {
			t.Errorf("FIXNAME has no words for the remedy %s", r)
		}
	}
	mustContain(t, "app.js", js,
		"remux_to_mkv: ['Another file type (remux to MKV)', 'Every stream is copied unchanged, bit for bit, into a Matroska (.mkv) file;",
		"  remux_to_mkv: 'The TV needs another file type'",
		"const ACTKIND = {remux_container: 'remux_to_mkv'",
		"remux_to_mkv: {switched_off: 'switched off by PLAYDOCARR_REMUX_FIX=off'},",
		"const remOffWords = o => (REMOFF[o.remedy] || {})[o.code] || o.code;",
		"const remuxFinding = x => x.findings.some(f => f.action === 'remux_container' && f.remedy === 'lossless');",
		"if (wk.on && rep.results.some(remuxFinding)) h += remediesOffLine((wk.remedies_off || []).filter(o => o.remedy === 'remux_to_mkv'));",
		"(remuxFinding(x) && remuxOn())",
		"(remuxFinding(x) && remuxOn() && b.state === 'done' && b.kind === 'remux' && !b.remux_refusal)",
		"x.kind === 'remux' ? (x.remux_refusal ? ['warn', 'Cannot be remuxed provably'] : ['ok', 'Can be remuxed to MKV without loss'])")
	// The codes the page keys on are the server's.
	if diagnose.AnalysisRemux != "remux" || string(fix.RecipeRemuxToMKV) != fixqueue.RemedyRemuxToMKV || diagnose.ActionRemuxContainer != "remux_container" {
		t.Error("the page's remux codes no longer match the server's")
	}
	para := slice(t, js, `<p id="h-remux">`, "</p>")
	for _, want := range []string{"Only the file type changes", "every video, audio and subtitle stream is copied unchanged",
		"beside the original, which stays", "bit for bit", "timeline", "tracks", "chapters", "refused before anything is written",
		"never in its place", "on by default", "<code>PLAYDOCARR_REMUX_FIX=off</code> turns it off"} {
		if !strings.Contains(para, want) {
			t.Errorf("the Help paragraph on the remux does not say %q", want)
		}
	}
}
