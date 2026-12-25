package server

import (
	"regexp"
	"strings"
	"testing"
)

// Library (was Files): filters for device, verdict, fix type and seeding hold
// kept in the address, search, pages instead of the old 300-row cut, an
// expanded row with reason, evidence and its source, recommended action,
// alternative and unknowns, a batch bar with "Analyse" and "Make a plan for
// these N", and the copy's own actions.
func TestUILibraryScreen(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	if strings.Contains(js, "first 300 shown") || strings.Contains(js, "rows.slice(0, 300)") {
		t.Error("the Library still cuts the list at 300 rows")
	}
	mustContain(t, "app.js", js,
		"const LIBPAGE = 50;",
		// The filters live in the address, so Home's verdict rows and sent links open a filtered list.
		"for (const k of ['d', 'v', 'r', 'h', 'q']) if (L[k] && !(k === 'v' && L[k] === 'attention')) q.set(k, L[k]);",
		"history.replaceState(history.state, '', libHash(L))",
		// Another kept device shows its own latest report; the current device does not change.
		"r.device_id === d.id && r.profile_id === d.profile_id",
		"for (const x of S.devices) sel.append(new Option(x.name + (x.is_default ? ' (current)' : ''), x.id, false, !!d && x.id === d.id));",
		"api('/reports', {method: 'POST', json: {device_id: d.id}})",
		// Seeding hold from the kept originals' hold code; a disabled filter says why.
		"(ORIGS.waiting || []).filter(k => k.hold === 'seeding').map(k => k.source_id)",
		`<div id="fhwhy" class="mut small">Seeding filter: ${esc(off)}</div>`,
		"&& (!L.h || (L.h === 'seeding') === seed.has(x.file.source_id))",
		// While deleting originals is not offered, neither the seeding filter nor a line about it shows.
		"const seedingHidden = () => S.me.role === 'owner' && !!ORIGS && !!ORIGS.closed;",
		"off = seed || noSeed ? '' : seedingOff();",
		"${noSeed ? '' : `<select id=\"fh\"",
		"if ($('#fh')) $('#fh').onchange",
	)
	if strings.Contains(js, "Seeding holds apply to deleting originals") {
		t.Error("the Library still explains a seeding filter while deleting originals is not offered")
	}
	render := slice(t, js, "function renderFiles(rep, d) {", "\n}\n")
	mustContain(t, "renderFiles", render,
		"const shown = rows.slice(L.p * LIBPAGE, (L.p + 1) * LIBPAGE);",
		"Page ${L.p + 1} of ${pages}",
		`disabled title="This is the first page"`, `disabled title="This is the last page"`,
		// Expanded row: the well, the findings, where the verdict comes from, then advice and the copy.
		"o += sourceHTML(x) + adviceHTML(x);", "o += copyActions(fx);",
		// Untrusted titles reach the page escaped, also in the pick box's label.
		`aria-label="Pick ${esc(x.file.title)}"`, "<span class=\"tt\">${esc(x.file.title)}</span>",
		// The batch bar: analysis of the picked files, a test-first plan for them on the shown device.
		"api('/analyses', {method: 'POST', json: {report_id: rep.id, source_ids: ids()}})",
		"const p = await proposePlan(d0, ids());", "L.sel.clear(); L.msg = null; openPlan(p);",
		"Make a plan for these ${n}",
		"!d0 ? NODEVICE : ''", "${plOff === NODEVICE ? ' <a href=\"#/devices\">Devices →</a>' : ''}",
		// A read token sees the list but picks nothing.
		"const pick = S.me.role !== 'read';",
		// The copy's actions are wired on the Library too, and redraw the list.
		"wireUndo((S.fixes || {}).fixes || [], list);", "wireProblem(list);", "wireOriginals(list);",
	)
	advice := slice(t, js, "function adviceHTML(x) {", "\n}\n")
	// The recommendation, its alternative and what else stops direct play are
	// the server's (x.choice); the page shows them and ranks nothing itself.
	mustContain(t, "adviceHTML", advice, "<b>Recommended:</b>", "<b>Alternative:</b>", "<b>Not known:</b>",
		"<b>Also stops direct play:</b>", "const c = x.choice", "routeHTML(x, c.recommended)",
		"routeHTML(x, c.alternative)", "(c.also || [])", "esc(f ? said(f) : code)",
		"not known: the server sent no recommendation for this file", "unknown.map(esc).join('; ')")
	for _, ranked := range []string{"REMORDER", "leave it as it is: the media server converts it"} {
		if strings.Contains(js, ranked) {
			t.Errorf("the page still decides the route itself (%q)", ranked)
		}
	}
	mustContain(t, "routeHTML", slice(t, js, "function routeHTML(x, rt) {", "\n}\n"),
		"esc(rt.words)", "remedyOf(x, f)", "ROUTE[rt.class]")
	mustContain(t, "sourceHTML", slice(t, js, "function sourceHTML(x) {", "\n}\n"),
		"evidenceHTML(x.evidence)", "<b>Evidence from:</b>", "esc(p.source)", "esc(p.checked_on)")
	css := get(t, s.URL, "/app.css")
	if !strings.Contains(css, ":not(.keep){display:none}") {
		t.Error("a read token loses the Library's page buttons")
	}
}

