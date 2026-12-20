package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// Every shipped profile loads through the same strict path the server uses
// (unknown fields refused, Validate), names the server its app talks to, and
// the Emby and Plex ones say what was measured on 2026-12-09 and no more.
func TestShippedProfilesLoad(t *testing.T) {
	ps, err := loadProfiles(filepath.Join("..", "..", "profiles"))
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]diagnose.Profile{}
	for _, p := range ps {
		if p.Server == "" {
			t.Errorf("%s: names no server", p.ID)
		}
		if p.Verified {
			t.Errorf("%s: no shipped profile is verified yet", p.ID)
		}
		byID[p.ID] = p
	}
	for id, server := range map[string]string{
		"google-tv-streamer-4k.jellyfin-androidtv": "jellyfin",
		"google-tv-streamer-4k.emby-androidtv":     "emby",
		"google-tv-streamer-4k.plex-androidtv":     "plex",
	} {
		if p, ok := byID[id]; !ok || p.Server != server || p.Tier != diagnose.TierCommunityProfile {
			t.Errorf("%s: missing, or server %q tier %d", id, p.Server, p.Tier)
		}
	}

	mkv := func(codec, rng, audio string, dv, compat int) diagnose.File {
		return diagnose.File{Container: "mkv", Video: &diagnose.Video{Codec: codec, Range: rng, DVProfile: dv, DVCompatID: compat,
			DVEnhancementLayer: dv == 7}, Audio: []diagnose.Audio{{Codec: audio, Default: true}}}
	}
	m2ts := mkv("hevc", "HDR10", "ac3", 0, 0)
	m2ts.Container = "ts"
	for _, c := range []struct {
		profile, what string
		f             diagnose.File
		want          diagnose.Verdict
		code          string
	}{
		// Emby for Android TV: both measured direct plays, the M2TS remux, the
		// profile 7 file sent unchanged, DTS not known (DTS-HD MA converted).
		{"google-tv-streamer-4k.emby-androidtv", "HDR10+ AAC", mkv("hevc", "HDR10", "aac", 0, 0), diagnose.DirectPlay, ""},
		{"google-tv-streamer-4k.emby-androidtv", "M2TS", m2ts, diagnose.NoDirectPlay, "container"},
		{"google-tv-streamer-4k.emby-androidtv", "DV profile 7", mkv("hevc", "DolbyVision", "ac3", 7, 6), diagnose.DirectPlay, ""},
		{"google-tv-streamer-4k.emby-androidtv", "DTS", mkv("h264", "SDR", "dts", 0, 0), diagnose.Unknown, "not_known_audio_codec"},
		{"google-tv-streamer-4k.emby-androidtv", "DV profile 8", mkv("hevc", "DolbyVision", "aac", 8, 1), diagnose.Unknown, "dv_profile_unlisted"},
		// Plex for Android (TV): HDR10+ and M2TS direct, profile 7 to SDR.
		{"google-tv-streamer-4k.plex-androidtv", "HDR10+ AAC", mkv("hevc", "HDR10Plus", "aac", 0, 0), diagnose.DirectPlay, ""},
		{"google-tv-streamer-4k.plex-androidtv", "M2TS", m2ts, diagnose.DirectPlay, ""},
		{"google-tv-streamer-4k.plex-androidtv", "DV profile 7", mkv("hevc", "DOVIWithEL", "ac3", 7, 6), diagnose.NoDirectPlay, diagnose.FindingDVProfile7},
		{"google-tv-streamer-4k.plex-androidtv", "DTS", mkv("h264", "SDR", "dts", 0, 0), diagnose.Unknown, "not_known_audio_codec"},
	} {
		r := diagnose.Diagnose(c.f, byID[c.profile])
		if r.Verdict != c.want || (c.code == "") != (len(r.Findings) == 0) || (c.code != "" && r.Findings[0].Code != c.code) {
			t.Errorf("%s, %s: %s %+v, want %s %q", c.profile, c.what, r.Verdict, r.Findings, c.want, c.code)
		}
		if c.code == diagnose.FindingDVProfile7 && r.Findings[0].Reason != "Dolby Vision profile 7 (dual layer) is not played by this device; the transcode drops to SDR" {
			t.Errorf("%s: %q", c.profile, r.Findings[0].Reason)
		}
	}
}

