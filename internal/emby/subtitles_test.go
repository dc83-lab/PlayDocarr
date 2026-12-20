package emby

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// The film's tracks keep the numbers they have inside it, whether the server
// numbers the files beside the film before its streams or after them.
func TestConvertNumbersTracksInsideTheFilm(t *testing.T) {
	const first, last = `{"Type":"Subtitle","Codec":"srt","Language":"eng","IsExternal":true,"Index":0},`,
		`,{"Type":"Subtitle","Codec":"srt","Language":"eng","IsExternal":true,"Index":4}`
	for what, c := range map[string]struct {
		before, after string
		shift         int
	}{"before": {first, "", 1}, "after": {"", last, 0}} {
		var it item
		if err := json.Unmarshal([]byte(fmt.Sprintf(`{"Id":"m1","Name":"A Film","Type":"Movie","MediaSources":[{"Id":"s1","Path":"/media/a.mkv","Container":"mkv",
		  "MediaStreams":[%s{"Type":"Video","Codec":"h264","Index":%d},{"Type":"Audio","Codec":"ac3","Index":%d},
		   {"Type":"Subtitle","Codec":"ass","Language":"eng","Index":%d},{"Type":"Subtitle","Codec":"ass","Language":"eng","Index":%d}%s]}]}`,
			c.before, c.shift, c.shift+1, c.shift+2, c.shift+3, c.after)), &it); err != nil {
			t.Fatal(err)
		}
		f := convert(it)[0]
		var own []int
		for _, s := range f.Subtitles {
			if !s.External {
				own = append(own, s.Index)
			}
		}
		if len(f.Subtitles) != 3 || !reflect.DeepEqual(own, []int{2, 3}) || f.Audio[0].Index != 1 {
			t.Errorf("%s: %+v %+v", what, f.Subtitles, f.Audio)
		}
	}
}

// Subtitle tracks reach the diagnosis with their flags, as on Jellyfin.
func TestConvertReadsSubtitleTracks(t *testing.T) {
	var it item
	if err := json.Unmarshal([]byte(`{"Id":"m1","Name":"A Film","Type":"Movie","MediaSources":[{"Id":"s1","Path":"/media/a.mkv","Container":"mkv",
	  "MediaStreams":[{"Type":"Video","Codec":"h264","Index":0},
	   {"Type":"Subtitle","Codec":"ass","Language":"eng","Title":"Signs","IsDefault":true,"IsForced":true,"Index":2},
	   {"Type":"Subtitle","Codec":"srt","Language":"eng","IsExternal":true,"Path":"/media/a.eng.srt","Index":5}]}]}`), &it); err != nil {
		t.Fatal(err)
	}
	got := convert(it)[0].Subtitles
	want := []diagnose.Subtitle{{Index: 2, Codec: "ass", Language: "eng", Title: "Signs", Default: true, Forced: true},
		{Index: 5, Codec: "srt", Language: "eng", External: true, Path: "/media/a.eng.srt"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}
