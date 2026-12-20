package plex

import (
	"reflect"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// Plex marks an HDR10+ file with HDR10PlusPresent on its video stream. With
// the shipped profile (HDR10Plus refused) the file must get the same
// hdr_range_type finding, and the same lossless remedy, as on Jellyfin.
func TestPlexHDR10PlusGetsRangeFinding(t *testing.T) {
	prof := shippedProfile(t)
	f := plexFile(t, `{"Metadata":[{"ratingKey":"50","type":"movie","title":"A Film","Media":[{"id":501,"container":"mkv","Part":[{"id":5001,"file":"/data/d.mkv","container":"mkv",
	  "Stream":[{"streamType":1,"codec":"hevc","width":3840,"height":2160,"bitDepth":10,"colorTrc":"smpte2084","HDR10PlusPresent":true},
	   {"streamType":2,"index":1,"codec":"aac","channels":2,"languageCode":"eng","default":true}]}]}]}]}`)
	if f.Video.Range != "HDR10Plus" || f.Video.DVProfile != 0 {
		t.Fatalf("%+v", f.Video)
	}
	jellyfin := diagnose.File{ItemID: "j", SourceID: "j", Container: "mkv",
		Video: &diagnose.Video{Codec: "hevc", Range: "HDR10Plus", Width: 3840, Height: 2160, BitDepth: 10},
		Audio: []diagnose.Audio{{Index: 1, Codec: "aac", Channels: 2, Language: "eng", Default: true}}}
	got, want := diagnose.Diagnose(f, prof), diagnose.Diagnose(jellyfin, prof)
	if g := codes(got); len(g) != 1 || g[0] != diagnose.FindingHDRRangeType {
		t.Fatalf("Plex findings %v, want [%s]", g, diagnose.FindingHDRRangeType)
	}
	if got.Verdict != want.Verdict || !reflect.DeepEqual(got.Findings, want.Findings) {
		t.Fatalf("Plex %s %+v\nJellyfin %s %+v", got.Verdict, got.Findings, want.Verdict, want.Findings)
	}
	if got.Findings[0].Action != diagnose.ActionHDR10PlusToHDR10 {
		t.Fatalf("action %q", got.Findings[0].Action)
	}
}

// A profile 7 file with a full enhancement layer, as Plex recorded it
// (DOVIProfile 7, DOVIBLCompatID 6, DOVIELPresent), must get the same
// finding and remedy as Jellyfin's DOVIWithEL, which the shipped profile
// maps to a transcode in HDR.
func TestPlexProfile7FELMatchesJellyfin(t *testing.T) {
	prof := shippedProfile(t)
	f := plexFile(t, `{"Metadata":[{"ratingKey":"60","type":"movie","title":"A Film","Media":[{"id":601,"container":"mkv","Part":[{"id":6001,"file":"/data/e.mkv","container":"mkv",
	  "Stream":[{"streamType":1,"codec":"hevc","width":3840,"height":2160,"bitDepth":10,"colorTrc":"smpte2084","DOVIPresent":"1","DOVIProfile":"7","DOVIBLCompatID":"6","DOVIELPresent":"1"},
	   {"streamType":2,"index":1,"codec":"ac3","channels":6,"languageCode":"eng","default":true}]}]}]}]}`)
	if f.Video.Range != "DOVIWithEL" || f.Video.DVProfile != 7 || f.Video.DVCompatID != 6 || !f.Video.DVEnhancementLayer {
		t.Fatalf("%+v", f.Video)
	}
	jellyfin := diagnose.File{ItemID: "j", SourceID: "j", Container: "mkv",
		Video: &diagnose.Video{Codec: "hevc", Range: "DOVIWithEL", Width: 3840, Height: 2160, BitDepth: 10, DVProfile: 7, DVCompatID: 6, DVEnhancementLayer: true},
		Audio: []diagnose.Audio{{Index: 1, Codec: "ac3", Channels: 6, Language: "eng", Default: true}}}
	got, want := diagnose.Diagnose(f, prof), diagnose.Diagnose(jellyfin, prof)
	if g := codes(got); len(g) != 1 || g[0] != diagnose.FindingDVProfile7 {
		t.Fatalf("Plex findings %v, want [%s]", g, diagnose.FindingDVProfile7)
	}
	if got.Verdict != want.Verdict || !reflect.DeepEqual(got.Findings, want.Findings) {
		t.Fatalf("Plex %s %+v\nJellyfin %s %+v", got.Verdict, got.Findings, want.Verdict, want.Findings)
	}
	if fd := got.Findings[0]; fd.Remedy != diagnose.RemedyNeedsCheck || fd.Action != "dv_p7_to_p81" {
		t.Fatalf("%+v", fd)
	}
}

// Every Dolby Vision range Plex can describe maps onto Jellyfin's names.
func TestPlexRangeLabels(t *testing.T) {
	for _, c := range []struct {
		s    stream
		want string
	}{
		{stream{ColorTrc: "bt709"}, "SDR"},
		{stream{ColorTrc: "smpte2084"}, "HDR10"},
		{stream{ColorTrc: "smpte2084", HDR10Plus: "1"}, "HDR10Plus"},
		{stream{ColorTrc: "arib-std-b67"}, "HLG"},
		{stream{DOVIPresent: "1", DOVIProfile: "7", DOVIBLCompat: "6", DOVIELPresent: "1"}, "DOVIWithEL"},
		{stream{DOVIPresent: "1", DOVIProfile: "7", DOVIBLCompat: "6", DOVIELPresent: "1", HDR10Plus: "true"}, "DOVIWithELHDR10Plus"},
		{stream{DOVIPresent: "1", DOVIProfile: "8", DOVIBLCompat: "1"}, "DOVIWithHDR10"},
		{stream{DOVIPresent: "1", DOVIProfile: "8", DOVIBLCompat: "1", HDR10Plus: "1"}, "DOVIWithHDR10Plus"},
		{stream{DOVIPresent: "1", DOVIProfile: "8", DOVIBLCompat: "4"}, "DOVIWithHLG"},
		{stream{DOVIPresent: "1", DOVIProfile: "8", DOVIBLCompat: "2"}, "DOVIWithSDR"},
		{stream{DOVIPresent: "1", DOVIProfile: "5", DOVIBLCompat: "0", HDR10Plus: "1"}, "DOVI"},
		{stream{DOVIProfile: "8", DOVIBLCompat: "1"}, "DOVIWithHDR10"}, // profile without the presence flag
	} {
		if got := rangeLabel(c.s); got != c.want {
			t.Errorf("%+v = %s, want %s", c.s, got, c.want)
		}
	}
}
