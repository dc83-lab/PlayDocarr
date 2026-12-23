package server

import (
	"os"
	"strings"
	"testing"
)

// The Libraries card has one control per state: the originals fieldset sets
// the preset; the preset is shown only under Show advanced, read-only; the
// library's save sends no preset, so neither save silently changes the other
// (product surface §3). Retention has its own line outside the replace-only
// details, and a preset that cannot act says why in plain words.
func TestUILibrariesOneControlPerState(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	card := slice(t, js, "function placementHTML(pv, ov) {", "function wirePlacement(v) {")
	mustContain(t, "Libraries card", card,
		"${originalsChoiceHTML(origs[l.id], (ov || {}).suggested_keep_days, {report: true, kbOff})}",
		"${presetReadOnlyHTML(l, pv.presets || [], allow)}",
		`<div class="adv"><label for="pp${id}">Preset in force</label><select id="pp${id}" disabled>${opts}</select> ${disabledHint('Read only: it follows “What happens to the original of a fixed film” above.')}</div>`,
		"${retentionHTML(l)}",
		`<label for="pr${id}">Undone and left-over copies are deleted after (days)</label>`,
		"const kbOff = sbs.filesystem_supports === false && !sbs.allowed ? esc(presetWhy(sbs.reason)) : '';")
	if strings.Contains(card, `data-f="preset"`) {
		t.Error("the library card still has an editable preset")
	}
	// Retention and the purge consent are no longer inside the replace-only details.
	details := slice(t, card, "For replacing originals", "</details>")
	if strings.Contains(details, "retention_days") || strings.Contains(details, "Automatic purge") {
		t.Error("retention still sits under For replacing originals")
	}
	wire := slice(t, js, "function wirePlacement(v) {", "\n}\n")
	if strings.Contains(wire, "preset:") || strings.Contains(wire, "f('preset')") {
		t.Error("the library's save still sends the preset")
	}
	mustContain(t, "wirePlacement", wire, "if (f('retention_days')) body.retention_days = Math.round(+f('retention_days').value);")

	// Disabled presets in plain words, without .dpd jargon.
	mustContain(t, "app.js", js,
		"'replace gate not passed': 'not offered yet (it waits for an acceptance test)'",
		"replace_keep_seeding: 'Replace every film at once; seeding continues from the hidden original'",
		"side_by_side: 'Keep both — add the fixed copy next to the original'",
		"retention_days: 'Undone and left-over copies are deleted after'")
	if presets := slice(t, js, "const PRESET = {", "};"); strings.Contains(presets, ".dpd") {
		t.Error("a preset label still says .dpd")
	}

	// The user guide uses the card's words.
	b, err := os.ReadFile("../../docs/user-guide.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := strings.Join(strings.Fields(string(b)), " ")
	for _, w := range []string{"Undone and left-over copies are deleted after", "Preset in force", "*Report only*",
		"the filesystem refused the trial swap"} {
		if !strings.Contains(guide, w) {
			t.Errorf("docs/user-guide.md does not say %q", w)
		}
	}
	// Replace is offered since 1.1: the shut gate's words are the page's alone.
	for _, w := range []string{"not offered yet", "Coming in a later version", "not offered in this version"} {
		if strings.Contains(guide, w) {
			t.Errorf("docs/user-guide.md still says %q", w)
		}
	}
}
