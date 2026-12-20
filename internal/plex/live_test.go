package plex

import (
	"context"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/livetest"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

// liveSuite is the live API-shape test of this adapter: every answer it
// reads, with every field it decodes. Run it against a server with
//
//	PLAYDOCARR_LIVE_PLEX_URL=http://plex.example:32400 PLAYDOCARR_LIVE_PLEX_KEY=<account token> \
//	  go test ./internal/plex -run TestLive -v [-dpd.record]
//
// The library listing reads every item once more, as a scan does, so on a
// large library the test takes as long as one.
var liveSuite = livetest.Suite{Kind: Adapter.Kind, Exercise: exercise, Endpoints: []livetest.Endpoint{
	{Name: "identity", Match: livetest.Exact("/"), Shape: identity{}, Wrap: "MediaContainer",
		Rules: map[string]livetest.Kind{"friendlyName": livetest.Name, "version": livetest.Keep}},
	{Name: "library-sections", Match: livetest.Exact("/library/sections"), Shape: sectionList{}, Wrap: "MediaContainer",
		Rules: map[string]livetest.Kind{"Directory[].key": livetest.ID, "Directory[].type": livetest.Keep}},
	{Name: "library-section-all", Match: livetest.Pattern("/library/sections/{}/all"), Shape: sectionPage{}, Wrap: "MediaContainer",
		Counts: map[string]string{"totalSize": "Metadata"}, Rules: map[string]livetest.Kind{"Metadata[].ratingKey": livetest.ID}},
	{Name: "library-metadata", Match: livetest.Pattern("/library/metadata/{}"), Shape: metadataList{}, Wrap: "MediaContainer",
		Optional: append(streamDetails(), "Metadata[].grandparentTitle", "Metadata[].viewOffset", "Metadata[].Media[].Part[].decision"),
		Rules:    metadataRules()},
	{Name: "status-sessions", Match: livetest.Exact("/status/sessions"), Shape: metadataList{}, Wrap: "MediaContainer",
		Optional: append(streamDetails(), "Metadata[].title", "Metadata[].grandparentTitle", "Metadata[].viewOffset",
			"Metadata[].Media[].container", "Metadata[].Media[].Part", "Metadata[].Media[].Part[].id", "Metadata[].Media[].Part[].file",
			"Metadata[].Media[].Part[].size", "Metadata[].Media[].Part[].container", "Metadata[].Media[].Part[].decision",
			"Metadata[].Media[].Part[].Stream", "Metadata[].Media[].Part[].Stream[].streamType", "Metadata[].Media[].Part[].Stream[].codec",
			"Metadata[].Media[].Part[].Stream[].width", "Metadata[].Media[].Part[].Stream[].height",
			"Metadata[].Media[].Part[].Stream[].channels", "Metadata[].Media[].Part[].Stream[].index",
			"Metadata[].Player.version", "Metadata[].Player.state"),
		Rules: metadataRules()},
}}

const stream0 = "Metadata[].Media[].Part[].Stream[]."

// streamDetails are the stream fields only some files have.
func streamDetails() []string {
	var out []string
	for _, f := range []string{"profile", "bitDepth", "languageCode", "default", "colorTrc", "DOVIPresent", "DOVIProfile",
		"DOVIBLCompatID", "DOVIELPresent", "HDR10PlusPresent", "forced", "key", "selected", "title"} {
		out = append(out, stream0+f)
	}
	return out
}

func metadataRules() map[string]livetest.Kind {
	r := map[string]livetest.Kind{"Metadata[].ratingKey": livetest.ID, "Metadata[].type": livetest.Keep,
		"Metadata[].title": livetest.Name, "Metadata[].grandparentTitle": livetest.Name,
		"Metadata[].Media[].id": livetest.ID, "Metadata[].Media[].container": livetest.Keep,
		"Metadata[].Media[].Part[].id": livetest.ID, "Metadata[].Media[].Part[].file": livetest.Path,
		"Metadata[].Media[].Part[].size": livetest.Size, "Metadata[].Media[].Part[].container": livetest.Keep,
		"Metadata[].Media[].Part[].decision":  livetest.Keep,
		"Metadata[].Player.machineIdentifier": livetest.ID, "Metadata[].Player.title": livetest.Name,
		"Metadata[].Player.product": livetest.Keep, "Metadata[].Player.version": livetest.Keep, "Metadata[].Player.state": livetest.Keep,
		"Metadata[].TranscodeSession.videoDecision": livetest.Keep, "Metadata[].TranscodeSession.audioDecision": livetest.Keep}
	for _, f := range []string{"codec", "profile", "languageCode", "colorTrc", "DOVIPresent", "DOVIProfile", "DOVIBLCompatID",
		"DOVIELPresent", "HDR10PlusPresent", "selected"} {
		r[stream0+f] = livetest.Keep
	}
	r[stream0+"key"] = livetest.ID // a separate subtitle file's stream address
	r[stream0+"title"] = livetest.Name
	return r
}

func exercise(t *testing.T, s *livetest.Session) mediaserver.Info {
	c := New(s.URL, s.Key)
	s.Watch(c.HTTP)
	ctx := context.Background()
	info, err := c.Info(ctx)
	if err != nil {
		t.Fatalf("server info: %v", err)
	}
	if _, err := c.Files(ctx); err != nil {
		t.Errorf("library listing: %v", err)
	}
	if s.Has("status-sessions") {
		if _, err := c.Sessions(ctx); err != nil {
			t.Errorf("sessions (the account token is needed, see Adapter.SessionsRefusedHelp): %v", err)
		}
	}
	return info
}

func TestLive(t *testing.T) { liveSuite.Live(t) }

func TestRecordedAnswersReplay(t *testing.T) { liveSuite.Replay(t) }

// The recorder and the replay, against the simulated server: no name, path
// or title of it may reach a fixture, and what is recorded must replay.
func TestLiveRecordingRoundTrip(t *testing.T) {
	srv := fakePlex(t)
	defer srv.Close()
	liveSuite.RoundTrip(t, srv.URL, "tok", []string{"A Film", "A Show", "Pilot", "/data/", "Living room", "Phone", "Speaker", `"home"`})
}
