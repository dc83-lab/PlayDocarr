package verify

import (
	"strconv"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/tools"
)

// sampleEvents is an ASS track as its packets store it (Matroska, time base
// 1/1000): styled spans, a positioned line, an empty event, two overlapping
// events (the second stored first, as a muxer may), a \N line break and
// non-ASCII text.
func sampleEvents() tools.SubtitleEvents {
	ev := func(pts, dur int64, text string) tools.SubtitleEvent {
		return tools.SubtitleEvent{PTS: pts, HasPTS: true, Duration: dur, Text: text}
	}
	return tools.SubtitleEvents{TimeBase: "1/1000", Codec: "ass", Events: []tools.SubtitleEvent{
		ev(500, 700, `{\i1}Leaning{\i0} words`),
		ev(1300, 700, `{\pos(40,30)}A sign up top`),
		ev(2100, 300, ``),
		ev(3000, 1000, `{\b1}Over{\b0} the top`),
		ev(2500, 1000, `First voice\Nsecond line`),
		ev(4100, 800, `Привіт, café — 日本語`),
	}}
}

// sampleSRT is what ffmpeg's srt encoder wrote for sampleEvents (observed
// 2026-12-11, internal/tools/srt_real_test.go).
const sampleSRT = "1\n00:00:00,500 --> 00:00:01,200\n<font face=\"Sans\" size=\"20\"><i>Leaning</i> words</font>\n\n" +
	"2\n00:00:01,300 --> 00:00:02,000\n<font face=\"Serif\" color=\"#ffff00\"><b>{\\an8}A sign up top</b></font>\n\n" +
	"3\n00:00:02,100 --> 00:00:02,400\n<font face=\"Sans\" size=\"20\"></font>\n\n" +
	"4\n00:00:02,500 --> 00:00:03,500\n<font face=\"Sans\" size=\"20\">First voice\nsecond line</font>\n\n" +
	"5\n00:00:03,000 --> 00:00:04,000\n<font face=\"Sans\" size=\"20\"><b>Over</b> the top</font>\n\n" +
	"6\n00:00:04,100 --> 00:00:04,900\n<font face=\"Sans\" size=\"20\">Привіт, café — 日本語</font>\n\n"

func srtReport(src tools.SubtitleEvents, srt string) Report {
	var r Report
	SRTSidecar(&r, src, []byte(srt))
	return r
}

// failedOnly asserts the report failed exactly the named check.
func failedOnly(t *testing.T, r Report, name, detail string) {
	t.Helper()
	f := r.Failed()
	if r.OK() || len(f) != 1 || f[0].Name != name {
		t.Fatalf("want only %s failed, got %+v", name, r.Checks)
	}
	if !strings.Contains(f[0].Detail, detail) {
		t.Errorf("detail %q does not name %q", f[0].Detail, detail)
	}
}

