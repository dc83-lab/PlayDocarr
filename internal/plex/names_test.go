package plex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// shippedProfile is the profile the repository ships, read as the service
// reads it.
func shippedProfile(t *testing.T) diagnose.Profile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "profiles", "google-tv-streamer-4k.jellyfin-androidtv.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p diagnose.Profile
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// plexFile converts one /library/metadata answer the way Files does.
func plexFile(t *testing.T, answer string) diagnose.File {
	t.Helper()
	var mc struct {
		Metadata []metadata `json:"Metadata"`
	}
	if err := json.Unmarshal([]byte(answer), &mc); err != nil {
		t.Fatal(err)
	}
	files := convert(mc.Metadata[0])
	if len(files) != 1 {
		t.Fatalf("%d files", len(files))
	}
	return files[0]
}

func codes(r diagnose.Result) []string {
	var out []string
	for _, f := range r.Findings {
		out = append(out, f.Code)
	}
	return out
}

// Plex names DTS "dca". With the shipped profile (DTS not known) a DTS file
// must read "not known" on Plex, exactly as Jellyfin's "dts" does.
func TestPlexDCAIsJellyfinDTS(t *testing.T) {
	prof := shippedProfile(t)
	f := plexFile(t, `{"Metadata":[{"ratingKey":"30","type":"movie","title":"A Film","Media":[{"id":301,"container":"mkv","Part":[{"id":3001,"file":"/data/b.mkv","container":"mkv",
	  "Stream":[{"streamType":1,"codec":"h264","width":1920,"height":1080,"bitDepth":8,"colorTrc":"bt709"},
	   {"streamType":2,"index":1,"codec":"dca","profile":"dts","channels":6,"languageCode":"eng","default":true}]}]}]}]}`)
	if f.Audio[0].Codec != "dts" {
		t.Fatalf("audio codec %q, want dts", f.Audio[0].Codec)
	}
	jellyfin := diagnose.File{ItemID: "j", SourceID: "j", Container: "mkv",
		Video: &diagnose.Video{Codec: "h264", Range: "SDR", Width: 1920, Height: 1080, BitDepth: 8},
		Audio: []diagnose.Audio{{Index: 1, Codec: "dts", Profile: "DTS", Channels: 6, Language: "eng", Default: true}}}
	got, want := diagnose.Diagnose(f, prof), diagnose.Diagnose(jellyfin, prof)
	if got.Verdict != diagnose.Unknown || got.Verdict != want.Verdict {
		t.Fatalf("Plex %s, Jellyfin %s; want both %s", got.Verdict, want.Verdict, diagnose.Unknown)
	}
	if g, w := codes(got), codes(want); len(g) != 1 || len(w) != 1 || g[0] != w[0] || g[0] != "not_known_audio_codec" {
		t.Fatalf("Plex %v, Jellyfin %v", g, w)
	}
}

// Plex names the container of an .m2ts file "mpegts"; the shipped profile
// lists Jellyfin's "ts", so there must be no container finding.
func TestPlexMPEGTSIsTS(t *testing.T) {
	f := plexFile(t, `{"Metadata":[{"ratingKey":"40","type":"movie","title":"A Film","Media":[{"id":401,"container":"mpegts","Part":[{"id":4001,"file":"/data/c.m2ts","container":"mpegts",
	  "Stream":[{"streamType":1,"codec":"hevc","width":3840,"height":2160,"bitDepth":10,"colorTrc":"smpte2084"},
	   {"streamType":2,"index":1,"codec":"ac3","channels":6,"default":true}]}]}]}]}`)
	if f.Container != "ts" {
		t.Fatalf("container %q, want ts", f.Container)
	}
	r := diagnose.Diagnose(f, shippedProfile(t))
	for _, fd := range r.Findings {
		if fd.Code == "container" {
			t.Fatalf("container finding on an .m2ts file: %+v", fd)
		}
	}
	if r.Verdict != diagnose.DirectPlay {
		t.Fatalf("%s %v", r.Verdict, codes(r))
	}
}
