package jellyfin

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// Jellyfin numbers the files beside a film before the film's own streams
// (FFProbeVideoInfo.Fetch). However many there are, the film's tracks, sound
// included, keep the numbers they have inside it.
func TestConvertNumbersTracksInsideTheFilm(t *testing.T) {
	const beside = `{"Type":"Subtitle","Codec":"subrip","Language":"eng","IsExternal":true,"Path":"/media/a.eng.srt","Index":0},`
	const another = `{"Type":"Subtitle","Codec":"subrip","Language":"fre","IsExternal":true,"Path":"/media/a.fre.srt","Index":1},`
	for n, files := range []string{"", beside, beside + another} {
		var it item
		if err := json.Unmarshal([]byte(fmt.Sprintf(`{"Id":"i1","Name":"Example Film","Type":"Movie","MediaSources":[{"Id":"s1","Path":"/media/a.mkv","Container":"mkv",
		  "MediaStreams":[%s{"Type":"Video","Codec":"h264","Index":%d},{"Type":"Audio","Codec":"ac3","Language":"jpn","Index":%d},
		   {"Type":"Subtitle","Codec":"ass","Language":"eng","Title":"First translator","Index":%d},
		   {"Type":"Subtitle","Codec":"ass","Language":"eng","Title":"Second translator","Index":%d}]}]}`, files, n, n+1, n+2, n+3)), &it); err != nil {
			t.Fatal(err)
		}
		f := convert(it)[0]
		want := []diagnose.Subtitle{{Index: 2, Codec: "ass", Language: "eng", Title: "First translator"},
			{Index: 3, Codec: "ass", Language: "eng", Title: "Second translator"}}
		if len(f.Subtitles) != n+2 || !reflect.DeepEqual(f.Subtitles[n:], want) || f.Audio[0].Index != 1 {
			t.Errorf("%d files beside the film: %+v %+v", n, f.Subtitles, f.Audio)
		}
		for i, s := range f.Subtitles[:n] {
			if !s.External || s.Index != i {
				t.Errorf("%d files beside the film: %+v", n, s)
			}
		}
	}
}

// Subtitle tracks reach the diagnosis with their flags: inside the file or
// beside it, default, forced, language.
func TestConvertReadsSubtitleTracks(t *testing.T) {
	var it item
	if err := json.Unmarshal([]byte(`{"Id":"i1","Name":"Example Film","Type":"Movie","MediaSources":[{"Id":"s1","Path":"/media/a.mkv","Container":"mkv",
	  "MediaStreams":[{"Type":"Video","Codec":"h264","Index":0},
	   {"Type":"Subtitle","Codec":"ASS","Language":"eng","IsDefault":true,"Index":2},
	   {"Type":"Subtitle","Codec":"ssa","Language":"jpn","Title":"Signs","IsForced":true,"Index":3},
	   {"Type":"Subtitle","Codec":"subrip","Language":"eng","IsExternal":true,"Path":"/media/a.eng.srt","Index":4}]}]}`), &it); err != nil {
		t.Fatal(err)
	}
	got := convert(it)[0].Subtitles
	want := []diagnose.Subtitle{{Index: 2, Codec: "ass", Language: "eng", Default: true},
		{Index: 3, Codec: "ssa", Language: "jpn", Title: "Signs", Forced: true},
		{Index: 4, Codec: "subrip", Language: "eng", External: true, Path: "/media/a.eng.srt"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}