func TestSRTSidecarFaithful(t *testing.T) {
	r := srtReport(sampleEvents(), sampleSRT)
	if !r.OK() {
		t.Fatalf("a faithful conversion was refused: %+v", r.Checks)
	}
	var names []string
	for _, c := range r.Checks {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != "srt_cues,srt_timing,srt_text" {
		t.Errorf("checks %v", names)
	}
	if !strings.Contains(r.Checks[0].Detail, "5 cues for the 5 events that show words (6 events in the track, 6 cues in the SRT)") {
		t.Errorf("cue detail %q", r.Checks[0].Detail)
	}

	// The same file with a byte order mark, CRLF line ends and the empty
	// cue left out still passes: the empty event shows nothing either way.
	crlf := "\xef\xbb\xbf" + strings.ReplaceAll(dropCue(sampleSRT, 3), "\n", "\r\n")
	if r := srtReport(sampleEvents(), crlf); !r.OK() {
		t.Errorf("BOM + CRLF, no empty cue: %+v", r.Checks)
	}
}

// dropCue removes cue n (1-based) and renumbers the rest.
func dropCue(srt string, n int) string {
	blocks := strings.Split(strings.TrimSuffix(srt, "\n\n"), "\n\n")
	blocks = append(blocks[:n-1], blocks[n:]...)
	for i, b := range blocks {
		_, rest, _ := strings.Cut(b, "\n")
		blocks[i] = strconv.Itoa(i+1) + "\n" + rest
	}
	return strings.Join(blocks, "\n\n") + "\n\n"
}

func TestSRTSidecarDroppedCue(t *testing.T) {
	r := srtReport(sampleEvents(), dropCue(sampleSRT, 4))
	failedOnly(t, r, CheckSRTCues, "5 events of the track show words, 4 cues of the SRT do")
	if !strings.Contains(r.Failed()[0].Detail, `first difference is at event 00:00:02,500 "First voice\nsecond line"`) {
		t.Errorf("detail does not point at the dropped cue: %q", r.Failed()[0].Detail)
	}
	// An extra cue is refused the same way.
	extra := sampleSRT + "7\n00:00:05,000 --> 00:00:05,500\nNot in the track\n"
	failedOnly(t, srtReport(sampleEvents(), extra), CheckSRTCues, "5 events of the track show words, 6 cues of the SRT do")
}

func TestSRTSidecarShiftedCue(t *testing.T) {
	shifted := strings.Replace(sampleSRT, "00:00:04,100 --> 00:00:04,900", "00:00:04,140 --> 00:00:04,940", 1)
	failedOnly(t, srtReport(sampleEvents(), shifted), CheckSRTTiming,
		"1 of 5 cues are more than 1ms from their events: cue 00:00:04,140 → 00:00:04,940, its event 00:00:04,100 → 00:00:04,900")

	// Only the end moved.
	cut := strings.Replace(sampleSRT, "00:00:00,500 --> 00:00:01,200", "00:00:00,500 --> 00:00:01,100", 1)
	failedOnly(t, srtReport(sampleEvents(), cut), CheckSRTTiming, "cue 00:00:00,500 → 00:00:01,100")

	// 1 ms either way is within the tolerance, 2 ms is not.
	near := strings.Replace(sampleSRT, "00:00:00,500 --> 00:00:01,200", "00:00:00,501 --> 00:00:01,199", 1)
	if r := srtReport(sampleEvents(), near); !r.OK() {
		t.Errorf("1 ms off was refused: %+v", r.Failed())
	}
	far := strings.Replace(sampleSRT, "00:00:00,500 --> 00:00:01,200", "00:00:00,502 --> 00:00:01,200", 1)
	failedOnly(t, srtReport(sampleEvents(), far), CheckSRTTiming, "00:00:00,502")

	// Every cue shifted by a file start time ffmpeg subtracted.
	all := sampleEvents()
	for i := range all.Events {
		all.Events[i].PTS += 67
	}
	failedOnly(t, srtReport(all, sampleSRT), CheckSRTTiming, "5 of 5 cues")
}

// The cues are read in file order, as a player reads them: an SRT holding
// every right cue in the wrong order is refused.
func TestSRTSidecarCuesOutOfOrder(t *testing.T) {
	swapped := "1\n00:00:02,000 --> 00:00:02,500\nSecond\n\n2\n00:00:01,000 --> 00:00:01,500\nFirst\n"
	src := tools.SubtitleEvents{TimeBase: "1/1000", Codec: "ass", Events: []tools.SubtitleEvent{
		{PTS: 1000, HasPTS: true, Duration: 500, Text: "First"},
		{PTS: 2000, HasPTS: true, Duration: 500, Text: "Second"},
	}}
	failedOnly(t, srtReport(src, swapped), CheckSRTCues,
		"cue 2 starts at 00:00:01,000, before cue 1 (00:00:02,000): the cues are not in time order")
}

// Events that start together keep the track's order, as ffmpeg writes them (a
// long sign before a short line, two lines at the same times); their cues the
// other way round are refused, not silently matched up.
func TestSRTSidecarEventsThatStartTogether(t *testing.T) {
	src := tools.SubtitleEvents{TimeBase: "1/1000", Codec: "ass", Events: []tools.SubtitleEvent{
		{PTS: 1000, HasPTS: true, Duration: 3000, Text: "Long sign"},
		{PTS: 1000, HasPTS: true, Duration: 1000, Text: "Short line"},
		{PTS: 5000, HasPTS: true, Duration: 1000, Text: "Zebra"},
		{PTS: 5000, HasPTS: true, Duration: 1000, Text: "Apple"},
	}}
	const long, short = "00:00:01,000 --> 00:00:04,000\nLong sign\n\n", "00:00:01,000 --> 00:00:02,000\nShort line\n\n"
	const zebra, apple = "00:00:05,000 --> 00:00:06,000\nZebra\n\n", "00:00:05,000 --> 00:00:06,000\nApple\n\n"
	srt := func(cues ...string) string {
		out := ""
		for i, c := range cues {
			out += strconv.Itoa(i+1) + "\n" + c
		}
		return out
	}
	if r := srtReport(src, srt(long, short, zebra, apple)); !r.OK() {
		t.Fatalf("the track's own order was refused: %+v", r.Failed())
	}
	failedOnly(t, srtReport(src, srt(long, short, apple, zebra)), CheckSRTText, `the cue shows "Apple", its event "Zebra"`)
	if r := srtReport(src, srt(short, long, zebra, apple)); r.OK() || r.Failed()[0].Name != CheckSRTTiming {
		t.Fatalf("swapped cues passed: %+v", r.Checks)
	}
}

func TestSRTSidecarAlteredText(t *testing.T) {
	for name, tc := range map[string]struct{ from, to, detail string }{
		"a word":             {"<b>Over</b> the top", "<b>Over</b> the tap", `the cue shows "Over the tap", its event "Over the top"`},
		"a lost line break":  {"First voice\nsecond line", "First voice second line", `"First voice second line"`},
		"a lost letter":      {"Привіт, café", "Привіт, cafe", `"Привіт, cafe — 日本語"`},
		"a tag left as text": {"<i>Leaning</i>", "<em>Leaning</em>", `"<em>Leaning</em> words"`},
		"another ASS tag":    {`{\an8}A sign`, `{\fs20}A sign`, `"{\\fs20}A sign up top"`},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(sampleSRT, tc.from) {
				t.Fatalf("sample has no %q", tc.from)
			}
			failedOnly(t, srtReport(sampleEvents(), strings.Replace(sampleSRT, tc.from, tc.to, 1)), CheckSRTText, tc.detail)
		})
	}
}

