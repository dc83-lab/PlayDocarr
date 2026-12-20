package emby

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// fakeEmby answers the three reads the adapter makes, in Emby's own shapes
// (OpenAPI document, server 4.10), and checks the token header on each.
func fakeEmby(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "k" {
			w.WriteHeader(401)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("adapter sent %s %s; it only reads", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/System/Info":
			w.Write([]byte(`{"ServerName":"home","Version":"4.10.2.0"}`))
		case "/Items":
			if r.URL.Query().Get("StartIndex") != "0" {
				w.Write([]byte(`{"Items":[],"TotalRecordCount":2}`))
				return
			}
			w.Write([]byte(`{"TotalRecordCount":2,"Items":[
			 {"Id":"m1","Name":"A Film","Type":"Movie","Path":"/media/a.mkv","MediaSources":[{"Id":"s1","Container":"mkv","Size":100,
			  "MediaStreams":[{"Type":"Video","Codec":"HEVC","Width":3840,"Height":2160,"BitDepth":10,"VideoRange":"HDR","ExtendedVideoType":"DolbyVision","ExtendedVideoSubType":"DoviProfile76"},
			   {"Type":"Audio","Codec":"TRUEHD","Channels":8,"Language":"eng","IsDefault":true,"Index":1}]}]},
			 {"Id":"e1","Name":"Pilot","SeriesName":"A Show","Type":"Episode","MediaSources":[{"Id":"s2","Path":"/media/show/e1.mp4","Container":"mp4",
			  "MediaStreams":[{"Type":"Video","Codec":"h264","VideoRange":"SDR","ExtendedVideoType":"None","ExtendedVideoSubType":"None"}]}]}]}`))
		case "/Sessions":
			w.Write([]byte(`[
			 {"DeviceId":"tv","DeviceName":"Living room","Client":"Emby for Android TV","ApplicationVersion":"2.1",
			  "LastPlaybackCheckIn":"2026-12-07T20:00:05.0000000",
			  "NowPlayingItem":{"Id":"m1","MediaType":"Video","MediaStreams":[{"Type":"Subtitle","Index":0,"IsExternal":true},{"Type":"Video","Index":1},{"Type":"Audio","Index":2},
			   {"Type":"Subtitle","Index":3}]},"PlayState":{"PlayMethod":"Transcode","MediaSourceId":"s1","IsPaused":true,"PositionTicks":600000000,"SubtitleStreamIndex":3},
			  "TranscodingInfo":{"IsVideoDirect":false,"IsAudioDirect":true,"TranscodeReasons":["VideoRangeNotSupported"]}},
			 {"DeviceId":"phone","DeviceName":"Phone","Client":"Emby for iOS","NowPlayingItem":{"Id":"song","MediaType":"Audio"},"PlayState":{"PlayMethod":"DirectPlay"}},
			 {"DeviceId":"idle","DeviceName":"Idle","Client":"Emby Web"}]`))
		case "/Devices":
			w.Write([]byte(`{"Items":[
			 {"Name":"Living room","Id":"7","ReportedDeviceId":"tv","LastUserName":"viewer","AppName":"Emby for Android TV","AppVersion":"2.5.05g",
			  "LastUserId":"u1","DateLastActivity":"2026-12-08T21:14:03.0000000Z","IconUrl":""},
			 {"Name":"Old box","Id":"8","LastUserName":"viewer","AppName":"Emby Theater","AppVersion":"3.0","DateLastActivity":"2026-11-01T10:00:00Z"},
			 {"Name":"broken","Id":"","ReportedDeviceId":"","AppName":"X"}],"TotalRecordCount":3}`))
		default:
			w.WriteHeader(404)
		}
	}))
}

