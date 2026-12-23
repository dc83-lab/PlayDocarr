package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/placement"
)

// versionedLib is a library that states its version.
type versionedLib struct {
	fakeLib
	version string
}

func (v versionedLib) Info(context.Context) (mediaserver.Info, error) {
	return mediaserver.Info{Kind: "jellyfin", Name: "Jellyfin", Version: v.version}, nil
}

// previewRig has movie folders and a season folder under the library root.
func previewRig(t *testing.T, version string) *analysisRig {
	return newRigWithFixes(t, "", (&fakeFixer{}).run, func(c *Config) {
		root := c.LibraryRoots[0]
		files := []struct{ id, rel, kind string }{
			{"film-i", "Film I (2023)/Film I (2023) - Remux.mkv", diagnose.KindMovie},
			{"film-i-ext", "Film I (2023)/Film I (2023) - Extended.mkv", diagnose.KindMovie},
			{"ep1", "Show X (2020)/Season 01/Show X (2020) - S01E01.mkv", diagnose.KindEpisode},
			{"ep2", "Show X (2020)/Season 01/Show X (2020) - S01E02.mkv", diagnose.KindEpisode},
			{"film-e", "Film E (2023)/Film.E.2023.2160p.UHD.BluRay.Remux.mkv", diagnose.KindMovie},
		}
		var lib []diagnose.File
		for _, x := range files {
			p := filepath.Join(root, x.rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("media"), 0o644); err != nil {
				t.Fatal(err)
			}
			lib = append(lib, diagnose.File{ItemID: "item-" + x.id, SourceID: x.id, Kind: x.kind,
				Title: x.rel, Path: "/srv/media/" + x.rel, Container: "mkv",
				Video: &diagnose.Video{Codec: "hevc", DVProfile: 7, DVEnhancementLayer: true}, Audio: []diagnose.Audio{{Codec: "ac3"}}})
		}
		c.Library = versionedLib{fakeLib{lib}, version}
	})
}

func TestFixPreviewNamesTheCopyAndForecastsItsTile(t *testing.T) {
	rig := previewRig(t, "12.4.0")
	if resp, m := do(t, "GET", rig.url+"/api/v1/fixes/preview?source_id=film-i", "", ""); resp.StatusCode != 404 {
		t.Fatalf("before any report: %d %v", resp.StatusCode, m)
	}
	do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)

	q := func(id string) map[string]any {
		t.Helper()
		resp, m := do(t, "GET", rig.url+"/api/v1/fixes/preview?source_id="+id, "", "")
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d %v", id, resp.StatusCode, m)
		}
		return m
	}
	// " - direct play" sorts before " - Extended" and " - Remux": the copy plays first.
	m := q("film-i")
	if m["copy_name"] != "Film I (2023) - direct play.mkv" || m["tile"] != "together" || m["default_version"] != "copy" ||
		m["server_version"] != "12.4.0" || m["source_id"] != "film-i" || m["tile_reason"] == "" || m["default_reason"] == "" {
		t.Fatalf("movie: %v", m)
	}
	// Keep both (and a shut replace gate): nothing is said about deleting the original.
	if _, ok := m["original_note"]; ok {
		t.Fatalf("original_note where the original stays: %v", m)
	}
	m = q("ep1")
	if m["copy_name"] != "Show X (2020) - S01E01 - direct play.mkv" || m["tile"] != "together" || m["default_version"] != "original" {
		t.Fatalf("episode: %v", m)
	}
	m = q("film-e")
	if m["copy_name"] != "Film E (2023) - direct play.mkv" || m["tile"] != "separate" || m["default_version"] != "original" {
		t.Fatalf("scene-named movie: %v", m)
	}
	// The scene name keeps the copy apart: the preview says how it would group,
	// from the real folder name; the movie named like its folder has no advice.
	if a, _ := m["tile_advice"].(string); !strings.Contains(a, `"Film.E.2023.2160p.UHD.BluRay.Remux.mkv"`) ||
		!strings.Contains(a, `"Film E (2023)`) || !strings.Contains(a, "This service never renames files.") {
		t.Fatalf("scene-named movie's advice: %v", m)
	}
	if m = q("film-i"); m["tile_advice"] != "" {
		t.Fatalf("advice where the copy groups: %v", m)
	}

	if resp, m := do(t, "GET", rig.url+"/api/v1/fixes/preview?source_id=nope", "", ""); resp.StatusCode != 404 || m["error"] != "not_found" {
		t.Fatalf("unknown source: %d %v", resp.StatusCode, m)
	}
	if resp, _ := do(t, "GET", rig.url+"/api/v1/fixes/preview", "", ""); resp.StatusCode != 400 {
		t.Fatalf("no source id: %d", resp.StatusCode)
	}
}

func TestFixPreviewOnJellyfin10SaysAnEpisodeCopyStaysSeparate(t *testing.T) {
	rig := previewRig(t, "10.11.0")
	do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	_, m := do(t, "GET", rig.url+"/api/v1/fixes/preview?source_id=ep2", "", "")
	if m["tile"] != "separate" || m["server_version"] != "10.11.0" || m["copy_name"] != "Show X (2020) - S01E02 - direct play.mkv" {
		t.Fatalf("episode on 10.11: %v", m)
	}
}

func TestFixPreviewNeedsTheTokenAndAFixWorker(t *testing.T) {
	rig := newRigWithFixes(t, "tok", (&fakeFixer{}).run)
	if resp, _ := do(t, "GET", rig.url+"/api/v1/fixes/preview?source_id=x", "", ""); resp.StatusCode != 401 {
		t.Fatalf("without a token: %d", resp.StatusCode)
	}
	plain := newAnalysisRig(t, "")
	if resp, m := do(t, "GET", plain.url+"/api/v1/fixes/preview?source_id=x", "", ""); resp.StatusCode != 503 {
		t.Fatalf("without fixes: %d %v", resp.StatusCode, m)
	}
}

// The preview says a loss only for a lossy fix, and that the original goes
// only for a fix that replaces it.
func TestPreviewOriginalNoteFitsTheFix(t *testing.T) {
	ps := placement.Defaults()
	ps.Preset, ps.AutoPurge, ps.RetentionDays = placement.WaitOneLink, true, 3
	full := placement.LossyOriginalNote(ps, true)
	for _, c := range []struct {
		kind, remedy string
		goes, lost   bool
	}{
		{diagnose.AnalysisDVProfile7, fixqueue.RemedyP7FELToP81, true, true},
		{diagnose.AnalysisDVProfile7, fixqueue.RemedyP7MELToP81, true, false},
		{diagnose.AnalysisHDR10Plus, fixqueue.RemedyHDR10PlusToHDR10, true, false},
		{diagnose.AnalysisRemux, fixqueue.RemedyRemuxToMKV, false, false},
		{diagnose.AnalysisRemux, "", false, false}, // not analysed yet
		{diagnose.AnalysisAudio, fixqueue.RemedyAddEAC3Track, false, false},
	} {
		n := originalNoteFor(full, c.kind, c.remedy)
		if goes, lost := strings.Contains(n, "3 days after"), strings.Contains(n, "cannot come back"); goes != c.goes || lost != c.lost {
			t.Errorf("%s %q: %q", c.kind, c.remedy, n)
		}
	}
	if n := originalNoteFor("", diagnose.AnalysisDVProfile7, fixqueue.RemedyP7MELToP81); n != "" {
		t.Errorf("a note where the original stays: %q", n)
	}
}
