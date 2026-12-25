package server

import (
	"fmt"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/plans"
)

// Every kind of decision the server opens has a Home card: a title and the
// question it asks, in the user-flow design's words.
func TestUIHomeCardForEveryDecisionKind(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	dkind := slice(t, js, "const DKIND = {", "};")
	cardq := slice(t, js, "const CARDQ = {", "};")
	for _, k := range []string{plans.KindPlan, plans.KindLossy, plans.KindWhenNow, plans.KindCanary, plans.KindRegression,
		plans.KindError, plans.KindRelease, plans.KindWrong, plans.KindPurgeConflict} {
		if !strings.Contains(dkind, k+": '") {
			t.Errorf("DKIND has no title for %s", k)
		}
		if !strings.Contains(cardq, k+": '") {
			t.Errorf("CARDQ has no question for %s", k)
		}
	}
	for _, want := range []string{
		"canary: 'Your test copy is ready'", "two minutes and one jump ahead is enough. Did it play right?",
		// The test's three answers, the release's remainder (films · GB · nights), the wrong card's options.
		"'canary/played_right': 'It played right'", "'canary/something_wrong': 'Something was wrong'", "'canary/didnt_watch': \"I didn't watch it yet\"",
		"else if (d.kind === 'release' && d.remainder) text = ",
		"const remainderLine = m => `${plural(m.films || 0, 'film')} · <span class=\"mono\">${gb(m.bytes)}</span> · about ${plural(m.nights || 0, 'night')}",
		"let text = esc(cardQ(d, fx) || '');",
		// A fix that failed once its placement had begun promises nothing about the original; a regression
		// asks for an undo only where one can run, and says what it means for this fix's original.
		"const cardQ = (d, fx) => d.kind === 'error' && d.placement_begun ? PLACEQ : d.kind === 'regression' ? (srtOf(d, fx) ? SRTREGQ : CARDQ.regression) + undoQ(fx, srtOf(d, fx)) : CARDQ[d.kind] + (d.kind === 'plan' ? ' ' + origNever() : '');",
		": undoable(fx) ? ' Undo it? ' + undoOrig(fx) : ' It cannot be undone now.';",
		"regression: 'A copy plays worse than its original.',",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	placeq := slice(t, js, "const PLACEQ = '", "';")
	if strings.Contains(placeq, "untouched") || strings.Contains(placeq, "unchanged") || !strings.Contains(placeq, "on the Activity screen, under History") {
		t.Errorf("the card of a begun placement: %q", placeq)
	}
}

// The Journal tab names a conflict and leaves what became of the files to the
// record's note: not every conflict overwrote nothing for certain.
func TestUIJournalPromisesNothingOfAConflict(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	states := slice(t, js, "const JSTATE = {", "};")
	if !strings.Contains(states, "conflict: ['bad', 'conflict']") || strings.Contains(js, "nothing overwritten") {
		t.Errorf("journal states: %s", states)
	}
}

// Home is one column: a status line, one main card, the library, the fixed films. No checklist, no side column.
func TestUIHomeColumns(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	home := slice(t, js, "screens.home = async v => {", "\n};\n")
	mustContain(t, "Home", home, "${homeStatus(f, c, purge)}<section class=\"card main\" id=\"maincard\"", "${rep ? libraryCard(rep) : ''}", "wireCheck();",
		"quiet('/settings/replace/run')", "quiet('/purge')")
	mustNotContain(t, "Home", home, "<aside", "tokens")
	mustContain(t, "homeContext", slice(t, js, "async function homeContext() {", "\n}\n"),
		"api('/filesystem-probes')", "api('/settings/work')", "api('/settings/placement')", "'/fix-kinds'", "loadJobs()")
	mustContain(t, "app.js", js, "$('#gomsg').textContent = e.message;")
	mustNotContain(t, "app.js", js, "Hide this list", "You're all set", "<h3>Set-up ·", "Open the dashboard")
	// Every setting the first run no longer asks is still in Settings.
	settings := settingsBlock(t, js)
	for _, id := range []string{"s-server", "s-arr", "s-replace", "s-notify"} {
		if !strings.Contains(settings, `id="`+id+`"`) {
			t.Errorf("Settings has no %s", id)
		}
	}
}

// The report → choice: groups by what the TV needs in the design's order, the
// numbers per group and in total, the two buttons with the exact risk note, then
// now or tonight, sent as a plan proposal. Titles are untrusted: escaped.
func TestUIReportChoice(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	order := []string{"['advice', 'Advice only — no copy needed'", "['copy', 'Fixes that make a copy'", "['none', 'Cannot be fixed yet'"}
	last := -1
	for _, o := range order {
		i := strings.Index(js, o)
		if i < 0 || i < last {
			t.Fatalf("section %s missing or out of order", o)
		}
		last = i
	}
	groups := slice(t, js, "function reportGroups(rep, held) {", "\n}\n")
	for _, want := range []string{
		// A kind is the finding's recipe; a file already fixed or queued is not offered again.
		"fs.find(f => FIXKIND[fixKindOf(f)] && COPYREM[f.remedy])", "if (fx && LIVEFIX[fx.state]) { fixed++; continue; }",
		"key = fixKindOf(cf); off = remedyOff(wk, key)", "f0.code.startsWith('not_known_') ? 'not_known' : f0.code",
	} {
		if !strings.Contains(groups, want) {
			t.Errorf("reportGroups does not contain %q", want)
		}
	}
	for _, want := range []string{
		// Per group: films, nights, extra GB kept, working space; format names under details.
		"${nightsWord(nightsOf(g.bytes, c))} · keeps <span class=\"num\">${gb(g.bytes)}</span> more", "working space while converting",
		"<details class=\"more small\"><summary>Details</summary>", "esc(x.file.title)", "esc(g.label)",
		// In total, against the free space the server reads.
		"the copies keep <span class=\"num\">${gb(t.bytes)}</span> more on your library disk, against ${freeWords(c)}", "p.free_bytes",
		// The two buttons and the exact note of the design.
		"`Try on ${plural(test.length, 'film')} first (recommended)`", "Fix everything without a test",
		"We work out what your TV plays from what your media server reports. That is sometimes wrong. If it is, the copies use about ${gb(x)} and still won't play directly. ${origNever()} Copies can be undone.",
		"Already confirmed on this TV, no test needed — they go straight to the night queue",
		// The choice's numbers are the server's (S10): the plans the two buttons would make, asked as
		// dry runs; films not in them are offered analysis, the rest left out with the server's reason.
		"const ask = mode => api('/plans', {method: 'POST', json: Object.assign(planBody(rep, mode, 'tonight'), {idempotency_key: undefined, dry_run: true})});",
		"const [test, untested] = await Promise.all([ask('test_first'), ask('untested')]); return {test, untested};",
		"h += gs.groups.length ? groupsHTML(gs, c) + choiceHTML(rep, c, gs, dry, open)",
		"k.films++; if (it.test) k.test = true; if (it.no_canary) k.conf = true;",
		"const taken = new Set([...its, ...(tp.refused || [])].map(x => x.source_id));",
		"<button id=\"ranalyse\"", "await api('/analyses', {method: 'POST', json: {report_id: rep.id}})",
		"if (!its.length) return h + `<div class=\"small\"><b>Nothing can be planned yet.</b></div>${after}</div>`;",
		"No film could go into this plan, so nothing will run.",
		// Space (B1): need against free above the floor, per disk; the first line says it, and how many fit.
		"Math.max(w.library_free_floor_bytes || 0,", ".floor_bytes || 0)", // The fix's own two rules, as each library folder states them (T2).
		"const ok = sep ? kept + z * here + o.floor <= o.free && z * sep.share <= sep.free : kept + z * reserve + o.floor <= o.free;",
		"if (p.scratch_same_filesystem === false && typeof p.scratch_free_bytes === 'number') o.sep = {free: p.scratch_free_bytes, share: p.scratch_share, copy: p.copy_share};",
		"<b>Not enough scratch space: the largest film needs about ${gb(sp.scratchNeed)} there while it converts",
		// A report screen left while it loads writes nothing (T4); after queueing analysis it can ask again (T6),
		// reading the report again by id so a refusal the analysis recorded since is shown as the server settles it.
		"const gen = routeGen; // every write below is for this opening only",
		"$('#rlook').onclick = async () => { const gen = routeGen; try { await reloadReport(rep.id); } catch (e) { S.report = null; } if (gen === routeGen) route(); };",
		"S.report = await api('/reports/' + encodeURIComponent(id));",
		"waits for you under Needs you on Home.",
		"<b>Not enough space: ${these} need about ${gb(sp.need)}, ${gb(sp.free)} is free</b>",
		"fit; the rest wait for room.",
		"${g.sec === 'copy' ? shortHTML(spaceFor(filmSpots([g]), c)) : ''}<div class=\"small\">${nums}</div>", "spaceFor(itemSpots(all), c)",
		"Fix everything without a test${fits}",
		// Then when.
		"Start the test now", "Tonight instead", "Tonight, in your fix hours", "Now, when the server is idle",
		// The proposal: the device, the report, the mode, when, and one key per choice.
		"const b = {device: device().id, report_id: rep.id, mode, idempotency_key: CHOICE.key};",
		"if (mode === 'test_first') Object.assign(b, {when: CHOICE.allConfirmed ? at : 'tonight', test_when: at}); else b.when = at;",
		"await api('/plans', {method: 'POST', json: planBody(rep, mode, b.dataset.when)})",
		// Only the owner chooses; without fixes, a device or a report for it, the reason is shown instead.
		"if (S.me.role !== 'owner') return 'Choosing what to fix is the owner\\'s.",
		"Plans are made for a named device.", "if (rep.device_id !== d.id)",
		"screens.report = async v => {",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js does not contain %q", want)
		}
	}
	// No group or plan line shows a server value without esc().
	for _, fn := range []string{"function groupHTML(g, c) {", "function proposedWords(p) {"} {
		body := slice(t, js, fn, "\n}\n")
		for _, bad := range []string{"${g.label}", "${x.file.title}", "${p.id}", "${open[0].kind}"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s shows %s unescaped", fn, bad)
			}
		}
	}
}