// One fix path in Library: the page never queues a fix directly (POST /fixes
// stays for the command line and agents). The panel's lossless films, the
// batch bar's picks and a lossy film's row each propose a test-first plan on
// the device shown and open it; without a device they say "Choose the device
// first" and link to Devices. Help describes the plan flow only.
func TestUILibraryOneFixPath(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	if regexp.MustCompile(`api\('/fixes', \{method: 'POST'`).MatchString(js) {
		t.Error("the page still queues fixes through POST /fixes")
	}
	for _, gone := range []string{"direct-play cop", "Make a lossy copy", "I approve the loss — make the copy",
		"The first copy of each batch", "one by one on the Library screen", "approve one by one",
		"The first copy is a test: play it on the device, then confirm it on the Activity screen."} {
		if strings.Contains(js, gone) {
			t.Errorf("app.js still says %q", gone)
		}
	}
	mustContain(t, "app.js", js,
		"const NODEVICE = 'Choose the device first: a plan is for one device.';",
		"const proposePlan = (d, ids) => api('/plans', {method: 'POST', json: {device: d.id, source_ids: ids, mode: 'test_first', test_when: 'tonight'}});",
		"const openPlan = p => { location.hash = '#/plans/' + encodeURIComponent(p.id); };")
	panel := slice(t, js, "function fixPanel(rep) {", "\n}\n")
	mustContain(t, "fixPanel", panel,
		"const freshIDs = files.filter((_, i) => !st[i] || st[i] === 'cancelled').map(x => x.file.source_id)",
		"Make a plan for ${plural(fresh, 'film')} without loss", "${NODEVICE} <a href=\"#/devices\">Devices →</a>",
		"try { openPlan(await proposePlan(d, freshIDs)); }")
	lossy := slice(t, js, "function lossyOffer(x, fx, a) {", "\n}\n") + slice(t, js, "async function lossyClick(e, list) {", "\n}\n")
	mustContain(t, "lossy row", lossy,
		"Make a plan for this film…", "the loss waits on the plan for your yes", "${NODEVICE} <a href=\"#/devices\">Devices →</a>",
		"previewHTML(await api('/fixes/preview?source_id=' + encodeURIComponent(src)))", "<button data-lossy=\"yes\" disabled>Make the plan</button>",
		"try { openPlan(await proposePlan(d, [src])); }")
	help := slice(t, js, `<details class="group" id="h-fixes">`, "</details>`;")
	mustContain(t, "help", help,
		"Every fix goes through a plan for one device", "tests one film of each kind of fix first",
		"A lossy film (full enhancement layer) waits on its plan for its own yes.")
	// The direct queue stays in the API, and says the page uses plans.
	spec := get(t, s.URL, "/api/v1/openapi.yaml")
	_, fixes, _ := strings.Cut(spec, "\n  /fixes:\n")
	fixes, _, _ = strings.Cut(fixes, "\n  /")
	if !strings.Contains(fixes, "The web page never calls it: every fix it asks for is a test-first plan (POST /plans with source_ids)") {
		t.Error("POST /fixes does not say the page uses plans")
	}
}

