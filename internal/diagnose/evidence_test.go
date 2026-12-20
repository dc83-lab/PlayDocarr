package diagnose

import (
	"testing"
	"time"
)

func TestExplainEvidenceSaysWhatAVerdictRestsOn(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 11, d, 3, 0, 0, 0, time.UTC) }
	hdr := File{ItemID: "i", SourceID: "s", Video: &Video{Codec: "hevc", DVProfile: 7, Range: "DOVIWithEL"}}
	sdr := File{ItemID: "i", SourceID: "s", Video: &Video{Codec: "hevc", Range: "SDR"}}
	fc := func(change func(*Forecast)) Forecast {
		f := Forecast{ForecastKey: ForecastKey{ItemID: "i", SourceID: "s", PlayerID: "a"}, Transcode: true, HDROutcome: HDRSDR,
			Reasons: []string{"VideoRangeTypeNotSupported"}, Checked: day(30), Reported: day(29)}
		if change != nil {
			change(&f)
		}
		return f
	}
	obs := func(method, version string, d int) Observation {
		return Observation{ItemID: "i", SourceID: "s", ClientVersion: version, Method: method,
			VideoDirect: method == "DirectPlay", AudioDirect: method == "DirectPlay", LastSeen: day(d)}
	}
	for name, c := range map[string]struct {
		file  File
		fc    []Forecast
		obs   []Observation
		words string
	}{
		"rules": {file: hdr, words: "general rules (catalogue profile, 2026-11-01)"},
		"an answer about another file": {file: hdr, fc: []Forecast{fc(func(f *Forecast) { f.SourceID = "other" })},
			words: "general rules (catalogue profile, 2026-11-01)"},
		"an answer that says nothing": {file: hdr, fc: []Forecast{fc(func(f *Forecast) { f.Transcode = false })},
			words: "general rules (catalogue profile, 2026-11-01)"},
		"forecast": {file: hdr, fc: []Forecast{fc(nil)},
			words: "forecast, 2026-11-30 (the app's own device report, 2026-11-29) — HDR type not supported; HDR drops to SDR"},
		"forecast, HDR kept": {file: hdr, fc: []Forecast{fc(func(f *Forecast) { f.HDROutcome = HDRKept })},
			words: "forecast, 2026-11-30 (the app's own device report, 2026-11-29) — HDR type not supported; HDR is kept"},
		"forecast, no HDR to lose": {file: sdr, fc: []Forecast{fc(nil)},
			words: "forecast, 2026-11-30 (the app's own device report, 2026-11-29) — HDR type not supported"},
		"forecast of direct play": {file: hdr, fc: []Forecast{fc(func(f *Forecast) { f.Transcode, f.DirectPlay, f.HDROutcome, f.Reasons = false, true, HDRNone, nil })},
			words: "forecast, 2026-11-30 (the app's own device report, 2026-11-29)"},
		"two players, two HDR outcomes": {file: hdr, fc: []Forecast{fc(nil), fc(func(f *Forecast) { f.PlayerID, f.HDROutcome = "b", HDRKept })},
			words: "forecast, 2026-11-30 (the app's own device report, 2026-11-29) — HDR type not supported; HDR outcome not known"},
		"observed direct wins over a forecast": {file: hdr, fc: []Forecast{fc(nil)}, obs: []Observation{obs("DirectPlay", "1", 28)},
			words: "observed playback, 2026-11-28"},
		"observed transcode with a forecast": {file: hdr, fc: []Forecast{fc(nil)}, obs: []Observation{obs("Transcode", "1", 28)},
			words: "observed playback, 2026-11-28; HDR drops to SDR"},
		"an older app version does not speak": {file: hdr, obs: []Observation{obs("Transcode", "1", 20), obs("DirectPlay", "2", 28)},
			words: "observed playback, 2026-11-28"},
	} {
		res := []Result{{File: c.file}}
		ExplainEvidence(res, Profile{ID: "p", CheckedOn: "2026-11-01"}, c.fc, c.obs)
		if got := res[0].Evidence.Words(); got != c.words {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.words)
		}
	}
	if got := (*Evidence)(nil).Words(); got != "" {
		t.Errorf("no evidence says %q", got)
	}
}
