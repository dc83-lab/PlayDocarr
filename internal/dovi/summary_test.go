package dovi

import "testing"

// The shape below is what dovi_tool 2.3.4 printed for a real profile 7 film.
const fel = `Summary:
  Frames: 165921
  Profile: 7 (FEL)
  DM version: 1 (CM v2.9)
  Scene/shot count: 2285
`

func TestParseRealSummary(t *testing.T) {
	s, err := ParseSummary(fel)
	if err != nil || s.Frames != 165921 || s.Profile != 7 || s.Layer != LayerFEL || s.DMVersion != "1 (CM v2.9)" || s.Scenes != 2285 {
		t.Fatalf("%v %+v", err, s)
	}
	if c, _ := s.P7ToP81Loss(); c != LossPicture {
		t.Fatalf("a full enhancement layer must be reported as lossy, got %s", c)
	}
}

func TestMinimalLayerIsLossless(t *testing.T) {
	s, err := ParseSummary("  Frames: 10\n  Profile: 7 (MEL)\n")
	if c, _ := s.P7ToP81Loss(); err != nil || c != LossNone {
		t.Fatalf("%v %s", err, c)
	}
}

func TestNothingIsGuessed(t *testing.T) {
	s, err := ParseSummary("  Frames: 10\n  Profile: 7\n")
	if c, _ := s.P7ToP81Loss(); err != nil || c != LossUnknown {
		t.Fatalf("an unlabelled layer must stay unknown: %v %s", err, c)
	}
	s, _ = ParseSummary("  Frames: 10\n  Profile: 8\n")
	if c, _ := s.P7ToP81Loss(); c != LossUnknown {
		t.Fatalf("profile 8 is not a profile 7 conversion: %s", c)
	}
	for _, bad := range []string{"", "Profile: 7 (FEL)\n", "Frames: 0\nProfile: 7 (MEL)\n", "Frames: 12\n", "error: invalid RPU"} {
		if _, err := ParseSummary(bad); err == nil {
			t.Fatalf("a half-read summary was accepted: %q", bad)
		}
	}
}
