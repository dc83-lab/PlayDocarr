package server

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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
const base = {apart: '', untested: '', error: '', server: true, device: true, report: true, owner: true, fxOn: true, answer: 'yes', yes: true, days: 14, run: {stage: 'going'}, asks: 0, waits: [], jobs: [], failed: null, left: 0, work: {}};
const q = {id: 'f', state: 'queued', title: 'Film <A>'}, no = {answer: 'no', yes: false}, blank = {answer: '', yes: false}, custom = {answer: 'custom', yes: false};
INBOX = {ds: [{kind: 'canary'}]};
out = [
  ['error', {error: 'store <error>', asks: 1}], ['setup', {server: false}], ['setup', {device: false}], ['question', Object.assign({asks: 1}, blank)],
  ['answer', {asks: 1, jobs: [q]}], ['checking', {report: false}], ['checking', {run: {stage: 'checking'}}], ['off', {fxOn: false}], ['off', Object.assign({fxOn: false}, custom)],
  ['untested', {untested: '1.<2>'}], ['paths', {apart: '/media/<x>'}], ['working', {jobs: [q]}], ['working', {jobs: [Object.assign({}, q, {state: 'running'}), q]}],
  ['waiting', {waits: [{id: 'f', remedy: 'x'}]}], ['blocked', {run: {stage: 'blocked', code: 'no_space', message: 'too <little> room'}}],
  ['blocked', {report: false, run: {stage: 'blocked', code: 'library_unread', message: 'too <little> room'}}], ['paused', {run: {stage: 'paused'}}], ['paused', {report: false, run: {stage: 'paused'}}], ['blocked', {run: {stage: 'blocked', code: 'files_not_found', message: 'too <little> room'}}], ['blocked', {run: {stage: 'blocked', code: 'over_limit', message: 'too <little> room'}}], ['working', {jobs: [q], run: {stage: 'paused'}}],
  ['failed', {failed: {id: 'f', title: 'Film <A>'}}], ['reading', {run: {stage: 'reading', unread: 4}}], ['steady', {left: 3}], ['steady', {}],
  ['steady', Object.assign({left: 3}, no)], ['steady', Object.assign({fxOn: false}, no)], ['steady', Object.assign({owner: false}, blank)],
].map(([Want, o]) => { const f = Object.assign({}, base, o), Got = homeState(f); return {Want, Got, HTML: mainCard(Got, f)}; });
`, &out)
	if len(out) != 28 {
		t.Fatalf("%d states", len(out))
	}
	says := map[string]string{"error": "store &lt;error&gt;", "setup": "#/setup", "question": "", "answer": `<div id="inbox">`, "checking": "This only reads", "off": "Fixing is off",
		"untested": "1.&lt;2&gt;", "paths": "/media/&lt;x&gt;", "working": "film", "waiting": "almost ready", "paused": "Continue", "blocked": "Too &lt;little&gt; room", "failed": "Film &lt;A&gt;", "reading": "Reading 4 films to fix", "steady": "fix"}
	for _, s := range out {
		if s.Got != s.Want {
			t.Errorf("state %s, want %s", s.Got, s.Want)
		}
		mustContain(t, s.Got, strings.ToLower(s.HTML), strings.ToLower(says[s.Got]))
		mustNotContain(t, s.Got, s.HTML, "Film <A>", "undefined", "NaN", "Invalid Date")
		if n := strings.Count(s.HTML, `class="btn"`) + strings.Count(s.HTML, "<button"); n > 1 {
			t.Errorf("%s offers %d actions", s.Got, n)
		}
	}
}

// Home offers the apps that are not connected, each with what it gives, and nothing once they are or when
// what is connected could not be read.
func TestUIHomeOffersOtherApps(t *testing.T) {
	var out struct{ None, Arr, All, Webhook, Unread, Brief, Row, RowOn string }
	runUI(t, `
const arr = [{id: 'a', kind: 'sonarr'}], q = {url: 'x'}, off = {telegram: {}, webhook: {}}, on = {telegram: {enabled: true}};
out = {None: appsCard({arr: []}, off), Arr: appsCard({arr}, off), All: appsCard({arr, qbittorrent: q}, on), Webhook: appsCard({arr, qbittorrent: q}, {webhook: {enabled: true}}),
  Unread: appsCard(null, null), Brief: appsCard({arr}, off, true), Row: telegramRow({}), RowOn: telegramRow({enabled: true})};
