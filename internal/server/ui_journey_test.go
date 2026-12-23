package server

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/analysis"
)

// uiDOM stands in for the browser: anything asked of the page answers with
// itself, so app.js loads, and what a test calls returns its HTML as text.
const uiDOM = `
const stub = new Proxy(function () {}, {get: (t, k) => k === Symbol.toPrimitive ? () => '' : k === Symbol.iterator ? function* () {} : k === 'then' ? undefined : stub,
  set: () => true, apply: () => stub, construct: () => stub});
const kept = {};
for (const [k, v] of Object.entries({document: stub, window: stub, history: stub, matchMedia: stub, Option: stub, CSS: stub, addEventListener: stub,
  location: {hash: '', hostname: 'dpd.example', origin: 'https://dpd.example', search: ''}, fetch: () => new Promise(() => {}),
  localStorage: {getItem: k => kept[k] ?? null, setItem: (k, v) => { kept[k] = v; }, removeItem: k => { delete kept[k]; }}}))
  Object.defineProperty(globalThis, k, {value: v, configurable: true, writable: true});
`

// uiCommon: a signed-in owner with a device, fixes on and originals replaced.
const uiCommon = `
Object.assign(S, {me: {role: 'owner'}, devicesKept: true, devices: [{id: 'd', name: 'Living-room TV', profile_id: 'p', profile_name: 'TV', is_default: true}],
  settings: {media_server: {source: 'saved', kind: 'jellyfin', url: 'http://media:8096', version_known: true}, media_server_kinds: [{kind: 'jellyfin', name: 'Jellyfin'}]},
  health: {fixes: {on: true, replace_enabled: true, held_purge_enabled: true}}, fixes: {fixes: []}});
const FF = o => Object.assign({allowed: false, accepted: '', can_allow: true, why_not: [], report_id: 'r', need_bytes: 30e9, starts_at: null, starts_why: 'the fix hours are not set',
  films: [{kind: 'dv_p7_to_p81', kind_label: 'Dolby Vision to profile 8.1', item_id: 'a', title: 'Film <A>', root: '/library/films', size_bytes: 20e9, need_bytes: 30e9, fits: true, loss: '', needs_approval: false,
    alternatives: [{item_id: 'b', title: 'Film B', root: '/library/films', size_bytes: 9e9, need_bytes: 14e9, fits: true}, {item_id: 'c', title: 'Film C', root: '/library/films', size_bytes: 90e9, need_bytes: 140e9, fits: false}]}],
  space: [{root: '/library/films', roots: ['/library/films'], scratch: true, free_bytes: 200e9, floor_bytes: 50e9, need_bytes: 30e9, short_bytes: 0}],
  originals: [{root: '/library/films', choice: 'replace', answered: true, keep_original_days: 3, replace_when: 'per_film', auto_purge: true, delete_waits: true}],
  waiting_films: 41, needs_approval_films: 2, waves: true}, o);
`

// runUI runs script in the page's own scope and decodes what it assigns to out.
func runUI(t *testing.T, script string, out any) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed: the page's functions are not run")
	}
	s := srv("")
	defer s.Close()
	f := filepath.Join(t.TempDir(), "page.js")
	src := uiDOM + get(t, s.URL, "/app.js") + uiCommon + "(async () => {\nlet out;\n" + script + "\nprocess.stdout.write(JSON.stringify(out), () => process.exit(0));\n})();\n"
	if err := os.WriteFile(f, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, f)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
}

func mustNotContain(t *testing.T, what, text string, not ...string) {
	t.Helper()
	for _, bad := range not {
		if strings.Contains(text, bad) {
			t.Errorf("%s contains %q:\n%s", what, bad, text)
		}
	}
}

