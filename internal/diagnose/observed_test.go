package diagnose

import (
	"testing"
	"time"
)

var day = time.Date(2026, 1, 2, 20, 0, 0, 0, time.UTC)

func seen(method string, version string, at time.Time, reasons ...string) Observation {
	return Observation{DeviceID: "d", Device: "box", Client: "App", ClientVersion: version,
		ItemID: "i", SourceID: "s", Method: method, VideoDirect: method != "Transcode", AudioDirect: true,
		Reasons: reasons, LastSeen: at}
}

func one(f File, obs ...Observation) Result {
	f.ItemID, f.SourceID = "i", "s"
	rs, _ := Report([]File{f}, dev, obs...)
	return rs[0]
}

var plain = file(Video{Codec: "hevc"}, Audio{Codec: "eac3", Default: true})
var p7 = file(Video{Codec: "hevc", DVProfile: 7, DVEnhancementLayer: true, DVCompatID: 6}, Audio{Codec: "ac3"})

func noAction(t *testing.T, r Result) {
	t.Helper()
	for _, f := range r.Findings {
		if f.Action != "" || f.Remedy != RemedyNone {
			t.Fatalf("an action survived a withdrawn verdict: %+v", f)
		}
	}
}

func TestObservedDirectPlayPromotesTheForecastToTier1(t *testing.T) {
	r := one(plain, seen("DirectPlay", "1.0", day))
	if r.Verdict != DirectPlay || r.Provenance.Tier != TierObservedThisFile || !r.Provenance.Verified || r.Provenance.CheckedOn != "2026-01-02" {
		t.Fatalf("%+v", r)
	}
}

func TestObservedFailureConfirmsAForecastAndKeepsItsRemedy(t *testing.T) {
	r := one(p7, seen("Transcode", "1.0", day, "VideoRangeTypeNotSupported"))
	if r.Verdict != NoDirectPlay || r.Provenance.Tier != TierObservedThisFile {
		t.Fatalf("%+v", r)
	}
	if f := codes(r)["dv_profile_7"]; f.Action != "dv_p7_to_p81" {
		t.Fatalf("the confirmed remedy was lost: %+v", r.Findings)
	}
	if _, ok := codes(r)["observed_not_direct"]; !ok {
		t.Fatalf("no evidence finding: %+v", r.Findings)
	}
}

func TestObservedPlayAgainstTheForecastWithdrawsEveryAction(t *testing.T) {
	r := one(p7, seen("DirectPlay", "1.0", day))
	if r.Verdict != Unknown || r.Findings[0].Code != "observed_plays_against_forecast" {
		t.Fatalf("%+v", r)
	}
	noAction(t, r)
}

func TestObservedFailureAgainstTheForecastIsUnknown(t *testing.T) {
	r := one(plain, seen("Transcode", "1.0", day, "VideoCodecNotSupported"))
	if r.Verdict != Unknown || r.Findings[0].Code != "observed_not_direct" {
		t.Fatalf("%+v", r)
	}
	noAction(t, r)
}

func TestMixedObservationsOnOneVersionAreAConflict(t *testing.T) {
	r := one(p7, seen("Transcode", "1.0", day), seen("DirectPlay", "1.0", day.Add(time.Hour)))
	if r.Verdict != Unknown || r.Findings[0].Code != "observed_conflict" {
		t.Fatalf("%+v", r)
	}
	noAction(t, r)
}

func TestOnlyTheNewestAppVersionCounts(t *testing.T) {
	r := one(plain, seen("Transcode", "0.9", day), seen("DirectPlay", "1.0", day.Add(48*time.Hour)))
	if r.Verdict != DirectPlay || r.Provenance.Tier != TierObservedThisFile || r.Provenance.ClientVersion != "1.0" {
		t.Fatalf("%+v", r)
	}
}

func TestObservationOfAnotherFileChangesNothing(t *testing.T) {
	o := seen("Transcode", "1.0", day)
	o.ItemID = "other"
	r := one(plain, o)
	if r.Verdict != DirectPlay || r.Provenance.Tier != TierCommunityProfile {
		t.Fatalf("%+v", r)
	}
}

func TestProfileClaimsOnlyItsOwnApp(t *testing.T) {
	p := dev
	p.MatchClients = []string{"App"}
	if !p.Describes(seen("DirectPlay", "1", day)) || p.Describes(Observation{Client: "Other"}) || dev.Describes(seen("DirectPlay", "1", day)) {
		t.Fatal("client matching is wrong")
	}
}

func TestSuggestForNeedsOneProfile(t *testing.T) {
	a := Profile{ID: "a", MatchClients: []string{"TV App"}}
	b := Profile{ID: "b", MatchClients: []string{"TV App"}}
	c := Profile{ID: "c", MatchClients: []string{"Other"}}
	if got := SuggestFor("TV App", []Profile{a, c}); got != "a" {
		t.Fatalf("one match: %q", got)
	}
	if got := SuggestFor("TV App", []Profile{a, b, c}); got != "" {
		t.Fatalf("two boxes run the app, no suggestion: %q", got)
	}
	if got := SuggestFor("Nobody", []Profile{a, c}); got != "" {
		t.Fatalf("no match: %q", got)
	}
}
