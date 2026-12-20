package diagnose

import (
	"strings"
	"testing"
	"time"
)

const subtitleReason = "SubtitleCodecNotSupported"

// had is playback o with the film's subtitle track at index on.
func had(o Observation, index int) Observation {
	o.Selection, o.SubtitleIndex = SelectionTrack, &index
	return o
}

// selected is playback o with selection sel, which is no track of the film.
func selected(o Observation, sel SubtitleSelection) Observation {
	o.Selection = sel
	return o
}

// firstFindingAgrees fails when a conflict is told, or the finding in front
// contradicts the subtitle finding that offers something.
func firstFindingAgrees(t *testing.T, name string, r Result) {
	t.Helper()
	if _, ok := codes(r)["observed_conflict"]; ok {
		t.Errorf("%s: a conflict: %+v", name, r.Findings)
	}
	first := r.Findings[0]
	if first.Code != "observed_direct_but_subtitle" || !strings.Contains(first.Explain, "The film plays directly") {
		t.Errorf("%s: first finding %+v", name, first)
	}
	for _, words := range []string{"Nothing will be changed", "no fix is proposed"} {
		if strings.Contains(first.Explain, words) {
			t.Errorf("%s: the first finding says %q beside an offer: %+v", name, words, first)
		}
	}
}

// The same app played the film directly with its SRT track on and converted it
// with its ASS track on (measured 2026-12-12 on a real box): the track explains
// the difference, so there is no conflict and the sidecar is offered for that
// track. The verdict rests on the conversion, also when the direct playback is
// the newer one and on another device.
func TestAConversionForOneSubtitleTrackIsNoConflict(t *testing.T) {
	f := subFile(Subtitle{Index: 3, Codec: "ass", Language: "ukr"}, Subtitle{Index: 4, Codec: "subrip", Language: "eng"})
	conv := had(seen("Transcode", "1.0", day, subtitleReason), 3)
	conv.DeviceID, conv.Device = "d2", "other box"
	later := seen("DirectPlay", "1.0", day.Add(48*time.Hour))
	for name, direct := range map[string]Observation{
		"the SRT track on":   had(later, 4),
		"subtitles off":      selected(later, SelectionOff),
		"a separate file on": selected(later, SelectionFile),
	} {
		r := one(f, direct, conv)
		s, ok := subOf(r)
		if !ok || s.Action != ActionMakeSRTSidecar || s.Remedy != RemedyLossy || r.Verdict != NoDirectPlay ||
			!SameTrack(s.SubtitleTrack, &SubtitleTrack{Index: 3, Language: "ukr"}) {
			t.Errorf("%s: %s %+v", name, r.Verdict, r.Findings)
			continue
		}
		firstFindingAgrees(t, name, r)
		if why := r.Findings[0].Reason; !strings.Contains(why, "(ASS, ukr, track 3 of the file)") ||
			!strings.Contains(why, "directly on 2026-01-04") || !strings.Contains(why, "converted on 2026-01-02") {
			t.Errorf("%s: reason %q", name, why)
		}
		if p := r.Provenance; p.Tier != TierObservedThisFile || !p.Verified || p.CheckedOn != "2026-01-02" ||
			p.ClientVersion != "1.0" || p.Source != "observed playback on other box · App 1.0" {
			t.Errorf("%s: provenance %+v", name, p)
		}
		r.File.ItemID, r.File.SourceID = "i", "s"
		rs := []Result{r}
		ExplainEvidence(rs, dev, nil, []Observation{direct, conv})
		if e := rs[0].Evidence; e.Ground != GroundObserved || e.Checked != "2026-01-02" || len(e.Reasons) != 1 {
			t.Errorf("%s: evidence %+v", name, e)
		}
	}
}

// Whatever the track does not explain stays a conflict, and nothing is offered.
func TestAConversionTheSubtitleTrackDoesNotExplainIsAConflict(t *testing.T) {
	f := subFile(Subtitle{Index: 3, Codec: "ass", Language: "ukr"}, Subtitle{Index: 4, Codec: "subrip", Language: "eng"},
		Subtitle{Index: 5, Codec: "pgssub", Language: "fre"}, Subtitle{Index: 6, Codec: "ass", Language: "ger", Default: true})
	changed := f
	changed.MTime = day.Unix() + 30
	after := day.Add(time.Minute)
	direct := had(seen("DirectPlay", "1.0", after), 4)
	conv := had(seen("Transcode", "1.0", day, subtitleReason), 3)
	legacy, otherApp := direct, direct
	legacy.Selection = SelectionUnknown
	otherApp.Client = "Another app"
	for _, c := range []struct {
		name string
		f    File
		obs  []Observation
	}{
		{"it played directly with that track too", f, []Observation{had(seen("DirectPlay", "1.0", after), 3), conv}},
		{"one of two direct playbacks had that track", f, []Observation{direct, had(seen("DirectPlay", "1.0", after), 3), conv}},
		{"another reason besides", f, []Observation{direct, had(seen("Transcode", "1.0", day, subtitleReason, "VideoBitrateNotSupported"), 3)}},
		{"no reason given", f, []Observation{direct, had(seen("Transcode", "1.0", day), 3)}},
		{"the track is not named", f, []Observation{direct, seen("Transcode", "1.0", day, subtitleReason)}},
		{"the direct playback's selection is not known", f, []Observation{seen("DirectPlay", "1.0", after), conv}},
		{"an earlier version stored the direct playback", f, []Observation{legacy, conv}},
		{"the track is PGS", f, []Observation{direct, had(seen("Transcode", "1.0", day, subtitleReason), 5)}},
		{"the conversion is older than the file", changed, []Observation{direct, conv}},
		{"the direct playback's track number is older than the file", changed,
			[]Observation{had(seen("Transcode", "1.0", after, subtitleReason), 3), had(seen("DirectPlay", "1.0", day), 4)}},
		{"another conversion is not explained", f, []Observation{direct, conv, seen("Transcode", "1.0", day, "VideoCodecNotSupported")}},
		{"only another app played it directly", f, []Observation{otherApp, conv}},
	} {
		r := one(c.f, c.obs...)
		if r.Verdict != Unknown || r.Findings[0].Code != "observed_conflict" {
			t.Errorf("%s: %s %+v", c.name, r.Verdict, r.Findings)
			continue
		}
		if s, ok := subOf(r); ok {
			t.Errorf("%s: a subtitle finding: %+v", c.name, s)
		}
		noAction(t, r)
		if rest, bySub := SubtitleExplained(c.f, c.obs); len(bySub) != 0 || len(rest) != len(c.obs) {
			t.Errorf("%s: split into %d and %d", c.name, len(rest), len(bySub))
		}
	}
}

