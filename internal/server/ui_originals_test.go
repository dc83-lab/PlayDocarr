package server

import (
	"strings"
	"testing"
)

// "Delete original" on the web page: the list is the owner's and read with
// the other queues; while the gate is shut no button shows and the card says
// it is not offered in this version; a finished copy's row and the Files
// screen offer it with what it frees; one confirm that says it cannot be
// undone; each request carries the token of what the person saw.
func TestUIDeleteOriginal(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	load := slice(t, js, "async function loadOriginals() {", "\n}\n")
	for _, want := range []string{
		"if (!S.me || S.me.role !== 'owner') { ORIGS = null; return ORIGS; }", "ORIGS = await api('/originals');",
		"e.code === 'replace_gate_closed' ? {closed: true, message: e.message} : null",
	} {
		if !strings.Contains(load, want) {
			t.Errorf("loadOriginals does not contain %q", want)
		}
	}
	card := slice(t, js, "function originalsHTML() {", "\n}\n")
	for _, want := range []string{
		"if (o.closed) return h + `<div>Deleting originals is not offered in this version.</div>",
		"Delete originals of all fixed films (frees ${gb(o.frees_bytes)})", "This cannot be undone.",
		"u.token !== (o.list_token || '')", "Not now: ",
	} {
		if !strings.Contains(card, want) {
			t.Errorf("originalsHTML does not contain %q", want)
		}
	}
	if strings.Contains(card[:strings.Index(card, "if (o.closed)")+200], "orAll") {
		t.Error("a delete button shows while the gate is shut")
	}
	row := slice(t, js, "function origHTML(x) {", "\n}\n")
	for _, want := range []string{"const u = ORIGUI[x.id] || {}, k = origOf(x.id);", "if (!k) return bad;",
		"Delete original (frees ${gb(k.frees_bytes)})", "This cannot be undone.", "Keep both"} {
		if !strings.Contains(row, want) {
			t.Errorf("origHTML does not contain %q", want)
		}
	}
	wire := slice(t, js, "function wireOriginals(again) {", "\n}\n")
	for _, want := range []string{
		"'/fixes/' + encodeURIComponent(id) + '/delete-original', {method: 'POST', json: {confirm_token: u.token || ''}}",
		"api('/originals', {method: 'POST', json: {list_token: u.token || ''}})",
		"ORIGUI[k.fix_id] = {step: 'ask', token: k.confirm_token};",
	} {
		if !strings.Contains(wire, want) {
			t.Errorf("wireOriginals does not contain %q", want)
		}
	}
	for _, want := range []string{
		"return fx + await analysesHTML('history') + originalsHTML(); },", "wireOriginals(draw);",
		"+ undoHTML(x) + origHTML(x) + origClosed(x) + problemHTML(x)", "Promise.all([openDecisions(), plansList(tab === 'plans' ? 50 : 10), loadOriginals()])",
		// While the gate is shut, a kept copy says "Delete original" is not offered, on Activity and Library alike.
		"Delete original: not offered in this version.", "undoHTML(fx) + origHTML(fx) + origClosed(fx) + problemHTML(fx)",
		// The Library screen: the way to it, and a copy that took the original's place.
		"'<span class=\"tag ok\">Fixed — copy added</span>' + origLink(f)", "Fixed — the copy took the original\\'s place",
		"Delete original (frees ${gb(k.frees_bytes)}) →",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
}

// A replace that was stopped never reads as a clean success: the stored reason
// and where the original may be show on every done fix's row, whether or not the
// copy ended under the film's name, and only an unstopped request with a held
// original promises its deletion.
func TestUIAStoppedReplaceNeverReadsClean(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")

	words := slice(t, js, "const doneWords = x => {", "\n};\n")
	notClean := "if (exchangeStopped(x) || origAway(x)) return `<span class=\"warn\">The copy has the original's name, but the replace did not end cleanly</span>`;"
	mustContain(t, "doneWords", words, notClean,
		"if (!r.replaced) return origAway(x) ? '<span class=\"warn\">Copy added; its original may have moved</span>'",
		"(d && r.held_original\n    ? `<div class=\"mut small\">You asked")
	if strings.Index(words, notClean) > strings.Index(words, "it is deleted while nothing plays") {
		t.Error("doneWords promises the deletion before it asks whether the request was stopped")
	}
	mustContain(t, "app.js", js,
		"const exchangeStopped = x => !!((x.delete_original || {}).stopped || (x.later_replace || {}).stopped);",
		"const origAway = x => !!(x.result && (x.result.original_at || x.result.original_unsure));",
		// On every done fix's row, also where a test copy's words take the headline's place.
		": doneWords(x)) + stoppedHTML(x) +",
		// The Library screen's tag comes before the one that says the copy took the original's place.
		"if (f.state === 'done' && origAway(f)) return '<span class=\"tag warn\">Fixed, but the original may have moved — see Activity</span>';\n    if (f.state === 'done' && f.result && f.result.replaced)")

	mustContain(t, "stoppedHTML", slice(t, js, "function stoppedHTML(x) {", "\n}\n"),
		"return (d.stopped || d.note ? `<div class=\"small warn\">${esc(cap1(d.stopped || d.note))}.</div>`", "(later ? `",
		"Replacing the original: stopped — ${esc(later)}.", "(origAway(x) ? `<div class=\"small warn\">${esc(origWhere(r))}</div>` : '')")
	mustContain(t, "origWhere", slice(t, js, "const origWhere = r => ", ";\n"),
		"The original is at ${r.original_at}.", "Where the original is was not confirmed; it may be at ${r.original_at}.",
		"The original was not found at any name of the replace, so where it is now is not known.")
	// An undo is offered only when the server says it can run, and "untouched" comes last: only
	// where no replace ever touched the library.
	mustContain(t, "app.js", js, "const undoable = x => x.state === 'done' && x.undoable === true;")
	mustContain(t, "undoHTML", slice(t, js, "function undoHTML(x) {", "\n}\n"), "if (!undoable(x)) return '';", "${esc(undoOrig(x))}")
	orig := slice(t, js, "function undoOrig(x, done) {", "\n}\n")
	last := -1
	for _, want := range []string{"if (!x) return '';", "if (r.replaced && (done || undoable(x))) return", "if (origAway(x)) return",
		"if (r.replaced) return '';", "if (exchangeStopped(x)) return",
		"return 'The original is untouched.';"} {
		at := strings.Index(orig, want)
		if at <= last {
			t.Errorf("undoOrig: %q is missing or out of order:\n%s", want, orig)
		}
		last = at
	}
	// The waiting line is only for a replace still to come.
	mustContain(t, "laterHTML", slice(t, js, "function laterHTML(x) {", "\n}\n"), "if (!lr || lr.stopped || x.state !== 'done'")
}

// The API description never says the original of a stopped replace is at a
// hidden name only: it may be at the visible name the copy had before.
func TestSpecSaysWhereTheOriginalMayBe(t *testing.T) {
	s := srv("")
	defer s.Close()
	spec := get(t, s.URL, "/api/v1/openapi.yaml")
	const either = "a hidden name, or the visible side-by-side name the copy had before"
	mustContain(t, "result.original_at", slice(t, spec, "carries result.original_at (", "Such a fix cannot be queued again"),
		"never the film's own", either)
	mustContain(t, "the journal's original_at", slice(t, spec, "        original_at: {", "\n"),
		"when that is not the library name", either)
}