`, &out)
	mustContain(t, "nothing connected", out.None, "Radarr, Sonarr", "#/settings?a=s-arr", "#/settings?a=s-qbit", "#/settings?a=s-telegram", "Not now")
	mustContain(t, "one connected", out.Arr, "qBittorrent", "Telegram")
	mustNotContain(t, "one connected", out.Arr, "Radarr")
	if out.All != "" || out.Webhook != "" || out.Unread != "" {
		t.Errorf("offers what is there or not known: %q %q %q", out.All, out.Webhook, out.Unread)
	}
	mustContain(t, "beside the fixed films", out.Brief, "Connect qBittorrent, Telegram", "appslater")
	mustNotContain(t, "beside the fixed films", out.Brief, "<section")
	mustContain(t, "Telegram in Settings", out.Row, ">Connect<", "s-telegram")
	mustContain(t, "Telegram in Settings, on", out.RowOn, "✓ On", ">Change<")
}

// The question about a test film says why it is asked and how often; no other question does.
func TestUITestQuestionSaysWhyAndHowOften(t *testing.T) {
	var out struct{ Test, Other, Play, Seen string }
	runUI(t, `
const d = kind => homeDecision({id: 'd', kind, resolutions: ['played_right'], seen: {device: 'TV', in_place: true}}, null, {id: 'f', title: 'Film'});
const v = direct => homeDecision({id: 'd', kind: 'canary', resolutions: ['played_right'], seen: {device: 'TV', version: 'V2', direct}}, null, {id: 'f', title: 'Film'});
out = {Test: d('canary'), Other: d('error'), Play: v(null), Seen: v({player: 'Box · App'})};
`, &out)
	mustContain(t, "a test", out.Test, "for two minutes", "Only you can see the picture.", "once per kind of problem")
	mustNotContain(t, "another question", out.Other, "once per kind")
	mustContain(t, "a version not seen yet", out.Play, "version <b>V2</b>")
	mustContain(t, "a version seen playing", out.Seen, "played directly on Box · App")
}

// Queued films say why they wait: somebody watches, the hour, or their own breaks.
func TestUIHomeSaysWhyFilmsWait(t *testing.T) {
	var out struct{ Watching, Later, Never string }
	runUI(t, `
const jobs = [{id: 'f', state: 'queued'}];
S.fixes = {worker: {waiting: {reason: 'playback'}}}; out = {Watching: waitWords({jobs})};
S.fixes = {worker: {}}; out.Later = waitWords({jobs, work: {status: {next_open: '2099-12-24T01:00:00Z'}}}); out.Never = waitWords({jobs, work: {status: {}}});
`, &out)
	mustContain(t, "watching", out.Watching, "Someone is watching.")
	mustContain(t, "later", out.Later, "Fixing starts ", "2099")
	mustContain(t, "never", out.Never, "Your breaks cover every fix hour.")
}

// The status line and the film rows never promise a deletion that is paused, nor hide one that is not.
func TestUIHomeOriginals(t *testing.T) {
	var out struct {
		StopFailed, RealFailed                                                                                                              bool
		Back, Beside, LinkOnly, Yes, No, NoClean, Custom, Rows, Paused, Gone, Reader, Now, Stopped, Off, Waits, CopyGone, CopyKept, CopyDue string
	}
	runUI(t, `
