package server

import (
	"strings"
	"testing"
)

// Home lists every open decision as a card: the one waiting longest
// first, its kind linking to its page, its plan's device, its file or plan,
// how long it waits, and its primary answer (a canary's two equal ones) in
// the decision page's words. Answering goes through the same code as the
// decision page and reads the list again. Only an owner gets buttons; any
// other token reads "Answering it needs an owner token".
func TestUIHomeInbox(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	over := slice(t, js, "screens.home = async v => {", "\n};\n")
	for _, want := range []string{
		"INMSG = null; INBOX = await inboxData();", "h += `<div id=\"inbox\"></div>`;", "v.innerHTML = h;\n  drawInbox();",
	} {
		if !strings.Contains(over, want) {
			t.Errorf("Home does not contain %q", want)
		}
	}
	data := slice(t, js, "async function inboxData() {", "\n}\n")
	for _, want := range []string{
		// The open decisions that waited longest, oldest first as the server lists them, and the true count.
		"const page = (await longestOpen()) || {ds: [], total: 0}, ds = page.ds;",
		"total: Math.max(live.length, page.total - (ds.length - live.length))",
		// Each plan once — of a decision, or of a test copy whose question has not opened — and the
		// fixes for a file's title.
		"x.state === 'done' && x.canary_state === 'waiting').map(x => x.plan_id)",
		"new Set(ds.map(d => d.plan_id).concat(waits).filter(Boolean))", "api('/plans/' + encodeURIComponent(id)).catch(() => null)", "(await api('/fixes')).fixes",
	} {
		if !strings.Contains(data, want) {
			t.Errorf("inboxData does not contain %q", want)
		}
	}
	card := slice(t, js, "function inboxCard(d, p, fx) {", "\n}\n")
	for _, want := range []string{
		// Kind, linked to its page; device; file or plan; how long it waits.
		"<a class=\"tt\" href=\"${decisionHref(d.id)}\">${esc(dkind(d))}</a>",
		"'For ' + devName(p.device_id)", "esc(fx.title || fx.source_id)", "planSize(p)",
		"waits ${esc(waited(d.created_at))}", "${esc(d.note)}",
		// The buttons are the decision page's, limited to the card's answers.
		"decisionButtons(d, cardAnswers(d, p, fx), p, fx)", "Its plan could not be read just now; open it to answer.", "<a href=\"${decisionHref(d.id)}\">See it in full →</a>",
	} {
		if !strings.Contains(card, want) {
			t.Errorf("inboxCard does not contain %q", want)
		}
	}
	for _, want := range []string{
		"const primary = lossyWaits ? 'lossless_only' : DPRIMARY[d.kind];",
		"(plans[d.plan_id].decisions || []).some(x => x.id === d.id && x.state === 'open')",
		// Owner-only buttons, as on the decision page.
		"function decisionButtons(d, answers = d.resolutions || [], p = null, fx = null) {", "const rs = answers.filter(() => S.me.role === 'owner');",
		"Answering it needs an owner token.",
		// One answer path for the page and the cards: the plan's hash as read, the refusal of a changed plan.
		"DMSG = Object.assign({id: d.id}, await answerDecision(d, r, p, extra));",
		"INMSG = await answerDecision(d, r, INBOX.plans[d.plan_id] || null, extra);",
		// Answering reads the list again; an undo asks first, as on the decision page.
		"delete DUNDO[d.id];\n    await showInbox();", "async function showInbox() { INBOX = await inboxData(); drawInbox(); }",
		"if (r === 'undo' && !b.dataset.sure) { b.disabled = true; DUNDO[d.id] = await undoAsk(fx); drawInbox(); return; }",
		"const undoAsk = async fx => Object.assign({fx, orig: undoOrig(fx), done: undoOrig(fx, true)}, fx ? await retentionDays(fx) : {days: -1});",
		// An undo is offered only for a loaded fix the server says can be undone; else the card keeps the copy.
		"const offered = (d, p, r, fx) => !(r === 'undo' && !(fx && undoable(fx))) &&",
		"if (d.kind === 'regression' && !offered(d, p, 'undo', fx)) return (d.resolutions || []).filter(r => r === 'dismiss');",
		"if (DUNDO[d.id] && offered(d, p, 'undo', fx)) return `", "rs.filter(r => offered(d, p, r, fx)).map(",
		// The result of an answer, escaped.
		"const answerMsg = m => `${esc(m.text)}",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	answer := slice(t, js, "async function answerDecision(d, r, p, extra) {", "\n}\n")
	for _, want := range []string{"await resolveDecision(d.id, r, p ? p.plan_hash : '', extra)", "e.code === 'plan_changed'", "|| doneWord(d, r)}"} {
		if !strings.Contains(answer, want) {
			t.Errorf("answerDecision does not contain %q", want)
		}
	}
	// No card shows a value from the server without esc().
	for _, bad := range []string{"${d.note}", "${fx.title", "${d.kind}", "${d.id}"} {
		if strings.Contains(card, bad) {
			t.Errorf("inboxCard shows %s unescaped", bad)
		}
	}
	// The listed decisions carry their answers (the API adds them to GET /decisions).
	if !strings.Contains(get(t, s.URL, "/api/v1/openapi.yaml"), "resolutions: {type: array, items: {type: string}, description: \"what this kind of decision takes; without undo, hide_copy and hide_kind while fixes are switched off") {
		t.Error("the API description does not list a decision's resolutions")
	}
}

// Past 200 open decisions the inbox asks the server for the oldest 200, not
// the newest, and its heading says "200 of N" with the true count.
func TestUIHomeInboxOldestFirstWithTrueCount(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	page := slice(t, js, "async function longestOpen() {", "\n}\n")
	for _, want := range []string{
		"api('/decisions?state=open&order=oldest&limit=200')",
		"return {ds, total: Math.max(ds.length, r.total || 0)};", "catch (e) { return null; }",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("longestOpen does not contain %q", want)
		}
	}
	data := slice(t, js, "async function inboxData() {", "\n}\n")
	if strings.Contains(data, "openDecisions()") || strings.Contains(data, ".sort(") {
		t.Error("inboxData still reads the newest open decisions and sorts them itself")
	}
	html := slice(t, js, "function inboxHTML(ib) {", "\n}\n")
	for _, want := range []string{
		"ib.total > ib.ds.length ? `${ib.ds.length} of ${plural(ib.total, 'decision')}, those waiting longest` : plural(ib.ds.length, 'decision')",
		"<h2>Needs you: ${count}</h2>",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("inboxHTML does not contain %q", want)
		}
	}
	spec := get(t, s.URL, "/api/v1/openapi.yaml")
	for _, want := range []string{"{name: order, in: query,", "enum: [newest, oldest], default: newest", "required: [decisions, total]"} {
		if !strings.Contains(spec, want) {
			t.Errorf("the API description does not contain %q", want)
		}
	}
}

// At phone width (390 px) the inbox is one card per row and the buttons take
// the full width; wider screens put cards side by side.
func TestUIHomeInboxOnPhones(t *testing.T) {
	s := srv("")
	defer s.Close()
	css := get(t, s.URL, "/app.css")
	for _, want := range []string{
		".inbox{display:grid;grid-template-columns:repeat(auto-fill,minmax(min(100%,22rem),1fr))",
		".icard{min-width:0;overflow-wrap:anywhere}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css does not contain %q", want)
		}
	}
	i := strings.Index(css, "@media (max-width: 600px){")
	if i < 0 {
		t.Fatal("app.css has no phone block")
	}
	phone := css[i : i+strings.Index(css[i:], "\n}\n")]
	for _, want := range []string{"  .inbox{grid-template-columns:minmax(0,1fr)}", "  .icard .row button{flex:1 1 100%}"} {
		if !strings.Contains(phone, want) {
			t.Errorf("the phone block (390 px falls in it) does not contain %q", want)
		}
	}
}
