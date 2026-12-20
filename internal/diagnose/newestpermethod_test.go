package diagnose

import (
	"slices"
	"testing"
	"time"
)

const streamingLimit = "ContainerBitrateExceedsLimit"

func TestNewestPerMethodKeepsOneRowPerFilmAndMethod(t *testing.T) {
	later := day.Add(time.Hour)
	older := had(seen("Transcode", "1.0", day, subtitleReason), 3)
	newer := had(seen("Transcode", "1.0", later, "AudioCodecNotSupported"), 4)
	direct := selected(seen("DirectPlay", "1.0", day), SelectionOff)
	otherFilm, otherVersion, otherDevice, otherApp := older, older, older, older
	otherFilm.SourceID = "s2"
	otherVersion.ClientVersion = "0.9"
	otherDevice.DeviceID = "d2"
	otherApp.Client = "Another app"
	same := func(a, b Observation) bool {
		return a.DeviceID == b.DeviceID && a.Client == b.Client && a.ClientVersion == b.ClientVersion && a.SourceID == b.SourceID &&
			a.Method == b.Method && a.LastSeen.Equal(b.LastSeen) && slices.Equal(a.Reasons, b.Reasons)
	}
	for name, c := range map[string]struct{ obs, want []Observation }{
		"none":                       {nil, nil},
		"two selections":             {[]Observation{newer, older}, []Observation{newer}},
		"the older one listed first": {[]Observation{older, direct, newer}, []Observation{direct, newer}},
		"seen at the same time":      {[]Observation{older, older}, []Observation{older}},
		"all else apart": {[]Observation{newer, otherFilm, otherVersion, otherDevice, otherApp, older},
			[]Observation{newer, otherFilm, otherVersion, otherDevice, otherApp}},
	} {
		if got := NewestPerMethod(c.obs); !slices.EqualFunc(got, c.want, same) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, c.want)
		}
	}
}

// A film converted over the streaming limit and converted later, with another
// subtitle selection, for something else: the limit no longer stops it, so its
// advice goes, and the evidence line does not name it either. The first row may
// be one stored before the selection was kept.
func TestTheStreamingAdviceGoesWithTheNewestPlayback(t *testing.T) {
	later := day.Add(time.Hour)
	for name, capped := range map[string]Observation{
		"selection not known": seen("Transcode", "1.0", day, streamingLimit),
		"another track":       had(seen("Transcode", "1.0", day, streamingLimit), 3),
	} {
		if !HasBitrateCap(one(plain, capped)) {
			t.Fatalf("%s: the fixture has no streaming advice", name)
		}
		direct := had(seen("DirectPlay", "1.0", later), 4)
		if r := one(plain, direct, capped); HasBitrateCap(r) {
			t.Errorf("%s, then played directly: %+v", name, r.Findings)
		}
		conv := had(seen("Transcode", "1.0", later, "VideoCodecNotSupported"), 4)
		r := one(plain, conv, capped)
		if HasBitrateCap(r) {
			t.Errorf("%s, then converted for another reason: %+v", name, r.Findings)
		}
		rs := []Result{r}
		ExplainEvidence(rs, dev, nil, []Observation{conv, capped})
		if e := rs[0].Evidence; !slices.Equal(e.Reasons, []string{"video format not supported"}) {
			t.Errorf("%s: evidence %+v", name, e)
		}
		// The other way round the limit is what the server said last.
		conv.LastSeen, capped.LastSeen = day, later
		if r := one(plain, capped, conv); !HasBitrateCap(r) {
			t.Errorf("%s, the limit last: no advice: %+v", name, r.Findings)
		}
	}
}

// The remux must be the only fix needed: what counts is the newest conversion
// of the film by the player, whatever subtitles an older one had on.
func TestAnotherCauseIsReadFromTheNewestConversion(t *testing.T) {
	f := tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"})
	f.ItemID, f.SourceID = "i", "s"
	later := day.Add(time.Hour)
	both := had(seen("Transcode", "1.0", day, "ContainerNotSupported", "VideoRangeTypeNotSupported"), 3)
	alone := had(seen("Transcode", "1.0", later, "ContainerNotSupported"), 4)
	for name, c := range map[string]struct {
		obs   []Observation
		other bool
	}{
		"the file type alone last": {[]Observation{alone, both}, false},
		"the other reason last": {[]Observation{
			had(seen("Transcode", "1.0", later, "ContainerNotSupported", "VideoRangeTypeNotSupported"), 3),
			had(seen("Transcode", "1.0", day, "ContainerNotSupported"), 4)}, true},
	} {
		if got := OtherCause(FindingContainer, f, nil, c.obs); got != c.other {
			t.Errorf("%s: other cause %v, want %v", name, got, c.other)
		}
		rs := []Result{Diagnose(f, dev)}
		ApplyObservations(rs, c.obs)
		if want := map[bool]string{false: AnalysisRemux, true: ""}[c.other]; AnalysisKind(rs[0]) != want {
			t.Errorf("%s: report %+v", name, rs[0].Findings)
		}
	}
}

// A conversion of the same track for another reason besides keeps the
// contradiction, although a later one was for the subtitle alone: the subtitle
// rule reads every row, and the evidence line names every reason behind it.
func TestAnEarlierConversionForAnotherReasonKeepsTheConflict(t *testing.T) {
	f := subFile(Subtitle{Index: 3, Codec: "ass", Language: "ukr"}, Subtitle{Index: 4, Codec: "subrip", Language: "eng"})
	obs := []Observation{
		had(seen("Transcode", "1.0", day.Add(2*time.Hour), subtitleReason), 3),
		had(seen("Transcode", "1.0", day.Add(time.Hour), subtitleReason, "VideoCodecNotSupported"), 3),
		had(seen("DirectPlay", "1.0", day), 4),
	}
	r := one(f, obs...)
	if r.Verdict != Unknown || r.Findings[0].Code != "observed_conflict" {
		t.Fatalf("%s %+v", r.Verdict, r.Findings)
	}
	noAction(t, r)
	rs := []Result{r}
	ExplainEvidence(rs, dev, nil, obs)
	if e := rs[0].Evidence; len(e.Reasons) != 2 {
		t.Fatalf("evidence %+v", e)
	}
}

// A subtitle reason the server no longer gives offers nothing: track 3 was
// converted for subtitle and audio, then for audio alone.
func TestAnOlderSubtitleReasonOffersNoSidecar(t *testing.T) {
	f := subFile(Subtitle{Index: 3, Codec: "ass", Language: "ukr"})
	three := 3
	on := func(o Observation) Observation { o.Selection, o.SubtitleIndex = SelectionTrack, &three; return o }
	r := one(f, on(seen("Transcode", "1.0", day, "SubtitleCodecNotSupported", "AudioCodecNotSupported")),
		on(seen("Transcode", "1.0", day.Add(time.Minute), "AudioCodecNotSupported")))
	if s, ok := subOf(r); ok && s.Action != "" {
		t.Fatalf("%+v", r.Findings)
	}
}
