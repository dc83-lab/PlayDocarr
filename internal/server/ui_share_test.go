package server

import (
	"strings"
	"testing"
)

// The share reminder (E8) shows only while preparing is on and a result that
// differs from the shipped profile is new; it leads to the report in Settings.
func TestUIHomeShareReminder(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	// Asked apart from Home's other data (it may wait on the media server),
	// drawn only while the same Home is still shown; the report screen never asks.
	if ctx := slice(t, js, "async function homeContext() {", "\n}\n"); strings.Contains(ctx, "/share/status") {
		t.Error("homeContext waits on the share status")
	}
	mustContain(t, "Home", slice(t, js, "screens.home = async v => {", "\n};\n"),
		"api('/share/status').then(st => { const el = $('#sharerem'); if (gen === routeGen && el) el.outerHTML = shareReminderHTML(st); }, () => {});")
	card := slice(t, js, "const shareReminderHTML = st =>", "</div></div>`;")
	mustContain(t, "shareReminderHTML", card,
		"!st || !st.prepare || !st.remind ? '' :",
		"${plural(st.new, 'new result')} from your players",
		"${st.new === 1 ? 'differs' : 'differ'} from the shipped device profile.",
		"you review it and post it yourself.",
		`<a href="#/settings?a=s-sharing">Review the report →</a>`)
}

// Every way set-up ends — its last step and the two report-only exits — asks
// the share question once, word for word, No preselected; "Open Home" saves
// the answer before how set-up ended is written and the page leaves.
func TestUIFirstRunShareQuestion(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "shareQuestionHTML", slice(t, js, "function shareQuestionHTML(st) {", "\n}\n"),
		"const yes = !!(st.share || {}).prepare;",
		"<legend>${esc(SHARE_QUESTION)}</legend>",
		`<input type="radio" name="wshare" value="yes" ${yes ? 'checked' : ''}> Yes</label>`,
		`<input type="radio" name="wshare" value="no" ${yes ? '' : 'checked'}> No</label>`)
	mustContain(t, "wizDone", slice(t, js, "function wizDone(st) {", "\n}\n"), "${shareQuestionHTML(st)}", `<button id="whome">Open the dashboard</button>`)
	stop := slice(t, js, "function wireWizStop(st) {", "\n}\n")
	mustContain(t, "wireWizStop", stop, "${shareQuestionHTML(st)}", `<button id="whome">Open the dashboard</button>`, "wireWizExit('report_only');")
	if strings.Contains(stop, "SETUP_KEY") || strings.Contains(stop, "location.hash") {
		t.Error("a report-only exit leaves set-up without saving the share answer")
	}
	mustContain(t, "wireWizExit", slice(t, js, "function wireWizExit(ended) {", "\n}\n"),
		"try { await api('/settings/sharing', {method: 'PUT', json: {prepare: yes}}); }\n    catch (e) {",
		"b.disabled = false; return; }\n    store.set(SETUP_KEY, ended); location.hash = '#/home';")
	mustContain(t, "app.js", js, "6: () => wireWizExit('done'),", "api('/settings/sharing'), api('/settings/forecast')]);",
		"const SHARE_QUESTION = '"+SharePrepareQuestion+"';")
	if SharePrepareQuestion != "Prepare shareable player results and remind me when they differ from the shipped profile? You review and post each report yourself." {
		t.Error("the share question is not worded as decided")
	}
}