// Through the server: the plan the choice sends is accepted; a second click with
// the same key answers the same plan; the report's finding action is the kind
// (recipe) the plan sorts by, which is what the grouping assumes; "Fix everything
// without a test" is mode untested.
func TestUIReportChoiceThroughTheServer(t *testing.T) {
	pr := newPlanRig(t)
	st, rep := call(t, "GET", pr.url+"/api/v1/reports/"+pr.repID, "", "", "")
	if st != 200 {
		t.Fatalf("report: %d %v", st, rep)
	}
	action := map[string]string{}
	for _, r := range rep["results"].([]any) {
		x := r.(map[string]any)
		src := sub(x, "file")["source_id"].(string)
		for _, f := range x["findings"].([]any) {
			if a, _ := f.(map[string]any)["action"].(string); a != "" {
				action[src] = a
			}
		}
	}
	body := fmt.Sprintf(`{"device":%q,"report_id":%q,"mode":"test_first","idempotency_key":"web-%s-test_first-1","when":"tonight","test_when":"now"}`, pr.devID, pr.repID, pr.repID)
	st, plan := call(t, "POST", pr.url+"/api/v1/plans", "", "", body)
	if st != 201 || plan["mode"] != "test_first" || plan["test_when"] != "now" {
		t.Fatalf("propose: %d %v", st, plan)
	}
	for src, it := range itemsBy(t, plan) {
		if it["recipe"] != action[src] {
			t.Errorf("%s: plan kind %v, report action %q", src, it["recipe"], action[src])
		}
	}
	if st, again := call(t, "POST", pr.url+"/api/v1/plans", "", "", body); st != 200 || again["id"] != plan["id"] {
		t.Fatalf("a second click: %d %v", st, again)
	}
	un := fmt.Sprintf(`{"device":%q,"report_id":%q,"mode":"untested","idempotency_key":"web-%s-untested-1","when":"tonight"}`, pr.devID, pr.repID, pr.repID)
	if st, p := call(t, "POST", pr.url+"/api/v1/plans", "", "", un); st != 201 || p["mode"] != "untested" {
		t.Fatalf("untested: %d %v", st, p)
	}
	// What the device remembers per kind, which splits tested from confirmed kinds.
	if st, k := call(t, "GET", pr.url+"/api/v1/devices/"+pr.devID+"/fix-kinds", pr.viewer, "", ""); st != 200 || k["kinds"] == nil {
		t.Fatalf("fix-kinds: %d %v", st, k)
	}
}