// Rows that are only "not known" read as not known: the reason names the
// shown device, "Needs attention" and its count leave them out and point to
// "Not known yet", and the analysis answer says which files need none.
func TestUINotKnownRows(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"x.findings.every(f => f.code.startsWith('not_known_') || f.code === 'dv_profile_unlisted')",
		"const ATTENTION = x => x.verdict !== 'direct_play_expected' && !NOT_KNOWN_ONLY(x);",
		"s.replace('whether this device plays', 'whether ' + name + ' plays')",
		"return fs.filter(f => UNKNOWN_CODE(f.code)).map(said)",
		// The answer to "Analyse": files with nothing to settle need no analysis; the rest were skipped.
		"q.refused.filter(x => x.code === 'not_analysable').length",
		"; ${none} ${none === 1 ? 'needs' : 'need'} no analysis",
		"let t = anCounts(q, 'Queued');", "let t = anCounts(q, 'Analysis: queued');",
	)
	if strings.Contains(js, "skipped ${q.refused.length}") {
		t.Error("the analysis answer still counts every refused file as skipped")
	}
	render := slice(t, js, "function renderFiles(rep, d) {", "\n}\n")
	mustContain(t, "renderFiles", render,
		"want === 'attention' ? ATTENTION(x) : x.verdict === want",
		"rep.results.filter(x => x.verdict === 'unknown').length",
		"libHash({d: L.d, v: 'unknown'})", "not known yet</a>",
		`<span class="why">${esc(said(first))}</span>`, "<b>${esc(said(f))}</b>",
	)
	if strings.Contains(render, "plain(first.reason)") || strings.Contains(render, "<b>${esc(plain(f.reason))}</b>") {
		t.Error("a Library row shows a reason without the device's name")
	}
}

// Activity (was Work) in four tabs: Queue, Plans, History, Journal; a link to
// one fix opens History; the Journal wires GET /journal and the audit journal.
func TestUIActivityTabs(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	tabs := regexp.MustCompile(`\['([a-z]+)', '([A-Za-z]+)'\]`).FindAllStringSubmatch(slice(t, js, "const ATABS = [", ";"), -1)
	var got []string
	for _, m := range tabs {
		got = append(got, m[1]+"="+m[2])
	}
	if want := "queue=Queue plans=Plans history=History journal=Journal"; strings.Join(got, " ") != want {
		t.Errorf("Activity tabs = %q, want %q", strings.Join(got, " "), want)
	}
	mustContain(t, "app.js", js,
		"(q.get('a') || '').startsWith('fx-') ? 'history' : 'queue'",
		`<a href="#/activity?t=${t[0]}"${t[0] === tab ? ' class="on" aria-current="page"' : ''}>${t[1]}</a>`,
		// Queue: what waits and why, tonight's budget, the stops; History: what ended.
		"const live = rows.filter(x => LIVEJOB[x.state]);", "const ended = rows.filter(x => !LIVEJOB[x.state]);",
		"Tonight's budget: <span class=\"mono\">${gb(used)}</span>", "nightly_rewrite_limit_bytes",
		"filter(x => live(x) === (tab === 'queue'))",
		// Plans: each plan in progress with its kinds of fix, wired per plan.
		"kinds && planOpen(p) ? kindSections(p, true) : ''", `<div data-plan="${esc(p.id)}">`,
		"if (root) wirePlanKinds(root, p, draw);",
		// History: observed playback of a test copy.
		"playback: 'the server saw it play directly on your device'",
		// Journal: the audit journal (owner) and the placement journal, linked to the plan or fix.
		"api('/audit?limit=100')", "api('/journal?limit=100')",
		"<th>Time</th><th>Change</th><th>Film</th><th>Outcome</th>",
		"fixes.find(x => String(j).startsWith(x.id + '-'))",
		"route.includes('/plans/{id}') ? planHref(target)", "`<a href=\"${href}\">${esc(target)}</a>` : ''", "${auditTarget(e) || esc(e.target)}",
		"This server keeps no placement journal (it runs without fixes).",
		// Links into History from the Library and the journal.
		"href=\"#/activity?t=history&a=fx-${esc(f.id)}\"",
	)
	// Every journal and audit value shown goes through esc().
	rows := slice(t, js, "function journalRows(recs, fixes) {", "\n}\n")
	for _, f := range []string{"noteOf(r)", "r.by", "r.job_id", "jopOf(r)", "f.title || f.source_id", "f.id"} {
		if !strings.Contains(rows, "esc("+f) {
			t.Errorf("journalRows shows %s without esc()", f)
		}
	}
	// The plan page leads back to every plan.
	if !strings.Contains(js, `<a href="#/activity?t=plans">Every plan</a>`) {
		t.Error("the plan page does not lead back to Activity → Plans")
	}
}