// Home shows one main card, chosen by facts the server holds: what cannot be
// trusted first, then what is missing, what asks a person, what runs by itself.
func TestUIHomeStates(t *testing.T) {
	var out []struct{ Want, Got, HTML string }
	runUI(t, `
const base = {error: '', server: true, device: true, report: true, checking: false, owner: true, fxOn: true, asks: false, jobs: [], failed: null, allowed: false, fixable: true, reading: 0, answered: true, stayed: false};
const rep = {summary: {}, profile: {id: 'p', name: 'TV'}, results: []}, c = {fxOn: true, libraries: [{settings: {preset: 'wait_for_one_link'}}], notify: {webhook: {}, telegram: {}}, chats: [], work: {settings: {}, status: {}}};
const q = {id: 'f', state: 'queued', canary: true, title: 'Film <A>'};
INBOX = {ds: [{kind: 'canary'}]};
out = [
  ['error', {error: 'store <error>', asks: true}], ['setup', {server: false, report: false}], ['setup', {device: false, report: false}],
  ['scanning', {report: false}], ['scanning', {checking: true}], ['scanning', {reading: 4}],
  ['answer', {asks: true, jobs: [q], allowed: true}], ['off', {fxOn: false}], ['tonight', {allowed: true, jobs: [q], tests: 1}],
  ['tonight', {allowed: true, jobs: [Object.assign({outside_window: true}, q)]}],
  ['failed', {allowed: true, failed: {id: 'f', title: 'Film <A>', reason: 'no <space>'}}], ['consent', {}], ['originals', {answered: false}],
  ['consent', {failed: {id: 'f', title: 'Film <A>', reason: 'old'}}], ['stayed', {stayed: true}], ['viewer', {owner: false}], ['steady', {allowed: true}], ['steady', {fixable: false}],
].map(([Want, o]) => { const f = Object.assign({}, base, o), Got = homeState(f); return {Want, Got, HTML: mainCard(Got, f, {rep, c, ff: FF()})}; });
globalThis.fetch = async () => new Response(JSON.stringify({id: 'p', items: [{source_id: 'a', test: true}, {source_id: 'b'}]}), {headers: {'Content-Type': 'application/json'}});
out.push({Want: '1', Got: String(await testJobs([{plan_id: 'p', source_id: 'a'}, {plan_id: 'p', source_id: 'b'}])), HTML: ''});
`, &out)
	if len(out) != 19 {
		t.Fatalf("%d states", len(out))
	}
	says := map[string]string{"error": "store &lt;error&gt;", "setup": "Continue set-up", "scanning": "nothing", "answer": `<div id="inbox">`, "off": "This server only reports",
		"tonight": "waits its turn", "failed": "no &lt;space&gt;", "consent": "Allow test fixes", "originals": "Your answer starts nothing", "stayed": "Look at the test fixes",
		"viewer": "is the owner's", "steady": "Nothing left to fix"}
	for _, s := range out {
		if s.Got != s.Want {
			t.Errorf("state %s, want %s", s.Got, s.Want)
		}
		if s.HTML == "" {
			continue
		}
		if n := strings.Count(s.HTML, `id="maincard"`); n != 1 || !strings.Contains(strings.ToLower(s.HTML), strings.ToLower(says[s.Got])) {
			t.Errorf("%s: %d main cards, without %q:\n%s", s.Got, n, says[s.Got], s.HTML)
		}
		mustNotContain(t, s.Got, s.HTML, "Film <A>", "undefined", "NaN", "Invalid Date")
		if s.Got == "tonight" && !strings.Contains(s.HTML, "When it starts is not known.") && !strings.Contains(s.HTML, "It does not wait for the fix hours") {
			t.Errorf("tonight names a start nobody gave:\n%s", s.HTML)
		}
	}
}

// A film that waits because somebody watches says so in its heading.
func TestUIHomeSaysSomeoneIsWatching(t *testing.T) {
	var out string
	runUI(t, `
S.fixes = {worker: {waiting: {reason: 'playback', detail: 'something is playing'}}, fixes: []};
out = tonightCard({jobs: [{id: 'f', state: 'queued', title: 'Film A', outside_window: true}], tests: 1}, {work: {}});
`, &out)
	mustContain(t, "the card", out, "Someone is watching: 1 test film waits", "one that had begun starts again afterwards", "a film starts when nobody is watching")
	mustNotContain(t, "the card", out, "waits its turn")
}