// Review fixes on the shell and Home: Log out reloads only once the server
// ended the session; a made test copy whose question has not opened shows one
// quiet line on Home; Queue says where ended work is; the shut replace gate is
// said once, in plain words.
func TestUIReviewFixesShellAndHome(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	logout := slice(t, js, "$('#logout').onclick = async () => {", "\n};\n")
	mustContain(t, "Log out", logout,
		"if (a.status === 403 && a.j.error === 'csrf_failed') { await refreshSession(); a = await sessionCall('DELETE'); }",
		"if (!a.ok && a.status !== 401) { alertCard(new Error('Not logged out: '")
	if i, j := strings.Index(logout, "if (!a.ok"), strings.Index(logout, "location.reload()"); i < 0 || j < i {
		t.Error("Log out reloads before it checks the server's answer")
	}
	mustContain(t, "app.js", js,
		// A made copy whose question has not opened: Home says what it waits for.
		"waits: recs.filter(x => x.state === 'done' && x.canary_state === 'waiting')", "case 'waiting': return card('A test film is almost ready', esc(listWaitWords(isSrt(f.waits[0]))));",
		"return top + fx + await analysesHTML('queue') + ENDEDLINK;", `<a href="#/activity?t=history">What already ended`,
		"const REPLACE_LATER = 'Coming in a later version. For now a fix adds a checked copy next to the original.';")
	if strings.Contains(js, "'Not offered in this version: ' + esc(o.replace_note") {
		t.Error("the replace option still repeats the server's note")
	}
}

