package diagnose

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/dovi"
)

func TestChoose(t *testing.T) {
	analysed := func(loss, reason string) Result {
		res, _ := Report([]File{p7file("p7")}, dev)
		ApplyAnalyses(res, func(File) (Analysed, bool) { return Analysed{loss, reason}, true })
		return res[0]
	}
	noP5 := dev
	noP5.DVProfiles = []int{8}
	hdr10plus := dev
	hdr10plus.RefusedRangeTypes = []string{"HDR10Plus"}
	bothHDR := dev
	bothHDR.RefusedRangeTypes = []string{"HDR10Plus", "HDR10"}
	seen := func() Result {
		f := p7file("seen")
		p := dev
		p.MatchClients = []string{"App"}
		res, _ := Report([]File{f}, p, Observation{Client: "App", ClientVersion: "1", ItemID: f.ItemID,
			SourceID: f.SourceID, Method: "DirectPlay", LastSeen: time.Now()})
		return res[0]
	}
	p7truehd := p7file("p7truehd")
	p7truehd.Audio = []Audio{{Codec: "truehd", Default: true}}
	adviceAndP7 := p7file("both")
	adviceAndP7.Audio = []Audio{{Codec: "truehd", Default: true}, {Codec: "ac3"}}

	keep := &Route{Class: RouteKeep, Words: WordsKeep}
	cases := []struct {
		name      string
		r         Result
		rec       string // class
		action    string
		alt       *Route // nil: none; only Class, Action and Finding are compared unless Words is set
		also      []string
		wordsHave string
		lossHave  string
	}{
		{name: "plays directly", r: Diagnose(file(Video{Codec: "hevc"}, Audio{Codec: "eac3"}), dev),
			rec: RouteNone, wordsHave: "nothing to do"},
		{name: "plays with reduced quality", r: Diagnose(file(Video{Codec: "hevc", DVProfile: 8, DVCompatID: 1}, Audio{Codec: "ac3"}),
			Profile{ID: "t", Name: "t", Tier: 4, Source: "s", Containers: []string{"mkv"}, VideoCodecs: []string{"hevc"},
				AudioCodecs: []string{"ac3"}, DVBaseLayerFallback: true}),
			rec: RouteNone, wordsHave: "plays without conversion"},
		{name: "advice only", r: Diagnose(file(Video{Codec: "hevc"}, Audio{Codec: "truehd", Default: true}, Audio{Codec: "ac3"}), dev),
			rec: RouteAdvice, alt: keep, wordsHave: "Choose the compatible track"},
		{name: "profile 7 not analysed", r: Diagnose(p7file("p7"), dev),
			rec: RouteNeedsAnalysis, action: "dv_p7_to_p81", alt: keep, wordsHave: "Which one this file has"},
		{name: "profile 7 MEL", r: analysed(dovi.LossNone, "minimal layer"),
			rec: RouteLossless, action: "dv_p7_to_p81", alt: keep, wordsHave: "minimal layer"},
		{name: "profile 7 FEL", r: analysed(dovi.LossPicture, "full layer"),
			rec: RouteLossy, action: "dv_p7_to_p81", alt: keep, wordsHave: "full layer", lossHave: "would drop that data"},
		{name: "HDR10+", r: Diagnose(file(Video{Codec: "hevc", Range: "HDR10Plus"}, Audio{Codec: "ac3"}), hdr10plus),
			rec: RouteLossless, action: ActionHDR10PlusToHDR10, alt: keep, wordsHave: "HDR10 static metadata stays"},
		{name: "HDR10+ where HDR10 is refused too", r: Diagnose(file(Video{Codec: "hevc", Range: "HDR10Plus"}, Audio{Codec: "ac3"}), bothHDR),
			rec: RouteKeep, wordsHave: WordsKeep},
		{name: "profile 5 report only", r: Diagnose(file(Video{Codec: "hevc", DVProfile: 5}, Audio{Codec: "ac3"}), noP5),
			rec: RouteKeep, wordsHave: WordsKeep},
		// E3: a Matroska file whose only problem is a TrueHD track gets the
		// added E-AC-3 track (an additive route), with keep as its alternative.
		{name: "audio codec alone is the added track", r: Diagnose(file(Video{Codec: "hevc"}, Audio{Codec: "truehd"}), dev),
			rec: RouteAdditive, action: ActionAddAudioTrack, alt: keep, wordsHave: "the original track stays"},
		{name: "profile 7 and an unplayable audio codec", r: Diagnose(p7truehd, dev),
			rec: RouteNeedsAnalysis, action: "dv_p7_to_p81", alt: keep, also: []string{"audio_codec"}},
		// Two problems: the advice for the audio and the profile 7 fix are never
		// alternatives to each other, so the fix stays under also.
		{name: "advice and profile 7", r: Diagnose(adviceAndP7, dev),
			rec: RouteAdvice, alt: keep, also: []string{FindingDVProfile7}},
		{name: "remedy withdrawn by observed direct play", r: seen(),
			rec: RouteKeep, wordsHave: "until it is known"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Choose(tc.r)
			if c.Recommended.Class != tc.rec || c.Recommended.Action != tc.action {
				t.Fatalf("recommended %+v, want class %s action %q", c.Recommended, tc.rec, tc.action)
			}
			if !strings.Contains(c.Recommended.Words, tc.wordsHave) {
				t.Fatalf("words %q, want them to say %q", c.Recommended.Words, tc.wordsHave)
			}
			if !strings.Contains(c.Recommended.Loss, tc.lossHave) || (tc.lossHave == "" && c.Recommended.Loss != "") {
				t.Fatalf("loss %q, want %q", c.Recommended.Loss, tc.lossHave)
			}
			switch {
			case tc.alt == nil && c.Alternative != nil:
				t.Fatalf("alternative %+v, want none", c.Alternative)
			case tc.alt != nil && c.Alternative == nil:
				t.Fatalf("no alternative, want %+v", tc.alt)
			case tc.alt != nil:
				a := *c.Alternative
				if a.Class != tc.alt.Class || a.Action != tc.alt.Action || a.Finding != tc.alt.Finding ||
					(tc.alt.Words != "" && a.Words != tc.alt.Words) {
					t.Fatalf("alternative %+v, want %+v", a, *tc.alt)
				}
			}
			if !reflect.DeepEqual(c.Also, tc.also) {
				t.Fatalf("also %v, want %v", c.Also, tc.also)
			}
			if c.Recommended.Class != RouteKeep && c.Recommended.Class != RouteNone && c.Recommended.Finding == "" {
				t.Fatalf("a route of a finding names it: %+v", c.Recommended)
			}
		})
	}
}