// A consent given before the card existed is enough only while the server says
// so: where a deletion waits for the card, the card is shown.
func TestUIHomeFactsTrustTheServer(t *testing.T) {
	var out struct {
		Old, Waits, Unread bool
		Asks               string
	}
	runUI(t, `
const ms = {source: 'saved'}, rep = {results: []}, c = {fxOn: true, work: {settings: {lossless_consent: {granted: true}}}, libraries: []};
const facts = ff => homeFacts(ms, rep, c, ff, {ds: []}, '');
out = {Old: facts(FF({allowed: true})).allowed, Waits: facts(FF({allowed: false})).allowed, Unread: facts({error: 'x'}).allowed};
S.fixes = {fixes: []};
out.Asks = homeState(Object.assign(facts(FF({films: [], needs_approval_films: 0, originals: [{root: '/a', choice: 'report_only', answered: false}], can_allow: false, why_not: [{code: 'originals_unanswered', message: 'x'}]})), {device: true}));
`, &out)
	if !out.Old || out.Waits || !out.Unread || out.Asks != "originals" {
		t.Fatalf("%+v", out)
	}
}

// The consent card: the films, when, the space, the originals with the deletion
// rule, how many wait; two buttons with exact words, and a disabled one says why.
func TestUIConsentCard(t *testing.T) {
	var out struct{ OK, Plus, Start, Now, Short, Lossy, Empty, Old, Error, Off, Reader string }
	runUI(t, `
const rep = {results: []}, bad = FF().films[0];
out = {OK: consentHTML(FF(), rep), Now: consentHTML(FF({starts_at: new Date().toISOString(), starts_why: 'as soon as nothing is playing'}), rep), Start: consentHTML(FF({starts_at: '2099-12-24T01:00:00Z', starts_why: 'the fix hours open then'}), rep),
  Short: consentHTML(FF({can_allow: false, why_not: [{code: 'no_space', message: 'the test films need 12 GB more'}], space: [{root: '/library/films', roots: ['/library/films'], free_bytes: 60e9, floor_bytes: 50e9, need_bytes: 22e9, short_bytes: 12e9}]}), rep),
  Lossy: consentHTML(FF({films: [Object.assign({}, bad, {needs_approval: true, loss: 'the enhancement layer'})], can_allow: false, why_not: [{code: 'no_test_films', message: 'no film can be tested'}]}), rep),
  Plus: consentHTML(FF({films: [Object.assign({}, bad, {kind: 'hdr10plus_to_hdr10', needs_approval: false, loss: ''})]}), rep), Empty: consentHTML(FF({films: []}), rep), Old: consentHTML(FF({originals: [{root: '/library/films', choice: 'report_only', answered: false}]}), rep), Error: consentHTML({error: 'no <answer>'}, rep)};
S.health.fixes.on = false; out.Off = consentHTML({error: 'x'}, rep); S.health.fixes.on = true;
S.me.role = 'read'; out.Reader = consentHTML(FF(), rep);
`, &out)
	mustContain(t, "the card", out.OK, `<button id="ffallow" >Allow test fixes</button><button id="ffstay" class="outline strong">Stay with the report</button>`,
		"Film &lt;A&gt; — 20 GB", "Film B — 9.0 GB", `<option value="c"  disabled>Film C — 90 GB (does not fit now)`, `<label class="sr" for="ff0">`,
		"When it starts is not known. The fix hours are not set.", "needs about", ">30 GB</b>", ">200 GB</b> free; 50 GB must stay free",
		"kept hidden for 3 days and deleted by itself, never before the copy has played directly on your device", "The original of a test film is not deleted before you answer.",
		"41 films wait for your answer.", "They do not all fit at once", "2 films can only be fixed with a loss", "Same picture and sound: nothing is lost.")
	mustContain(t, "an HDR10+ film", out.Plus, "only the HDR10+ dynamic metadata is dropped")
	mustNotContain(t, "an HDR10+ film", out.Plus, "nothing is lost")
	mustNotContain(t, "the card", out.OK, "Film <A>", "Not possible now", "Not before", "undefined")
	mustContain(t, "a known start", out.Start, "Not before ", "The fix hours open then.")
	mustContain(t, "a start that is now", out.Now, "It may start right after your yes. As soon as nothing is playing.")
	mustContain(t, "short of space", out.Short, `<button id="ffallow" disabled aria-describedby="ffwhy">`, "12 GB short", "The test films need 12 GB more.")
	mustContain(t, "only lossy", out.Lossy, `disabled aria-describedby="ffwhy"`, "No film can be tested.")
	mustNotContain(t, "only lossy", out.Lossy, "Film &lt;A&gt;")
	mustContain(t, "no film left", out.Empty, `<button id="ffallow" >`, "No test film is left to make.")
	mustContain(t, "an old choice", out.Old, "you have not said yet")
	mustContain(t, "an error", out.Error, "no &lt;answer&gt;", "Try again", "Stay with the report")
	mustNotContain(t, "an error", out.Error, "ffallow")
	mustContain(t, "fixes off", out.Off, `disabled aria-describedby="ffwhy"`, "Fixes is off")
	mustContain(t, "not the owner", out.Reader, `disabled aria-describedby="ffwhy"`, "Only the owner changes settings")
}

