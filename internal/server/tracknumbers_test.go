package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
)

// jellyfinListing is a film with two ASS tracks of one language as the
// Jellyfin adapter reads it while the files beside are listed, and the
// subtitle index of a playback with the second ASS track on. Jellyfin numbers
// the files beside the film first (FFProbeVideoInfo.Fetch).
func jellyfinListing(t *testing.T, film string, beside map[string]string) ([]diagnose.Subtitle, *int) {
	t.Helper()
	var streams []map[string]any
	add := func(s map[string]any) {
		s["Index"] = len(streams)
		streams = append(streams, s)
	}
	for path, lang := range beside {
		add(map[string]any{"Type": "Subtitle", "Codec": "subrip", "Language": lang, "IsExternal": true, "Path": path})
	}
	add(map[string]any{"Type": "Video", "Codec": "hevc"})
	add(map[string]any{"Type": "Audio", "Codec": "ac3"})
	add(map[string]any{"Type": "Subtitle", "Codec": "ass", "Language": "fre", "Title": "First"})
	add(map[string]any{"Type": "Subtitle", "Codec": "ass", "Language": "fre", "Title": "Second"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Items":
			json.NewEncoder(w).Encode(map[string]any{"TotalRecordCount": 1, "Items": []any{map[string]any{"Id": "i", "Type": "Movie",
				"MediaSources": []any{map[string]any{"Id": "s", "Path": film, "MediaStreams": streams}}}}})
		case "/Sessions":
			json.NewEncoder(w).Encode([]any{map[string]any{"DeviceId": "d", "NowPlayingItem": map[string]any{"Id": "i", "MediaType": "Video", "MediaStreams": streams},
				"PlayState": map[string]any{"PlayMethod": "Transcode", "SubtitleStreamIndex": len(streams) - 1}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := jellyfin.New(srv.URL, "k")
	files, err := c.Files(context.Background())
	if err != nil || len(files) != 1 {
		t.Fatalf("listing: %v %+v", err, files)
	}
	obs, err := c.Playing(context.Background())
	if err != nil || len(obs) != 1 {
		t.Fatalf("sessions: %v %+v", err, obs)
	}
	return files[0].Subtitles, obs[0].SubtitleIndex
}

// On Jellyfin every SRT added beside a film moves the numbers of its own
// tracks. The fix is still made from the track that was on, and once the media
// server lists the new SRT it is known as that track's, not the other's.
func TestAnSRTKeepsItsTrackWhenJellyfinListsIt(t *testing.T) {
	ff := &fakeFixer{ending: ".fre.srt"}
	pr := newPickRig(t, ff, true)
	film := pr.files[0].Path
	stem := strings.TrimSuffix(film, ".mkv")
	beside := map[string]string{stem + ".eng.srt": "eng"} // a person's own

	var on *int
	pr.files[0].Subtitles, on = jellyfinListing(t, film, beside)
	pr.played(t, on)
	const second = `{"index":3,"language":"fre","title":"Second"}`
	if _, f := pr.report(t); mustString(f["subtitle_track"]) != second || f["action"] != diagnose.ActionMakeSRTSidecar {
		t.Fatalf("the track that was on: %s", mustString(f))
	}
	do(t, "POST", pr.url+"/api/v1/analyses", "", `{"source_ids":["s-twice"]}`)
	waitDone(t, pr.url, 1)
	if _, m := do(t, "POST", pr.url+"/api/v1/fixes", "", `{"source_ids":["s-twice"],"approve_lossy":true}`); m["queued"] != float64(1) {
		t.Fatalf("queue: %v", m)
	}
	waitFixes(t, pr.url, func(m map[string]any) bool { return m["awaiting_confirmation"] == float64(1) })
	if jobs := ff.Jobs(); len(jobs) != 1 || mustString(jobs[0].SubtitleTrack) != second {
		t.Fatalf("jobs: %+v", jobs)
	}

	beside[stem+".fre.srt"] = "fre"
	pr.files[0].Subtitles, on = jellyfinListing(t, film, beside)
	pr.played(t, on)
	if _, f := pr.report(t); f["remedy"] != diagnose.RemedyAdvice || mustString(f["subtitle_track"]) != second ||
		!strings.Contains(f["explain"].(string), "This service already made") {
		t.Fatalf("its own track, the SRT listed: %s", mustString(f))
	}
	first := 2
	pr.played(t, &first)
	if _, f := pr.report(t); f["remedy"] != diagnose.RemedyReportOnly || f["action"] != nil ||
		!strings.Contains(f["explain"].(string), "from another subtitle track of the film (track 3 of the file)") {
		t.Fatalf("the other track: %s", mustString(f))
	}
}
