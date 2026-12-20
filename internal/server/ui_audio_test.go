package server

import (
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// The added compatible audio track has words wherever the page names a fix:
// its name and what its copy keeps, its kind, why it is off, the fix panel's
// off line, the analysis result; where a lossy item shows what it loses, an
// additive one shows what it adds (plan view), and no card, box or word asks
// for a yes of its own; Settings → Fixing says how to
// turn it on; each library has an owner-only approval that is disabled, with
// the reason, while the fix is off; and Help has one paragraph on it.
func TestUIAddedAudioTrackWords(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	fixname := slice(t, js, "const FIXNAME = {", "\n};")
	if !strings.Contains(fixname, "  "+fixqueue.RemedyAddEAC3Track+": ['A compatible audio track (E-AC-3)', 'Every original stream is copied unchanged, bit for bit;") {
		t.Error("FIXNAME has no words for the added audio track")
	}
	mustContain(t, "app.js", js,
		"add_eac3_track: 'The TV needs a compatible audio track',",
		"const ACTKIND = {remux_container: 'remux_to_mkv', add_compatible_audio_track: 'add_eac3_track',",
		"add_eac3_track: {switched_off: 'switched off by PLAYDOCARR_AUDIO_FIX=off', tools_missing: 'the ffmpeg in use has no eac3 encoder'},",
		"const audioFinding = x => x.findings.some(f => f.action === 'add_compatible_audio_track' && f.remedy === 'additive');",
		"const COPYREM = {lossless: 1, needs_analysis: 1, lossy_needs_approval: 1, additive: 1};",
		"if (cf.remedy === 'additive') g.adds++; else if (r[0] === 'warn') g.lossy++;",
		"with a newly encoded audio track added; the original track stays.</div>",
		"additive: ['ok', 'Adds an audio track', 'A copy with every original stream unchanged and one newly encoded compatible audio track; you approved this library for it.'],",
		"if (wk.on && rep.results.some(audioFinding)) h += remediesOffLine((wk.remedies_off || []).filter(o => o.remedy === 'add_eac3_track'));",
		"(audioFinding(x) && audioOn())",
		"if (audioFinding(x)) return stale(x, b, 'audio') ? 'again' : b.state;",
		"x.kind === 'audio' ? (x.audio_refusal ? ['warn', 'A compatible audio track cannot be added provably']",
		// Only a lossy item needs a yes of its own.
		"const needsYes = i => i.action_class === 'lossy';",
		"const ly = heldOf(p, recipe).filter(needsYes);", "<span class=\"warn\">— loses ${esc(it.loss || 'some picture data')}</span>",
		"${it.adds ? `<div class=\"small\">Adds: ${esc(it.adds)}</div>` : ''}",
		"it.action_class === 'additive' ? ['ok', 'Adds a track']",
		"${m.additive ? ` · ${m.additive} with an added audio track` : ''}",
		"adds ? `${adds} with an added audio track` : ''",
		"const lossyWaits = d.kind === 'plan' && p && (p.items || []).some(i => needsYes(i) && i.state === 'pending');",
		// Settings → Fixing: switched off, it says so like the remux (remOffWords).
		"k === 'add_eac3_track' ? 'On. Not changed here: PLAYDOCARR_AUDIO_FIX=off in the container settings turns it off.")
	// Settings → Libraries: the owner's per-library approval, disabled with its reason.
	lib := slice(t, js, "function audioApprovalHTML(l) {", "\n}\n")
	for _, want := range []string{"settingsOff() ||", "'Fixes are off on this server.'", "'Adding audio tracks is off on this server: ' + esc(remOffWords(o))",
		"data-f=\"add_audio_tracks\"", "${why ? 'disabled' : ''}", "Add compatible audio tracks</label> ${disabledHint(why)}",
		"This is your approval for every film in the library; a plan does not ask again for each.", "esc(when(s.add_audio_tracks_since))"} {
		if !strings.Contains(lib, want) {
			t.Errorf("the library's audio approval does not say %q", want)
		}
	}
	if !strings.Contains(js, "${audioApprovalHTML(l)}") ||
		!strings.Contains(js, "const au = f('add_audio_tracks'); if (au && !au.disabled) body.add_audio_tracks = au.checked;") {
		t.Error("the library card does not show or save the audio approval")
	}
	// Help: what it adds and keeps, the default track, the checks, keep-both
	// only, the library's approval that covers every film, on by default (the
	// library approval off).
	para := slice(t, js, `<p id="h-audio">`, "</p>")
	for _, want := range []string{"keeps every original stream unchanged, bit for bit", "adds one E-AC-3 track", "nothing is removed",
		"becomes the default one", "the original track stays in the copy", "checked against the original", "in step with it",
		"refused before anything is written", "never in its place", "that approval covers every film in the library", "a library you approve for it",
		"on by default", "<code>PLAYDOCARR_AUDIO_FIX=off</code> turns it off", "that approval is off by default"} {
		if !strings.Contains(para, want) {
			t.Errorf("the Help paragraph on the added track does not say %q", want)
		}
	}
}
