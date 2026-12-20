package server

import (
	"strings"
	"testing"
)

// mustContain fails for every want the text lacks.
func mustContain(t *testing.T, what, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%s does not contain %q", what, want)
		}
	}
}

// A test of a kind is answered on its decision page and on its Home card
// with the three answers and their follow-ups: a symptom before "something
// was wrong", a reminder day before "didn't watch", when and the lossy yes
// before "fix the rest untested". An answer the server kept open says why in
// its own words (unconfirmed_words) and that nothing was remembered.
func TestUITestAnswers(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		// Every answer in words, the old build's two kept for answered decisions.
		"'canary/played_right': 'It played right'", "'canary/something_wrong': 'Something was wrong'",
		"'canary/didnt_watch': \"I didn't watch it yet\"", "'canary/release_untested': 'Fix the remaining films anyway, untested'",
		"'canary/continue': 'It played directly — continue'",
		"'release/tonight':", "'release/now_when_idle':", "'release/later':",
		"'wrong/test_another':", "'wrong/dont_offer':", "'wrong/hide_copy':", "'wrong/hide_kind':", "'wrong/dismiss':",
		// The symptoms the API takes.
		"no_picture:", "wrong_colours:", "no_sound:", "sound_out_of_step:", "stutter:", "wont_start:", "cant_find_copy:", "server_converted:",
		`<select data-x="symptom" aria-label="What was wrong">`,
		// Second steps: opened by a first click, sent by their own button, closed by "Not now".
		"const STEPPED = {something_wrong: 1, didnt_watch: 1, release_untested: 1, dont_offer: 1, hide_copy: 1, hide_kind: 1};",
		"if (DSTEP[d.id]) return stepHTML(d, p, DSTEP[d.id]);",
		`<button data-dres="${esc(r)}" data-sure="1">`, `data-dstep-no="1"`,
		`<input type="date" data-x="remind" value="${inDays(3)}"`, `<select data-x="when" aria-label="When"><option value="tonight">`,
		// The extras go with the answer.
		"if (r === 'something_wrong' && sym) x.symptom = sym.value;", "x.remind_on = new Date(day.value + 'T09:00:00').toISOString();",
		"if (r === 'release_untested' && wh) x.when = wh.value;", "if (yes.length) x.lossy_yes = yes;",
		// Both places answer through one path, with the extras read from the box of buttons.
		"if (firstStep(d, r, b)) { again(); return; }", "if (firstStep(d, r, b)) { drawInbox(); return; }",
		"const extra = answerExtra(b.closest('[data-did]'), r);",
		`if (open) h += `+"`<div data-did=\"${esc(d.id)}\">${decisionButtons(d, d.resolutions || [], p, fx)}</div>`;",
		// An answer kept open: the server's words, nothing remembered.
		"nd.unconfirmed_words + ' Nothing was remembered; the test stays open.'", "(kept && nd.answer_words)",
		// The words follow what happened, not the button: a whole-plan test remembers nothing, a
		// confirmed kind with nothing waiting opens no release, a release counts what went stale.
		"if (legacy && r === 'played_right') m.text = DDONE['canary/continue'];",
		"No other film of this kind waits in this plan.", "if (!went) Object.assign(m, {cls: 'warn', text: `Nothing was queued. ${rest}.`});",
		"const GOES = {approved: 1, queued: 1, running: 1, done: 1};", "for its own yes",
		// The release after a confirmed test is the plan's card for the kind, whichever test opened it.
		"x.kind === 'release' && !legacy ? x.plan_id === d.plan_id && x.recipe === recipe : x.fix_id === d.fix_id",
		"else if (r === 'played_right' && !legacy && !heldOf(p, recipe).length)",
		// A confirmed test leads to the release card, something wrong to the wrong card.
		"played_right: ['release']", "something_wrong: ['regression', 'wrong']",
		// The next card: the undo or what-may-help card about this very test copy; the plan's release of the kind.
		"const g = ((await openDecisions()) || []).find(x => next.includes(x.kind) &&",
		"const NEXTWORD = {regression: 'Undo this fix?', wrong: 'What may help', release: 'Fix the rest of this kind'};",
	)
	detail := slice(t, js, "function decisionDetail(d, p) {", "\n}\n")
	mustContain(t, "decisionDetail", detail,
		// What the server saw is drawn above; a test adds its version, the films that wait and why an answer did not count.
		"pick the version <b>${esc(d.seen.version)}</b>", "Two minutes and one jump ahead is enough.",
		// A copy the server lists as a title of its own is opened there, not picked as a version.
		"if (d.seen && d.seen.separate)", "open the copy's own title",
		"<b>Not counted as a test:</b> ${esc(d.unconfirmed_words)} Nothing was remembered.",
		"Watch the copy again (the test stays open), say something was wrong", "anyway, untested",
		"findHelp(d)",
		// A release: films, GB, nights, and when its approval lapses.
		"Left to fix: <b>${remainderLine(d.remainder)}</b>", "The approval lapses seven days after it, only until the first of them starts",
		// A wrong card: symptom, advice cheapest first, held films and copies.
		"What was wrong: <b>${esc(d.symptom_words)}</b>", "What may help, cheapest first:", "d.advice.map(x => `<li>${esc(x)}</li>`)",
		"of this kind wait on this device;", "Nothing is hidden or deleted on its own.",
		"Your answer: ${esc(d.answer_words)}",
	)
	mustContain(t, "app.js", js,
		"const remainderLine = m => `${plural(m.films || 0, 'film')} · <span class=\"mono\">${gb(m.bytes)}</span> · about ${plural(m.nights || 0, 'night')}",
		"<summary>Help me find the copy</summary>",
		// The release is filled; a test's answers and a wrong card's options are not.
		"release: 'tonight', purge_conflict: 'dismiss'};",
		// Lossy held films each get their own box on the same card.
		`<input type="checkbox" data-lossy="${esc(it.source_id)}">`,
		"return (d.kind === 'release' ? lossyBoxes(p, kindOf(d, p)) : '')",
		// Answers that cannot apply are not offered.
		"!(r === 'release_untested' && !heldOf(p, kindOf(d, p)).length)", "!(r === 'test_another' && !d.held)", "!(r === 'hide_copy' && !d.fix_id)",
	)
	if m := slice(t, js, "const DPRIMARY = {", "};"); strings.Contains(m, "wrong") {
		t.Error("a wrong card's option is filled; its options stay equal")
	}
	// The Home card: every test answer and wrong option, the release's two ways, a line of detail.
	answers := slice(t, js, "function cardAnswers(d, p, fx) {", "\n}\n")
	mustContain(t, "cardAnswers", answers,
		"if (d.kind === 'release') return (d.resolutions || []).filter(r => r !== 'later');",
		"d.kind === 'canary' || d.kind === 'wrong' || r === primary")
	card := slice(t, js, "function inboxCard(d, p, fx) {", "\n}\n")
	mustContain(t, "inboxCard", card, "${cardDetail(d)}", "'For ' + devName(d.device_id)")
	mustContain(t, "cardDetail", slice(t, js, "function cardDetail(d) {", "\n}\n"),
		"${esc(d.unconfirmed_words)}", "Seen: ${esc(d.seen.words)}", "${remainderLine(d.remainder)}",
		"What was wrong: ${esc(d.symptom_words)}", "Try first: ${esc(d.advice[0])}")
	mustContain(t, "app.js", js, "el.querySelectorAll('button[data-dstep-no]')", "const sno = v.querySelector('button[data-dstep-no]');")
	// The Work card of a test copy: its question's note and what was seen, linked to its page; before the
	// media server lists the copy, it says the question opens then. The old two buttons stay only for a
	// server that keeps no decisions.
	work := slice(t, js, "async function fixesHTML(tab) {", "\n}\n")
	mustContain(t, "fixesHTML", work,
		"cd = openFor(x.id, 'canary')", "<p class=\"small\">${esc(cd.note)}</p>", "What the server saw: ${esc(cd.seen.words)}",
		"<b>Answer the test →</b>", "else if (ds) h +=", "${esc(listWaitWords(isSrt(x)))} Its question opens then",
		// Condition 7: the way forward on the card, asked or not; the plan read when the list lacks it.
		"<b>Answer the test →</b></a></div>${forward}</div>", "${origSafe(x)}</p>${forward}</div>",
		"const forward = ct ? untestedNowHTML(cp, ct.recipe) : '';", "more.map(id => api('/plans/' + encodeURIComponent(id))")
}

