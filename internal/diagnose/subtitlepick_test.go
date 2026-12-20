package diagnose

import (
	"slices"
	"strings"
	"testing"
)

var (
	pickEng   = Subtitle{Index: 2, Codec: "ass", Language: "eng", Title: "First translator"}
	pickSigns = Subtitle{Index: 3, Codec: "ass", Language: "eng", Title: "Second\ttranslator\x1b[31m"}
)

// undecided is the result of a file whose transcode named the subtitle format
// and no track.
func undecided(subs ...Subtitle) Result {
	return judged(subFile(subs...), dev, []Forecast{answer("transcode", HDRNone, "SubtitleCodecNotSupported")})
}

// noPick is the lookup of a server where nobody picked anything.
func noPick(File) (SubtitleTrack, bool) { return SubtitleTrack{}, false }

func pickOf(i int) func(File) (SubtitleTrack, bool) {
	return func(File) (SubtitleTrack, bool) { return SubtitleTrack{Index: i, Language: "eng"}, true }
}

// read is the subtitle finding as a reader gets it, the stored result left as
// it was.
func read(t *testing.T, r Result, on bool, pick func(File) (SubtitleTrack, bool)) (Finding, Result) {
	t.Helper()
	r.Findings = slices.Clone(r.Findings)
	rs := []Result{r}
	ApplySubtitlePicks(rs, on, pick)
	f, ok := subOf(rs[0])
	if !ok {
		t.Fatalf("no subtitle finding: %+v", rs[0].Findings)
	}
	return f, rs[0]
}

// A finding whose track is not known offers the film's own ASS/SSA tracks and
// no other, each told apart in words, and asks for the pick.
func TestAnUnknownSubtitleTrackOffersAPick(t *testing.T) {
	f, _ := read(t, undecided(pickEng, pickSigns, Subtitle{Index: 4, Codec: "pgssub", Language: "fre"},
		Subtitle{Index: 5, Codec: "ass", Language: "ger", External: true},
		Subtitle{Index: 6, Codec: "ssa"}), true, noPick)
	var labels []string
	for _, c := range f.SubtitleChoices {
		labels = append(labels, c.Label)
	}
	want := []string{`ASS, eng, "First translator", track 2 of the file`, `ASS, eng, "Second translator[31m", track 3 of the file`,
		`SSA, und, track 6 of the file`}
	if !slices.Equal(labels, want) {
		t.Fatalf("labels %q", labels)
	}
	if f.Remedy != RemedyReportOnly || f.Action != "" || f.SubtitleTrack != nil || !strings.Contains(f.Explain, "Pick the track you turn on") ||
		strings.Contains(f.Explain, "changes nothing") {
		t.Fatalf("%+v", f)
	}
	// one ASS track beside a track that is not SRT: it may be picked too
	f, _ = read(t, undecided(pickEng, Subtitle{Index: 4, Codec: "pgssub", Language: "fre"}), true, noPick)
	if len(f.SubtitleChoices) != 1 || f.SubtitleChoices[0].Index != 2 || !strings.Contains(f.Explain, "(PGS, fre) is not SRT either, so which one was turned on is not known. Pick") {
		t.Fatalf("beside a PGS track: %+v", f)
	}
}