func TestSRTSidecarRefusesWhatFFmpegLeavesAsText(t *testing.T) {
	one := func(text string) tools.SubtitleEvents {
		return tools.SubtitleEvents{TimeBase: "1/1000", Codec: "ass", Events: []tools.SubtitleEvent{
			{PTS: 1000, HasPTS: true, Duration: 500, Text: text},
			{PTS: 2000, HasPTS: true, Duration: 500, Text: "Plain"},
		}}
	}
	cue := func(text string) string {
		return "1\n00:00:01,000 --> 00:00:01,500\n" + text + "\n\n2\n00:00:02,000 --> 00:00:02,500\nPlain\n"
	}
	// ffmpeg's srt encoder keeps a brace comment, \h and a drawing's
	// commands as text (observed 2026-12-11); an ASS renderer shows none of
	// them, so the SRT would show the viewer something the track never did.
	failedOnly(t, srtReport(one(`Hello {a note} there`), cue(`Hello {a note} there`)), CheckSRTText, `"Hello {a note} there", its event "Hello  there"`)
	failedOnly(t, srtReport(one(`Wait\hhere`), cue(`Wait\hhere`)), CheckSRTText, `"Wait\\hhere"`)
	failedOnly(t, srtReport(one(`{\p1}m 0 0 l 10 0 10 10{\p0}`), cue(`m 0 0 l 10 0 10 10`)), CheckSRTCues, "1 events of the track show words, 2 cues of the SRT do")
}