// "Allow test fixes" sends the report, the device and the films picked, and
// nothing that loses something; a refusal is said and leads to a fresh card.
func TestUIConsentRequest(t *testing.T) {
	var out struct {
		Sent           []map[string]any
		Again, Allowed int
		Msg, Busy      string
	}
	runUI(t, `
const el = {ffallow: {disabled: false}, ffstay: {}}, bad = Object.assign({}, FF().films[0], {kind: 'x', item_id: 'z', needs_approval: true});
Object.defineProperty(globalThis, 'document', {value: {querySelector: q => el[q.slice(1)] || null, querySelectorAll: () => [], getElementById: () => null}});
out = {Sent: [], Again: 0, Allowed: 0};
let refuse = false;
globalThis.fetch = async (u, o) => { out.Sent.push(JSON.parse(o.body)); return new Response(JSON.stringify(refuse ? {error: 'report_changed', message: 'there is a newer report'} : {fixes: []}), {status: refuse ? 409 : 200, headers: {'Content-Type': 'application/json'}}); };
const ff = FF(); ff.films.push(bad); FFPICK = {dv_p7_to_p81: 'b'};
const go = async () => { el.ffallow = {disabled: false}; wireConsent(ff, {}, () => { out.Again++; }, () => { out.Allowed++; }, () => {}); const p = el.ffallow.onclick(); out.Busy = el.ffallow.textContent; await p; };
await go(); refuse = true; await go(); out.Msg = FFMSG;
`, &out)
	if len(out.Sent) != 2 || out.Allowed != 1 || out.Again != 1 || !strings.Contains(out.Msg, "Nothing was allowed. there is a newer report") {
		t.Fatalf("%+v", out)
	}
	if out.Busy != "Saving…" {
		t.Errorf("the button says %q while it saves", out.Busy)
	}
	b, _ := json.Marshal(out.Sent[0])
	if string(b) != `{"device_id":"d","films":["b"],"report_id":"r"}` {
		t.Errorf("sent %s", b)
	}
}

