package diagnose

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// audioDev is the E3 test profile: AAC, AC-3 and E-AC-3 are played, DTS and
// TrueHD are not; Matroska is a listed file type.
var audioDev = Profile{ID: "a", Name: "audio test device", Tier: TierCommunityProfile, Source: "test",
	Containers: []string{"mkv", "mp4"}, VideoCodecs: []string{"h264", "hevc"},
	DVProfiles: []int{8}, AudioCodecs: []string{"aac", "ac3", "eac3"}}

func audioOf(r Result) Finding { return codes(r)[FindingAudioCodec] }

// The audio_codec finding offers the added track only when it is the file's
// one stop, the profile lists E-AC-3 and Matroska, the file is Matroska and
// the judged track is DTS or TrueHD; otherwise it is report only and names
// the one reason (E3, "which findings").
func TestAudioFindingIsAnAddedTrackOnlyWhenItIsTheOneProblem(t *testing.T) {
	noEAC3 := audioDev
	noEAC3.AudioCodecs = []string{"aac", "ac3"}
	eac3NotKnown := noEAC3
	eac3NotKnown.NotKnown.AudioCodecs = []string{"eac3"}
	noMKV := audioDev
	noMKV.Containers = []string{"mp4", "ts"}
	ts := func(a ...Audio) File { f := file(Video{Codec: "h264"}, a...); f.Container = "ts"; return f }
	mp4 := func(a ...Audio) File { f := file(Video{Codec: "h264"}, a...); f.Container = "mp4"; return f }
	p7 := file(Video{Codec: "hevc", DVProfile: 7, DVEnhancementLayer: true, DVCompatID: 6}, Audio{Codec: "dts", Default: true})
	for name, c := range map[string]struct {
		f       File
		p       Profile
		offered bool
		explain string
	}{
		"Matroska and DTS 5.1":         {file(Video{Codec: "h264"}, Audio{Codec: "dts", Channels: 6, Default: true}), audioDev, true, "made from the DTS track"},
		"Matroska and TrueHD":          {file(Video{Codec: "hevc"}, Audio{Codec: "truehd", Channels: 8}), audioDev, true, "made from the TrueHD track"},
		"the default track is judged":  {file(Video{Codec: "h264"}, Audio{Codec: "flac"}, Audio{Codec: "dts", Default: true}), audioDev, true, "DTS"},
		"FLAC only":                    {file(Video{Codec: "h264"}, Audio{Codec: "flac"}), audioDev, false, "FLAC track is not proved"},
		"an MPEG-TS file with DTS":     {ts(Audio{Codec: "dts"}), audioDev, false, "another problem too (container ts"},
		"no E-AC-3 on the profile":     {file(Video{Codec: "h264"}, Audio{Codec: "dts"}), noEAC3, false, "does not list E-AC-3"},
		"E-AC-3 not known":             {file(Video{Codec: "h264"}, Audio{Codec: "dts"}), eac3NotKnown, false, "does not list E-AC-3"},
		"no Matroska on the profile":   {mp4(Audio{Codec: "dts"}), noMKV, false, "does not list Matroska"},
		"an MP4 file the device plays": {mp4(Audio{Codec: "truehd"}), audioDev, false, "only to a Matroska (.mkv) file"},
		"a profile 7 file":             {p7, audioDev, false, "also stops direct play"},
	} {
		r := Diagnose(c.f, c.p)
		f, ok := codes(r)[FindingAudioCodec]
		if !ok || !strings.Contains(f.Explain, c.explain) {
			t.Errorf("%s: %+v", name, r.Findings)
			continue
		}
		wantRemedy, wantAction, wantKind := RemedyReportOnly, "", ""
		if c.offered {
			wantRemedy, wantAction, wantKind = RemedyAdditive, ActionAddAudioTrack, AnalysisAudio
		}
		if f.Remedy != wantRemedy || f.Action != wantAction || !FixFinding(f, r.File) {
			t.Errorf("%s: %+v", name, f)
		}
		if name != "a profile 7 file" && AnalysisKind(r) != wantKind {
			t.Errorf("%s: analysis kind %q, want %q", name, AnalysisKind(r), wantKind)
		}
		if r.Verdict != NoDirectPlay {
			t.Errorf("%s: verdict %s", name, r.Verdict)
		}
	}
}

