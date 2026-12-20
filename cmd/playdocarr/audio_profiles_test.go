package main

import (
	"path/filepath"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// No shipped profile offers the added audio track today (E3): the Jellyfin
// Streamer profile lists TrueHD and keeps DTS under not_known (verdict
// unknown, never a change on disk), the Emby and Plex ones keep DTS, TrueHD
// and E-AC-3 under not_known, and the second Jellyfin profile lists both. A
// profile change that makes one offer it must change this test on purpose.
func TestNoShippedProfileOffersTheAddedTrack(t *testing.T) {
	ps, err := loadProfiles(filepath.Join("..", "..", "profiles"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) == 0 {
		t.Fatal("no profile is shipped")
	}
	file := func(codec string) diagnose.File {
		return diagnose.File{SourceID: "s", Path: "/media/a.mkv", Container: "mkv",
			Video: &diagnose.Video{Codec: "h264"}, Audio: []diagnose.Audio{{Codec: codec, Channels: 6, Default: true}}}
	}
	seen := map[string]bool{}
	for _, p := range ps {
		seen[p.ID] = true
		for _, codec := range []string{"dts", "truehd"} {
			r := diagnose.Diagnose(file(codec), p)
			if diagnose.AnalysisKind(r) == diagnose.AnalysisAudio {
				t.Errorf("%s, %s: the added track is offered: %+v", p.ID, codec, r.Findings)
			}
			for _, f := range r.Findings {
				if f.Action == diagnose.ActionAddAudioTrack || f.Remedy == diagnose.RemedyAdditive {
					t.Errorf("%s, %s: %+v", p.ID, codec, f)
				}
			}
		}
	}
	const streamer = "google-tv-streamer-4k.jellyfin-androidtv"
	if !seen[streamer] {
		t.Fatal("the Jellyfin Streamer profile is not shipped")
	}
	for _, p := range ps {
		if p.ID != streamer {
			continue
		}
		r := diagnose.Diagnose(file("dts"), p)
		if r.Verdict != diagnose.Unknown || len(r.Findings) != 1 || r.Findings[0].Code != "not_known_audio_codec" {
			t.Fatalf("a Matroska DTS file on the Streamer: %+v", r)
		}
	}
}