// The first run's originals step preselects nothing, not even how or how long,
// and every answer says it starts nothing; Settings shows what is saved.
func TestUIOriginalsStepPreselectsNothing(t *testing.T) {
	var out struct{ First, Answered, Settings, Step string }
	runUI(t, `
const lib = o => Object.assign({id: 'l', root: '/library/films', preset: 'report_only', replace_enabled: true, originals: {choice: 'report_only', keep_original_days: 14}}, o);
const yes = lib({shared_path: false, originals: {choice: 'replace', keep_original_days: 3, replace_when: 'at_once'}});
out = {First: originalsChoiceHTML(lib(), [0, 3, 14], {first: true}), Answered: originalsChoiceHTML(yes, [0, 3, 14], {first: true}), Settings: originalsChoiceHTML(lib(), [0, 3, 14], {report: true}),
  Step: wizOriginals({libs: [lib(), yes], o: {replace_enabled: true, suggested_keep_days: [0, 3, 14]}, done: [true, true, true, true, true, true]})};
`, &out)
	mustNotContain(t, "the first run", out.First, " checked>", " checked >", " checked  >")
	mustContain(t, "the first run", out.First, `<option value="" selected>Not answered</option>`, "delete at once", "3 days", "14 days", "Nothing is deleted yet:")
	if n := strings.Count(out.First, "This answer starts nothing yet."); n != 2 {
		t.Errorf("%d of the two answers say they start nothing", n)
	}
	if n := strings.Count(strings.ReplaceAll(out.Answered, " checked >", " checked>"), " checked>"); n != 3 {
		t.Errorf("a saved answer is not shown (%d checked):\n%s", n, out.Answered)
	}
	mustNotContain(t, "Settings", out.Settings, "starts nothing yet", "Nothing is deleted yet")
	mustContain(t, "the step", out.Step, "Your answer allows nothing yet.", "1 library without an answer only reports.", `href="#/setup?s=6">Continue →`)
	mustContain(t, "app.js", readUI(t), "say('bad small', 'Choose when to replace.')", "'Choose keep both or replace first.'")
}

func readUI(t *testing.T) string {
	t.Helper()
	s := srv("")
	defer s.Close()
	return get(t, s.URL, "/app.js")
}

// A media server just saved stays on its step, connected and named, before
// Continue; the report step has Continue only, with the space in its body.
func TestUIWizardServerAndReportSteps(t *testing.T) {
	var out struct{ Before, After, Report, Unknown string }
	runUI(t, `
const st = {probes: [], roots: ['/library'], done: [true, true]};
WIZCONN = 'Home <10>'; out = {After: wizServer(st)}; WIZCONN = '';
const ms = S.settings.media_server; S.settings.media_server = {source: 'none'}; out.Before = wizServer({probes: [], done: [true, false]}); S.settings.media_server = ms;
const rep = {summary: {files: 1}, profile: {name: 'TV'}, results: [{verdict: 'will_not_direct_play', file: {source_id: 'a', title: 'A', path: '/library/a.mkv', size: 20e9}, findings: [{code: 'dv_profile_7', remedy: 'lossless', action: 'dv_p7_to_p81', reason: 'x'}]}]};
const free = [{root: '/library', free_bytes: 500e9, allowed_presets: []}];
out.Report = wizReport({rep, roots: ['/library'], probes: free, work: {settings: {library_free_floor_bytes: 50e9}}}); out.Unknown = wizReport({rep, roots: ['/library'], probes: [], work: null});
`, &out)
	mustContain(t, "after a save", out.After, "<b>✓ Connected</b> to Home &lt;10&gt;.", "Continue →", `role="status"`)
	mustNotContain(t, "before a save", out.Before, "✓ Connected", "Continue →")
	mustContain(t, "the report", out.Report, "A fixed copy of this film needs about", ">35 GB</b>", ">500 GB</b> is free; 50 GB must stay free", "Continue →")
	mustContain(t, "space not known", out.Unknown, "How much is free is not known.")
	mustNotContain(t, "the report", out.Report, "<button", "Stop here", "report only")
}

// The alert step: one channel at a time, always skippable, reached only after
// "allow"; the messages it switches on are added to those already on.
func TestUIAlertStep(t *testing.T) {
	js := readUI(t)
	mustContain(t, "wizardState", slice(t, js, "async function wizardState() {", "\n}\n"), "!!(first || {}).allowed, false];")
	step := slice(t, js, "async function wizAlert(st) {", "\n}\n")
	mustContain(t, "wizAlert", step, "Skip — open Home", "Bot token from @BotFather", "Needed for a webhook", "secretInput('walurl', 'Address', w.url_set)")
	mustContain(t, "wireWizAlert", slice(t, js, "function wireWizAlert(v, st) {", "\n}\n"),
		"new Set([...(st.ns.events || []), 'job_done', 'job_failed'])", "Saved, but the test message did not arrive: ", "skip.onclick = () => leaveSetup('allowed');")
	var out []string
	runUI(t, `out = [alertOn({webhook: {enabled: true, url_set: true}}, []), alertOn({webhook: {enabled: true, url_set: true}, external_base_url: 'https://dpd.example'}, []), alertOn({telegram: {enabled: true}}, []), alertOn({telegram: {enabled: true}}, [{}]), alertOn(null, null)];`, &out)
	if strings.Join(out, "|") != "|your webhook||Telegram|" {
		t.Errorf("channels said to be on: %q", out)
	}
}