// The audio track is never the alternative to a profile 7 conversion: it is
// another problem, listed in also.
func TestChooseNeverOffersAnotherFindingAsTheAlternative(t *testing.T) {
	f := p7file("x")
	f.Audio = []Audio{{Codec: "truehd", Default: true}}
	c := Choose(Diagnose(f, dev))
	if c.Alternative == nil || c.Alternative.Finding == "audio_codec" || c.Alternative.Class != RouteKeep {
		t.Fatalf("alternative %+v", c.Alternative)
	}
}

// No choice offers another finding's route as its alternative, nor lists the
// finding its own recommended route rests on under also.
func TestChooseAlternativeIsAlwaysTheSameProblem(t *testing.T) {
	both := p7file("both")
	both.Audio = []Audio{{Codec: "truehd", Default: true}, {Codec: "ac3"}}
	p7truehd := p7file("p7truehd")
	p7truehd.Audio = []Audio{{Codec: "truehd", Default: true}}
	for _, f := range []File{both, p7truehd, p7file("p7"), tsFile(Video{Codec: "h264"}, Audio{Codec: "aac"})} {
		r := Diagnose(f, dev)
		for _, c := range []Choice{Choose(r), ChooseFix(r)} {
			if a := c.Alternative; a != nil && a.Finding != "" && a.Finding != c.Recommended.Finding {
				t.Errorf("%s: alternative %+v rests on another finding than %+v", f.Title, *a, c.Recommended)
			}
			for _, code := range c.Also {
				if code == c.Recommended.Finding {
					t.Errorf("%s: also lists the recommended route's own finding %s", f.Title, code)
				}
			}
		}
	}
}

// The choice a plan item carries is about the fix it runs: keep as the
// alternative, and the advice — another problem — under also. A file with no
// fix gets Choose's answer.
func TestChooseFix(t *testing.T) {
	both := p7file("both")
	both.Audio = []Audio{{Codec: "truehd", Default: true}, {Codec: "ac3"}}
	c := ChooseFix(Diagnose(both, dev))
	if c.Recommended.Finding != FindingDVProfile7 || c.Recommended.Action != "dv_p7_to_p81" || c.Alternative == nil ||
		c.Alternative.Class != RouteKeep || !reflect.DeepEqual(c.Also, []string{"audio_default_track"}) {
		t.Fatalf("%+v", c)
	}
	r := Diagnose(file(Video{Codec: "hevc"}, Audio{Codec: "truehd", Default: true}, Audio{Codec: "ac3"}), dev)
	if !reflect.DeepEqual(ChooseFix(r), Choose(r)) {
		t.Fatalf("no fix: %+v", ChooseFix(r))
	}
	r = Diagnose(file(Video{Codec: "hevc"}, Audio{Codec: "eac3"}), dev)
	if ChooseFix(r).Recommended.Class != RouteNone {
		t.Fatalf("plays directly: %+v", ChooseFix(r))
	}
}

// A fix the general rules alone ask for is advice (RequireEvidence): the route
// is that advice, and the file keeps as the alternative.
func TestChooseFollowsRequireEvidence(t *testing.T) {
	res, _ := Report([]File{p7file("p7")}, dev)
	ApplyAnalyses(res, func(File) (Analysed, bool) { return Analysed{dovi.LossNone, "minimal"}, true })
	RequireEvidence(res)
	c := Choose(res[0])
	if c.Recommended.Class != RouteAdvice || c.Recommended.Words != ExplainStaticOnly || c.Alternative == nil ||
		c.Alternative.Class != RouteKeep || len(c.Also) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestChoiceJSON(t *testing.T) {
	b, _ := json.Marshal(Choose(Diagnose(file(Video{Codec: "hevc"}), dev)))
	if string(b) != `{"recommended":{"class":"none","words":"nothing to do"}}` {
		t.Fatalf("%s", b)
	}
	b, _ = json.Marshal(Choose(Diagnose(p7file("p7"), dev)))
	for _, k := range []string{`"recommended":{"class":"needs_analysis","action":"dv_p7_to_p81","finding":"dv_profile_7"`, `"alternative":{"class":"keep"`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("%s lacks %s", b, k)
		}
	}
}
