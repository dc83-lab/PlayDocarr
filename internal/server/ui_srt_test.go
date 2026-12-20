package server

import (
	"regexp"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// The test of an SRT file beside a film sends the person to the film itself
// and its new subtitles, never to a version to pick or a copy the server has
// not listed: those words stay behind the copies' branches.
func TestUISRTSidecarTestWords(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"const sidecarSubs = d => d.seen.version ? `the external subtitles <b>${esc(d.seen.version)}</b>` : 'the new external SRT subtitles';",
		"const findHelp = d => d.seen && d.seen.sidecar ? findSubs(d) : d.seen && d.seen.in_place ? `<details")
	help := slice(t, js, "const findSubs = d =>", "</details>`;")
	mustContain(t, "findSubs", help, "Open the film itself", "turn on ${sidecarSubs(d)}", "there is no other version to choose")
	if strings.Contains(help, "has not listed the copy yet") {
		t.Error("a sidecar's help speaks of a copy")
	}
	mustContain(t, "decisionDetail", slice(t, js, "function decisionDetail(d, p) {", "\n}\n"),
		"if (d.seen && d.seen.sidecar) h +=", "open the film itself and turn on ${sidecarSubs(d)}.",
		"else if (d.seen && d.seen.separate) h +=", "else if (d.seen && d.seen.version) h +=")
}

// Around its question too, the test of an SRT file is told in subtitles and the
// test of a copy in copies, each behind the sidecar case: the decision's
// heading, Home's waiting line, the Activity cards and row, what it waits for,
// the plan's line about it, the symptom to pick and the card after it.
func TestUISRTSidecarTestNamesNoCopy(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"const isSrt = x => !!x && x.remedy === '"+fixqueue.RemedySRTSidecar+"';",
		"const srtAsk = d => !!(d.seen && d.seen.sidecar) || d.recipe === '"+string(fix.RecipeSRTSidecar)+"';",
		"const srtCanary = p => isSrt((p.items || []).find(i => i.fix_id && i.fix_id === p.canary.fix_id));",
		// The heading.
		"const dkind = d => (srtAsk(d) && SRTKIND[d.kind]) || DKIND[d.kind] || d.kind;", "canary: 'Your test copy is ready'",
		"wrong: 'Something was wrong with a copy'",
		// What it waits for.
		"const listWaitWords = srt => `Waiting for your media server to list ${srt ? 'the new subtitles' : 'the copy'}. ",
		// The symptom.
		"${(srt && SRTSYM[k]) || FIXSYM[k]}", "cant_find_copy: \"Couldn't find the copy\"", "cant_find_copy: '"+sidecarNoSubtitles+"'",
		"${symptomSelect(srtAsk(d))}", "${symptomSelect(isSrt(x))}")
	for _, m := range []string{"const SRTKIND = {", "const SRTWORD = {", "const SRTSYM = {"} {
		words := strings.TrimPrefix(slice(t, js, m, "};"), m)
		words = strings.ReplaceAll(words, "cant_find_copy:", "") // the API's code, not a word shown
		if !strings.Contains(words, "subtitles") || strings.Contains(words, "copy") || strings.Contains(words, "version") {
			t.Errorf("%s speaks of a copy or a version: %s", m, words)
		}
	}
	mustContain(t, "testsWaitingHTML", slice(t, js, "function testsWaitingHTML(ib) {", "\n}\n"),
		"isSrt(x) ? `New subtitles for ${film} are ready to test.` : `Test copy of ${film} is ready.`", "${esc(listWaitWords(isSrt(x)))}")
	mustContain(t, "fixesHTML", slice(t, js, "async function fixesHTML(tab) {", "\n}\n"),
		"<h3>Check ${isSrt(x) ? 'the new subtitles' : 'this copy'} on your device: ", "${esc(listWaitWords(isSrt(x)))}",
		"<h3>The new subtitles were not right: ", "<h3>This copy did not play directly: ",
		// Without decisions the card's own words.
		"else if (isSrt(x)) h +=", "turn on the new external SRT subtitles", "play the new version on your device")
	mustContain(t, "fixRow", slice(t, js, "function fixRow(x, rows, wk) {", "\n}\n"),
		"isSrt(x) ? 'Subtitles ready; play the film with them on your device' : 'Copy ready; play it on your device'",
		// A failed test of subtitles says that test's result only: its plan's other kinds go on.
		"isSrt(x) ? 'Subtitles added, but they were not right on your device' : 'Copy added, but it did not play directly on your device; its plan stopped';",
		"['fail', isSrt(x) ? 'Not right' : 'Did not play']")
	mustContain(t, "canaryWord", slice(t, js, "function canaryWord(state, by, p, srt) {", "\n}\n"),
		"if (srt) return 'Something was wrong with the new subtitles; this kind waits';", "return (srt ? SRTWORD : CANARYWORD)[state] || state;")
	for _, f := range []string{"function planRow(p) {", "function planCard(p, here = '') {"} {
		mustContain(t, f, slice(t, js, f, "\n}\n"), "${esc(canaryWord(p.canary.state, p.canary.by, p, srtCanary(p)))}")
	}
	mustContain(t, "decisionDetail", slice(t, js, "function decisionDetail(d, p) {", "\n}\n"),
		"srtAsk(d) ? `${plural(d.copies || 0, 'subtitle file')} of it were made` : `${plural(d.copies || 0, 'copy', 'copies')} of it were made")
}