// With a pick the finding is for that track, as if it were delivered: the
// sidecar is offered for it and no other, and the choices stay.
func TestAPickedSubtitleTrackIsTheOneTheSidecarIsFor(t *testing.T) {
	r := undecided(pickEng, pickSigns)
	f, got := read(t, r, true, pickOf(3))
	if f.Remedy != RemedyLossy || f.Action != ActionMakeSRTSidecar || f.SubtitleTrack == nil || *f.SubtitleTrack != (SubtitleTrack{Index: 3, Language: "eng", Title: "Second translator[31m"}) ||
		len(f.SubtitleChoices) != 2 || !strings.Contains(f.Reason, `the track picked for this film is ASS, eng, "Second translator[31m", track 3 of the file`) {
		t.Fatalf("%+v", f)
	}
	if s, ok := FixSubtitle(got); !ok || s.Index != 3 || AnalysisKind(got) != AnalysisSubtitle {
		t.Fatalf("the fix is for %+v", s)
	}
	if f, _ := subOf(r); f.Action != "" || f.SubtitleTrack != nil {
		t.Fatalf("the stored result changed: %+v", f)
	}
	// a refusal of the picked track leaves the pick open to change
	rs := []Result{got}
	OfferFixes(rs, []Gate{SubtitleGate(true, func(_ File, track *SubtitleTrack) string {
		if track != nil && track.Index == 3 {
			return "not this one"
		}
		return ""
	})})
	if f, _ := subOf(rs[0]); f.Remedy != RemedyReportOnly || len(f.SubtitleChoices) != 2 || !strings.Contains(f.Explain, "not this one") {
		t.Fatalf("refused: %+v", f)
	}
	// an SRT with the track's words is there: advice, nothing to make
	if f, _ := read(t, undecided(pickEng, Subtitle{Index: 3, Codec: "ass", Language: "ger"}, Subtitle{Index: 4, Codec: "subrip", Language: "eng"}), true, pickOf(2)); f.Remedy != RemedyAdvice || f.Action != "" || len(f.SubtitleChoices) != 2 {
		t.Fatalf("an SRT is there: %+v", f)
	}
	// a track the file does not have is no pick
	if f, _ := read(t, r, true, pickOf(9)); f.Remedy != RemedyReportOnly || f.SubtitleTrack != nil {
		t.Fatalf("no such track: %+v", f)
	}
}

// Nothing is asked where the answer would change nothing: no SRT is made here,
// the playback said which track was on, or the file was seen playing directly.
func TestNoPickIsAskedWhenItWouldChangeNothing(t *testing.T) {
	if f, _ := read(t, undecided(pickEng, pickSigns), false, pickOf(3)); f.SubtitleChoices != nil || f.Action != "" || f.SubtitleTrack != nil ||
		f.Explain != explainSubtitleWhich {
		t.Fatalf("switched off: %+v", f)
	}
	named := []Forecast{answer("transcode", HDRNone, "SubtitleCodecNotSupported")}
	if f, _ := read(t, judged(subFile(pickEng, pickSigns), dev, named, seenWith(2)), true, pickOf(3)); f.SubtitleChoices != nil ||
		f.SubtitleTrack == nil || f.SubtitleTrack.Index != 2 {
		t.Fatalf("the playback named the other one: %+v", f)
	}
	if f, _ := read(t, judged(subFile(pickEng, pickSigns), dev, named, seen("DirectPlay", "1.0", day)), true, pickOf(3)); f.SubtitleChoices != nil ||
		f.Action != "" || f.Remedy != RemedyNone {
		t.Fatalf("seen playing directly: %+v", f)
	}
}

// A pick is about one file: another size, modification time or list of streams
// inside is another file; a subtitle file added beside it is not, and neither
// is one that only cannot be reached now.
func TestASubtitlePickIsForOneFile(t *testing.T) {
	f := subFile(pickEng, pickSigns)
	f.ItemID, f.SourceID, f.Size, f.MTime = "i", "s", 100, 1700000000
	p, ok := NewSubtitlePick(f, 3, day)
	if !ok || p.Track != (SubtitleTrack{Index: 3, Language: "eng"}) || !p.Fits(f) || p.Outdated(f) {
		t.Fatalf("%v %+v", ok, p)
	}
	for _, i := range []int{4, 9} {
		g := f
		g.Subtitles = append(slices.Clone(f.Subtitles), Subtitle{Index: 4, Codec: "subrip", Language: "eng"})
		if _, ok := NewSubtitlePick(g, i, day); ok {
			t.Errorf("track %d was picked", i)
		}
	}
	for name, c := range map[string]struct {
		change         func(*File)
		fits, outdated bool
	}{
		"same":          {func(*File) {}, true, false},
		"renamed title": {func(f *File) { f.Title = "Another name" }, true, false},
		"an SRT beside it": {func(f *File) {
			f.Subtitles = append(slices.Clone(f.Subtitles), Subtitle{Index: 4, Codec: "srt", Language: "eng", External: true, Own: true})
		}, true, false},
		"size":                        {func(f *File) { f.Size++ }, false, true},
		"time":                        {func(f *File) { f.MTime++ }, false, true},
		"a track fewer":               {func(f *File) { f.Subtitles = f.Subtitles[1:] }, false, true},
		"another audio":               {func(f *File) { f.Audio = []Audio{{Index: 1, Codec: "dts", Channels: 6}} }, false, true},
		"not reachable":               {func(f *File) { f.MTime = 0 }, false, false},
		"not reachable, another size": {func(f *File) { f.MTime, f.Size = 0, 7 }, false, true},
		"another source":              {func(f *File) { f.SourceID = "other" }, false, false},
	} {
		g := f
		c.change(&g)
		if p.Fits(g) != c.fits || p.Outdated(g) != c.outdated {
			t.Errorf("%s: fits %v, outdated %v", name, p.Fits(g), p.Outdated(g))
		}
	}
}