const c = {work: {status: {next_open: '2099-12-24T01:00:00Z'}}}, f = o => Object.assign({owner: true, fxOn: true, answer: 'yes', yes: true, days: 14, untested: '', libs: [{root: '/m/films', settings: {auto_purge: true}, undone_copies_purge: true}]}, o);
const lib = o => f({libs: [Object.assign({root: '/m/films', settings: {auto_purge: true}}, o)]}), copy = o => held(Object.assign({kind: 'undone_copy'}, o));
const held = o => ({items: [Object.assign({fix_id: 'f', root: '/m/films', kind: 'held_original', state: 'waiting', eligible_at: '2099-01-06T00:00:00Z'}, o)]});
const recs = [{id: 'f', state: 'done', title: 'Film <A>', result: {replaced: true, sibling: '/a'}, undoable: true}];
const back = [Object.assign({}, recs[0], {state: 'undone', undoable: false})];
const no = f({answer: 'no', yes: false});
const failed = r => { S.fixes = {fixes: [Object.assign({id: 's', state: 'failed'}, r)]}; return !!homeFacts({}, null, c, {answer: 'yes'}, null, null, '').failed; };
const beside = [Object.assign({}, back[0], {result: {sibling: '/a'}})];
out = {Back: filmsCard(back, held({state: 'gone'}), f()), Beside: filmsCard(beside, null, f()), LinkOnly: filmsCard(beside, copy({kind: 'undone_copy_link_only'}), f()), StopFailed: failed({error: 'stopped by a person'}), RealFailed: failed({error: 'no space'}), Yes: homeStatus(f(), c, null), No: homeStatus(no, c, held()), NoClean: homeStatus(no, c, held({state: 'gone'})), Custom: homeStatus(f({answer: 'custom', yes: false}), c, null),
  Rows: filmsCard(recs, held(), f()), Paused: filmsCard(recs, held(), no), Gone: filmsCard(recs, held({state: 'gone'}), f()), Reader: filmsCard(recs, held(), f({owner: false})), Now: filmsCard(recs, held({state: 'eligible'}), f()),
  Stopped: homeStatus(f({run: {stage: 'paused'}}), c, null), Off: filmsCard(recs, held(), lib({settings: {auto_purge: false}})), Waits: filmsCard(recs, held(), lib({delete_waits: true})),
  CopyGone: filmsCard(back, copy({state: 'gone'}), f()), CopyKept: filmsCard(back, copy(), lib({})), CopyDue: filmsCard(back, copy(), f())};
`, &out)
	mustContain(t, "after an undo", out.Back, "Undone · original is back")
	mustNotContain(t, "after an undo", out.Back, "original deleted")
	mustNotContain(t, "after an undo of a copy beside its original", out.Beside+out.LinkOnly, "original is back")
	mustContain(t, "an undone copy with one name left", out.LinkOnly, "copy deleted after")
	if out.StopFailed || !out.RealFailed {
		t.Errorf("a person's Stop is a failure: %v, a real failure is one: %v", out.StopFailed, out.RealFailed)
	}
	mustContain(t, "yes", out.Yes, "Replacing · 14-day undo · next run")
	mustContain(t, "no", out.No, "Report only · deletion paused")
	mustContain(t, "no, nothing held", out.NoClean, "Report only · nothing changed")
	mustContain(t, "custom", out.Custom, "Custom · per library")
	mustContain(t, "a row", out.Rows, "Film &lt;A&gt;", "Replaced · original deleted after ", `data-undo="f"`)
	mustNotContain(t, "a row", out.Rows, "Film <A>")
	mustContain(t, "after a no", out.Paused, "deletion paused")
	mustNotContain(t, "after a no", out.Paused, "deleted after")
	mustContain(t, "deleted", out.Gone, "original deleted")
	mustContain(t, "after Stop", out.Stopped, "Paused · 14-day undo")
	mustContain(t, "its library does not delete by itself", out.Off, "deletion paused")
	mustContain(t, "the consent was withdrawn", out.Waits, "deletion paused")
	mustContain(t, "an undone copy went", out.CopyGone, "copy deleted")
	mustNotContain(t, "an undone copy went", out.CopyGone, "original deleted")
	mustContain(t, "an undone copy stays", out.CopyKept, "copy kept")
	mustContain(t, "an undone copy goes later", out.CopyDue, "copy deleted after ")
	mustContain(t, "time is up", out.Now, "original can be deleted now")
	mustNotContain(t, "another reader", out.Reader, "data-undo")
}

// The one question: nothing is picked beforehand, the deletion is said beside it, a yes that cannot be
// is off with its reason, and expired originals are announced before the yes that deletes them.
func TestUIQuestion(t *testing.T) {
	var out struct{ Blank, Yes, Torrents, Seeding, Expired, NoTime, Blocked, Some, No, Same, Again, Reader, Unread string }
	runUI(t, `