// The answers of a sidecar's wrong card remove subtitles — on the button, in
// its second step and after it — with the resolutions a copy's card sends; a
// copy's answers keep their words.
func TestUISRTSidecarWrongAnswers(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"const SRTRES = {'wrong/hide_copy': '"+sidecarRemove+"', 'wrong/hide_kind': 'Remove the subtitles of every film of this kind',",
		"'regression/undo': '"+sidecarRemove+"', 'regression/dismiss': 'Keep the subtitles'};",
		"const srtOf = (d, fx) => srtAsk(d) || isSrt(fx);",
		"const resWord = (d, r, fx) => (srtOf(d, fx) && SRTRES[d.kind + '/' + r]) || DRES[d.kind + '/' + r] ||",
		"const doneWord = (d, r) => ((srtOf(d, (DUNDO[d.id] || {}).fx) && SRTDONE[d.kind + '/' + r]) || DDONE[d.kind + '/' + r] || 'Answered.') +",
		"(r === 'undo' && (DUNDO[d.id] || {}).done ? ' ' + DUNDO[d.id].done : '');",
		"(kept && nd.answer_words) || counted || doneWord(d, r)}", "Answered: ${esc(resWord(d, d.resolution, fx))}",
		// A copy's words.
		"'wrong/hide_copy': 'Hide this copy', 'wrong/hide_kind': 'Hide every copy of this kind on this device',",
		"'wrong/hide_copy': 'Hidden: the copy leaves the library (the media server drops it at its next scan). The original stays in the library.',",
		"'wrong/hide_kind': 'Hidden: every copy of this kind for this device leaves the library. The originals stay in it.',")
	step := slice(t, js, "function stepHTML(d, p, r) {", "\n}\n")
	mustContain(t, "stepHTML", step, "${esc(resWord(d, r))}</button>",
		"else if (r === 'hide_copy') h = `Hide this copy: it leaves the library at once", "else h = `Hide every copy of this kind made for this device (")
	own := slice(t, step, "else if (r === 'hide_copy' && srtAsk(d)) h =", "else if (r === 'hide_copy') h =")
	mustContain(t, "stepHTML for a sidecar", own, "`Remove these subtitles: the subtitle file leaves the library at once",
		"else if (r === 'hide_kind' && srtAsk(d)) h = `Remove the subtitles of every film of this kind made for this device (${plural(d.copies || 0, 'subtitle file')})")
	// Removing or hiding a whole kind lists its files by name before the
	// answer (the API's copy_names, at most ten) and says how many more.
	list := slice(t, js, "function kindFiles(d) {", "\n}\n")
	mustContain(t, "kindFiles", list, "const ns = d.copy_names || [], more = (d.copies || 0) - ns.length;",
		"${ns.map(n => `<li>${esc(n)}</li>`).join('')}", "${more > 0 ? `<div>and ${more} more</div>` : ''}")
	mustContain(t, "stepHTML", step, "The films are untouched.${kindFiles(d)}`;", "${origStays()}${kindFiles(d)}`;")
	for what, words := range map[string]string{"stepHTML": own, "SRTRES": slice(t, js, "const SRTRES = {", "};"),
		"SRTDONE": slice(t, js, "const SRTDONE = {", "};")} {
		// hide_copy is the API's code and d.copies its count, not words shown.
		words = strings.NewReplacer("hide_copy", "", "d.copies", "").Replace(words)
		if strings.Contains(words, "copy") || strings.Contains(words, "copies") || strings.Contains(words, "copy_bytes") {
			t.Errorf("%s speaks of a copy: %s", what, words)
		}
	}
}