// player_settings loads through the same strict path: a misspelt setting is
// refused, not read as "the profile does not know".
func TestProfilePlayerSettingsLoadStrictly(t *testing.T) {
	base := `{"id":"x","name":"X","tier":4,"source":"test","containers":["mkv"],"video_codecs":["hevc"],` +
		`"dolby_vision_profiles":[],"audio_codecs":["aac"],"player_settings":%s}`
	for _, c := range []struct {
		settings string
		ok       bool
	}{
		{`{"max_bitrate":"Settings → Playback → Maximum bitrate","default_max_bitrate_mbps":120}`, true},
		{`{"max_bitrat":"Settings → Playback"}`, false},
		{`{"refresh_rate_switching":"Settings → Playback","default_max_bitrate_mbps":5000}`, false},
		{`{}`, false},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "x.json"), []byte(fmt.Sprintf(base, c.settings)), 0o600); err != nil {
			t.Fatal(err)
		}
		ps, err := loadProfiles(dir)
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v", c.settings, err)
		}
		if c.ok && (len(ps) != 1 || ps[0].MaxBitrateSetting() != "Settings → Playback → Maximum bitrate") {
			t.Errorf("%s: loaded %+v", c.settings, ps)
		}
	}
}

// The two Jellyfin for Android TV profiles say ASS and SSA are burned into
// the video (the app's own device report, 0.20.1), and say where that comes
// from; the Emby and Plex profiles, not measured for it, say nothing.
func TestShippedProfilesSubtitleBurnIn(t *testing.T) {
	ps, err := loadProfiles(filepath.Join("..", "..", "profiles"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"mecool-km2-plus.jellyfin-androidtv": true, "google-tv-streamer-4k.jellyfin-androidtv": true,
		"google-tv-streamer-4k.emby-androidtv": false, "google-tv-streamer-4k.plex-androidtv": false}
	seen := 0
	for _, p := range ps {
		burn, ok := want[p.ID]
		if !ok {
			continue
		}
		seen++
		if burn && (!reflect.DeepEqual(p.SubtitleBurnIn, []string{"ass", "ssa"}) || !strings.Contains(p.Source, "subtitle_burn_in")) {
			t.Errorf("%s: %v, source %q", p.ID, p.SubtitleBurnIn, p.Source)
		}
		if !burn && len(p.SubtitleBurnIn) != 0 {
			t.Errorf("%s: %v without a measurement", p.ID, p.SubtitleBurnIn)
		}
		if !burn {
			continue
		}
		f := diagnose.File{Container: "mkv", Video: &diagnose.Video{Codec: "h264"}, Audio: []diagnose.Audio{{Codec: "ac3", Default: true}},
			Subtitles: []diagnose.Subtitle{{Index: 2, Codec: "ass", Language: "eng", Default: true}}}
		r := diagnose.Diagnose(f, p)
		if r.Verdict != diagnose.NoDirectPlay || len(r.Findings) != 1 || r.Findings[0].Code != diagnose.FindingSubtitleBurnIn ||
			r.Findings[0].Action != diagnose.ActionMakeSRTSidecar {
			t.Errorf("%s: %s %+v", p.ID, r.Verdict, r.Findings)
		}
	}
	if seen != len(want) {
		t.Fatalf("%d of %d profiles found", seen, len(want))
	}
}

// The range-type map of the shipped Jellyfin profiles counts for every Dolby
// Vision profile: a profile 8 DOVIInvalid file the Mecool's app transcodes is
// not forecast as direct play, while profile 7 keeps its verdicts exactly.
func TestShippedProfilesDolbyVisionRangeTypes(t *testing.T) {
	ps, err := loadProfiles(filepath.Join("..", "..", "profiles"))
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]diagnose.Profile{}
	for _, p := range ps {
		byID[p.ID] = p
	}
	mecool, gtv := byID["mecool-km2-plus.jellyfin-androidtv"], byID["google-tv-streamer-4k.jellyfin-androidtv"]
	if mecool.ID == "" || gtv.ID == "" {
		t.Fatal("a shipped Jellyfin profile is missing")
	}
	mkv := func(rng string, dv, compat int) diagnose.File {
		return diagnose.File{Container: "mkv", Video: &diagnose.Video{Codec: "hevc", Range: rng, DVProfile: dv, DVCompatID: compat,
			DVEnhancementLayer: dv == 7}, Audio: []diagnose.Audio{{Codec: "ac3", Default: true}}}
	}

	r := diagnose.Diagnose(mkv("DOVIInvalid", 8, 1), mecool)
	if r.Verdict != diagnose.NoDirectPlay || len(r.Findings) != 1 {
		t.Fatalf("profile 8 DOVIInvalid: %s %+v", r.Verdict, r.Findings)
	}
	if f := r.Findings[0]; f.Code != diagnose.FindingDVRangeType || f.Remedy != diagnose.RemedyReportOnly || f.Action != "" ||
		f.Reason != "Dolby Vision profile 8 (range type DOVIInvalid) is not played by this device; the transcode keeps HDR" ||
		f.Explain != "There is no lossless conversion for this; this version reports it and changes nothing." {
		t.Errorf("profile 8 DOVIInvalid: %+v", f)
	}
	for _, p := range []diagnose.Profile{mecool, gtv} {
		if r := diagnose.Diagnose(mkv("DOVIWithHDR10", 8, 1), p); r.Verdict != diagnose.DirectPlay || len(r.Findings) != 0 {
			t.Errorf("%s, profile 8 DOVIWithHDR10: %s %+v", p.ID, r.Verdict, r.Findings)
		}
	}

	// Profile 7, every Dolby Vision range type: the verdicts these profiles
	// gave before the map counted for other profiles.
	keeps := "Dolby Vision profile 7 (dual layer) is not played by this device; the transcode keeps HDR"
	plain := "Dolby Vision profile 7 (dual layer) is not played by this device"
	want := map[string]map[string]string{ // range type → finding reason; "" = direct play
		mecool.ID: {"DOVI": "", "DOVIWithHDR10": "", "DOVIWithHLG": "", "DOVIWithSDR": "", "DOVIWithEL": keeps,
			"DOVIWithHDR10Plus": "", "DOVIWithELHDR10Plus": "", "DOVIInvalid": keeps},
		gtv.ID: {"DOVI": plain, "DOVIWithHDR10": plain, "DOVIWithHLG": plain, "DOVIWithSDR": plain, "DOVIWithEL": keeps,
			"DOVIWithHDR10Plus": plain, "DOVIWithELHDR10Plus": keeps, "DOVIInvalid": plain},
	}
	for _, p := range []diagnose.Profile{mecool, gtv} {
		for rng, reason := range want[p.ID] {
			r := diagnose.Diagnose(mkv(rng, 7, 6), p)
			if reason == "" {
				if r.Verdict != diagnose.DirectPlay || len(r.Findings) != 0 {
					t.Errorf("%s, profile 7 %s: %s %+v, want direct play", p.ID, rng, r.Verdict, r.Findings)
				}
				continue
			}
			if r.Verdict != diagnose.NoDirectPlay || len(r.Findings) != 1 || r.Findings[0].Code != diagnose.FindingDVProfile7 ||
				r.Findings[0].Reason != reason || r.Findings[0].Remedy != diagnose.RemedyNeedsCheck || r.Findings[0].Action != "dv_p7_to_p81" {
				t.Errorf("%s, profile 7 %s: %s %+v, want %q", p.ID, rng, r.Verdict, r.Findings, reason)
			}
		}
	}
}