// A profile 7 file with an unplayable DTS track gets the profile 7 fix; the
// audio finding stays report only and under also.
func TestProfile7KeepsItsFixBesideTheAudio(t *testing.T) {
	r := Diagnose(file(Video{Codec: "hevc", DVProfile: 7, DVEnhancementLayer: true, DVCompatID: 6}, Audio{Codec: "dts"}), audioDev)
	if AnalysisKind(r) != AnalysisDVProfile7 || audioOf(r).Remedy != RemedyReportOnly {
		t.Fatalf("%+v", r.Findings)
	}
	c := ChooseFix(r)
	if c.Recommended.Action != "dv_p7_to_p81" || !reflect.DeepEqual(c.Also, []string{FindingAudioCodec}) {
		t.Fatalf("%+v", c)
	}
}

// The gate: off, a report made before this version, a refusal; on and
// unrefused it keeps the offer. Another finding is never touched.
func TestAudioGate(t *testing.T) {
	offered := Diagnose(file(Video{Codec: "h264"}, Audio{Codec: "dts"}), audioDev)
	old := offered
	old.Findings = []Finding{{Code: FindingAudioCodec, Reason: "no audio track", Remedy: RemedyAdditive,
		Action: ActionAddAudioTrack, Explain: explainAudioBefore}}
	refuse := func(File) string { return ExplainAudioNotApproved }
	for name, c := range map[string]struct {
		r       Result
		on      bool
		refusal func(File) string
		explain string
	}{
		"on":                   {offered, true, nil, ""},
		"off":                  {offered, false, nil, ExplainAudioOff},
		"old report":           {old, true, nil, ExplainAudioOldReport},
		"old report off":       {old, false, nil, ExplainAudioOldReport},
		"not approved":         {offered, true, refuse, ExplainAudioNotApproved},
		"off and not approved": {offered, false, refuse, ExplainAudioOff},
	} {
		rs := []Result{c.r}
		rs[0].Findings = append([]Finding(nil), c.r.Findings...)
		OfferFixes(rs, []Gate{AudioGate(c.on, c.refusal)})
		f := audioOf(rs[0])
		if c.explain == "" {
			if f.Remedy != RemedyAdditive || AnalysisKind(rs[0]) != AnalysisAudio {
				t.Errorf("%s: %+v", name, f)
			}
			continue
		}
		if f.Remedy != RemedyReportOnly || f.Action != "" || f.Explain != c.explain || AnalysisKind(rs[0]) != "" {
			t.Errorf("%s: %+v", name, f)
		}
	}
	// The remux's and HDR10+'s findings are never the audio gate's.
	rs := []Result{Diagnose(tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"}), dev)}
	OfferFixes(rs, []Gate{AudioGate(false, nil)})
	if remuxOf(rs[0]).Remedy != RemedyLossless {
		t.Fatalf("%+v", rs[0].Findings)
	}
	if got := ExplainAudioRefused("a cover image"); !strings.Contains(got, "a cover image. This version") {
		t.Fatal(got)
	}
}

// A current answer that names the audio format alone keeps the added track;
// one that gives another reason too, or none, makes it report only (the one
// evidence rule the remux follows).
func TestForecastReasonsDecideTheAddedTrack(t *testing.T) {
	f := file(Video{Codec: "h264"}, Audio{Codec: "dts"})
	f.ItemID, f.SourceID, f.Size = "i", "s", 10
	key := ForecastKey{ItemID: "i", SourceID: "s", FileSize: 10}
	for name, c := range map[string]struct {
		reasons []string
		kind    string
		explain string
	}{
		"the audio alone":    {[]string{"AudioCodecNotSupported"}, AnalysisAudio, ""},
		"the audio and more": {[]string{"AudioCodecNotSupported", "AudioChannelsNotSupported"}, "", "names another reason"},
		"another reason":     {[]string{"VideoLevelNotSupported"}, "", "names another reason"},
		"no reason":          {nil, "", "does not name the audio format"},
	} {
		fc := []Forecast{{ForecastKey: key, Transcode: true, Reasons: c.reasons}}
		rs := []Result{Diagnose(f, audioDev)}
		ApplyForecasts(rs, fc)
		if AnalysisKind(rs[0]) != c.kind {
			t.Errorf("%s: %+v", name, rs[0].Findings)
		}
		if x := audioOf(rs[0]); c.kind == "" && (x.Remedy != RemedyReportOnly || !strings.Contains(x.Explain, c.explain) ||
			!strings.Contains(x.Explain, "adding a compatible audio track")) {
			t.Errorf("%s: %+v", name, x)
		}
		if _, supports := ForecastsOn(FindingAudioCodec, f, fc); supports != (c.kind != "") {
			t.Errorf("%s: supports %v", name, supports)
		}
		if other := OtherCause(FindingAudioCodec, f, fc, nil); other != (c.kind == "" && len(c.reasons) > 0) {
			t.Errorf("%s: other cause %v", name, other)
		}
	}
}

// Observed playback that names another reason makes the added track report
// only, as it does the remux.
func TestObservedReasonsDecideTheAddedTrack(t *testing.T) {
	f := file(Video{Codec: "h264"}, Audio{Codec: "truehd"})
	f.ItemID, f.SourceID, f.Size = "i", "s", 10
	seen := func(reasons ...string) Observation {
		return Observation{ItemID: "i", SourceID: "s", ClientVersion: "2", Method: "Transcode", Reasons: reasons,
			LastSeen: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}
	}
	for name, c := range map[string]struct {
		obs  []Observation
		kind string
	}{
		"the audio alone": {[]Observation{seen("AudioCodecNotSupported")}, AnalysisAudio},
		"subtitles too":   {[]Observation{seen("AudioCodecNotSupported", "SubtitleCodecNotSupported")}, ""},
	} {
		rs := []Result{Diagnose(f, audioDev)}
		ApplyObservations(rs, c.obs)
		if AnalysisKind(rs[0]) != c.kind {
			t.Errorf("%s: %+v", name, rs[0].Findings)
		}
		if x := audioOf(rs[0]); c.kind == "" && (x.Remedy != RemedyReportOnly || !strings.Contains(x.Explain, "subtitle format not supported") ||
			!strings.HasPrefix(x.Explain, "Observed playback")) {
			t.Errorf("%s: %+v", name, x)
		}
		if other := OtherCause(FindingAudioCodec, f, nil, c.obs); other != (c.kind == "") {
			t.Errorf("%s: other cause %v", name, other)
		}
	}
}

func TestAPlaybackWithoutReasonsSaysByItsStreamsWhetherTheAudioStoppedIt(t *testing.T) {
	file := File{ItemID: "i", SourceID: "s"}
	for _, c := range []struct {
		name         string
		video, audio bool
		reasons      []string
		other        bool
	}{
		{name: "audio converted alone", video: true, audio: false, other: false},
		{name: "video converted", video: false, audio: false, other: true},
		{name: "audio played unchanged", video: true, audio: true, other: true},
		{name: "reasons given decide", video: false, audio: true, reasons: []string{"AudioCodecNotSupported"}, other: false},
	} {
		o := Observation{ItemID: "i", SourceID: "s", Method: "Transcode", VideoDirect: c.video, AudioDirect: c.audio, Reasons: c.reasons}
		if got := OtherCause(FindingAudioCodec, file, nil, []Observation{o}); got != c.other {
			t.Errorf("%s: other cause %v, want %v", c.name, got, c.other)
		}
		if OtherCause(FindingContainer, file, nil, []Observation{o}) && c.reasons == nil {
			t.Errorf("%s: the remux keeps its reasons-only rule", c.name)
		}
	}
}

// The added track's single-cause rule reads each player by its own newest app
// version too: another player's newer app never hides a current playback that
// names another reason; the same player's older app is stale.
func TestAudioOtherCauseJudgesEachPlayerByItsOwnVersion(t *testing.T) {
	f := File{ItemID: "i", SourceID: "s"}
	seen := func(device, client, version string, day int, reasons ...string) Observation {
		return Observation{ItemID: "i", SourceID: "s", DeviceID: device, Client: client, ClientVersion: version,
			Method: "Transcode", VideoDirect: true, Reasons: reasons, LastSeen: time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC)}
	}
	for name, c := range map[string]struct {
		obs   []Observation
		other bool
	}{
		"another player on a newer app hides nothing": {[]Observation{
			seen("living-room", "Example TV", "1.0", 1, "AudioCodecNotSupported", "SubtitleCodecNotSupported"),
			seen("bedroom", "Example Box", "5.0", 2, "AudioCodecNotSupported")}, true},
		"the same player's older app is stale": {[]Observation{
			seen("living-room", "Example TV", "1.0", 1, "AudioCodecNotSupported", "SubtitleCodecNotSupported"),
			seen("living-room", "Example TV", "2.0", 2, "AudioCodecNotSupported")}, false},
		"two players, the audio alone": {[]Observation{
			seen("living-room", "Example TV", "1.0", 1, "AudioCodecNotSupported"),
			seen("bedroom", "Example Box", "5.0", 2, "AudioCodecNotSupported")}, false},
	} {
		if got := OtherCause(FindingAudioCodec, f, nil, c.obs); got != c.other {
			t.Errorf("%s: other cause %v, want %v", name, got, c.other)
		}
	}
}