// User-flow-v1 condition 7: every waiting test (Home and Activity, the plan's
// kinds) offers "Fix the remaining M anyway, untested" from the moment its copy
// is made, also before the media server lists it; the card says what it waits
// for and what helps, in the words of the server's kind.
func TestUIWaitingTestWayForward(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		// What it waits for and what helps, per server kind.
		"jellyfin: 'Scan the library in Jellyfin (Dashboard → Libraries → Scan)'", "emby: 'Scan the library in Emby", "plex: \"Scan the library in Plex",
		"`Waiting for your media server to list ${srt ? 'the new subtitles' : 'the copy'}. ${SCANHOW[((S.settings || {}).media_server || {}).kind] || 'Scan the library in your media server'} or wait for its scheduled scan.`",
		"const untestedWord = n => `Fix the remaining ${plural(n, 'film')} anyway, untested`;",
		// A done copy nobody answered.
		"(it.result || {}).state === 'done' && (it.result || {}).canary_state === 'waiting'")
	now := slice(t, js, "function untestedNowHTML(p, recipe) {", "\n}\n")
	mustContain(t, "untestedNowHTML", now,
		// Owner only, an open plan, a film that waits; two steps.
		"if (!n || S.me.role !== 'owner' || !planOpen(p)) return '';", "if (!USTEP[p.id + '/' + recipe])",
		"${esc(untestedWord(n))}</button>", "Your device remembers the kind as not tested",
		"A lossy film still waits for its own yes on the plan.",
		`data-unow-go="tonight"`, `data-unow-go="now_when_idle"`, "data-unow-no")
	wire := slice(t, js, "function wireUntestedNow(root, again, done) {", "\n}\n")
	mustContain(t, "wireUntestedNow", wire,
		"'/release-untested', {method: 'POST', json: {recipe: b.dataset.ukind, when: b.dataset.unowGo}}",
		"delete USTEP[key(b)]; await loadJobs();", "was = new Set(b.dataset.uheld.split(", "if (done) return done(warn);",
		"m.textContent = warn;", "m.textContent = e.message;")
	if !strings.Contains(js, "const UNQUEUED = 'Nothing was queued: the films of this kind") ||
		!strings.Contains(js, "INMSG = warn ? {cls: 'warn', text: warn}") {
		t.Fatal("Home does not show the nothing-queued warning after its redraw")
	}
	home := slice(t, js, "function testsWaitingHTML(ib) {", "\n}\n")
	mustContain(t, "testsWaitingHTML", home,
		"if (it && !testWaits(it)) return '';", "${it && it.test ? untestedNowHTML(p, it.recipe) : ''}")
	mustContain(t, "drawInbox", slice(t, js, "function drawInbox() {", "\n}\n"),
		"wireUntestedNow(el, drawInbox, warn => { INMSG = warn ? {cls: 'warn', text: warn} : {cls: 'ok', text: DDONE['canary/release_untested']}; showInbox(); });")
	mustContain(t, "kindSections", slice(t, js, "function kindSections(p, inline) {", "\n}\n"),
		"else if (testWaits(test)) b += `<div class=\"small\">${esc(listWaitWords(isSrt(test)))}</div>${untestedNowHTML(p, k)}`;")
	mustContain(t, "wirePlanKinds", slice(t, js, "function wirePlanKinds(root, p, again) {", "\n}\n"), "wireUntestedNow(root, again);")
	mustContain(t, "app.js", js, "wireUntestedNow($('#wbody'), draw);")
}

