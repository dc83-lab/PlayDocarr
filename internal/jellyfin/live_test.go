package jellyfin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/livetest"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

// liveSuite is the live API-shape test of this adapter: every answer it
// reads, with every field it decodes. Run it against a server with
//
//	PLAYDOCARR_LIVE_JELLYFIN_URL=http://jellyfin.example:8096 PLAYDOCARR_LIVE_JELLYFIN_KEY=… \
//	  go test ./internal/jellyfin -run TestLive -v [-dpd.record]
//
// The forecast's PlaybackInfo is the one call it leaves out: it is a POST,
// off unless the operator turns the dry-run on, and the doctor never sends it
// for a test's sake.
var liveSuite = livetest.Suite{Kind: Adapter.Kind, Exercise: exercise, Endpoints: []livetest.Endpoint{
	{Name: "system-info", Match: livetest.Exact("/System/Info"), Shape: ServerInfo{},
		Rules: map[string]livetest.Kind{"ServerName": livetest.Name, "Version": livetest.Keep}},
	{Name: "users", Match: livetest.Exact("/Users"), Shape: []user(nil),
		Rules: map[string]livetest.Kind{"[].Id": livetest.ID}},
	{Name: "items", Match: func(u *url.URL) bool { return u.Path == "/Items" && !u.Query().Has("Ids") }, Shape: itemsPage{},
		Counts: map[string]string{"TotalRecordCount": "Items"},
		Optional: []string{"Items[].SeriesName", "Items[].MediaSources[].MediaStreams[].Profile",
			"Items[].MediaSources[].MediaStreams[].Language", "Items[].MediaSources[].MediaStreams[].BitDepth",
			// Subtitle flags and the frame rate: a library may have no subtitle, a stream no frame rate.
			"Items[].MediaSources[].MediaStreams[].Title", "Items[].MediaSources[].MediaStreams[].IsForced", "Items[].MediaSources[].MediaStreams[].IsExternal", "Items[].MediaSources[].MediaStreams[].Path",
			"Items[].MediaSources[].MediaStreams[].RealFrameRate"},
		Rules: map[string]livetest.Kind{"Items[].Id": livetest.ID, "Items[].Name": livetest.Name, "Items[].Type": livetest.Keep,
			"Items[].Path": livetest.Path, "Items[].SeriesName": livetest.Name, "Items[].MediaSources[].Id": livetest.ID,
			"Items[].MediaSources[].Path": livetest.Path, "Items[].MediaSources[].Container": livetest.Keep,
			"Items[].MediaSources[].Size": livetest.Size, "Items[].MediaSources[].MediaStreams[].Type": livetest.Keep, "Items[].MediaSources[].MediaStreams[].Path": livetest.Path, "Items[].MediaSources[].MediaStreams[].Title": livetest.Name,
			"Items[].MediaSources[].MediaStreams[].Codec": livetest.Keep, "Items[].MediaSources[].MediaStreams[].Profile": livetest.Keep,
			"Items[].MediaSources[].MediaStreams[].Language": livetest.Keep, "Items[].MediaSources[].MediaStreams[].VideoRangeType": livetest.Keep}},
	{Name: "items-by-id", Match: func(u *url.URL) bool { return u.Path == "/Items" && u.Query().Has("Ids") }, Shape: admissionList{},
		Optional: []string{"Items[].MediaSources[].MediaStreams[].VideoRangeType"},
		Rules: map[string]livetest.Kind{"Items[].Id": livetest.ID, "Items[].Type": livetest.Keep, "Items[].MediaType": livetest.Keep,
			"Items[].LocationType": livetest.Keep, "Items[].Path": livetest.Path, "Items[].MediaSources[].Id": livetest.ID,
			"Items[].MediaSources[].Path": livetest.Path, "Items[].MediaSources[].Protocol": livetest.Keep,
			"Items[].MediaSources[].MediaStreams[].Type": livetest.Keep, "Items[].MediaSources[].MediaStreams[].VideoRangeType": livetest.Keep}},
	{Name: "sessions", Match: livetest.Exact("/Sessions"), Shape: []session(nil),
		Optional: []string{"[].UserId", "[].ApplicationVersion", "[].LastPlaybackCheckIn", "[].PlayState.PlayMethod",
			"[].PlayState.MediaSourceId", "[].PlayState.PositionTicks", "[].PlayState.SubtitleStreamIndex", "[].TranscodingInfo.TranscodeReasons",
			"[].Capabilities.DeviceProfile", "[].NowPlayingItem.MediaStreams[].IsExternal"},
		Rules: map[string]livetest.Kind{"[].DeviceId": livetest.ID, "[].UserId": livetest.ID, "[].DeviceName": livetest.Name,
			"[].Client": livetest.Keep, "[].NowPlayingItem.MediaStreams[].Type": livetest.Keep, "[].ApplicationVersion": livetest.Keep, "[].LastPlaybackCheckIn": livetest.Time,
			"[].NowPlayingItem.Id": livetest.ID, "[].NowPlayingItem.MediaType": livetest.Keep, "[].PlayState.PlayMethod": livetest.Keep,
			"[].PlayState.MediaSourceId": livetest.ID, "[].TranscodingInfo.TranscodeReasons": livetest.Keep,
			// A device profile lists an app's codecs, containers and limits; its
			// name, id and identification are dropped.
			"[].Capabilities.DeviceProfile": livetest.Profile}},
	{Name: "devices", Match: livetest.Exact("/Devices"), Shape: devicesPage{},
		Optional: []string{"Items[].CustomName", "Items[].LastUserName"},
		Rules: map[string]livetest.Kind{"Items[].Id": livetest.ID, "Items[].Name": livetest.Name, "Items[].CustomName": livetest.Name,
			"Items[].AppName": livetest.Keep, "Items[].AppVersion": livetest.Keep, "Items[].LastUserName": livetest.Name,
			"Items[].DateLastActivity": livetest.Time}},
	{Name: "device-info", Match: livetest.Exact("/Devices/Info"), Shape: deviceUserInfo{}, Optional: []string{"LastUserId"},
		Rules: map[string]livetest.Kind{"LastUserId": livetest.ID}},
	{Name: "logs", Match: livetest.Exact("/System/Logs"), Shape: []logFile(nil),
		Rules: map[string]livetest.Kind{"[].Name": livetest.File, "[].DateCreated": livetest.Time, "[].DateModified": livetest.Time}},
	// A log file's text is the server's own words about the library: read, never recorded.
	{Name: "log", Match: livetest.Exact("/System/Logs/Log"), Text: true},
}}