// Without a direct playback nothing is set apart: the newest track that was
// named is the one the finding is about, as before. Beside a direct playback
// every conversion is explained by its own track, and the newest wins too.
func TestTheNewestNamedTrackWinsWithAndWithoutADirectPlayback(t *testing.T) {
	f := subFile(Subtitle{Index: 2, Codec: "ass", Language: "ukr"}, Subtitle{Index: 3, Codec: "ass", Language: "eng"})
	older := had(seen("Transcode", "1.0", day, subtitleReason), 2)
	newer := had(seen("Transcode", "1.0", day.Add(time.Hour), subtitleReason), 3)
	off := selected(seen("DirectPlay", "1.0", day.Add(2*time.Hour)), SelectionOff)
	for _, c := range []struct {
		name        string
		obs         []Observation
		rest, bySub int
		first       string
	}{
		{"no direct playback", []Observation{newer, older}, 2, 0, "observed_not_direct"},
		{"a direct playback", []Observation{off, newer, older}, 1, 2, "observed_direct_but_subtitle"},
	} {
		if rest, bySub := SubtitleExplained(f, c.obs); len(rest) != c.rest || len(bySub) != c.bySub {
			t.Errorf("%s: split into %d and %d", c.name, len(rest), len(bySub))
		}
		r := one(f, c.obs...)
		if s, _ := subOf(r); s.Action != ActionMakeSRTSidecar || s.SubtitleTrack == nil || s.SubtitleTrack.Index != 3 ||
			r.Findings[0].Code != c.first || r.Verdict != NoDirectPlay {
			t.Errorf("%s: %s %+v", c.name, r.Verdict, r.Findings)
		}
	}
}

// Whatever the rules or the server's answer said before, the sidecar is offered
// once, for the track that was on, the finding in front agrees with it, and
// every other fix is withdrawn.
func TestAConversionForOneSubtitleTrackOverridesTheForecast(t *testing.T) {
	f := subFile(Subtitle{Index: 3, Codec: "ass", Language: "ukr", Default: true}, Subtitle{Index: 4, Codec: "subrip", Language: "eng"})
	direct := had(seen("DirectPlay", "1.0", day.Add(time.Minute)), 4)
	conv := had(seen("Transcode", "1.0", day, subtitleReason), 3)
	named := []Forecast{answer("transcode", HDRNone, subtitleReason)}
	plays := []Forecast{answer("play", HDRNone)}
	boxed := f
	boxed.Container = "avi"
	for name, r := range map[string]Result{
		"the rules burn it in":             judged(f, subDev, nil, direct, conv),
		"the rules and the answer":         judged(f, subDev, named, direct, conv),
		"the answer alone":                 judged(f, dev, named, direct, conv),
		"the rules refuse the file type":   judged(boxed, dev, nil, direct, conv),
		"the answer says it plays":         judged(f, dev, plays, direct, conv),
		"the answer contradicts the rules": judged(f, subDev, plays, direct, conv),
	} {
		if r.Verdict != NoDirectPlay || r.Provenance.Tier != TierObservedThisFile {
			t.Errorf("%s: %s %+v", name, r.Verdict, r.Findings)
			continue
		}
		firstFindingAgrees(t, name, r)
		n := 0
		for _, x := range r.Findings {
			switch {
			case x.Code == FindingSubtitleBurnIn:
				n++
				if x.Action != ActionMakeSRTSidecar || x.SubtitleTrack == nil || x.SubtitleTrack.Index != 3 {
					t.Errorf("%s: %+v", name, x)
				}
			case x.Action != "" || x.Remedy != RemedyNone:
				t.Errorf("%s: another fix is proposed: %+v", name, x)
			}
		}
		if n != 1 {
			t.Errorf("%s: %d subtitle findings", name, n)
		}
	}
}