// A per-kind plan shows its kinds of fix: the test film and how it stands, the
// films that wait for it, those released or confirmed, those refused because
// the kind does not work on the device. On a waiting test the owner may let
// the rest go untested, or make another waiting film the test before it starts.
func TestUIPlanKinds(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	kinds := slice(t, js, "function kindSections(p, inline) {", "\n}\n")
	mustContain(t, "kindSections", kinds,
		"if (p.mode !== 'test_first' && p.mode !== 'untested') return '';",
		"i.state === 'held'", "i.no_canary", "i.state === 'refused'",
		"test ? 'test 1' : ''", "`waiting ${held.length}`", "`${freeWord(p, test)} ${free.length}`", "`does not work ${refused.length}`",
		"<b>Test:</b> <span class=\"tt\">${esc(test.title || test.source_id)}</span>",
		"<a href=\"${decisionHref(td.id)}\">Answer the test →</a>",
		"data-untested=\"${esc(td.id)}\">${esc(untestedWord(held.length))} →</a>",
		// Swap: owner only, while the plan is open and the test has not started.
		"owner && held.length && planOpen(p) && !(test.result && STARTED[test.result.state])",
		"<select data-swap-pick", "<button class=\"small ghost\" data-swap>Test this film instead</button>",
		"Your device confirmed this kind: no test needed.", "Waiting for the test:", "Does not work on this device:",
		"x.code === 'kind_does_not_work'",
		// The test as it stands (after "test another" a kind has two), in words that do not claim a check
		// an untested release never made.
		"test = activeTest(its, p)", "canaryWord(test.canary_state, (test.result || {}).canary_by, p, isSrt(test))",
	)
	active := slice(t, js, "function activeTest(its, p) {", "\n}\n")
	mustContain(t, "activeTest", active,
		"x.kind === 'canary' && x.fix_id === i.fix_id && x.state === 'open'", "i.canary_state === 'waiting' || !ENDED[st(i)] ? 4",
		// Not the list position: a passed test, then one that ended without a copy, the newest first.
		"=== 'passed' ? 3 : NOCOPY[st(i)] ? 2 : 1", "rank(b) - rank(a) || when(b) - when(a)")
	word := slice(t, js, "function canaryWord(state, by, p, srt) {", "\n}\n")
	mustContain(t, "canaryWord", word,
		"if (state === 'passed' && by === 'untested') return 'Rest fixed without a test (nothing confirmed)';",
		"return 'Something was wrong with the test copy; this kind waits';")
	// A failed test made no copy: the swap stays offered.
	mustContain(t, "app.js", js, "const STARTED = {running: 1, done: 1, undone: 1};")
	if strings.Contains(js, "esc(CANARYWORD[") {
		t.Error("a canary state is shown without canaryWord")
	}
	wire := slice(t, js, "function wirePlanKinds(root, p, again) {", "\n}\n")
	mustContain(t, "wirePlanKinds", wire,
		"api('/plans/' + encodeURIComponent(p.id) + '/test-item', {method: 'POST', json: {source_id: box.querySelector('select[data-swap-pick]').value}})",
		"DSTEP[a.dataset.untested] = 'release_untested';")
	mustContain(t, "app.js", js,
		"screens.plans = async (v, id) => {", "kindSections(p) + planCard(p)",
		"<a class=\"tt\" href=\"${planHref(p.id)}\">Plan for ${devName(p.device_id)}</a>",
		"held: 'Waits for the test of its kind'", "${it.test ? ' <span class=\"tag\">Test film</span>' : ''}",
		"if (p) h += kindSections(p) + planCard(p, d.id)", "if (p) wirePlanKinds(v, p, again);")
	// Shown values from the server go through esc().
	for _, bad := range []string{"${test.title", "${i.title", "${x.title", "${k}"} {
		if strings.Contains(kinds, bad) {
			t.Errorf("kindSections shows %s unescaped", bad)
		}
	}
}

