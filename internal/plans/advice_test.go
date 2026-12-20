package plans

import (
	"slices"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// Invented menu paths of an invented player app.
var testSettings = diagnose.PlayerSettings{
	RefreshRateSwitching:  "Menu → Video → Match display rate",
	MaxBitrate:            "Menu → Network → Stream quality",
	DefaultMaxBitrateMbps: 80,
}

// Stutter: with the app's refresh-rate setting known, the first line names
// it and stands in for the generic frame-rate line; without it, the generic
// line stays where it was.
func TestStutterAdviceNamesTheRefreshRateSetting(t *testing.T) {
	generic := Advice(SymptomStutter, fix.RecipeP7ToP81, diagnose.PlayerSettings{})
	if !slices.Equal(generic[:len(adviceTable[SymptomStutter])], adviceTable[SymptomStutter]) {
		t.Fatalf("without a setting the generic lines change: %v", generic)
	}
	got := Advice(SymptomStutter, fix.RecipeP7ToP81, testSettings)
	if !strings.Contains(got[0], testSettings.RefreshRateSwitching) || !strings.Contains(got[0], "refresh-rate switching") {
		t.Fatalf("first line: %q", got[0])
	}
	if len(got) != len(generic) || slices.Contains(got, adviceTable[SymptomStutter][1]) {
		t.Fatalf("the generic frame-rate line should give way: %v", got)
	}
	if strings.Contains(strings.Join(got, "\n"), testSettings.MaxBitrate) {
		t.Fatalf("stutter names the bitrate setting: %v", got)
	}
	// Only the bitrate setting known: stutter keeps its generic lines.
	only := Advice(SymptomStutter, fix.RecipeP7ToP81, diagnose.PlayerSettings{MaxBitrate: "Menu → Quality"})
	if !slices.Equal(only, generic) {
		t.Fatalf("stutter with only a bitrate setting: %v", only)
	}
}

// Server converted: with the app's maximum-bitrate setting known, the first
// line names it (and the measured default) in place of the generic quality
// line; without it, the generic line is first.
func TestServerConvertedAdviceNamesTheBitrateSetting(t *testing.T) {
	generic := Advice(SymptomServerConverted, fix.RecipeP7ToP81, diagnose.PlayerSettings{})
	if generic[0] != adviceTable[SymptomServerConverted][0] {
		t.Fatalf("without a setting: %v", generic)
	}
	got := Advice(SymptomServerConverted, fix.RecipeP7ToP81, testSettings)
	if !strings.Contains(got[0], testSettings.MaxBitrate) || !strings.Contains(got[0], "80 Mbit/s") ||
		!strings.Contains(got[0], "maximum/auto") {
		t.Fatalf("first line: %q", got[0])
	}
	if len(got) != len(generic) || slices.Contains(got, adviceTable[SymptomServerConverted][0]) ||
		!slices.Contains(got, adviceTable[SymptomServerConverted][1]) {
		t.Fatalf("lines: %v", got)
	}
	noDefault := testSettings
	noDefault.DefaultMaxBitrateMbps = 0
	if got := Advice(SymptomServerConverted, fix.RecipeP7ToP81, noDefault); strings.Contains(got[0], "Mbit/s") {
		t.Fatalf("no measured default, yet a number: %q", got[0])
	}
	// Other symptoms are not changed by the settings.
	for _, s := range []string{SymptomNoSound, SymptomWontStart, ""} {
		if !slices.Equal(Advice(s, fix.RecipeP7ToP81, testSettings), Advice(s, fix.RecipeP7ToP81, diagnose.PlayerSettings{})) {
			t.Fatalf("%q changed with settings", s)
		}
	}
}

// A problem reported on a device whose profile names the app's settings
// carries the named first line on its card; the device is the one asked.
func TestProblemAdviceUsesTheDevicesSettings(t *testing.T) {
	r := testRig(t)
	var asked []string
	r.svc.cfg.PlayerSettings = func(deviceID string) diagnose.PlayerSettings {
		asked = append(asked, deviceID)
		if deviceID == "dev1" {
			return testSettings
		}
		return diagnose.PlayerSettings{}
	}
	r.fixes.mu.Lock()
	r.fixes.recs = append(r.fixes.recs,
		fixqueue.Record{ID: "d1", Batch: "d1", SourceID: "s1", Title: "One", Remedy: fixqueue.RemedyP7MELToP81, State: fixqueue.StateDone, Size: 100, DeviceID: "dev1"},
		fixqueue.Record{ID: "d2", Batch: "d2", SourceID: "s2", Title: "Two", Remedy: fixqueue.RemedyP7MELToP81, State: fixqueue.StateDone, Size: 50, DeviceID: "dev2"})
	r.fixes.mu.Unlock()
	w, err := r.svc.ReportProblem("d1", SymptomStutter, owner)
	if err != nil || len(w.Advice) == 0 || !strings.Contains(w.Advice[0], testSettings.RefreshRateSwitching) {
		t.Fatalf("dev1: %+v %v", w, err)
	}
	w, err = r.svc.ReportProblem("d2", SymptomStutter, owner)
	if err != nil || len(w.Advice) == 0 || w.Advice[0] != adviceTable[SymptomStutter][0] {
		t.Fatalf("dev2: %+v %v", w, err)
	}
	if !slices.Equal(asked, []string{"dev1", "dev2"}) {
		t.Fatalf("devices asked: %v", asked)
	}
}