// Radarr and Sonarr are offered only once a library replaces originals and
// neither is connected, and never again after "Not now".
func TestUIArrPrompt(t *testing.T) {
	var out []bool
	runUI(t, `
const c = (preset, arr) => ({conns: {arr}, libraries: [{settings: {preset}}]});
out = [c('wait_for_one_link', []), c('replace_keep_seeding', []), c('side_by_side', []), c('wait_for_one_link', [{kind: 'radarr'}]), {libraries: []}].map(x => arrPromptHTML(x) !== '');
store.set(ARRPROMPT_KEY, 'hidden'); out.push(arrPromptHTML(c('wait_for_one_link', [])) !== '');
`, &out)
	want := []bool{true, true, false, false, false, false}
	for i := range want {
		if i >= len(out) || out[i] != want[i] {
			t.Fatalf("shown %v, want %v", out, want)
		}
	}
}

// While films are read the consent card names the film, and it draws itself
// anew once a read gives a test film; with nothing being read it leaves the
// button alone.
func TestUIConsentCardFollowsTheReading(t *testing.T) {
	var out struct {
		Text   string
		Turns  []bool
		Hidden bool
		Idle   bool
	}
	runUI(t, `
const msg = {innerHTML: ''}, rd = {classList: {add: c => { rd.hidden = c === 'hide'; }}}, seen = {done: -1, was: false};
const file = (state, id) => ({state, source_id: id});
let now, films = true;
api = async p => p.startsWith('/first-fix') ? FF(films ? {} : {films: []}) : now;
const look = async (running, ...a) => { now = {worker: running ? {on: true, running: {title: running, since: '2026-12-23T01:00:00Z'}} : {on: true}, analyses: a}; return readingTurn(seen, rd, msg); };
const turns = [await look('Film <A>', file('running', 'a'), file('queued', 'b'), file('refused', 'c'))], text = msg.innerHTML;
films = false; turns.push(await look('Film B', file('done', 'a'), file('running', 'b'), file('queued', 'd'), file('refused', 'c')));
films = true; turns.push(await look('Film D', file('done', 'a'), file('done', 'b'), file('running', 'd'), file('refused', 'c')));
turns.push(await look('', file('done', 'a'), file('done', 'b'), file('done', 'd')));
now = {worker: {on: true}, analyses: [file('refused', 'c')]};
out = {Text: text, Turns: turns, Hidden: !!rd.hidden, Idle: await readingTurn({done: -1, was: false}, rd, msg)};`, &out)
	if !strings.Contains(out.Text, "Reading <b>Film &lt;A&gt;</b>") || !strings.Contains(out.Text, "2 films left") || !out.Hidden {
		t.Errorf("%+v", out)
	}
	// Not at the first look, not for a read that gave no test film, then for one that did and at the end.
	if want := []bool{false, false, true, true}; !slices.Equal(out.Turns, want) || out.Idle {
		t.Errorf("drawn anew %v, want %v; with nothing read %v", out.Turns, want, out.Idle)
	}
}

func TestWholeReportReadsTheSmallestOfEachKindFirst(t *testing.T) {
	var in []analysis.Target
	size := map[string]int64{"p-big": 60, "h-big": 50, "p-small": 20, "h-small": 30, "p-mid": 40}
	for _, id := range []string{"p-big", "h-big", "p-small", "h-small", "p-mid"} {
		in = append(in, analysis.Target{SourceID: id, Kind: id[:1]})
	}
	var got []string
	for _, x := range smallestOfEachKindFirst(in, size) {
		got = append(got, x.SourceID)
	}
	if want := "p-small h-small p-mid h-big p-big"; strings.Join(got, " ") != want {
		t.Errorf("%v, want %s", got, want)
	}
}