func exercise(t *testing.T, s *livetest.Session) mediaserver.Info {
	c := New(s.URL, s.Key)
	s.Watch(c.HTTP)
	ctx := context.Background()
	info, err := c.Info(ctx)
	if err != nil {
		t.Fatalf("server info: %v", err)
	}
	files, err := c.Files(ctx)
	if err != nil {
		t.Errorf("library listing: %v", err)
	}
	if len(files) > 0 && s.Has("items-by-id") {
		if _, err := c.admissionItem(ctx, files[0].ItemID); err != nil {
			t.Errorf("one item, as the forecast reads it: %v", err)
		}
	}
	if s.Has("sessions") {
		if _, err := c.Sessions(ctx); err != nil {
			t.Errorf("sessions: %v", err)
		}
	}
	var devices []mediaserver.KnownDevice
	if s.Has("devices") {
		if devices, err = c.KnownDevices(ctx); err != nil {
			t.Errorf("devices: %v", err)
		}
	}
	if len(devices) > 0 && s.Has("device-info") {
		if _, err := c.deviceUser(ctx, devices[0].DeviceID); err != nil && !errors.Is(err, mediaserver.ErrNoUser) {
			t.Errorf("a device's last user: %v", err)
		}
	}
	if s.Has("logs") {
		logs, err := c.Logs(ctx)
		if err != nil {
			t.Errorf("log folder: %v", err)
		}
		if len(logs) > 0 && s.Has("log") {
			small := logs[0]
			for _, l := range logs {
				if l.Size < small.Size {
					small = l
				}
			}
			if _, err := c.Log(ctx, small.Name); err != nil && !errors.Is(err, mediaserver.ErrLogTooLarge) {
				t.Errorf("one log file: %v", err)
			}
		}
	}
	return info
}

func TestLive(t *testing.T) { liveSuite.Live(t) }

func TestRecordedAnswersReplay(t *testing.T) { liveSuite.Replay(t) }