// Once "Remove these subtitles" ran, nothing on the page tells of a copy
// undone: History's row and its tag on Library, the journal's line, the undo
// confirmation on Activity, Home and the decision page, its buttons and its
// result. A copy keeps its words. The banner after a removal says what the
// server counted, so it never says subtitles left when none did.
func TestUISRTSidecarRemovalWords(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		// History's row, its state and the Library tag.
		"`${isSrt(x) ? 'Subtitles removed' : 'Copy undone'} ${esc(when(x.undone_at))}: hidden from the library. ${esc(undoOrig(x, true))}`",
		"x.state === 'undone' && isSrt(x) ? ['skip', 'Removed'] : (STATE[x.state]",
		"if (f.state === 'undone') return isSrt(f) ? '<span class=\"tag\">Subtitles removed — the film untouched</span>' : '<span class=\"tag\">Copy undone — original kept</span>';",
		// The journal.
		"const JOPSRT = {keep_both: 'Subtitle file published beside its film', undo_keep_both: 'Subtitles removed'};",
		// A removal that ended in conflict (or did not end) is named as an attempt, never "Subtitles removed".
		"const JOPSRTTRY = {keep_both: 'Publishing a subtitle file beside its film', undo_keep_both: 'Removing subtitles'};",
		// The row's label comes from the server's subtitle_file, not from GET /fixes.
		"const jopOf = r => (r.subtitle_file && (r.state === 'done' ? JOPSRT : JOPSRTTRY)[r.op]) || JOP[r.op || 'replace'] || r.op;",
		"<td data-l=\"Change\">${esc(jopOf(r))}",
		// Its note in subtitle words: the link-only undo removed the visible name; the hidden link stays.
		"const SRTNOTE = [[' was unlinked; its data stays under the hidden name ', ' was removed; its hidden link stays as '],",
		"[\"the copy's\", \"the subtitle file's\"], ['the copy', 'the subtitle file'], ['converted file', 'subtitle file']];",
		"const noteOf = r => r.subtitle_file ? SRTNOTE.reduce((n, [a, b]) => n.split(a).join(b), r.note) : r.note;",
		"<div class=\"mut\">${esc(noteOf(r))}</div>",
		// A file beside the film has no original.
		"if (isSrt(x)) return 'The film is untouched.';",
		// The undo confirmation and its result, on Activity and on a decision.
		"const undoWords = x => isSrt(x) ? UNDOSRT : UNDOW;",
		"${w.ask} ${w.what} <b>${esc(name)}</b> is hidden from the library at once",
		"b.textContent = w.busy;", "UNDO[id] = {step: 'done', text: w.done + purgeWords(u.days, u.auto)",
		"const uw = undoWords(fx);", "${uw.ask} ${uw.what} is hidden from the library at once", "<button data-dres=\"undo\" data-sure=\"1\">${uw.yes}</button>",
		"const undoAsk = async fx => Object.assign({fx, ",
		// Home's regression card.
		"const SRTREGQ = 'The film was not right on your device with its new subtitles.';",
		"const undoQ = (fx, srt = isSrt(fx)) => !fx ? '' : srt ? (undoable(fx) ? ' Remove them? ' + undoOrig(fx) : ' They cannot be removed now.')",
		// A sidecar's regression card is known by its decision too, before its fix is loaded.
		"(srtOf(d, fx) ? SRTREGQ : CARDQ.regression) + undoQ(fx, srtOf(d, fx))", "${esc(undoQ(fx, srtOf(d, fx)).trim())}",
		"regression: 'The new subtitles were not right.'}",
		"'regression/undo': 'Removed: the subtitle file is hidden from the library (gone after the next library scan).',",
		"'regression/dismiss': 'Kept: the subtitle file stays, and nothing asks about it again.'};",
		// Where a test's answer leads: a sidecar's regression card asks to remove the subtitles.
		"const SRTNEXT = {regression: 'Remove these subtitles?'};",
		"const nextWord = g => (srtAsk(g) && SRTNEXT[g.kind]) || NEXTWORD[g.kind];", "m.next = nextWord(g);",
		// The banner: what the server counted.
		"const counted = (r === 'hide_copy' || r === 'hide_kind') && nd.answered === r && nd.answer_words;")
	srt := slice(t, js, "const UNDOSRT = {", "};")
	mustContain(t, "UNDOSRT", srt, "ask: 'Remove these subtitles?'", "what: 'The subtitle file'", "yes: 'Yes, remove these subtitles'",
		"keep: 'Keep the subtitles'", "button: '"+sidecarRemove+"'", "done: 'Removed: the subtitle file is hidden from the library")
	for what, words := range map[string]string{"UNDOSRT": srt, "JOPSRT": slice(t, js, "const JOPSRT = {", "};"),
		"JOPSRTTRY": slice(t, js, "const JOPSRTTRY = {", "};"),
		"SRTREGQ":   slice(t, js, "const SRTREGQ = ", ";"), "SRTNEXT": slice(t, js, "const SRTNEXT = {", "};")} {
		// Only the quoted words are shown; the names and keys are code.
		words = strings.ToLower(strings.Join(regexp.MustCompile(`'[^']*'`).FindAllString(words, -1), " "))
		if strings.Contains(words, "cop") || strings.Contains(words, "undo") || strings.Contains(words, "original") {
			t.Errorf("%s speaks of a copy, an undo or an original: %s", what, words)
		}
	}
	// A copy keeps its words.
	mustContain(t, "UNDOW", slice(t, js, "const UNDOW = {", "};"), "ask: 'Undo this fix?'", "what: 'The copy'", "yes: 'Yes, undo this fix'",
		"keep: 'Keep the copy'", "done: 'Undone: the copy is hidden from the library")
}

