package main

import (
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// The fake Jellyfin answers only what the doctor asks a real one. Anything
// else is logged, so a new request in `playdocarr serve` shows up as a 404 here.
// The same port serves the fake Radarr, Sonarr and qBittorrent under their
// own path prefixes (connectors.go).

// Devices on the fake server. The TV app is what the bundled profile
// describes (its match_clients); the tablet is a second, unrelated player.
const (
	tvDeviceID     = "demo-device-living-room-tv"
	tvDevice       = "Living Room TV"
	tvClient       = "Jellyfin Android TV"
	tvVersion      = "0.18.4"
	tabletDeviceID = "demo-device-tablet"
	tabletDevice   = "Kitchen Tablet"
	tabletClient   = "Jellyfin Android"
	tabletVersion  = "2.6.1"
	webDeviceID    = "demo-device-browser"
	// serverVersion is a Jellyfin version this release is tested with
	// (mediaserver.TestedVersions), so the demo shows no "not tested, fixes
	// are refused" warning a real tested install never shows. The web client
	// ships with the server, so it carries the same version.
	serverVersion = "10.11.4"
)

// tvProfile is a shortened device profile of the kind a TV app reports.
const tvProfile = `{"Name":"Jellyfin Android TV","MaxStreamingBitrate":120000000,
"DirectPlayProfiles":[{"Container":"mkv,mp4,ts,webm","Type":"Video","VideoCodec":"h264,hevc,vp9,av1","AudioCodec":"aac,ac3,eac3,mp3,opus,flac"}],
"CodecProfiles":[{"Type":"Video","Codec":"hevc","Conditions":[{"Condition":"EqualsAny","Property":"VideoRangeType","Value":"SDR|HDR10|HLG|DOVIWithHDR10"}]}],
"SubtitleProfiles":[{"Format":"srt","Method":"External"},{"Format":"ass","Method":"Encode"}]}`

// fakeHandler serves the library as it is listed now, after the stage 3
// fixes (listedLibrary).
func fakeHandler(logf func(string, ...any)) http.Handler { return fakeHandlerOf(logf, listedLibrary()) }

// fakeHandlerOf serves lib as the media server's listing; a test passes the
// library as it was listed before the stage 3 fixes.
func fakeHandlerOf(logf func(string, ...any), lib fakeLibrary) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /System/Info", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ServerName": "Demo Media Server", "Version": serverVersion, "Id": idOf("server")})
	})
	mux.HandleFunc("GET /System/Info/Public", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ServerName": "Demo Media Server", "Version": serverVersion, "Id": idOf("server")})
	})
	mux.HandleFunc("GET /Items", lib.items)
	mux.HandleFunc("GET /Users", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []map[string]any{{"Id": idOf("user"), "Policy": map[string]any{"IsAdministrator": true, "EnableAllFolders": true}}})
	})
	mux.HandleFunc("GET /Sessions", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, sessions())
	})
	mux.HandleFunc("POST /Items/{id}/PlaybackInfo", lib.playbackInfo)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		logf("fake jellyfin: unknown request %s %s", r.Method, r.URL.RequestURI())
		http.NotFound(w, r)
	})
	jf, conns := auth(mux, logf), connectorsHandler(logf)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isConnectorPath(r.URL.Path) {
			conns.ServeHTTP(w, r)
			return
		}
		jf.ServeHTTP(w, r)
	})
}

