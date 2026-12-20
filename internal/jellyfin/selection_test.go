package jellyfin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// What a session had on for subtitles: off, a track inside the film, a separate
// file, or not known — no number given, or one that fits no subtitle track.
func TestJellyfinSubtitleSelection(t *testing.T) {
	for _, c := range []struct {
		on    string // the rest of PlayState
		track int    // -1 = none
		want  diagnose.SubtitleSelection
	}{
		{`,"SubtitleStreamIndex":-1`, -1, diagnose.SelectionOff},
		{`,"SubtitleStreamIndex":3`, 2, diagnose.SelectionTrack},
		{`,"SubtitleStreamIndex":0`, -1, diagnose.SelectionFile},
		{``, -1, diagnose.SelectionUnknown},
		{`,"SubtitleStreamIndex":null`, -1, diagnose.SelectionUnknown},
		{`,"SubtitleStreamIndex":2`, -1, diagnose.SelectionUnknown},
		{`,"SubtitleStreamIndex":9`, -1, diagnose.SelectionUnknown},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`[{"DeviceId":"d","Client":"App","NowPlayingItem":{"Id":"i","MediaType":"Video",
			 "MediaStreams":[{"Type":"Subtitle","Index":0,"IsExternal":true},{"Type":"Video","Index":1},{"Type":"Audio","Index":2},{"Type":"Subtitle","Index":3}]},
			 "PlayState":{"PlayMethod":"DirectPlay"` + c.on + `}}]`))
		}))
		snap, err := New(srv.URL, "k").Sessions(context.Background())
		srv.Close()
		if err != nil || len(snap.Playing) != 1 {
			t.Fatalf("%q: %v %+v", c.on, err, snap)
		}
		o := snap.Playing[0]
		if o.Selection != c.want || (o.SubtitleIndex == nil) != (c.track < 0) || o.SubtitleIndex != nil && *o.SubtitleIndex != c.track {
			t.Errorf("%q: %q %v, want %q %d", c.on, o.Selection, o.SubtitleIndex, c.want, c.track)
		}
	}
}