// The report knows the device's open plans: the choice card links to them
// instead of offering "Try on N films" and "Fix everything without a test"
// again (a film no plan holds can still be planned, by choice), and the films
// an open plan holds count with those already fixed or queued — not as "not
// in the plan yet".
func TestUIReportKnowsOpenPlans(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"const PLANHOLD = {pending: 1, approved: 1, held: 1};",
		"if (held && held.has(x.file.source_id)) { fixed++; planned++; continue; }",
		"already fixed${gs.planned ? ', queued or in an open plan' : ' or queued'}",
		"['proposed', 'approved', 'running'].map(st => api('/plans?state=' + st + '&limit=200'))",
		".filter(p => p.device_id === devId)",
		"const held = heldByPlans(open);", "const gs = reportGroups(rep, held);",
		"A plan for this device is open — ${films(ps[0])}. <a href=\"${planHref(ps[0].id)}\">Open it →</a>",
		"plans for this device are open:",
		"${open && open.length ? openPlansHTML(open) : ''}",
		"data-choice-more", "CHOICE = {rep: rep.id, more: true}")
	choice := slice(t, js, "function choiceHTML(rep, c, gs, dry, open) {", "\n}\n")
	i, j := strings.Index(choice, "if (open && open.length && !CHOICE.more && !CHOICE.step) {"), strings.Index(choice, "data-choice=\"test_first\"")
	if i < 0 || j < 0 || j < i {
		t.Error("the choice offers its buttons before it checks for an open plan")
	}
	body := slice(t, js, "function openPlansHTML(ps) {", "\n}\n")
	for _, bad := range []string{"${p.id}", "${ps[0].id}", "${p.created_at}"} {
		if strings.Contains(body, bad) {
			t.Errorf("openPlansHTML shows %s unescaped", bad)
		}
	}
}

