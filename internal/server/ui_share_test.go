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

// The share question is asked once, on Home after set-up was left, word for
// word and with nothing preselected; it is put away only once the answer is saved.
func TestUIShareQuestionOnce(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "leaveSetup", slice(t, js, "function leaveSetup(how) {", "\n}\n"), "if (!store.get(SHAREASK_KEY)) store.set(SHAREASK_KEY, 'due');")
	mustContain(t, "shareAskHTML", slice(t, js, "const shareAskHTML = () =>", "</div></div>`;"),
		"store.get(SHAREASK_KEY) !== 'due' ? ''", "${esc(SHARE_QUESTION)}", `data-share="yes">Yes</button>`, `data-share="no">No</button>`)
	mustContain(t, "wireShareAsk", slice(t, js, "function wireShareAsk() {", "\n}\n"),
		"try { await api('/settings/sharing', {method: 'PUT', json: {prepare: b.dataset.share === 'yes'}}); }",
		"return; }\n    store.set(SHAREASK_KEY, 'asked');")
	mustContain(t, "app.js", js, "const SHARE_QUESTION = '"+SharePrepareQuestion+"';")
	if SharePrepareQuestion != "Prepare shareable player results and remind me when they differ from the shipped profile? You review and post each report yourself." {
		t.Error("the share question is not worded as decided")
	}
}
