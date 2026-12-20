package server

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// Originals held by a replace are a group of their own in Settings → Cleanup:
// one line that the service deletes none of them in this version, and per film
// why it is kept, what else is missing and what a person can do.
func TestUIHeldOriginalsGroup(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")

	card := slice(t, js, "async function purgeHTML() {", "\n}\n")
	mustContain(t, "purgeHTML", card,
		"const heldItems = items.filter(x => x.kind === 'held_original'), rest = items.filter(x => x.kind !== 'held_original');",
		"const copies = rest.filter(", "for (const x of rest) {", "return h + heldHTML(heldItems);")
	if strings.Contains(card, "for (const x of items) {") {
		t.Error("the hidden-names table still lists the held originals")
	}

	group := slice(t, js, "function heldHTML(items) {", "\n}\n")
	mustContain(t, "heldHTML", group, "if (!items.length) return '';", "<h3>Originals held by a replace</h3>",
		"The automatic purge of held originals is off in this version: the service deletes none of these by itself.",
		"k.rule === 'switch' && k.ok", "${esc(cap1(x.reason))}", "!k.ok && k.rule !== 'switch'", "Also missing:", "What you can do:",
		"heldAct(a)", "complaintHTML(x, c, acts.includes('dismiss_complaint'))")

	words := slice(t, js, "const HELDACT = {", "};\n")
	for _, act := range []string{purge.ActWait, purge.ActTestKind, purge.ActPlayCopy, purge.ActDismissComplaint, purge.ActLookAtFile} {
		if !strings.Contains(words, act+": '") {
			t.Errorf("no words for the action %s", act)
		}
	}
}

// "Dismiss this complaint" is the owner's, behind a confirm row that names the
// device and the date and says what it does not do; nothing is sent before
// the second click, and an original kept for good offers no button.
func TestUIDismissAComplaint(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")

	mustContain(t, "complaintWhere", slice(t, js, "const complaintWhere = c => ", ";\n"),
		"c.device || c.device_id || 'a device not recorded'", "c.at ? when(c.at) : 'on a day not recorded'")
	row := slice(t, js, "function complaintHTML(x, c, can) {", "\n}\n")
	mustContain(t, "complaintHTML", row, "owner = S.me.role === 'owner'", "if (!can) return h;",
		"Dismiss the complaint about this copy on <b>${esc(complaintWhere(c))}</b>?",
		"No file is deleted by this, and it is not “played right”", "Yes, dismiss it", "Keep it open",
		"${owner ? '' : 'disabled'}>Dismiss this complaint</button>", "Only the owner in person dismisses a complaint.")
	if strings.Index(row, "if (!can) return h;") > strings.Index(row, "<button") {
		t.Error("a button shows before it is known that a dismissal would change anything")
	}

	wire := slice(t, js, "function wireHeld(again) {", "\n}\n")
	ask := strings.Index(wire, "if (b.dataset.hc === 'ask') { delete HELDUI[fix]; HELDUI[key] = {step: 'ask'}; again(); return; }")
	send := strings.Index(wire, "'/fixes/' + encodeURIComponent(fix) + '/complaints/' + encodeURIComponent(id) + '/dismiss', {method: 'POST', json: {}}")
	if ask < 0 || send < ask {
		t.Errorf("the request is not behind the confirm row:\n%s", wire)
	}
	mustContain(t, "wireHeld", wire, "Complaint dismissed. Nothing was deleted.", "{step: 'bad', text: e.message}")
	mustContain(t, "wirePurge", slice(t, js, "function wirePurge(again) {", "\n}\n"), "wireHeld(again);")
}

// GET /purge gives a held original its rules, complaints and actions, and no
// other name any; the API document knows every rule and action.
func TestThePurgeListExplainsAHeldOriginal(t *testing.T) {
	at := time.Date(2026, 1, 20, 3, 0, 0, 0, time.UTC)
	items := []purge.Candidate{
		{Kind: swap.PurgeUndoneCopy, FixID: "a", Job: "a-1", Name: "/lib/a/.a", State: purge.Waiting, Reason: "kept"},
		{Kind: swap.PurgeHeldOriginal, FixID: "b", Job: "b-1", Name: "/lib/b/.b", State: purge.NeedsPerson, Reason: "reported",
			Held: &purge.HeldView{Checks: []purge.HeldCheck{{Rule: purge.RuleTime, OK: true}, {Rule: purge.RuleComplaint, Why: "reported"}},
				Complaints: []purge.Complaint{{ID: "c1", DeviceID: "d1", Device: "Living room", At: at}},
				Actions:    []string{purge.ActDismissComplaint}}},
	}
	stub := &purgeStub{plan: func() ([]purge.Candidate, error) { return items, nil }}
	rig := newRigWithFixes(t, "", nil, func(cfg *Config) { cfg.Fixes = stub })
	resp, m := do(t, "GET", rig.url+"/api/v1/purge", "", "")
	if resp.StatusCode != 200 {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	got := m["items"].([]any)
	if _, has := got[0].(map[string]any)["held"]; has {
		t.Errorf("an undone copy carries the held rules: %v", got[0])
	}
	held, _ := got[1].(map[string]any)["held"].(map[string]any)
	if held == nil || len(held["checks"].([]any)) != 2 || held["actions"].([]any)[0] != "dismiss_complaint" {
		t.Fatalf("held: %v", got[1])
	}
	if c := held["complaints"].([]any)[0].(map[string]any); c["id"] != "c1" || c["device"] != "Living room" || c["at"] != "2026-01-20T03:00:00Z" {
		t.Errorf("the complaint: %v", c)
	}

	doc, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, "HeldView", slice(t, string(doc), "\n    HeldView:\n", "\n    PurgeRun:\n"),
		"enum: ["+strings.Join([]string{purge.RulePermanent, purge.RuleIdentity, purge.RuleComplaint, purge.RuleConflict, purge.RuleTime,
			purge.RuleKinds, purge.RuleLinks, purge.RuleOwnSighting, purge.RuleSwitch}, ", ")+"]",
		"enum: ["+strings.Join([]string{purge.ActWait, purge.ActTestKind, purge.ActPlayCopy, purge.ActDismissComplaint, purge.ActLookAtFile}, ", ")+"]")
}