func TestSRTSidecarUnreadable(t *testing.T) {
	for name, tc := range map[string]struct{ srt, detail string }{
		"a blank line in a cue":  {strings.Replace(sampleSRT, "First voice\nsecond line", "First voice\n\nsecond line", 1), `"second line</font>" where cue number 5 belongs`},
		"a skipped number":       {strings.Replace(sampleSRT, "\n\n5\n", "\n\n7\n", 1), "cue number 5"},
		"a broken timing line":   {strings.Replace(sampleSRT, "00:00:01,300 --> ", "00:00:01.300 --> ", 1), "cue 2: timing line"},
		"an end before a start":  {strings.Replace(sampleSRT, "00:00:01,300 --> 00:00:02,000", "00:00:02,300 --> 00:00:02,000", 1), "cue 2 ends (00:00:02,000) before it starts (00:00:02,300)"},
		"sixty minutes":          {strings.Replace(sampleSRT, "00:00:01,300", "00:60:01,300", 1), "cue 2: time 00:60:01,300"},
		"a cue without a timing": {sampleSRT + "7\n", "cue 7 has no timing line"},
	} {
		t.Run(name, func(t *testing.T) {
			failedOnly(t, srtReport(sampleEvents(), tc.srt), CheckSRTCues, tc.detail)
		})
	}
}

func TestSRTSidecarTrackProblems(t *testing.T) {
	src := sampleEvents()
	src.Events[1].HasPTS = false
	failedOnly(t, srtReport(src, sampleSRT), CheckSRTCues, "event 2 of the track has no timestamp")

	src = sampleEvents()
	src.TimeBase = ""
	failedOnly(t, srtReport(src, sampleSRT), CheckSRTCues, `time base ""`)

	empty := tools.SubtitleEvents{TimeBase: "1/1000", Events: []tools.SubtitleEvent{{PTS: 0, HasPTS: true, Duration: 10, Text: `{\an8}`}}}
	failedOnly(t, srtReport(empty, ""), CheckSRTCues, "the track shows no words in any of its 1 events")
}

func TestASSShownText(t *testing.T) {
	for raw, want := range map[string]string{
		`{\i1}Leaning{\i0} words`:   "Leaning words",
		`{\pos(40,30)\pbo5}A sign`:  "A sign",
		`One\Ntwo\nthree`:           "One\ntwo\nthree",
		`  padded \N  `:             "padded",
		`a{\p2}m 0 0 l 5 5{\p0}b`:   "ab",
		`{\p1}m 0 0{\p0}{\i1}after`: "after",
		`{\p1}m 0 0`:                "",
		`open { brace`:              "open { brace",
		`{note}{\k20}ka{\k30}ra`:    "kara",
		`back\slash`:                `back\slash`,
		`nb\hsp`:                    "nb" + string(rune(0xA0)) + "sp",
		``:                          "",
	} {
		if got := ASSShownText(raw); got != want {
			t.Errorf("ASSShownText(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSRTShownText(t *testing.T) {
	for raw, want := range map[string]string{
		`<font face="Sans" size="20"><i>Leaning</i> words</font>`: "Leaning words",
		`<b>{\an8}Top</b>`:           "Top",
		`<U>under</U> <s>struck</s>`: "under struck",
		`<font face="Sans"></font>`:  "",
		"two\r\nlines ":              "two\nlines",
		`{\an0}not an alignment`:     `{\an0}not an alignment`,
		`<fontish>kept</fontish>`:    `<fontish>kept</fontish>`,
		`<i>`:                        "",
	} {
		if got := SRTShownText(raw); got != want {
			t.Errorf("SRTShownText(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestParseSRT(t *testing.T) {
	cues, err := ParseSRT([]byte(sampleSRT))
	if err != nil {
		t.Fatal(err)
	}
	if len(cues) != 6 || cues[3].Text != "<font face=\"Sans\" size=\"20\">First voice\nsecond line</font>" ||
		cues[5].Start.Milliseconds() != 4100 || cues[5].End.Milliseconds() != 4900 {
		t.Errorf("cues %+v", cues)
	}
	long, err := ParseSRT([]byte("1\n100:00:00,000 --> 100:00:01,250\nLate\n"))
	if err != nil || len(long) != 1 || long[0].End.Hours() < 100 {
		t.Errorf("a time past 99 hours: %+v %v", long, err)
	}
	if cues, err := ParseSRT(nil); err != nil || len(cues) != 0 {
		t.Errorf("an empty file: %+v %v", cues, err)
	}
}