// The report page's nights and space count an SRT sidecar by the most its file
// can take (fix.SRTMaxBytes), as the worker does, and a copy by its film's size;
// so small a size is not shown as "0.0 GB".
func TestUISRTSidecarEstimates(t *testing.T) {
	if fix.SRTMaxBytes != 32*1024*1024 {
		t.Errorf("fix.SRTMaxBytes is %d: SRTMAX in app.js must say the same", fix.SRTMaxBytes)
	}
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"const SRTMAX = 32 * 1024 * 1024;",
		"const fixBytes = (size, kind) => kind === '"+fixqueue.RemedySRTSidecar+"' ? SRTMAX : size || 0;",
		"size: fixBytes(x.file.size, g.key)", "size: fixBytes(i.size, i.recipe)",
		"all.reduce((t, i) => t + fixBytes(i.size, i.recipe), 0)",
		"const gb = b => b > 0 && b < 5e7 ? Math.ceil(b / 1e6) + ' MB'")
	mustContain(t, "reportGroups", slice(t, js, "function reportGroups(rep, held) {", "\n}\n"),
		"const z = sec === 'copy' ? fixBytes(x.file.size, key) : x.file.size || 0;",
		"g.bytes += z; g.max = Math.max(g.max, z);")
}

// Beside a finding that asks which subtitle track is on, the owner gets a
// select of the server's labels, kept and cleared through the API and read
// back from it; others read the pick. An analysis of another track counts for
// nothing on the page, as on the server.
func TestUISubtitleTrackPick(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "renderFiles", slice(t, js, "function renderFiles(rep, d) {", "\n}\n"),
		"${esc(plain(f.explain))}</div>${subtitlePickHTML(x, f)}</div>`;",
		"if (e.target.dataset.sub) { pickSubtitle(e.target, rep, () => { list(); analysisPanel(rep); fixPanel(rep); }); return; }")
	mustContain(t, "subtitlePickHTML", slice(t, js, "function subtitlePickHTML(x, f) {", "\n}\n"),
		"const cs = f.subtitle_choices || []; if (!cs.length) return '';",
		"if (S.me.role !== 'owner') return", "'Picked subtitle track: ' + esc(cur.label)",
		"<select data-sub=\"${esc(x.file.source_id)}\">", "${esc(c.label)}</option>")
	mustContain(t, "pickSubtitle", slice(t, js, "async function pickSubtitle(sel, rep, redraw) {", "\n}\n"),
		"'/settings/subtitle-tracks/' + encodeURIComponent(src)", "await api(path, {method: 'DELETE'});",
		"await api(path, {method: 'PUT', json: {index: Number(sel.value), report_id: rep.id}});",
		"S.report = Object.assign(rep, await reloadReport(rep.id));", "msg.textContent = e.message;")
	mustContain(t, "app.js", js,
		"const srt = a.kind === 'subtitle' && !a.subtitle_refusal && subtitleFinding(x) && aboutTrack(x, a);",
		"if (subtitleFinding(x)) return stale(x, b, 'subtitle') || (b.state && !aboutTrack(x, b)) ? 'again' : b.state;",
		"its row on the Library page lists the tracks: pick yours there.")
}