// auth refuses a request without the header a Jellyfin client sends; the key
// itself is not checked.
func auth(next http.Handler, logf func(string, ...any)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "MediaBrowser Token=") {
			logf("fake jellyfin: %s %s without a token", r.Method, r.URL.Path)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// fakeLibrary is the listing the fake media server answers with.
type fakeLibrary []demoItem

func (lib fakeLibrary) items(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list := []demoItem(lib)
	if ids := q.Get("Ids"); ids != "" {
		want := map[string]bool{}
		for _, id := range strings.Split(ids, ",") {
			want[id] = true
		}
		list = nil
		for _, it := range lib {
			// A copy's id names its film too (playbackInfo).
			if want[it.ID] || slices.ContainsFunc(it.MediaSources, func(ms demoSource) bool { return want[ms.ID] }) {
				list = append(list, it)
			}
		}
	}
	total := len(list)
	start, _ := strconv.Atoi(q.Get("StartIndex"))
	limit, err := strconv.Atoi(q.Get("Limit"))
	if err != nil || limit <= 0 {
		limit = total
	}
	start = min(max(start, 0), total)
	end := min(start+limit, total)
	page := list[start:end]
	if page == nil {
		page = []demoItem{}
	}
	writeJSON(w, map[string]any{"Items": page, "TotalRecordCount": total, "StartIndex": start})
}

// sessions: the TV transcodes a profile 7 film right now, the tablet and a
// browser are connected but idle.
func sessions() []map[string]any {
	playing := byTitle("Northern Static")
	return []map[string]any{
		{"DeviceId": tvDeviceID, "DeviceName": tvDevice, "Client": tvClient, "ApplicationVersion": tvVersion,
			"NowPlayingItem": map[string]any{"Id": playing.ID, "Name": playing.Name, "MediaType": "Video"},
			"PlayState":      map[string]any{"PlayMethod": "Transcode", "MediaSourceId": playing.ID, "IsPaused": false},
			"TranscodingInfo": map[string]any{"IsVideoDirect": false, "IsAudioDirect": false,
				"TranscodeReasons": []string{"VideoRangeTypeNotSupported", "AudioCodecNotSupported"}},
			"Capabilities": map[string]any{"DeviceProfile": json.RawMessage(tvProfile)}},
		{"DeviceId": tabletDeviceID, "DeviceName": tabletDevice, "Client": tabletClient, "ApplicationVersion": tabletVersion,
			"PlayState": map[string]any{}, "Capabilities": map[string]any{}},
		{"DeviceId": webDeviceID, "DeviceName": "Firefox", "Client": "Jellyfin Web", "ApplicationVersion": serverVersion,
			"PlayState": map[string]any{}},
	}
}

// playbackInfo answers the dry run: profile 7, TrueHD, DTS and AVI files
// would be transcoded, everything else plays directly.
func (lib fakeLibrary) playbackInfo(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	for _, it := range lib {
		// A copy is a version of its own on the server: asked by its id, the
		// answer lists the film's versions, as for the film.
		if it.ID != id && !slices.ContainsFunc(it.MediaSources, func(ms demoSource) bool { return ms.ID == id }) {
			continue
		}
		var srcs []map[string]any
		for _, ms := range it.MediaSources {
			reasons := []string{}
			for _, s := range ms.MediaStreams {
				switch {
				case s.Type == "Video" && s.DvProfile != nil && (*s.DvProfile == 7 || *s.DvProfile == 5):
					reasons = append(reasons, "VideoRangeTypeNotSupported")
				case s.Type == "Video" && s.Codec == "mpeg4":
					reasons = append(reasons, "VideoCodecNotSupported")
				case s.Type == "Audio" && s.IsDefault && (s.Codec == "truehd" || s.Codec == "dts"):
					reasons = append(reasons, "AudioCodecNotSupported")
				}
			}
			if ms.Container == "avi" {
				reasons = append(reasons, "ContainerNotSupported")
			}
			direct := len(reasons) == 0
			srcs = append(srcs, map[string]any{"Id": ms.ID, "SupportsDirectPlay": direct, "SupportsDirectStream": direct,
				"SupportsTranscoding": true, "TranscodeReasons": reasons})
		}
		writeJSON(w, map[string]any{"MediaSources": srcs, "PlaySessionId": idOf("play" + id)})
		return
	}
	writeJSON(w, map[string]any{"MediaSources": []any{}, "ErrorCode": "NoCompatibleStream"})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("fake jellyfin: %v", err)
	}
}