// A report made for no device (before devices were named) says so and offers
// a check for the current one; a report made for another device names the
// current one as before. The no-device case comes first.
func TestUIReportMadeBeforeDevicesWereNamed(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	body := slice(t, js, "function choiceBlocked(rep, c) {", "\n}\n")
	none := "if (!rep.device_id) return `This check was made before devices were named. <button id=\"rgo\" class=\"small\">Check again for ${esc(d.name)}</button>`;"
	other := "if (rep.device_id !== d.id) return `This check was made before ${esc(d.name)} was the current device."
	i, j := strings.Index(body, none), strings.Index(body, other)
	if i < 0 || j < 0 || j < i {
		t.Errorf("choiceBlocked: the no-device line must come before the other-device line:\n%s", body)
	}
}

// Through the server: what the report page reads to find open plans answers
// the owner, and a report-wide dry run leaves out the films an open plan holds
// (counted nowhere in it), so the page counts them itself.
func TestUIReportOpenPlansThroughTheServer(t *testing.T) {
	pr := newPlanRig(t)
	body := fmt.Sprintf(`{"device":%q,"report_id":%q,"mode":"test_first","when":"tonight","test_when":"tonight"}`, pr.devID, pr.repID)
	st, plan := call(t, "POST", pr.url+"/api/v1/plans", "", "", body)
	if st != 201 {
		t.Fatalf("propose: %d %v", st, plan)
	}
	found := false
	for _, state := range []string{"proposed", "approved", "running"} {
		st, ls := call(t, "GET", pr.url+"/api/v1/plans?state="+state+"&limit=200", "", "", "")
		if st != 200 {
			t.Fatalf("plans %s: %d %v", state, st, ls)
		}
		for _, p := range ls["plans"].([]any) {
			if x := p.(map[string]any); x["id"] == plan["id"] && x["device_id"] == pr.devID && len(x["items"].([]any)) > 0 {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("the open plan is not listed by its state: %v", plan)
	}
	dry := fmt.Sprintf(`{"device":%q,"report_id":%q,"mode":"test_first","when":"tonight","dry_run":true}`, pr.devID, pr.repID)
	st, d := call(t, "POST", pr.url+"/api/v1/plans", "", "", dry)
	if st != 200 || len(d["items"].([]any)) != 0 {
		t.Fatalf("a dry run beside an open plan offers its films again: %d %v", st, d)
	}
	for _, r := range d["refused"].([]any) {
		if r.(map[string]any)["code"] == plans.RefuseInAnotherPlan {
			t.Fatalf("a report-wide dry run counts a film of another plan: %v", r)
		}
	}
}

// The browser keeps no copy of the server's plan rule: no analysis-state test
// decides which films a plan takes (the dry run does).
func TestUIReportChoiceHasNoPlanRule(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	choice := slice(t, js, "function choiceHTML(rep, c, gs, dry, open) {", "\n}\n")
	for _, bad := range []string{"planReady", "S.analyses).analyses", "b.loss", "hdr10plus_messages", "remedyOf("} {
		if strings.Contains(js, "function planReady") || strings.Contains(choice, bad) {
			t.Errorf("the report choice decides plan membership itself (%s)", bad)
		}
	}
}

// Help says what the seeding notice tells and that it appears only where originals are replaced.
func TestUISeedingHelp(t *testing.T) {
	help := slice(t, readUI(t), `<details class="group" id="h-seeding"><summary>Seeding</summary>`, "</details>`;")
	mustContain(t, "Help", help, "Only where a library lets a copy replace its original once seeding ends${replaceOn() ? '' : ' (not offered in this version)'}",
		"at most one message an hour and usually held while fixes run, so a night of fixes mostly gives one message, not one per film (news older than a day goes out anyway)",
		"Titles only, and the signal in words")
}

// The purge card says what the hidden names hold in all (GET /purge).
func TestUIKeptTotals(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	card := slice(t, js, "async function purgeHTML() {", "\n}\n")
	mustContain(t, "purgeHTML", card, "tot.hidden_undone", "tot.held_originals",
		"On disk under hidden names: ${plural(hu.count || 0, 'undone copy', 'undone copies')}", "(eligible and waiting)",
		"${plural(ho.count, 'held original')}")
}
