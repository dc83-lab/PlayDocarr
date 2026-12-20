package diagnose

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPlayerSettingsValidate(t *testing.T) {
	ok := []*PlayerSettings{
		nil,
		{RefreshRateSwitching: "Settings → Playback → Refresh rate switching"},
		{MaxBitrate: "Settings → Playback → Maximum streaming bitrate", DefaultMaxBitrateMbps: 120},
		{DefaultMaxBitrateMbps: 1},
		{MaxBitrate: strings.Repeat("é", maxSettingLen), DefaultMaxBitrateMbps: 1000},
	}
	for _, s := range ok {
		p := dev
		p.PlayerSettings = s
		if err := p.Validate(); err != nil {
			t.Errorf("%+v refused: %v", s, err)
		}
	}
	bad := []*PlayerSettings{
		{},
		{MaxBitrate: strings.Repeat("a", maxSettingLen+1)},
		{RefreshRateSwitching: "Settings\n→ Playback"},
		{MaxBitrate: "Settings\t→ Playback"},
		{RefreshRateSwitching: "   "},
		{MaxBitrate: "Settings", DefaultMaxBitrateMbps: 1001},
		{MaxBitrate: "Settings", DefaultMaxBitrateMbps: -5},
	}
	for _, s := range bad {
		p := dev
		p.PlayerSettings = s
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "player_settings") {
			t.Errorf("%+v accepted: %v", s, err)
		}
	}
}

func TestPlayerSettingsJSON(t *testing.T) {
	var p Profile
	in := `{"player_settings":{"refresh_rate_switching":"A → B","max_bitrate":"A → C","default_max_bitrate_mbps":100}}`
	if err := json.Unmarshal([]byte(in), &p); err != nil {
		t.Fatal(err)
	}
	if p.RefreshRateSetting() != "A → B" || p.MaxBitrateSetting() != "A → C" || p.PlayerSettings.DefaultMaxBitrateMbps != 100 {
		t.Fatalf("decoded %+v", p.PlayerSettings)
	}
	// A profile without the object says nothing about the app's settings,
	// and writes nothing for it.
	if dev.MaxBitrateSetting() != "" || dev.RefreshRateSetting() != "" {
		t.Fatal("a setting was invented")
	}
	b, _ := json.Marshal(dev)
	if strings.Contains(string(b), "player_settings") {
		t.Fatalf("empty player_settings written: %s", b)
	}
}

func TestReportNamesTheProfilesBitrateSetting(t *testing.T) {
	p := dev
	p.PlayerSettings = &PlayerSettings{MaxBitrate: "Settings → Playback → Max bitrate"}
	f := plain
	f.ItemID, f.SourceID = "i", "s"
	rs, _ := Report([]File{f}, p, seen("Transcode", "1.0", day, "ContainerBitrateExceedsLimit"))
	if !HasBitrateCap(rs[0]) || !strings.Contains(rs[0].Findings[0].Explain, "(Settings → Playback → Max bitrate)") {
		t.Fatalf("the profile's setting is not named: %+v", rs[0].Findings)
	}
	// Without it, the generic words.
	r := one(plain, seen("Transcode", "1.0", day, "ContainerBitrateExceedsLimit"))
	if e := r.Findings[0].Explain; !strings.Contains(e, "the player app's maximum streaming bitrate,") || strings.Contains(e, "()") {
		t.Fatalf("generic advice lost: %+v", r.Findings)
	}
}
