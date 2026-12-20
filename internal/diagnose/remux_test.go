package diagnose

import (
	"strings"
	"testing"
	"time"
)

func remuxOf(r Result) Finding { return codes(r)[FindingContainer] }

func tsFile(v Video, audio ...Audio) File {
	f := file(v, audio...)
	f.Container = "ts"
	return f
}

// The container finding is a lossless remux only when it is the one finding
// that stops direct play and the profile lists Matroska; otherwise it is
// report only and says why (E2).
func TestContainerFindingIsARemuxOnlyWhenItIsTheOneProblem(t *testing.T) {
	noMKV := dev
	noMKV.Containers = []string{"mp4"}
	notKnownAudio := dev
	notKnownAudio.NotKnown.AudioCodecs = []string{"dts"}
	for name, c := range map[string]struct {
		f       File
		p       Profile
		remedy  string
		explain string
	}{
		"only the file type":       {tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"}), dev, RemedyLossless, "bit for bit"},
		"a profile 7 file":         {tsFile(Video{Codec: "hevc", DVProfile: 7, DVCompatID: 6}, Audio{Codec: "aac"}), func() Profile { p := dev; p.DVProfiles = []int{8}; return p }(), RemedyReportOnly, "also stops direct play"},
		"degraded base layer only": {tsFile(Video{Codec: "hevc", DVProfile: 8, DVCompatID: 1}, Audio{Codec: "aac"}), func() Profile { p := dev; p.DVProfiles = nil; return p }(), RemedyLossless, "bit for bit"},
		"an unplayable audio":      {tsFile(Video{Codec: "h264"}, Audio{Codec: "mp2"}), dev, RemedyReportOnly, "(no audio track in a format this device plays"},
		"a default track advice":   {tsFile(Video{Codec: "h264"}, Audio{Codec: "mp2", Default: true}, Audio{Codec: "aac"}), dev, RemedyReportOnly, "also stops direct play"},
		"an unknown audio":         {tsFile(Video{Codec: "h264"}, Audio{Codec: "dts"}), notKnownAudio, RemedyReportOnly, "also stops direct play"},
		"an unplayable video":      {tsFile(Video{Codec: "av1"}, Audio{Codec: "aac"}), dev, RemedyReportOnly, "video codec av1"},
		"no Matroska on the list":  {tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"}), noMKV, RemedyReportOnly, "does not list Matroska"},
	} {
		r := Diagnose(c.f, c.p)
		f, ok := codes(r)[FindingContainer]
		if !ok || f.Remedy != c.remedy || !strings.Contains(f.Explain, c.explain) {
			t.Errorf("%s: %+v", name, r.Findings)
			continue
		}
		lossless := c.remedy == RemedyLossless
		if (f.Action == ActionRemuxContainer) != lossless || (AnalysisKind(r) == AnalysisRemux) != lossless || !FixFinding(f, r.File) {
			t.Errorf("%s: action %q, kind %q", name, f.Action, AnalysisKind(r))
		}
		if r.Verdict != NoDirectPlay && r.Verdict != Unknown {
			t.Errorf("%s: verdict %s", name, r.Verdict)
		}
	}
}

// The server's choice for a remux file is the lossless remux with keep as the
// alternative; a report-only container finding is never a route.
func TestTheRemuxIsTheRecommendedRoute(t *testing.T) {
	c := Choose(Diagnose(tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"}), dev))
	if c.Recommended.Class != RouteLossless || c.Recommended.Action != ActionRemuxContainer ||
		c.Recommended.Finding != FindingContainer || c.Alternative == nil || c.Alternative.Class != RouteKeep || len(c.Also) != 0 {
		t.Fatalf("%+v", c)
	}
	c = Choose(Diagnose(tsFile(Video{Codec: "av1"}, Audio{Codec: "aac"}), dev))
	if c.Recommended.Class != RouteKeep || c.Alternative != nil {
		t.Fatalf("report only: %+v", c)
	}
}

// Evidence that the file plays directly withdraws the remux like any fix.
func TestObservedDirectPlayWithdrawsTheRemux(t *testing.T) {
	f := tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"})
	f.ItemID, f.SourceID, f.Size = "i", "s", 10
	rs := []Result{Diagnose(f, dev)}
	ApplyForecasts(rs, []Forecast{{ForecastKey: ForecastKey{ItemID: "i", SourceID: "s", FileSize: 10}, DirectPlay: true}})
	if AnalysisKind(rs[0]) != "" {
		t.Fatalf("%+v", rs[0].Findings)
	}
}

// A current answer that names the file type alone keeps the remux; one that
// names another reason too, or only another, makes it report only and names
// that reason — never advice, which the page would read as "no conversion
// needed": the copy would still not play directly. The evidence check at fix
// time (OtherCause) says the same.
func TestTheRemuxNeedsTheFileTypeAsTheOnlyReason(t *testing.T) {
	f := tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"})
	f.ItemID, f.SourceID, f.Size = "i", "s", 10
	key := ForecastKey{ItemID: "i", SourceID: "s", FileSize: 10}
	for name, c := range map[string]struct {
		fc   []Forecast
		kind string
	}{
		"file type alone":            {[]Forecast{{ForecastKey: key, Transcode: true, Reasons: []string{"ContainerNotSupported"}}}, AnalysisRemux},
		"file type and audio":        {[]Forecast{{ForecastKey: key, Transcode: true, Reasons: []string{"ContainerNotSupported", "AudioCodecNotSupported"}}}, ""},
		"two players, one with more": {[]Forecast{{ForecastKey: key, Transcode: true, Reasons: []string{"ContainerNotSupported"}}, {ForecastKey: func() ForecastKey { k := key; k.PlayerID = "b"; return k }(), Transcode: true, Reasons: []string{"ContainerNotSupported", "VideoLevelNotSupported"}}}, ""},
	} {
		rs := []Result{Diagnose(f, dev)}
		ApplyForecasts(rs, c.fc)
		if AnalysisKind(rs[0]) != c.kind {
			t.Errorf("%s: %+v", name, rs[0].Findings)
		}
		if x := remuxOf(rs[0]); c.kind == "" && (x.Remedy != RemedyReportOnly || !strings.Contains(x.Explain, "names another reason") ||
			Choose(rs[0]).Recommended.Class != RouteKeep) {
			t.Errorf("%s: %+v %+v", name, x, Choose(rs[0]))
		}
		if other := OtherCause(FindingContainer, f, c.fc, nil); other != (c.kind == "") {
			t.Errorf("%s: other cause %v", name, other)
		}
		if _, supports := ForecastsOn(FindingContainer, f, c.fc); supports != (c.kind != "") {
			t.Errorf("%s: supports %v", name, supports)
		}
	}
	// The other fixes keep the rule they had: their cause named among others still supports them.
	if OtherCause(FindingDVProfile7, f, []Forecast{{ForecastKey: key, Transcode: true, Reasons: []string{"VideoRangeTypeNotSupported", "AudioCodecNotSupported"}}}, nil) {
		t.Fatal("profile 7 held to the remux's rule")
	}
}

// OfferRemux is the one gate between a stored report and everything that
// reads it: a remux finding stays only while the remux is on, the finding was
// made by rules that check the container is the only stop, and no current
// analysis refused the file. Otherwise it is report only, says why, and is
// neither a route, an analysis to wait for nor a fix.
func TestOfferRemux(t *testing.T) {
	ts := tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"})
	ts.SourceID = "s"
	// A report made before the remux existed: same remedy and action, the old
	// text, and a second blocker no rule weighed.
	before := Diagnose(ts, dev)
	before.Findings[0] = Finding{Code: FindingContainer, Reason: "container ts is not played by this device",
		Remedy: RemedyLossless, Action: ActionRemuxContainer, Explain: explainRemuxBefore}
	refused := func(File) string {
		return "stream 2 is a mov_text subtitle, not known to be carried into Matroska by copy"
	}
	for name, c := range map[string]struct {
		r       Result
		now     RemuxNow
		explain string // "" = the remux stays
	}{
		"on, nothing against it":   {Diagnose(ts, dev), RemuxNow{On: true}, ""},
		"on, analysis can remux":   {Diagnose(ts, dev), RemuxNow{On: true, Refusal: func(File) string { return "" }}, ""},
		"off":                      {Diagnose(ts, dev), RemuxNow{}, ExplainRemuxOff},
		"on, analysis refused":     {Diagnose(ts, dev), RemuxNow{On: true, Refusal: refused}, "mov_text"},
		"a report made before":     {before, RemuxNow{On: true}, ExplainRemuxOldReport},
		"a report made before off": {before, RemuxNow{}, ExplainRemuxOldReport},
	} {
		rs := []Result{c.r}
		rs[0].Findings = append([]Finding(nil), c.r.Findings...)
		OfferRemux(rs, c.now)
		f, ch := remuxOf(rs[0]), Choose(rs[0])
		if c.explain == "" {
			if f.Remedy != RemedyLossless || AnalysisKind(rs[0]) != AnalysisRemux || ch.Recommended.Action != ActionRemuxContainer {
				t.Errorf("%s: %+v %+v", name, f, ch)
			}
			continue
		}
		if f.Remedy != RemedyReportOnly || f.Action != "" || !strings.Contains(f.Explain, c.explain) ||
			AnalysisKind(rs[0]) != "" || ch.Recommended.Class != RouteKeep || ch.Alternative != nil {
			t.Errorf("%s: %+v %+v", name, f, ch)
		}
	}
	// A profile 7 file in a container the old rules called a remux: the gate
	// gives the profile 7 analysis back.
	p7 := p7file("p7")
	p7.Container = "ts"
	r := Diagnose(p7, dev)
	for i := range r.Findings {
		if r.Findings[i].Code == FindingContainer {
			r.Findings[i] = Finding{Code: FindingContainer, Remedy: RemedyLossless, Action: ActionRemuxContainer, Explain: explainRemuxBefore}
		}
	}
	if AnalysisKind(r) != AnalysisRemux {
		t.Fatalf("the old finding should look like a remux before the gate: %q", AnalysisKind(r))
	}
	rs := []Result{r}
	OfferRemux(rs, RemuxNow{On: true})
	if AnalysisKind(rs[0]) != AnalysisDVProfile7 {
		t.Fatalf("after the gate: %q", AnalysisKind(rs[0]))
	}
}

// A current answer that names the file type keeps the remux; one that gives
// another reason, or none, makes it report only.
func TestForecastReasonsDecideTheRemux(t *testing.T) {
	f := tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"})
	f.ItemID, f.SourceID, f.Size = "i", "s", 10
	for reason, kind := range map[string]string{"ContainerNotSupported": AnalysisRemux, "VideoLevelNotSupported": "", "": ""} {
		rs := []Result{Diagnose(f, dev)}
		var reasons []string
		if reason != "" {
			reasons = []string{reason}
		}
		ApplyForecasts(rs, []Forecast{{ForecastKey: ForecastKey{ItemID: "i", SourceID: "s", FileSize: 10},
			Transcode: true, Reasons: reasons}})
		if AnalysisKind(rs[0]) != kind {
			t.Errorf("%s: %+v", reason, rs[0].Findings)
		}
		if x := remuxOf(rs[0]); kind == "" && x.Remedy != RemedyReportOnly {
			t.Errorf("%s: %+v", reason, x)
		}
		if _, supports := ForecastsOn(FindingContainer, f, []Forecast{{ForecastKey: ForecastKey{ItemID: "i", SourceID: "s", FileSize: 10},
			Transcode: true, Reasons: []string{reason}}}); supports != (kind != "") {
			t.Errorf("%s: supports %v", reason, supports)
		}
	}
}

// Observed playback is evidence for the remux's single-cause rule as an
// answer is, forecasts on or off: a playback under the newest app version
// that names another reason makes the remux report only in the report and
// at fix time (OtherCause); one under an older app version is stale.
func TestObservedReasonsDecideTheRemux(t *testing.T) {
	f := tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"})
	f.ItemID, f.SourceID, f.Size = "i", "s", 10
	seen := func(version string, day int, reasons ...string) Observation {
		return Observation{ItemID: "i", SourceID: "s", ClientVersion: version, Method: "Transcode", Reasons: reasons,
			LastSeen: time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC)}
	}
	for name, c := range map[string]struct {
		obs  []Observation
		kind string
	}{
		"the file type alone":   {[]Observation{seen("2", 2, "ContainerNotSupported")}, AnalysisRemux},
		"no reason given":       {[]Observation{seen("2", 2)}, AnalysisRemux},
		"audio too":             {[]Observation{seen("2", 2, "ContainerNotSupported", "AudioCodecNotSupported")}, ""},
		"audio on an older app": {[]Observation{seen("1", 1, "AudioCodecNotSupported"), seen("2", 2, "ContainerNotSupported")}, AnalysisRemux},
	} {
		rs := []Result{Diagnose(f, dev)}
		ApplyObservations(rs, c.obs)
		if AnalysisKind(rs[0]) != c.kind {
			t.Errorf("%s: %+v", name, rs[0].Findings)
		}
		if x := remuxOf(rs[0]); c.kind == "" && (x.Remedy != RemedyReportOnly || !strings.Contains(x.Explain, "audio format not supported")) {
			t.Errorf("%s: %+v", name, x)
		}
		if other := OtherCause(FindingContainer, f, nil, c.obs); other != (c.kind == "") {
			t.Errorf("%s: other cause %v", name, other)
		}
	}
}

// The single-cause rule reads each player by its own newest app version: a
// newer app on another player never hides a player's current playback that
// names another reason, while an older version of the same player stays
// stale. The report (ApplyObservations) and the fix check (OtherCause) agree.
func TestOtherCauseJudgesEachPlayerByItsOwnVersion(t *testing.T) {
	f := tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"})
	f.ItemID, f.SourceID, f.Size = "i", "s", 10
	seen := func(device, client, version string, day int, reasons ...string) Observation {
		return Observation{ItemID: "i", SourceID: "s", DeviceID: device, Client: client, ClientVersion: version,
			Method: "Transcode", Reasons: reasons, LastSeen: time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC)}
	}
	for name, c := range map[string]struct {
		obs   []Observation
		other bool
	}{
		"another player on a newer app hides nothing": {[]Observation{
			seen("living-room", "Example TV", "1.0", 1, "ContainerNotSupported", "VideoRangeTypeNotSupported"),
			seen("bedroom", "Example Box", "5.0", 2, "ContainerNotSupported")}, true},
		"the same app on another device is another player": {[]Observation{
			seen("living-room", "Example TV", "1.0", 1, "ContainerNotSupported", "VideoRangeTypeNotSupported"),
			seen("bedroom", "Example TV", "2.0", 2, "ContainerNotSupported")}, true},
		"the same player's older app is stale": {[]Observation{
			seen("living-room", "Example TV", "1.0", 1, "ContainerNotSupported", "VideoRangeTypeNotSupported"),
			seen("living-room", "Example TV", "2.0", 2, "ContainerNotSupported")}, false},
		"two players, the file type alone": {[]Observation{
			seen("living-room", "Example TV", "1.0", 1, "ContainerNotSupported"),
			seen("bedroom", "Example Box", "5.0", 2, "ContainerNotSupported")}, false},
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