// The Devices page lists what each device remembers per kind of fix: the kind's
// state now, and each app's record with how, the test film and the date; an
// owner clears one record with two clicks.
func TestUIDeviceFixKinds(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		`<div class="fixkinds" data-kinds="${esc(d.id)}"></div>`,
		"api('/devices/' + encodeURIComponent(box.dataset.kinds) + '/fix-kinds')",
		"'/fix-kinds/' + encodeURIComponent(id), {method: 'DELETE'}",
		"const KSTATE = {confirmed: ['ok', 'Plays right'], not_tested: ['', 'Not tested'], does_not_work: ['bad', 'Does not work']};",
		"await fixKindBoxes();\n  await captureBoxes();",
	)
	html := slice(t, js, "function fixKindsHTML(k) {", "\n}\n")
	mustContain(t, "fixKindsHTML", html,
		"const owner = S.me.role === 'owner'", "${esc(x.name)}", "on ${esc(c.client)}", "esc(c.how)", "${testFilm(c)}", "esc(c.note)",
		"esc(when(c.updated_at))", "not bound to the device now: not counted", "an older version of this fix: not counted",
		"${owner ? ` <button class=\"small ghost\" data-kclear>", "'Clear now — forget this app’s record; the kind then counts from the other apps’ records'",
		"(owner ? '' : `<div class=\"mut small\">Only the owner clears a record.</div>`)")
	// The test film links to its fix in History; its title is text.
	mustContain(t, "testFilm", slice(t, js, "const testFilm = c =>", "\nfunction fixKindsHTML"),
		"`<a class=\"tt\" href=\"#/activity?t=history&a=fx-${esc(encodeURIComponent(c.test_fix_id))}\">${esc(c.test_title)}</a>`",
		"`<span class=\"tt\">${esc(c.test_title)}</span>`")
	// A server without fixes says so instead of showing nothing.
	mustContain(t, "fixKindBoxes", slice(t, js, "async function fixKindBoxes() {", "\n}\n"),
		"e.code === 'plans_unavailable' ? 'Fixes it remembers: none — this server runs without fixes.'", "esc(e.message)")
	if !strings.Contains(slice(t, js, "function drawFixKinds(box, k) {", "\n}\n"), "if (DEVUI.kclear !== id) { DEVUI.kclear = id; drawFixKinds(box, k); return; }") {
		t.Error("a record is cleared on the first click")
	}
}