// What a purge run deletes is counted with the replaced originals in it, and a
// purge consent that waits for the consent card is never shown as on.
func TestUIPurgeNeverHidesAnOriginal(t *testing.T) {
	var out struct {
		N, Orig                   int
		On, Waits, OnLib, WaitLib string
		Part, Keep, Clean, Old    string
		NoPurge, Remux, Convert   string
		Ways                      string
	}
	runUI(t, `
const e = purgeEligible([{state: 'eligible', kind: 'held_original', size: 4e10}, {state: 'eligible', kind: 'undone_copy', size: 1}, {state: 'waiting', kind: 'held_original', size: 1}]);
const lib = w => ({id: 'l', root: '/library/films', delete_waits: w, originals: {auto_purge: true}, settings: {preset: 'wait_for_one_link', retention_days: 3, auto_purge: true}});
out = {N: e.n, Orig: e.orig, On: autoPurgeHTML({libraries: [lib(false)]}), Waits: autoPurgeHTML({libraries: [lib(true)]}), OnLib: retentionHTML(lib(false)), WaitLib: retentionHTML(lib(true)),
  Part: retentionHTML(Object.assign(lib(true), {undone_copies_purge: true})), Keep: ffOriginalHTML({root: '/a', choice: 'keep_both', answered: true, delete_waits: true, keep_original_days: 3}),
  Clean: ffOriginalHTML({root: '/a', choice: 'keep_both', answered: true}), Old: ffOriginalHTML({root: '/a', choice: 'report_only', answered: false, delete_waits: true, keep_original_days: 0}),
  NoPurge: ffOriginalHTML({root: '/a', choice: 'replace', answered: true, keep_original_days: 3, replace_when: 'per_film', auto_purge: false, delete_waits: false}),
  Ways: replaceWaysHTML({id: 'l'}), Remux: ffFilmHTML(ffFilms({films: [{kind: 'remux_to_mkv', item_id: 'a', title: 'A', size_bytes: 1, fits: true}]})[0], 0),
  Convert: ffFilmHTML(ffFilms({films: [{kind: 'dv_p7_to_p81', item_id: 'a', title: 'A', size_bytes: 1, fits: true}]})[0], 0)};
`, &out)
	if out.N != 2 || out.Orig != 1 {
		t.Errorf("%d names, %d originals", out.N, out.Orig)
	}
	mustContain(t, "Cleanup", out.On, `">on</span>`)
	mustContain(t, "Cleanup, waiting", out.Waits, "<b>waits</b>", "until you allow the test fixes")
	mustNotContain(t, "Cleanup, waiting", out.Waits, `">on</span>`)
	mustContain(t, "the library", out.OnLib, "<b>on</b>")
	mustContain(t, "the library, waiting", out.WaitLib, "<b>waits</b>")
	mustNotContain(t, "the library, waiting", out.WaitLib, "<b>on</b>")
	mustContain(t, "undone copies go already", out.Part, "<b>on for copies you undid</b>; replaced originals wait")
	mustContain(t, "keep both with a purge consent", out.Keep, "is not deleted.", "a copy you undid here is deleted by itself 3 days after the undo")
	mustNotContain(t, "keep both with a purge consent", out.Keep, "Nothing is deleted")
	mustContain(t, "keep both", out.Clean, "Nothing is deleted.")
	mustContain(t, "not answered, with a purge consent", out.Old, "soon after the undo")
	mustContain(t, "the library, waiting", out.WaitLib, "apart from an original you asked to delete that could not go at once")
	mustNotContain(t, "undone copies go already", out.Part, "apart from")
	mustContain(t, "replace without the purge consent", out.NoPurge, "kept hidden until you delete it")
	mustNotContain(t, "replace without the purge consent", out.NoPurge, "deleted by itself")
	mustContain(t, "when to replace", out.Ways, "Seeding has ended when the torrent is stopped or removed", "gone from your download folder")
	mustContain(t, "a remux test film", out.Remux, "stays beside the original, which is not replaced or deleted")
	mustNotContain(t, "a converted test film", out.Convert, "stays beside the original")
}
