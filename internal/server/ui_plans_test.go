package server

import (
	"regexp"
	"strings"
	"testing"
)

// slice returns js from the first from to the first to after it.
func slice(t *testing.T, js, from, to string) string {
	t.Helper()
	i := strings.Index(js, from)
	if i < 0 {
		t.Fatalf("app.js has no %q", from)
	}
	j := strings.Index(js[i:], to)
	if j < 0 {
		t.Fatalf("app.js has no %q after %q", to, from)
	}
	return js[i : i+j]
}

// The canary stop no longer empties the whole queue: it resolves the canary
// decision with "stop" (or calls the fix's own reject route on a server that
// keeps no decisions), so only that plan stops, and the failed canary gets a
// card that offers to undo its copy. The global Stop keeps its own button and
// meaning.
func TestUICanaryStopsOnePlan(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	wire := slice(t, js, "function wireFixes(again) {", "\n}\n")
	reject := slice(t, wire, "document.querySelectorAll('button[data-reject]')", "  });")
	if strings.Contains(reject, "/fixes/queue") || strings.Contains(reject, "empty(") {
		t.Error("the canary stop still empties the whole fix queue")
	}
	if !strings.Contains(reject, "answerCanary(b.dataset.reject, 'stop')") {
		t.Error("the canary stop does not resolve the canary decision with stop")
	}
	if !strings.Contains(wire, "stop.onclick") || !strings.Contains(wire, "api('/fixes/queue', {method: 'DELETE'})") {
		t.Error("the global Stop lost its own route")
	}
	answer := slice(t, js, "async function answerCanary(fixID, resolution) {", "\n}\n")
	for _, want := range []string{
		"x.kind === 'canary' && x.fix_id === fixID", "resolveDecision(d.id, resolution, '')",
		"(resolution === 'continue' ? '/confirm' : '/reject')",
	} {
		if !strings.Contains(answer, want) {
			t.Errorf("answerCanary does not contain %q", want)
		}
	}
	work := slice(t, js, "async function fixesHTML(tab) {", "\n}\n")
	for _, want := range []string{
		// Waiting canaries by their state: a failed one is done and unconfirmed too, and must not come back as a question.
		"x.state === 'done' && x.canary_state === 'waiting'",
		"x.state === 'done' && x.canary_state === 'failed' && (openFor(x.id, 'regression') || STOPPED[x.id])",
		"<h3>This copy did not play directly: ${esc(x.title || x.source_id)}</h3>", "${undoHTML(x)}",
		`data-dismiss="${esc(r.id)}"`,
		// Queue: the plans in progress come under the fix queue, each with its own stop.
		"const open = pl.filter(planOpen); h += `<h2>Plans in progress</h2>", "open.map(planRow)",
	} {
		if !strings.Contains(work, want) {
			t.Errorf("fixesHTML does not contain %q", want)
		}
	}
	if strings.Contains(js, "x.canary && !x.confirmed_at") || strings.Contains(js, "fx.canary && !fx.confirmed_at") {
		t.Error("app.js still tells a waiting canary by confirmed_at; a failed canary has none either")
	}
}

