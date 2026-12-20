package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

const probed = `{"Items":[{"Id":"i1","Type":"Movie","MediaType":"Video","LocationType":"FileSystem","Path":"/media/a.mkv",
 "MediaSources":[{"Id":"s1","Path":"/media/a.mkv","Protocol":"File","MediaStreams":[{"Type":"Video"},{"Type":"Audio"}]}]}]}`

// probedP7 is the same file probed as Dolby Vision profile 7 (HDR10 base layer).
var probedP7 = strings.Replace(probed, `{"Type":"Video"}`, `{"Type":"Video","VideoRangeType":"DOVIWithEL"}`, 1)

// fakeServer answers the item read with item and counts PlaybackInfo calls.
func fakeServer(t *testing.T, item string, posts *int32, body *string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/Items":
			if r.URL.Query().Get("Ids") != "i1" {
				t.Errorf("item read asked for %q", r.URL.Query().Get("Ids"))
			}
			w.Write([]byte(item))
		case r.Method == "POST" && r.URL.Path == "/Items/i1/PlaybackInfo":
			atomic.AddInt32(posts, 1)
			b, _ := io.ReadAll(r.Body)
			*body = string(b)
			w.Write([]byte(`{"MediaSources":[{"Id":"s1","SupportsDirectPlay":false,"SupportsDirectStream":false,
			  "SupportsTranscoding":true,"TranscodeReasons":["VideoRangeTypeNotSupported","AudioCodecNotSupported"]}]}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
}

func TestForecastAsksOnceForAProbedLocalFileAndOpensNothing(t *testing.T) {
	var posts int32
	var body string
	srv := fakeServer(t, probed, &posts, &body)
	defer srv.Close()
	f, err := New(srv.URL, "k").Forecast(context.Background(), mediaserver.ForecastRequest{
		ItemID: "i1", SourceID: "s1", UserID: "u1", Profile: json.RawMessage(`{"Name":"tv"}`), MaxBitrate: 80_000_000})
	if err != nil || posts != 1 {
		t.Fatalf("%v, %d calls", err, posts)
	}
	if f.DirectPlay || f.DirectStream || !f.Transcode || len(f.Reasons) != 2 {
		t.Fatalf("%+v", f)
	}
	var sent map[string]any
	json.Unmarshal([]byte(body), &sent)
	if sent["AutoOpenLiveStream"] != false || sent["MediaSourceId"] != "s1" || sent["UserId"] != "u1" ||
		sent["DeviceProfile"].(map[string]any)["Name"] != "tv" {
		t.Fatalf("request body = %s", body)
	}
}

// The runner names the player's device, not a user: the user is the one
// Jellyfin last saw on that device, because an API-key call with a device
// profile and no user fails on Jellyfin 12.4. Only that id is read from the
// device record.
func TestForecastAsksAsTheDevicesLastUser(t *testing.T) {
	for name, c := range map[string]struct {
		device, answer string
		want           string // UserId sent; "" = no PlaybackInfo call
	}{
		"last user":      {"dev1", `{"Id":"dev1","LastUserId":"5f0c1e2a9b7d4c3e8a1f2b3c4d5e6f70","AccessToken":"secret"}`, "5f0c1e2a9b7d4c3e8a1f2b3c4d5e6f70"},
		"no last user":   {"dev1", `{"Id":"dev1"}`, ""},
		"empty guid":     {"dev1", `{"Id":"dev1","LastUserId":"00000000-0000-0000-0000-000000000000"}`, ""},
		"unknown device": {"gone", ``, ""},
	} {
		var posts int32
		var body string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == "GET" && r.URL.Path == "/Items":
				w.Write([]byte(probed))
			case r.Method == "GET" && r.URL.Path == "/Devices/Info" && r.URL.Query().Get("id") == "dev1":
				w.Write([]byte(c.answer))
			case r.Method == "GET" && r.URL.Path == "/Devices/Info":
				w.WriteHeader(404)
			case r.Method == "POST" && r.URL.Path == "/Items/i1/PlaybackInfo":
				atomic.AddInt32(&posts, 1)
				b, _ := io.ReadAll(r.Body)
				body = string(b)
				w.Write([]byte(`{"MediaSources":[{"Id":"s1","SupportsDirectPlay":true}]}`))
			default:
				t.Errorf("%s: unexpected %s %s", name, r.Method, r.URL.Path)
				w.WriteHeader(404)
			}
		}))
		_, err := New(srv.URL, "k").Forecast(context.Background(), mediaserver.ForecastRequest{
			ItemID: "i1", SourceID: "s1", DeviceID: c.device, Profile: json.RawMessage(`{}`)})
		srv.Close()
		var sent struct{ UserId string }
		json.Unmarshal([]byte(body), &sent)
		switch {
		case c.want == "" && (!errors.Is(err, mediaserver.ErrNoUser) || posts != 0 || strings.Contains(fmt.Sprint(err), "secret")):
			t.Errorf("%s: err=%v, %d calls", name, err, posts)
		case c.want != "" && (err != nil || posts != 1 || sent.UserId != c.want || strings.Contains(body, "secret")):
			t.Errorf("%s: err=%v, %d calls, body %s", name, err, posts, body)
		}
	}
	// Neither a user nor a device: nothing is asked.
	if _, err := New("http://127.0.0.1:1", "k").Forecast(context.Background(), mediaserver.ForecastRequest{
		ItemID: "i1", Profile: json.RawMessage(`{}`)}); err == nil {
		t.Error("asked without a user or device")
	}
}

// Each of these would make Jellyfin refresh metadata, or is not a local file:
// the doctor must not ask at all.
func TestForecastRefusesWithZeroCallsWhenAskingCouldChangeTheServer(t *testing.T) {
	cases := map[string]string{
		"strm item":       strings.Replace(probed, `"Path":"/media/a.mkv",`+"\n", `"Path":"/media/a.STRM",`+"\n", 1),
		"strm source":     strings.Replace(probed, `"Path":"/media/a.mkv","Protocol"`, `"Path":"/media/a.strm","Protocol"`, 1),
		"unprobed":        strings.Replace(probed, `[{"Type":"Video"},{"Type":"Audio"}]`, `[]`, 1),
		"audio only":      strings.Replace(probed, `{"Type":"Video"},`, ``, 1),
		"remote protocol": strings.Replace(probed, `"Protocol":"File"`, `"Protocol":"Http"`, 1),
		"virtual":         strings.Replace(probed, `"LocationType":"FileSystem"`, `"LocationType":"Virtual"`, 1),
		"no path":         strings.Replace(probed, `"Path":"/media/a.mkv",`+"\n", `"Path":"",`+"\n", 1),
		"not video":       strings.Replace(probed, `"MediaType":"Video"`, `"MediaType":"Audio"`, 1),
		"a series":        strings.Replace(probed, `"Type":"Movie"`, `"Type":"Series"`, 1),
		"no sources":      `{"Items":[{"Id":"i1","Type":"Movie","MediaType":"Video","LocationType":"FileSystem","Path":"/m/a.mkv","MediaSources":[]}]}`,
		"not found":       `{"Items":[]}`,
	}
	for name, item := range cases {
		if item == probed {
			t.Fatalf("%s: the case did not change the item", name)
		}
		var posts int32
		var body string
		srv := fakeServer(t, item, &posts, &body)
		_, err := New(srv.URL, "k").Forecast(context.Background(), mediaserver.ForecastRequest{
			ItemID: "i1", SourceID: "s1", UserID: "u1", Profile: json.RawMessage(`{}`)})
		srv.Close()
		if !errors.Is(err, mediaserver.ErrNotAdmitted) || posts != 0 {
			t.Errorf("%s: err=%v, %d PlaybackInfo calls; want not admitted and 0", name, err, posts)
		}
	}
}

func TestForecastRefusesASourceTheItemNoLongerHas(t *testing.T) {
	var posts int32
	var body string
	srv := fakeServer(t, probed, &posts, &body)
	defer srv.Close()
	_, err := New(srv.URL, "k").Forecast(context.Background(), mediaserver.ForecastRequest{
		ItemID: "i1", SourceID: "gone", UserID: "u1", Profile: json.RawMessage(`{}`)})
	if !errors.Is(err, mediaserver.ErrNotAdmitted) || posts != 0 || strings.Contains(err.Error(), "gone") {
		t.Fatalf("err=%v, %d PlaybackInfo calls", err, posts)
	}
}

func TestForecastSaysWhatATranscodeWouldProduce(t *testing.T) {
	for answer, want := range map[string][2]string{
		`"SupportsDirectPlay":true,"TranscodingUrl":"/v?VideoCodec=h264"`: {"", diagnose.HDRNone},
		`"TranscodingUrl":"/v?VideoCodec=h264"`:                           {"h264", diagnose.HDRSDR},
		`"SupportsTranscoding":true`:                                      {"", diagnose.HDRUnknown},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" {
				w.Write([]byte(probed))
				return
			}
			w.Write([]byte(`{"MediaSources":[{"Id":"s1",` + answer + `}]}`))
		}))
		f, err := New(srv.URL, "k").Forecast(context.Background(), mediaserver.ForecastRequest{
			ItemID: "i1", SourceID: "s1", UserID: "u1", Profile: json.RawMessage(`{}`)})
		srv.Close()
		if err != nil || f.VideoCodec != want[0] || f.HDROutcome != want[1] {
			t.Errorf("%s: %+v %v", answer, f, err)
		}
	}
}

func TestTranscodeTarget(t *testing.T) {
	copied := []string{"AudioCodecNotSupported", "VideoRangeTypeNotSupported"}
	for _, c := range []struct{ url, codec, hdr string }{
		{"", "", diagnose.HDRUnknown},
		{"://", "", diagnose.HDRUnknown},
		{"/videos/x/master.m3u8", "", diagnose.HDRUnknown},
		{"/videos/x/master.m3u8?VideoCodec=h264&AudioCodec=aac", "h264", diagnose.HDRSDR},
		{"/videos/x/master.m3u8?videoCodec=AVC", "h264", diagnose.HDRSDR},
		{"/videos/x/master.m3u8?VideoCodec=h264,hevc&hevc-rangetype=HDR10", "h264", diagnose.HDRSDR},
		{"/videos/x/master.m3u8?VideoCodec=hevc", "hevc", diagnose.HDRUnknown},
		{"/videos/x/master.m3u8?VideoCodec=hevc&hevc-rangetype=HDR10,HLG", "hevc", diagnose.HDRKept},
		{"/videos/x/master.m3u8?VideoCodec=hevc,h264&hevc-rangetype=HDR10%7CDOVI", "hevc", diagnose.HDRKept},
		{"/videos/x/master.m3u8?VideoCodec=h265&h265-rangetype=HDR10", "hevc", diagnose.HDRKept},
		{"/videos/x/master.m3u8?VideoCodec=av1&VideoRangeType=DOVIWithHDR10,HDR10", "av1", diagnose.HDRKept},
		{"/videos/x/master.m3u8?VideoCodec=av1&VideoRangeType=DOVIWithHDR10", "av1", diagnose.HDRUnknown},
		{"/videos/x/master.m3u8?VideoCodec=hevc&hevc-rangetype=SDR", "hevc", diagnose.HDRSDR},
		{"/videos/x/master.m3u8?VideoCodec=hevc&hevc-rangetype=SDR,HDR10", "hevc", diagnose.HDRKept},
		{"/videos/x/master.m3u8?VideoCodec=hevc&hevc-rangetype=Unknown", "hevc", diagnose.HDRSDR},
		{"/videos/x/master.m3u8?VideoCodec=hevc&hevc-rangetype=", "hevc", diagnose.HDRUnknown},
		{"/videos/x/master.m3u8?VideoCodec=hevc&hevc-rangetype=Unknown,SDR", "hevc", diagnose.HDRSDR},
		// The shape Jellyfin 12.4 answered for a profile 7 file and an Android TV report profile.
		{realTranscodingURL, "hevc", diagnose.HDRKept},
		{"/videos/x/master.m3u8?VideoCodec=hevc&hevc-rangetype=SDR&RangeType=HDR10", "hevc", diagnose.HDRSDR},
		{"/videos/x/master.m3u8?VideoCodec=hevc&h264-rangetype=SDR", "hevc", diagnose.HDRUnknown},
		{"/videos/x/master.m3u8?VideoCodec=vp9&vp9-rangetype=HDR10", "vp9", diagnose.HDRUnknown},
	} {
		if codec, hdr := transcodeTarget(c.url, copied, "DOVIWithEL"); codec != c.codec || hdr != c.hdr {
			t.Errorf("%s: %q %q, want %q %q", c.url, codec, hdr, c.codec, c.hdr)
		}
	}
	// A reason that may re-encode the video: the server may well encode H.264
	// (HEVC encoding is off by default), so whether HDR survives is unknown.
	mixed := "/videos/x/master.m3u8?VideoCodec=hevc,h264&hevc-rangetype=SDR,HDR10&h264-rangetype=SDR"
	for _, c := range []struct {
		reasons []string
		hdr     string
	}{
		{copied, diagnose.HDRKept},
		{[]string{"ContainerNotSupported", "AudioChannelsNotSupported"}, diagnose.HDRKept},
		// Subtitles may be burnt in, which re-encodes the video.
		{[]string{"ContainerNotSupported", "SubtitleCodecNotSupported"}, diagnose.HDRUnknown},
		{[]string{"AudioCodecNotSupported", "VideoCodecNotSupported"}, diagnose.HDRUnknown},
		{[]string{"ContainerBitrateExceedsLimit"}, diagnose.HDRUnknown},
		{[]string{"VideoResolutionNotSupported"}, diagnose.HDRUnknown},
		{nil, diagnose.HDRUnknown},
	} {
		if _, hdr := transcodeTarget(mixed, c.reasons, "DOVIWithEL"); hdr != c.hdr {
			t.Errorf("%v: %q, want %q", c.reasons, hdr, c.hdr)
		}
	}
	// A refused range is dropped to the base layer only when the file has an
	// HDR10 one and the player takes HDR10; otherwise the video is tone-mapped.
	for _, c := range []struct{ source, url, hdr string }{
		{"DOVIWithHDR10", mixed, diagnose.HDRKept},
		{"DOVI", mixed, diagnose.HDRUnknown},
		{"HLG", mixed, diagnose.HDRUnknown},
		{"", mixed, diagnose.HDRUnknown},
		{"DOVIWithEL", "/videos/x/master.m3u8?VideoCodec=hevc&hevc-rangetype=HLG", diagnose.HDRUnknown},
	} {
		if _, hdr := transcodeTarget(c.url, copied, c.source); hdr != c.hdr {
			t.Errorf("%s %s: %q, want %q", c.source, c.url, hdr, c.hdr)
		}
	}
	if _, hdr := transcodeTarget("/videos/x/master.m3u8?VideoCodec=hevc&hevc-rangetype=HDR10", []string{"VideoCodecNotSupported"}, "DOVIWithEL"); hdr != diagnose.HDRUnknown {
		t.Errorf("hevc alone, re-encoded: %q", hdr)
	}
}

// realTranscodingURL has the shape of a Jellyfin 12.4 PlaybackInfo answer for
// a Dolby Vision profile 7 file with an Android TV app's own report profile
// (ids invented): HEVC first, HDR10 among the allowed ranges, and the reasons
// in the query while MediaSource.TranscodeReasons stays empty.
const realTranscodingURL = "/videos/0f1e2d3c/master.m3u8?DeviceId=example&MediaSourceId=s1&VideoCodec=hevc,h264" +
	"&AudioCodec=aac,mp3&AudioStreamIndex=1&VideoBitrate=180000000&AudioBitrate=384000&MaxFramerate=23.976025" +
	"&api_key=redacted&TranscodingMaxAudioChannels=8&RequireAvc=false&EnableAudioVbrEncoding=true" +
	"&Tag=abc&SegmentContainer=ts&MinSegments=1&BreakOnNonKeyFrames=True" +
	"&hevc-level=153&hevc-videobitdepth=10&hevc-profile=main10" +
	"&hevc-rangetype=Unknown,SDR,HDR10,HDR10Plus,HLG,DOVIWithHDR10,DOVIWithHDR10Plus" +
	"&h264-rangetype=SDR&TranscodeReasons=AudioCodecNotSupported,VideoRangeTypeNotSupported"

func TestForecastReadsReasonsAndHDRFromTheTranscodingURL(t *testing.T) {
	for name, field := range map[string]string{"null": `null`, "empty list": `[]`, "absent": ``, "own": `["AudioCodecNotSupported","VideoRangeTypeNotSupported"]`} {
		answer := `"SupportsDirectPlay":false,"SupportsDirectStream":false,"SupportsTranscoding":true,` +
			`"TranscodingUrl":"` + realTranscodingURL + `"`
		if field != "" {
			answer += `,"TranscodeReasons":` + field
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" {
				w.Write([]byte(probedP7))
				return
			}
			w.Write([]byte(`{"MediaSources":[{"Id":"s1",` + answer + `}]}`))
		}))
		f, err := New(srv.URL, "k").Forecast(context.Background(), mediaserver.ForecastRequest{
			ItemID: "i1", SourceID: "s1", UserID: "u1", Profile: json.RawMessage(`{}`)})
		srv.Close()
		if err != nil || !f.Transcode || f.VideoCodec != "hevc" || f.HDROutcome != diagnose.HDRKept ||
			strings.Join(f.Reasons, ",") != "AudioCodecNotSupported,VideoRangeTypeNotSupported" {
			t.Errorf("%s: %+v %v", name, f, err)
		}
	}
	// Any spelling of the parameter, repeated or with spaces, is read.
	if r := urlReasons("/v?TranscodeReasons=A,%20B&transcodereasons=C"); len(r) != 3 {
		t.Errorf("url reasons: %q", r)
	}
	for _, u := range []string{"", "://", "/v?VideoCodec=hevc"} {
		if r := urlReasons(u); r != nil {
			t.Errorf("%q: %q", u, r)
		}
	}
}

func TestReasonsReadsAListOrACommaString(t *testing.T) {
	if r := reasons(json.RawMessage(`"A, B"`)); len(r) != 2 || r[1] != "B" {
		t.Fatal(r)
	}
	if r := reasons(json.RawMessage(`null`)); len(r) != 0 {
		t.Fatal(r)
	}
}
