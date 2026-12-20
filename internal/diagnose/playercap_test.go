package diagnose

import (
	"strings"
	"testing"
	"time"
)

func TestBitrateOnly(t *testing.T) {
	for _, c := range []struct {
		reasons []string
		want    bool
	}{
		{nil, false},
		{[]string{"ContainerBitrateExceedsLimit"}, true},
		{[]string{"containerbitrateexceedslimit"}, true},
		// Decoder limits the device profile declares are not a streaming cap.
		{[]string{"VideoBitrateNotSupported", "AudioBitrateNotSupported"}, false},
		{[]string{"ContainerBitrateExceedsLimit", "VideoRangeTypeNotSupported"}, false},
		{[]string{"VideoRangeTypeNotSupported"}, false},
	} {
		if got := BitrateOnly(c.reasons); got != c.want {
			t.Errorf("BitrateOnly(%v) = %v", c.reasons, got)
		}
	}
}

// capFinding returns the result's cap finding and where it is.
func capFinding(t *testing.T, r Result) (Finding, int) {
	t.Helper()
	for i, f := range r.Findings {
		if f.Code == FindingPlayerBitrateCap {
			if f.Remedy != RemedyAdvice || !strings.Contains(f.Explain, "maximum streaming bitrate") ||
				!strings.Contains(f.Explain, "internet streaming limit") || !strings.Contains(f.Reason, "bitrate above the limit") {
				t.Fatalf("the cap is not explained: %+v", f)
			}
			return f, i
		}
	}
	t.Fatalf("no player_bitrate_cap finding: %+v", r.Findings)
	return Finding{}, -1
}

// A streaming limit never clears what the rules found: Jellyfin stops checking
// a file once its bitrate is over the limit. Beside another cause, or with the
// rules alone (forecasts off), the profile 7 fix stays; when the only answers
// name the limit (forecasts on), the fix waits as advice until the film is
// played under the limit. Either way the cap is advice after the finding.
func TestTheCapNeverClearsTheRulesFindings(t *testing.T) {
	for name, c := range map[string]struct {
		r     Result
		waits bool
	}{
		"answer":   {judged(p7HDR, dev, []Forecast{answer("transcode", HDRSDR, "ContainerBitrateExceedsLimit")}), true},
		"playback": {one(p7, seen("Transcode", "1.0", day, "ContainerBitrateExceedsLimit")), false},
		"mixed":    {judged(p7HDR, dev, []Forecast{answer("transcode", HDRSDR, "VideoRangeTypeNotSupported", "ContainerBitrateExceedsLimit")}), false},
	} {
		t.Run(name, func(t *testing.T) {
			r := c.r
			f, at := capFinding(t, r)
			if at == 0 || !strings.Contains(f.Explain, "listed as found") || OnlyBitrateCap(r) {
				t.Fatalf("the cap came first or cleared the file: %+v", r.Findings)
			}
			p7f := codes(r)[FindingDVProfile7]
			if c.waits {
				if p7f.Remedy != RemedyAdvice || p7f.Action != "" || p7f.Explain != ExplainWaitsForLimit || HasFix(r) {
					t.Fatalf("the unconfirmed fix is offered: %+v", r.Findings)
				}
				return
			}
			if p7f.Action != "dv_p7_to_p81" {
				t.Fatalf("the profile 7 fix was lost: %+v", r.Findings)
			}
		})
	}
}

// The rules found nothing and the bitrate alone stops direct play: the cap is
// the one thing to act on, and the file needs no change.
func TestTheCapAloneComesFirst(t *testing.T) {
	for name, r := range map[string]Result{
		"answer":   judged(plain, dev, []Forecast{answer("transcode", HDRUnknown, "ContainerBitrateExceedsLimit")}),
		"playback": one(plain, seen("Transcode", "1.0", day, "ContainerBitrateExceedsLimit")),
	} {
		t.Run(name, func(t *testing.T) {
			f, at := capFinding(t, r)
			if at != 0 || !OnlyBitrateCap(r) || !strings.Contains(f.Explain, "nothing will be changed") || NeedsAnalysis(r) {
				t.Fatalf("%+v", r.Findings)
			}
		})
	}
}

// A decoder bitrate limit the device declares is the device's, not a cap.
func TestDecoderBitrateLimitIsNoCap(t *testing.T) {
	r := one(plain, seen("Transcode", "1.0", day, "VideoBitrateNotSupported"))
	if HasBitrateCap(r) {
		t.Fatalf("%+v", r.Findings)
	}
}

func TestAnOlderAppVersionsCapPlaybackIsStale(t *testing.T) {
	// The old app hit the limit; the new one names the HDR type.
	r := one(p7, seen("Transcode", "0.9", day, "ContainerBitrateExceedsLimit"),
		seen("Transcode", "1.0", day.Add(48*time.Hour), "VideoRangeTypeNotSupported"))
	if HasBitrateCap(r) || codes(r)[FindingDVProfile7].Action != "dv_p7_to_p81" {
		t.Fatalf("stale evidence spoke: %+v", r.Findings)
	}
	// The old app hit the limit; the new one plays the file directly.
	r = one(plain, seen("Transcode", "0.9", day, "ContainerBitrateExceedsLimit"), seen("DirectPlay", "1.0", day.Add(48*time.Hour)))
	if HasBitrateCap(r) || r.Verdict != DirectPlay {
		t.Fatalf("stale evidence spoke: %+v", r)
	}
}

func TestDirectEvidenceGetsNoCap(t *testing.T) {
	other := answer("transcode", HDRUnknown, "ContainerBitrateExceedsLimit")
	other.PlayerID, other.Player = "p2", "Example Stick"
	r := judged(plain, dev, []Forecast{answer("play", HDRNone), other})
	if HasBitrateCap(r) {
		t.Fatalf("a player that plays it directly leaves nothing to advise as the cap: %+v", r.Findings)
	}
}

func TestExplainBitrateCapNamesTheSetting(t *testing.T) {
	if s := ExplainBitrateCap("Settings → Playback → Maximum bitrate", false); !strings.Contains(s, "(Settings → Playback → Maximum bitrate)") {
		t.Fatal(s)
	}
	if s := ExplainBitrateCap("", true); strings.Contains(s, "()") || !strings.Contains(s, "listed as found") {
		t.Fatal(s)
	}
}

// Two players disagree: one hits the streaming limit, the other names a codec.
// The limit is not all that stops the file.
func TestAnotherPlayersReasonIsNotTheCap(t *testing.T) {
	other := answer("transcode", HDRUnknown, "VideoCodecNotSupported")
	other.PlayerID, other.Player = "p2", "Example Stick"
	r := judged(plain, dev, []Forecast{answer("transcode", HDRUnknown, "ContainerBitrateExceedsLimit"), other})
	if f, _ := capFinding(t, r); OnlyBitrateCap(r) || strings.Contains(f.Explain, "nothing will be changed") {
		t.Fatalf("%+v", r.Findings)
	}
}

// A file the rules could not judge is never told it needs no fix.
func TestAnUnjudgedFileIsNotClearedByTheCap(t *testing.T) {
	r := Result{Findings: []Finding{{Code: FindingPlayerBitrateCap, Remedy: RemedyAdvice}, {Code: "not_known_video", Remedy: RemedyNone}}}
	if OnlyBitrateCap(r) {
		t.Fatal("cleared")
	}
	r.Findings[1] = Finding{Code: "no_video_info", Remedy: RemedyNone}
	if OnlyBitrateCap(r) {
		t.Fatal("a file without picture details cleared")
	}
}