// #/decisions/<id> shows one decision with its plan and its answers, one
// filled button at most; Home links "Needs you" to the open decisions;
// Activity lists plans with who proposed them, their state and a cancel.
func TestUIDecisionPageAndPlans(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	for _, want := range []string{
		// The router hands a screen its path argument.
		"const [name1, ...rest] = (name0 || 'home').split('/');", "await fn(v, arg);",
		"screens.decisions = async (v, id) => {", "api('/decisions/' + encodeURIComponent(id))",
		"api('/decisions?state=open&limit=200')", "async function plansList(limit = 10) {", "api('/plans?limit=' + limit)",
		"'/resolve', {method: 'POST', json: Object.assign(planHash ? {resolution, plan_hash: planHash} : {resolution}, extra)}",
		"await resolveDecision(d.id, r, p ? p.plan_hash : '', extra)",
		"e.code === 'plan_changed'",
		// One filled button: the primary answer; the rest outlined; a canary's two stay equal.
		"`<button ${r === DPRIMARY[d.kind] ? '' : 'class=\"outline strong\" '}data-dres=\"${esc(r)}\">${esc(r === 'release_untested' ? untestedWord(heldOf(p, kindOf(d, p)).length) : resWord(d, r, fx))}</button>`",
		"const DPRIMARY = {plan: 'approve', lossy: 'approve', when_now: 'approve', regression: 'undo', error: 'retry', release: 'tonight', purge_conflict: 'dismiss'};",
		// An automatic purge's conflict: its one answer lets the automatic purge go on.
		"purge_conflict: 'The automatic purge stopped at a file it did not expect'",
		"'purge_conflict/dismiss': 'I looked at it — let the automatic purge go on'",
		"`<div class=\"row${d.kind === 'canary' ? ' pair' : ''}\"",
		// The plan: device, items with class, size, loss and state.
		"<tr><th>File</th><th>Fix</th><th>Size</th><th>State</th></tr>",
		"<span class=\"tt\">${esc(it.title || it.source_id)}</span>", "Loses: ${esc(it.loss)}",
		// Home's count heads its inbox of open decisions (ui_inbox_test.go).
		"INMSG = null; INBOX = await inboxData();", "<h2>Needs you: ${count}</h2>",
		// Work's plans: who, state, cancel.
		"Proposed by ${byWho(p.created_by || {})}", "data-plan-cancel=\"${esc(p.id)}\"",
		"api('/plans/' + encodeURIComponent(b.dataset.planCancel) + '/cancel', {method: 'POST'})",
		"msgs = ['#anmsg', '#fxmsg', '#plmsg']",
		// A decision's evidence (a canary's copy seen transcoding) and a
		// server's note on how it was answered (passed from playback), escaped.
		"d.evidence.map(x => `<li>${esc(x)}</li>`)", "esc(d.resolution_note)",
		"const c = a.client ? esc(CLIENTWORD[a.client] || a.client) : '';",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	// No path in the DPRIMARY map names a canary answer: neither of its two is filled.
	if m := slice(t, js, "const DPRIMARY = {", "};"); strings.Contains(m, "canary") {
		t.Error("a canary answer is filled; its two answers stay equal")
	}
}

// Everything the plans and decisions code shows from the server — titles,
// notes, token names, clients, reasons, losses, ids — goes through esc().
func TestUIPlansEscaped(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	block := slice(t, js, "// A canary that did not play: its plan stopped", "// The copies waiting for a person's check go first") +
		slice(t, js, "// ---- Plans and decisions", "// The retention purge in Settings → Cleanup")
	// The text fields; ids and codes go into attributes and keys, pinned above.
	field := regexp.MustCompile(`\b(x|d|p|it|a|r|g|first|fx|ds\[0\]|p\.canary|p\.waiting|p\.created_by)\.(title|note|token_name|client|role|reason|loss|source_id|detail|message)\b(\s*(?:===|!==|&&|\?))?`)
	n := 0
	for _, line := range strings.Split(block, "\n") {
		for _, loc := range field.FindAllStringSubmatchIndex(line, -1) {
			if loc[6] >= 0 { // compared or tested, not shown
				continue
			}
			before := line[:loc[0]]
			if strings.HasSuffix(before, "FIXWAIT[") { // a key
				continue
			}
			n++
			// waitLine escapes its text itself.
			at := max(strings.LastIndex(before, "esc("), strings.LastIndex(before, "waitLine("))
			if at < 0 || strings.Count(before[at:], "(") <= strings.Count(before[at:], ")") {
				t.Errorf("%s is shown without esc(): %s", line[loc[0]:loc[1]], strings.TrimSpace(line))
			}
		}
	}
	if n < 15 {
		t.Errorf("only %d shown values found; the check reads the wrong names", n)
	}
}

// Each plan item shows, in one small line, what a person may do instead of
// its fix: the alternative the server chose when the plan was made, through
// the same route words as Library (its text escaped there).
func TestUIPlanItemShowsTheAlternative(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	card := slice(t, js, "function planCard(p, here = '') {", "\n}\n")
	mustContain(t, "planCard", card, "it.alternative ?", "Instead: ${routeHTML(null, it.alternative)}")
}

// A plan item not yet run, and the one-file preview, say "about N min" when
// the server's finished fixes of the kind give an estimate; with none the
// page keeps its file-size wording and adds nothing.
func TestUIPlanItemAndPreviewShowTheEstimate(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	about := slice(t, js, "function aboutTime(e) {", "\n}\n")
	mustContain(t, "aboutTime", about, "e.from !== 'history'", "about ${m} min")
	card := slice(t, js, "function planCard(p, here = '') {", "\n}\n")
	mustContain(t, "planCard", card, "estimateLine(it.estimate)", "it.result.state === 'queued'")
	pv := slice(t, js, "function previewHTML(p) {", "\n}\n")
	mustContain(t, "previewHTML", pv, "aboutTime(p.estimate)", "p.estimate.peak_bytes", "From the fixes of this kind this server finished.")
}

// The one-file preview shows the forecast's naming advice, escaped, only when
// the server gave one; the fix list shows it through tile_note (escaped too).
func TestUIPreviewShowsTheNamingAdvice(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	pv := slice(t, js, "function previewHTML(p) {", "\n}\n")
	mustContain(t, "previewHTML", pv, "p.tile_advice ?", "To show it as one title: ${esc(p.tile_advice)}", "data-tile-advice")
	if strings.Contains(pv, "${p.tile_advice}") {
		t.Fatal("previewHTML puts tile_advice on the page unescaped")
	}
	mustContain(t, "fix list", js, "if (x.tile_note) h += `<div class=\"small warn\">${esc(x.tile_note)}</div>`")
}