// The SRT sidecar has words wherever the page names a fix: its name and what
// it loses, its kind, the finding, why it is off, the fix panel's off line,
// the analysis result, the lossy offer that names the loss, the preview of
// the subtitle file's name; Settings → Fixing says how to turn it on; and
// Help has one paragraph on it.
func TestUISRTSidecarWords(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	fixname := slice(t, js, "const FIXNAME = {", "\n};")
	if !strings.Contains(fixname, "  "+fixqueue.RemedySRTSidecar+": ['SRT subtitles beside the film (lossy)',") {
		t.Error("FIXNAME has no words for the SRT sidecar")
	}
	mustContain(t, "app.js", js,
		"srt_sidecar: 'The TV needs SRT subtitles'",
		"subtitle_burn_in: 'The TV shows these subtitles only by converting the video',",
		"make_srt_sidecar: 'srt_sidecar'};",
		"srt_sidecar: {switched_off: 'off by default (it loses the styling); PLAYDOCARR_SRT_FIX=on turns it on'},",
		"const subtitleFinding = x => x.findings.some(f => f.action === 'make_srt_sidecar' && f.remedy === 'lossy_needs_approval');",
		"const srtOn = () => !!S.fixes && !remedyOff(S.fixes.worker, 'srt_sidecar');",
		"if (wk.on && rep.results.some(subtitleFinding)) h += remediesOffLine((wk.remedies_off || []).filter(o => o.remedy === 'srt_sidecar'));",
		"x.kind === 'subtitle' ? (x.subtitle_refusal ? ['warn', 'SRT subtitles cannot be made provably']",
		// The offer names the loss before the plan; the plan's yes names it again (fix.SRTLoss).
		"It keeps the text and timing of every line; the styling (positions, fonts, colours, karaoke) is lost. The film itself is not touched;",
		"if (p.sidecar) return `<div>Subtitle file: <b>${esc(p.copy_name)}</b> beside the film",
		"'Off. Set PLAYDOCARR_SRT_FIX=on in the container settings to turn it on.'",
		"<p id=\"h-srt\"><b>${esc(FIXNAME.srt_sidecar[0])}</b>",
		// Plex gives no transcode reason (plex.Client.Sessions), so nothing there names or asks for a track.
		"Plex does not say why it converts a film, so there neither the playback's track nor a pick applies: "+
			"the SRT is made only from the track the film shows by default.",
		"<code>PLAYDOCARR_SRT_FIX=on</code> turns it on.")
}