func TestEmbyReadsLibrarySessionsAndInfo(t *testing.T) {
	s := fakeEmby(t)
	defer s.Close()
	c := New(s.URL+"/", "k")
	ctx := context.Background()
	info, err := c.Info(ctx)
	if err != nil || info.String() != "home 4.10.2.0" || info.Kind != "emby" {
		t.Fatalf("%v %v", info, err)
	}
	files, err := c.Files(ctx)
	if err != nil || len(files) != 2 {
		t.Fatalf("%v %v", files, err)
	}
	a, e := files[0], files[1]
	if a.Path != "/media/a.mkv" || a.Video.Codec != "hevc" || a.Video.DVProfile != 7 || a.Video.DVCompatID != 6 ||
		!a.Video.DVEnhancementLayer || a.Video.Range != "DolbyVision" || len(a.Audio) != 1 || a.Audio[0].Codec != "truehd" {
		t.Fatalf("%+v %+v", a, a.Video)
	}
	if a.Kind != "movie" || e.Kind != "episode" {
		t.Fatalf("kinds %q %q", a.Kind, e.Kind)
	}
	if e.Title != "A Show — Pilot" || e.Video.DVProfile != 0 || e.Video.Range != "SDR" || e.Path != "/media/show/e1.mp4" {
		t.Fatalf("%+v %+v", e, e.Video)
	}

	snap, err := c.Sessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Busy) != 2 || len(snap.Playing) != 1 || len(snap.Profiles) != 0 {
		t.Fatalf("%+v", snap)
	}
	o := snap.Playing[0]
	if o.Method != "Transcode" || o.SourceID != "s1" || o.VideoDirect || !o.AudioDirect || o.Reasons[0] != "VideoRangeNotSupported" || o.ClientVersion != "2.1" ||
		!o.Paused || o.Position != time.Minute {
		t.Fatalf("%+v", o)
	}
	if o.SubtitleIndex == nil || *o.SubtitleIndex != 2 {
		t.Fatalf("subtitles on: %v", o.SubtitleIndex)
	}
	// The app's own last report; a date without a zone is UTC.
	if want := time.Date(2026, 12, 7, 20, 0, 5, 0, time.UTC); !o.CheckIn.Equal(want) {
		t.Fatalf("check-in: %v", o.CheckIn)
	}
	if _, err := New(s.URL, "wrong").Info(ctx); err == nil {
		t.Fatal("a wrong key was accepted")
	}
}

// The device list names a player by the id its sessions carry: Emby's
// ReportedDeviceId, its own row Id only when no reported one is kept.
func TestEmbyKnownDevices(t *testing.T) {
	s := fakeEmby(t)
	defer s.Close()
	got, err := New(s.URL, "k").KnownDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	tv := got[0]
	if tv.DeviceID != "tv" || tv.Name != "Living room" || tv.App != "Emby for Android TV" || tv.AppVersion != "2.5.05g" ||
		tv.LastUser != "viewer" || !tv.LastActivity.Equal(time.Date(2026, 12, 8, 21, 14, 3, 0, time.UTC)) {
		t.Fatalf("%+v", tv)
	}
	if got[1].DeviceID != "8" || got[1].App != "Emby Theater" {
		t.Fatalf("%+v", got[1])
	}
	if _, err := New(s.URL, "wrong").KnownDevices(context.Background()); err == nil {
		t.Fatal("a refused key gave a list")
	}
}

func TestDolbyVisionSubTypes(t *testing.T) {
	for sub, want := range map[string][2]int{"DoviProfile81": {8, 1}, "DoviProfile76": {7, 6}, "DoviProfile50": {5, 0},
		"DoviProfile84": {8, 4}, "DoviProfile02": {0, 0}, "None": {0, 0}, "": {0, 0}, "Hdr10": {0, 0}, "DoviProfileXY": {0, 0}} {
		p, c := DolbyVision(sub)
		if p != want[0] || c != want[1] {
			t.Errorf("%q = %d,%d want %v", sub, p, c, want)
		}
	}
}

// Emby's DirectStream without TranscodingInfo is the original file sent over
// HTTP unchanged (live, Emby for Android TV, 2026-12-09): direct play for the
// doctor. With TranscodingInfo it stays what Emby said.
func TestEmbyUnchangedDirectStreamIsDirectPlay(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[
		 {"DeviceId":"tv","DeviceName":"TV","Client":"AndroidTv","NowPlayingItem":{"Id":"a","MediaType":"Video"},"PlayState":{"PlayMethod":"DirectStream","MediaSourceId":"a","SubtitleStreamIndex":-1}},
		 {"DeviceId":"tv2","DeviceName":"TV2","Client":"AndroidTv","NowPlayingItem":{"Id":"b","MediaType":"Video"},"PlayState":{"PlayMethod":"DirectStream","MediaSourceId":"b"},
		  "TranscodingInfo":{"IsVideoDirect":true,"IsAudioDirect":true,"TranscodeReasons":["ContainerNotSupported"]}}]`))
	}))
	defer s.Close()
	snap, err := New(s.URL, "k").Sessions(context.Background())
	if err != nil || len(snap.Playing) != 2 {
		t.Fatalf("%+v %v", snap, err)
	}
	// -1 is subtitles off.
	if snap.Playing[0].SubtitleIndex != nil || snap.Playing[1].SubtitleIndex != nil {
		t.Fatalf("subtitles on: %+v", snap.Playing)
	}
	if snap.Playing[0].Method != "DirectPlay" || snap.Playing[1].Method != "DirectStream" {
		t.Fatalf("methods %q %q", snap.Playing[0].Method, snap.Playing[1].Method)
	}
}