const lib = o => Object.assign({root: '/library/<films>'}, o), rv = o => Object.assign({answer: '', undo_days: 14, libraries: [lib()], ask_torrents: false, expired: {count: 0, bytes: 0}}, o);
const q = (r, pick, opts, torrents = '') => { QA = {pick, torrents, msg: ''}; return questionHTML(r, opts); };
const stop = lib({root: '/b', blocked: true, why: 'no <room>'});
out = {Blank: q(rv(), ''), Yes: q(rv(), 'yes'), Torrents: q(rv({ask_torrents: true}), 'yes'), Seeding: q(rv({ask_torrents: true}), 'yes', {}, 'yes'), Expired: q(rv({expired: {count: 3, bytes: 12e10}}), 'yes'),
  NoTime: q(rv({undo_days: 0}), ''), Blocked: q(rv({libraries: [stop]}), ''), Some: q(rv({libraries: [lib(), stop]}), 'yes'), No: q(rv({ask_torrents: true, expired: {count: 3, bytes: 1}}), 'no'), Same: q(rv({answer: 'yes'}), 'yes', {now: 'yes'}), Again: q(rv({answer: 'yes', ask_torrents: true}), 'yes', {now: 'yes'}, 'no'), Unread: questionHTML(null)};
S.me.role = 'read'; out.Reader = q(rv(), '');
`, &out)
	const off, on = `<button id="qsave" disabled>`, `<button id="qsave" >`
	mustContain(t, "nothing picked", out.Blank, "Replace the files your TV can't play?", "Undo lasts 14 days; then originals are deleted permanently.", "You check one test film per kind of problem; the rest follow by themselves.", "Nothing on disk is copied, moved or deleted.", off)
	mustNotContain(t, "nothing picked", out.Blank, "checked", "torrents", "older original")
	mustContain(t, "yes", out.Yes, `value="yes" checked`, on)
	mustContain(t, "torrents not said", out.Torrents, "Do torrents download straight into these folders?", off)
	mustContain(t, "torrents said", out.Seeding, "Torrent files must stay, so those folders are only listed.", on)
	mustContain(t, "expired originals", out.Expired, `class="bad" id="qexp"`, "3 older originals (120 GB) may be deleted at once.")
	mustContain(t, "no undo", out.NoTime, "Originals are deleted at once and cannot come back.")
	mustNotContain(t, "no undo", out.NoTime, "Undo lasts")
	mustContain(t, "no folder can", out.Blocked, `value="yes"  disabled`, "Your folders cannot replace files.", "no &lt;room&gt;")
	mustContain(t, "the same yes answers the torrents", out.Again, "Do torrents download", on)
	mustContain(t, "one folder cannot", out.Some, "1 folder will only be listed", on)
	mustContain(t, "no", out.No, `value="no" checked`, on)
	mustNotContain(t, "no", out.No, "torrents", "older original")
	mustContain(t, "already saved", out.Same, off)
	mustContain(t, "not the owner", out.Reader, "Only the owner changes settings", off)
	mustContain(t, "unread", out.Unread, "could not be read")
	mustNotContain(t, "unread", out.Unread, "<input", "<button")
}

// Saving sends the answer with what the person was shown; a refusal is said in place, the question is
// read again, and nothing moves on.
func TestUIQuestionSaves(t *testing.T) {
	var out struct {
		Sent  []map[string]any
		Saved int
		Msg   string
	}
	runUI(t, `
