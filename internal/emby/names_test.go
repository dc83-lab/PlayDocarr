package emby

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// Emby 4.10 names the container of an .m2ts file "mpegts" (Jellyfin: "ts").
// With the shipped profile, which lists "ts", there must be no container
// finding.
func TestEmbyMPEGTSIsTS(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "profiles", "google-tv-streamer-4k.jellyfin-androidtv.json"))
	if err != nil {
		t.Fatal(err)
	}
	var prof diagnose.Profile
	if err := json.Unmarshal(raw, &prof); err != nil {
		t.Fatal(err)
	}
	var it item
	if err := json.Unmarshal([]byte(`{"Id":"m2","Name":"A Film","Type":"Movie","MediaSources":[{"Id":"s3","Path":"/media/c.m2ts","Container":"mpegts","Size":100,
	  "MediaStreams":[{"Type":"Video","Codec":"hevc","Width":3840,"Height":2160,"BitDepth":10,"VideoRange":"HDR 10","ExtendedVideoType":"Hdr10","ExtendedVideoSubType":"Hdr10"},
	   {"Type":"Audio","Codec":"ac3","Channels":6,"IsDefault":true,"Index":1}]}]}`), &it); err != nil {
		t.Fatal(err)
	}
	files := convert(it)
	if len(files) != 1 || files[0].Container != "ts" {
		t.Fatalf("%+v", files)
	}
	r := diagnose.Diagnose(files[0], prof)
	for _, fd := range r.Findings {
		if fd.Code == "container" {
			t.Fatalf("container finding on an .m2ts file: %+v", fd)
		}
	}
	if r.Verdict != diagnose.DirectPlay {
		t.Fatalf("%s %+v", r.Verdict, r.Findings)
	}
}