// A pick stored while tracks had the media server's numbers: one whose film had
// a file beside it, numbered before the film's streams, is another list of
// streams now and is dropped; one whose numbers were the film's own counts on.
func TestAPickByTheServersNumbersIsDropped(t *testing.T) {
	now := subFile(pickEng, pickSigns)
	now.ItemID, now.SourceID, now.Size, now.MTime = "i", "s", 100, 1700000000
	now.Audio = []Audio{{Index: 1, Codec: "ac3", Channels: 6}}
	shifted := now
	shifted.Audio = []Audio{{Index: 2, Codec: "ac3", Channels: 6}}
	shifted.Subtitles = []Subtitle{{Index: 0, Codec: "srt", Language: "eng", External: true}, pickEng, pickSigns}
	shifted.Subtitles[1].Index, shifted.Subtitles[2].Index = 3, 4
	for _, i := range []int{3, 4} { // 3 is one of the film's own tracks now, another one
		p, ok := NewSubtitlePick(shifted, i, day)
		if !ok || p.Fits(now) || !p.Outdated(now) {
			t.Errorf("track %d: %v, fits %v, outdated %v", i, ok, p.Fits(now), p.Outdated(now))
		}
	}
	if p, ok := NewSubtitlePick(now, 3, day); !ok || !p.Fits(now) {
		t.Errorf("the film's own numbers: %v %+v", ok, p)
	}
}

// A stored finding that names its track by a number that cannot be trusted
// offers nothing and says to make a new report; advice stays advice.
func TestAFindingByAnOldTrackNumberOffersNothing(t *testing.T) {
	r := judged(subFile(pickEng, pickSigns), dev, nil, seenWith(3))
	for i := range r.Findings {
		if track := r.Findings[i].SubtitleTrack; track != nil {
			track.Index = -13
		}
	}
	for _, on := range []bool{true, false} {
		f, got := read(t, r, on, pickOf(3))
		if f.Remedy != RemedyReportOnly || f.Action != "" || f.SubtitleTrack != nil || f.Explain != explainOldTrackNumber || FixTrack(got) != nil {
			t.Errorf("sidecar on %v: %+v", on, f)
		}
	}
	advice := judged(subFile(pickEng, pickSigns, Subtitle{Index: 4, Codec: "subrip", Language: "eng"}), dev, nil, seenWith(3))
	for i := range advice.Findings {
		if track := advice.Findings[i].SubtitleTrack; track != nil {
			track.Index = -13
		}
	}
	if f, _ := read(t, advice, true, noPick); f.Remedy != RemedyAdvice || f.SubtitleTrack != nil {
		t.Errorf("advice: %+v", f)
	}
}

// A track's title is the file author's text: one line, bounded.
func TestTrackTitleIsOneBoundedLine(t *testing.T) {
	for in, want := range map[string]string{"": "", " \n ": "", "Signs\nand  songs": "Signs and songs", "a‮b\x00c": "abc",
		strings.Repeat("я", 70): strings.Repeat("я", 59) + "…"} {
		if got := trackTitle(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