const btn = {}, box = {innerHTML: '', querySelectorAll: () => [], querySelector: s => s === '#qsave' ? btn : null};
out = {Sent: [], Saved: 0}; let refuse = false;
const view = n => ({answer: '', undo_days: 14, libraries: [{root: '/a'}], ask_torrents: true, expired: {count: n, bytes: 1e9}});
globalThis.fetch = async (u, o) => { const put = o && o.method === 'PUT'; if (put) out.Sent.push(JSON.parse(o.body)); return new Response(JSON.stringify(put && refuse ? {error: 'expired_originals', message: 'more <are> due'} : view(5)), {status: put && refuse ? 409 : 200, headers: {'Content-Type': 'application/json'}}); };
const ask = (pick, torrents) => { QA = {pick, torrents, msg: ''}; askQuestion(box, view(2), {}, () => { out.Saved++; }); return btn.onclick(); };
await ask('yes', 'no'); await ask('no', ''); refuse = true; await ask('yes', 'no'); out.Msg = box.innerHTML;
`, &out)
	b, _ := json.Marshal(out.Sent)
	if want := `[{"answer":"yes","expired_shown":2,"torrents_in_library":false},{"answer":"no"},{"answer":"yes","expired_shown":2,"torrents_in_library":false}]`; string(b) != want {
		t.Errorf("sent %s\nwant %s", b, want)
	}
	if out.Saved != 2 {
		t.Errorf("moved on %d times, want 2", out.Saved)
	}
	mustContain(t, "after a refusal", out.Msg, "more &lt;are&gt; due", "5 older originals")
}

// A film's advanced choice in Settings preselects nothing the server did not save.
func TestUIOriginalsChoiceShowsWhatIsSaved(t *testing.T) {
	var out struct{ None, Saved string }
	runUI(t, `
const lib = o => Object.assign({id: 'l', root: '/library/films', preset: 'report_only', replace_enabled: true, originals: {choice: 'report_only', keep_original_days: 14}}, o);
out = {None: originalsChoiceHTML(lib(), [0, 3, 14]), Saved: originalsChoiceHTML(lib({shared_path: false, originals: {choice: 'replace', keep_original_days: 3, replace_when: 'at_once'}}), [0, 3, 14])};
`, &out)
	mustContain(t, "report only", out.None, `<option value="" selected>Not answered</option>`, "delete at once", "3 days", "14 days")
	mustNotContain(t, "report only", out.None, `value="replace" checked`)
	mustContain(t, "replace", out.Saved, `value="replace" checked`)
	mustContain(t, "app.js", readUI(t), "say('bad small', 'Choose when to replace.')")
}

func readUI(t *testing.T) string {
	t.Helper()
	s := srv("")
	defer s.Close()
	return get(t, s.URL, "/app.js")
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
// purge consent that is not in force yet is never shown as on.
func TestUIPurgeNeverHidesAnOriginal(t *testing.T) {
	var out struct {
		N, Orig                   int
		On, Waits, OnLib, WaitLib string
		Part, Ways                string
	}
	runUI(t, `
const e = purgeEligible([{state: 'eligible', kind: 'held_original', size: 4e10}, {state: 'eligible', kind: 'undone_copy', size: 1}, {state: 'waiting', kind: 'held_original', size: 1}]);
const lib = w => ({id: 'l', root: '/library/films', delete_waits: w, originals: {auto_purge: true}, settings: {preset: 'wait_for_one_link', retention_days: 3, auto_purge: true}});
out = {N: e.n, Orig: e.orig, On: autoPurgeHTML({libraries: [lib(false)]}), Waits: autoPurgeHTML({libraries: [lib(true)]}), OnLib: retentionHTML(lib(false)), WaitLib: retentionHTML(lib(true)),
  Part: retentionHTML(Object.assign(lib(true), {undone_copies_purge: true})), Ways: replaceWaysHTML({id: 'l'})};
`, &out)
	if out.N != 2 || out.Orig != 1 {
		t.Errorf("%d names, %d originals", out.N, out.Orig)
	}
	mustContain(t, "Cleanup", out.On, `">on</span>`)
	mustContain(t, "Cleanup, waiting", out.Waits, "<b>waits</b>")
	mustNotContain(t, "Cleanup, waiting", out.Waits, `">on</span>`)
	mustContain(t, "the library", out.OnLib, "<b>on</b>")
	mustContain(t, "the library, waiting", out.WaitLib, "<b>waits</b>", "apart from an original you asked to delete that could not go at once")
	mustNotContain(t, "the library, waiting", out.WaitLib, "<b>on</b>")
	mustContain(t, "undone copies go already", out.Part, "<b>on for copies you undid</b>; replaced originals wait")
	mustNotContain(t, "undone copies go already", out.Part, "apart from")
	mustContain(t, "when to replace", out.Ways, "Seeding has ended when the torrent is stopped or removed", "gone from your download folder")
}
