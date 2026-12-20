package diagnose

import "testing"

var dev = Profile{ID: "t", Name: "test device", Tier: TierCommunityProfile, Source: "test",
	Containers: []string{"mkv", "mp4"}, VideoCodecs: []string{"h264", "hevc"},
	DVProfiles: []int{5, 8}, DVBaseLayerFallback: true, AudioCodecs: []string{"aac", "ac3", "eac3"}}

func file(v Video, audio ...Audio) File {
	return File{Title: "x", Container: "mkv", Video: &v, Audio: audio}
}
func codes(r Result) map[string]Finding {
	m := map[string]Finding{}
	for _, f := range r.Findings {
		m[f.Code] = f
	}
	return m
}

func TestPlainFilePlays(t *testing.T) {
	r := Diagnose(file(Video{Codec: "hevc"}, Audio{Codec: "eac3", Default: true}), dev)
	if r.Verdict != DirectPlay || len(r.Findings) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestProfile7NeedsAnalysisNotABlindConversion(t *testing.T) {
	r := Diagnose(file(Video{Codec: "hevc", DVProfile: 7, DVEnhancementLayer: true, DVCompatID: 6}, Audio{Codec: "ac3"}), dev)
	f, ok := codes(r)["dv_profile_7"]
	if r.Verdict != NoDirectPlay || !ok || f.Remedy != RemedyNeedsCheck || f.Action != "dv_p7_to_p81" {
		t.Fatalf("%+v", r)
	}
}

func TestProfile5IsReportOnly(t *testing.T) {
	p := dev
	p.DVProfiles = []int{8}
	r := Diagnose(file(Video{Codec: "hevc", DVProfile: 5}), p)
	if f := codes(r)["dv_profile_5"]; f.Remedy != RemedyReportOnly || f.Action != "" {
		t.Fatalf("%+v", r)
	}
}

func TestUnlistedDolbyVisionIsUnknownNotAGuess(t *testing.T) {
	p := dev
	p.DVProfiles, p.DVBaseLayerFallback = nil, false
	r := Diagnose(file(Video{Codec: "hevc", DVProfile: 8, DVCompatID: 1}), p)
	if r.Verdict != Unknown {
		t.Fatalf("want unknown, got %s", r.Verdict)
	}
	for _, f := range r.Findings {
		if f.Action != "" {
			t.Fatal("an unknown verdict must never carry an action")
		}
	}
}

func TestBaseLayerFallbackIsDegradedWithoutRemedy(t *testing.T) {
	p := dev
	p.DVProfiles = nil
	r := Diagnose(file(Video{Codec: "hevc", DVProfile: 8, DVCompatID: 1}), p)
	if r.Verdict != Degraded {
		t.Fatalf("%+v", r)
	}
}

func TestAudioAdviceBeforeConversion(t *testing.T) {
	r := Diagnose(file(Video{Codec: "hevc"}, Audio{Codec: "truehd", Default: true}, Audio{Codec: "ac3"}), dev)
	if f := codes(r)["audio_default_track"]; f.Remedy != RemedyAdvice {
		t.Fatalf("a compatible track exists: advice comes first, got %+v", r.Findings)
	}
	r = Diagnose(file(Video{Codec: "hevc"}, Audio{Codec: "truehd", Default: true}), dev)
	if f := codes(r)["audio_codec"]; f.Remedy != RemedyAdditive {
		t.Fatalf("%+v", r.Findings)
	}
}

// A container the device does not play is a remux only when nothing else
// stops direct play: beside a codec it cannot decode, a remux alone would not
// help, so both are report only (E2).
func TestContainerAndCodec(t *testing.T) {
	f := file(Video{Codec: "av1"})
	f.Container = "ts"
	c := codes(Diagnose(f, dev))
	if c["container"].Remedy != RemedyReportOnly || c["container"].Action != "" || c["video_codec"].Remedy != RemedyReportOnly {
		t.Fatalf("%+v", c)
	}
}

func TestEveryVerdictCarriesProvenance(t *testing.T) {
	r := Diagnose(file(Video{Codec: "hevc"}), dev)
	if r.Provenance.ProfileID != "t" || r.Provenance.Source == "" || r.Provenance.Tier != TierCommunityProfile {
		t.Fatalf("%+v", r.Provenance)
	}
}

func TestProfileValidation(t *testing.T) {
	if err := dev.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := dev
	bad.Source = ""
	if bad.Validate() == nil {
		t.Fatal("a profile without a source must be rejected")
	}
	bad = dev
	bad.Verified = true
	if bad.Validate() == nil {
		t.Fatal("verified without a date must be rejected")
	}
	for _, kind := range ServerKinds {
		ok := dev
		ok.Server = kind
		if err := ok.Validate(); err != nil {
			t.Fatalf("server %q: %v", kind, err)
		}
	}
	for _, kind := range []string{"Jellyfin", "kodi", " plex"} {
		bad = dev
		bad.Server = kind
		if bad.Validate() == nil {
			t.Fatalf("server %q must be rejected", kind)
		}
	}
}

// A profile that names its server is offered only for that kind; one that
// names none, for every kind.
func TestProfileOfferedForItsServerOnly(t *testing.T) {
	p := dev
	for _, kind := range ServerKinds {
		if !p.OfferedFor(kind) {
			t.Fatalf("no server: not offered for %s", kind)
		}
	}
	p.Server = "emby"
	if !p.OfferedFor("emby") || p.OfferedFor("jellyfin") || p.OfferedFor("plex") {
		t.Fatal("an Emby app profile must be offered only while Emby is connected")
	}
}

func TestReportPutsProblemsFirst(t *testing.T) {
	ok := file(Video{Codec: "hevc"})
	ok.Title = "A"
	bad := file(Video{Codec: "hevc", DVProfile: 7})
	bad.Title = "Z"
	res, sum := Report([]File{ok, bad}, dev)
	if res[0].File.Title != "Z" || sum.Files != 2 || sum.ByVerdict[string(NoDirectPlay)] != 1 {
		t.Fatalf("%+v %+v", res, sum)
	}
}

func TestUncheckedFormatIsUnknownAndCarriesNoAction(t *testing.T) {
	p := dev
	p.NotKnown.Containers, p.NotKnown.VideoCodecs = []string{"avi"}, []string{"mpeg4"}
	f := file(Video{Codec: "mpeg4"}, Audio{Codec: "ac3"})
	f.Container = "avi"
	r := Diagnose(f, p)
	if r.Verdict != Unknown || len(r.Findings) != 2 {
		t.Fatalf("%+v", r)
	}
	for _, fd := range r.Findings {
		if fd.Action != "" || fd.Remedy != RemedyNone {
			t.Fatal("unknown must never propose a change")
		}
	}
}

func TestDefiniteBlockerOutranksUnknown(t *testing.T) {
	p := dev
	p.NotKnown.AudioCodecs = []string{"truehd"}
	r := Diagnose(file(Video{Codec: "hevc", DVProfile: 7}, Audio{Codec: "truehd", Default: true}), p)
	if r.Verdict != NoDirectPlay {
		t.Fatalf("want will_not_direct_play, got %s", r.Verdict)
	}
}
