package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// On a shipped profile that lists only Matroska (the Emby one), an MPEG-TS
// file whose streams the device plays is a lossless remux; the same file with
// an audio codec the device does not play is report only, because moving the
// streams alone would not make it play directly (E2).
func TestShippedProfileOffersTheRemuxOnlyWhenTheFileTypeIsTheOneProblem(t *testing.T) {
	ps, err := loadProfiles(filepath.Join("..", "..", "profiles"))
	if err != nil {
		t.Fatal(err)
	}
	var emby diagnose.Profile
	for _, p := range ps {
		if p.ID == "google-tv-streamer-4k.emby-androidtv" {
			emby = p
		}
	}
	if emby.ID == "" {
		t.Fatal("the Emby profile is not shipped")
	}
	file := func(audio string) diagnose.File {
		return diagnose.File{SourceID: "s", Path: "/media/a.ts", Container: "ts",
			Video: &diagnose.Video{Codec: "h264"}, Audio: []diagnose.Audio{{Codec: audio, Default: true}}}
	}
	container := func(r diagnose.Result) diagnose.Finding {
		for _, f := range r.Findings {
			if f.Code == diagnose.FindingContainer {
				return f
			}
		}
		t.Fatalf("no container finding: %+v", r.Findings)
		return diagnose.Finding{}
	}

	r := diagnose.Diagnose(file("aac"), emby)
	if f := container(r); r.Verdict != diagnose.NoDirectPlay || len(r.Findings) != 1 || f.Remedy != diagnose.RemedyLossless ||
		f.Action != diagnose.ActionRemuxContainer || diagnose.AnalysisKind(r) != diagnose.AnalysisRemux {
		t.Fatalf("playable streams: %+v", r)
	}

	r = diagnose.Diagnose(file("mp2"), emby)
	if f := container(r); f.Remedy != diagnose.RemedyReportOnly || f.Action != "" ||
		!strings.Contains(f.Explain, "also stops direct play") || diagnose.AnalysisKind(r) != "" {
		t.Fatalf("unplayable audio: %+v", r)
	}
}