// The recorder and the replay, against a simulated server whose answers hold
// private-looking values: none may reach a fixture, and what is recorded
// must replay through the adapter with every field in place.
func TestLiveRecordingRoundTrip(t *testing.T) {
	const film = "0123456789abcdef0123456789abcdef"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != `MediaBrowser Token="private-key"` {
			w.WriteHeader(401)
			return
		}
		var body string
		switch r.URL.Path {
		case "/System/Info":
			body = `{"ServerName":"private-server","Version":"10.11.3","LocalAddress":"http://private-server:8096"}`
		case "/Users":
			body = `[{"Id":"aaaabbbbccccdddd0000111122223333","Name":"private-person","Policy":{"IsAdministrator":true,"EnableAllFolders":true,"IsDisabled":false}}]`
		case "/Items":
			if r.URL.Query().Has("Ids") {
				body = `{"Items":[{"Id":"` + film + `","Type":"Movie","MediaType":"Video","LocationType":"FileSystem","Path":"/srv/private/Private Film (2001)/Private Film.mkv",
				 "MediaSources":[{"Id":"` + film + `","Path":"/srv/private/Private Film (2001)/Private Film.mkv","Protocol":"File","MediaStreams":[{"Type":"Video","VideoRangeType":"DOVIWithHDR10"}]}]}]}`
				break
			}
			body = `{"TotalRecordCount":1,"Items":[{"Id":"` + film + `","Name":"Private Film","Type":"Movie","Path":"/srv/private/Private Film (2001)/Private Film.mkv",
			 "Overview":"a private overview","People":[{"Name":"private actor"}],
			 "MediaSources":[{"Id":"` + film + `","Path":"/srv/private/Private Film (2001)/Private Film.mkv","Container":"mkv","Size":48213377351,
			  "MediaStreams":[{"Type":"Video","Codec":"hevc","VideoRangeType":"DOVIWithHDR10","DvProfile":8,"DvBlSignalCompatibilityId":1,"Width":3840,"Height":2160,"BitDepth":10,"Index":0,"IsDefault":true,"Title":"private"},
			   {"Type":"Audio","Codec":"truehd","Profile":"Dolby TrueHD","Channels":8,"Language":"eng","Index":1,"IsDefault":true}]}]}]}`
		case "/Sessions":
			body = `[{"DeviceId":"private-device-id-1","UserId":"aaaabbbbccccdddd0000111122223333","DeviceName":"Private Living Room","Client":"Jellyfin Android TV",
			  "ApplicationVersion":"0.18.0","LastPlaybackCheckIn":"2026-12-07T20:00:05.1234567Z","RemoteEndPoint":"192.0.2.7",
			  "NowPlayingItem":{"Id":"` + film + `","MediaType":"Video","Name":"Private Film",
			   "MediaStreams":[{"Type":"Video","Index":0,"Title":"private"},{"Type":"Audio","Index":1}]},
			  "PlayState":{"PlayMethod":"Transcode","MediaSourceId":"` + film + `","IsPaused":false,"PositionTicks":600000000,"SubtitleStreamIndex":-1},
			  "TranscodingInfo":{"IsVideoDirect":false,"IsAudioDirect":true,"TranscodeReasons":["VideoRangeTypeNotSupported"]},
			  "Capabilities":{"DeviceProfile":{"MaxStreamingBitrate":120000000}}}]`
		case "/Devices":
			body = `{"Items":[{"Id":"private-device-id-1","Name":"Private Living Room","AppName":"Jellyfin Android TV","AppVersion":"0.18.0",
			  "LastUserName":"private-person","DateLastActivity":"2026-12-07T20:00:05.1234567Z"}],"TotalRecordCount":1}`
		case "/Devices/Info":
			body = `{"LastUserId":"aaaabbbbccccdddd0000111122223333","Name":"Private Living Room"}`
		case "/System/Logs":
			body = `[{"Name":"log_private.log","DateCreated":"2026-12-07T00:00:00Z","DateModified":"2026-12-07T20:00:00Z","Size":2048}]`
		case "/System/Logs/Log":
			w.Write([]byte("a log line naming /srv/private/Private Film.mkv\n"))
			return
		default:
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body))
	}))
	defer srv.Close()
	liveSuite.RoundTrip(t, srv.URL, "private-key", []string{"private", "Private", film, "aaaabbbbccccdddd", "48213377351", "192.0.2.7"})
}
