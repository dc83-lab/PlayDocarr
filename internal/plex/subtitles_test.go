package plex

import (
	"reflect"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// Plex lists subtitles as stream type 3; a track in a separate file carries
// a key, one inside the file does not.
func TestConvertReadsSubtitleTracks(t *testing.T) {
	f := plexFile(t, `{"Metadata":[{"ratingKey":"40","type":"movie","title":"A Film","Media":[{"id":401,"container":"mkv","Part":[{"id":4001,"file":"/data/a.mkv","container":"mkv",
	  "Stream":[{"streamType":1,"codec":"h264","width":1920,"height":1080,"bitDepth":8},
	   {"streamType":3,"index":2,"codec":"ass","languageCode":"jpn","default":true},
	   {"streamType":3,"index":3,"codec":"ass","languageCode":"eng","title":"Signs","forced":true},
	   {"streamType":3,"codec":"srt","languageCode":"eng","key":"/library/streams/77"}]}]}]}]}`)
	want := []diagnose.Subtitle{{Index: 2, Codec: "ass", Language: "jpn", Default: true},
		{Index: 3, Codec: "ass", Language: "eng", Title: "Signs", Forced: true},
		{Codec: "srt", Language: "eng", External: true}}
	if !reflect.DeepEqual(f.Subtitles, want) {
		t.Fatalf("%+v", f.Subtitles)
	}
}
