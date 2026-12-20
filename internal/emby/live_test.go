package emby

import (
	"context"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/livetest"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

// liveSuite is the live API-shape test of this adapter: every answer it
// reads, with every field it decodes. Run it against a server with
//
//	PLAYDOCARR_LIVE_EMBY_URL=http://emby.example:8096 PLAYDOCARR_LIVE_EMBY_KEY=… \
//	  go test ./internal/emby -run TestLive -v [-dpd.record]
var liveSuite = livetest.Suite{Kind: Adapter.Kind, Exercise: exercise, Endpoints: []livetest.Endpoint{
	{Name: "system-info", Match: livetest.Exact("/System/Info"), Shape: systemInfo{},
		Rules: map[string]livetest.Kind{"ServerName": livetest.Name, "Version": livetest.Keep}},
	{Name: "items", Match: livetest.Exact("/Items"), Shape: itemsPage{},
		Counts: map[string]string{"TotalRecordCount": "Items"},
		Optional: []string{"Items[].SeriesName", "Items[].MediaSources[].MediaStreams[].Profile",
			"Items[].MediaSources[].MediaStreams[].Language", "Items[].MediaSources[].MediaStreams[].BitDepth",
			"Items[].MediaSources[].MediaStreams[].ExtendedVideoSubType",
			// Subtitle details: a server may leave a false flag out.
			"Items[].MediaSources[].MediaStreams[].Title", "Items[].MediaSources[].MediaStreams[].IsForced", "Items[].MediaSources[].MediaStreams[].IsExternal", "Items[].MediaSources[].MediaStreams[].Path"},
		Rules: map[string]livetest.Kind{"Items[].Id": livetest.ID, "Items[].Name": livetest.Name, "Items[].Type": livetest.Keep,
			"Items[].Path": livetest.Path, "Items[].SeriesName": livetest.Name, "Items[].MediaSources[].Id": livetest.ID,
			"Items[].MediaSources[].Path": livetest.Path, "Items[].MediaSources[].Container": livetest.Keep,
			"Items[].MediaSources[].Size": livetest.Size, "Items[].MediaSources[].MediaStreams[].Type": livetest.Keep, "Items[].MediaSources[].MediaStreams[].Path": livetest.Path, "Items[].MediaSources[].MediaStreams[].Title": livetest.Name,
			"Items[].MediaSources[].MediaStreams[].Codec": livetest.Keep, "Items[].MediaSources[].MediaStreams[].Profile": livetest.Keep,
			"Items[].MediaSources[].MediaStreams[].Language": livetest.Keep, "Items[].MediaSources[].MediaStreams[].VideoRange": livetest.Keep,
			"Items[].MediaSources[].MediaStreams[].ExtendedVideoType":    livetest.Keep,
			"Items[].MediaSources[].MediaStreams[].ExtendedVideoSubType": livetest.Keep}},
	{Name: "sessions", Match: livetest.Exact("/Sessions"), Shape: []session(nil),
		Optional: []string{"[].ApplicationVersion", "[].LastPlaybackCheckIn", "[].PlayState.PlayMethod",
			"[].PlayState.MediaSourceId", "[].PlayState.PositionTicks", "[].PlayState.SubtitleStreamIndex", "[].TranscodingInfo.TranscodeReasons",
			"[].NowPlayingItem.MediaStreams[].IsExternal"},
		Rules: map[string]livetest.Kind{"[].NowPlayingItem.MediaStreams[].Type": livetest.Keep, "[].DeviceId": livetest.ID, "[].DeviceName": livetest.Name, "[].Client": livetest.Keep,
			"[].ApplicationVersion": livetest.Keep, "[].LastPlaybackCheckIn": livetest.Time, "[].NowPlayingItem.Id": livetest.ID,
			"[].NowPlayingItem.MediaType": livetest.Keep, "[].PlayState.PlayMethod": livetest.Keep,
			"[].PlayState.MediaSourceId": livetest.ID, "[].TranscodingInfo.TranscodeReasons": livetest.Keep}},
	{Name: "devices", Match: livetest.Exact("/Devices"), Shape: devicesPage{},
		Optional: []string{"Items[].ReportedDeviceId", "Items[].LastUserName"},
		Rules: map[string]livetest.Kind{"Items[].Id": livetest.ID, "Items[].ReportedDeviceId": livetest.ID, "Items[].Name": livetest.Name,
			"Items[].AppName": livetest.Keep, "Items[].AppVersion": livetest.Keep, "Items[].LastUserName": livetest.Name,
			"Items[].DateLastActivity": livetest.Time}},
}}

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
	if s.Has("sessions") {
		if _, err := c.Sessions(ctx); err != nil {
			t.Errorf("sessions: %v", err)
		}
	}
	if s.Has("devices") {
		if _, err := c.KnownDevices(ctx); err != nil {
			t.Errorf("devices: %v", err)
		}
	}
	return info
}

func TestLive(t *testing.T) { liveSuite.Live(t) }

func TestRecordedAnswersReplay(t *testing.T) { liveSuite.Replay(t) }

// The recorder and the replay, against the simulated server: no name, path
// or title of it may reach a fixture, and what is recorded must replay.
func TestLiveRecordingRoundTrip(t *testing.T) {
	srv := fakeEmby(t)
	defer srv.Close()
	liveSuite.RoundTrip(t, srv.URL, "k", []string{"A Film", "A Show", "Pilot", "/media/a.mkv", "/media/show", "Living room", "viewer", "Old box", `"home"`})
}