// A published copy on Activity carries "Something was wrong" for the owner: a
// symptom, then POST /fixes/{id}/problem, then a link to the card it opened.
func TestUICopyProblem(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"const problemable = x => S.me.role === 'owner' && x.state === 'done' && !!(x.result && x.result.sibling) && x.canary_state !== 'waiting'",
		// A copy no plan made: offered when the server knows one device, as the server rules; otherwise why not.
		"const problemDevice = x => !!x.plan_id || !!(x.device_id && S.devices.some(d => d.id === x.device_id)) || S.devices.length === 1;",
		"if (!problemDevice(x)) return `<div class=\"mut small\" style=\"margin-top:6px\">\"Something was wrong\" is not offered here. ${esc(problemWhy())}</div>`;",
		"'This copy was not made by a plan, and ' + (S.devices.length ? 'the server keeps more than one device and cannot tell which one it was for.' : 'the server keeps no device. Name your device under Devices first.')",
		"const freeWord = (p, test) => (p.mode === 'untested' && !test) || (test && (test.result || {}).canary_by === 'untested') ? 'without a test' : test ? 'released' : 'confirmed';",
		`<button class="small ghost" data-prob-ask="${esc(x.id)}">Something was wrong</button>`,
		"api('/fixes/' + encodeURIComponent(id) + '/problem', {method: 'POST', json: {symptom: row.querySelector('[data-x=symptom]').value}})",
		"link: decisionHref(d.id)", "What may help →", "wireProblem(again);",
	)
	// The page's reason is the server's (directCopyDevice).
	if !strings.Contains(js, "'"+copyDeviceWhy+"'") {
		t.Error("the page's reason for not offering it differs from the server's")
	}
	// The route the button calls is the owner's.
	spec := get(t, s.URL, "/api/v1/openapi.yaml")
	i := strings.Index(spec, "  /fixes/{id}/problem:")
	if i < 0 || !strings.Contains(spec[i:i+200], "x-dpd-role: owner") {
		t.Error("POST /fixes/{id}/problem is not the owner's")
	}
}
