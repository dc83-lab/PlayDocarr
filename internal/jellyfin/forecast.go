package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

// admissionItem is what the admission rule reads about an item. It comes from
// the same plain item listing the library scan uses, which starts nothing.
type admissionItem struct {
	ID           string `json:"Id"`
	Type         string `json:"Type"`
	MediaType    string `json:"MediaType"`
	LocationType string `json:"LocationType"`
	Path         string `json:"Path"`
	MediaSources []struct {
		ID           string            `json:"Id"`
		Path         string            `json:"Path"`
		Protocol     string            `json:"Protocol"`
		MediaStreams []admissionStream `json:"MediaStreams"`
	} `json:"MediaSources"`
}

// videoRange is the range type of the source's video, as Jellyfin's own probe
// named it ("" when it did not).
func (it admissionItem) videoRange(sourceID string) string {
	for _, ms := range it.MediaSources {
		if sourceID != "" && ms.ID != sourceID {
			continue
		}
		for _, st := range ms.MediaStreams {
			if st.Type == "Video" {
				return st.VideoRangeType
			}
		}
		return ""
	}
	return ""
}

// admit decides whether asking Jellyfin's PlaybackInfo about this item is
// safe. Jellyfin answers a PlaybackInfo for a .strm item, or for one whose
// first media source has no video or audio stream yet, by running a full
// metadata refresh with a remote probe (MediaSourceManager.
// GetPlaybackMediaSources). That would be the doctor changing the server, so
// anything not proven to be an already-probed local video file is refused and
// its verdict stays "unknown".
func admit(it admissionItem, sourceID string) (bool, string) {
	switch {
	case it.Type != "Movie" && it.Type != "Episode":
		return false, "not a movie or an episode"
	case !strings.EqualFold(it.MediaType, "Video"):
		return false, "not a video item"
	case it.LocationType != "" && it.LocationType != "FileSystem":
		return false, "not a file on the server's disk (location " + it.LocationType + ")"
	case it.Path == "":
		return false, "the item has no known path"
	case strings.HasSuffix(strings.ToLower(it.Path), ".strm"):
		return false, ".strm items are probed remotely when asked about"
	case len(it.MediaSources) == 0:
		return false, "the item has no media source yet"
	}
	first := it.MediaSources[0]
	if !hasVideo(first.MediaStreams) {
		return false, "the first media source has not been probed (no video stream yet)"
	}
	for _, ms := range it.MediaSources {
		if sourceID != "" && ms.ID != sourceID {
			continue
		}
		switch {
		case ms.Protocol != "" && ms.Protocol != "File":
			return false, "the media source is not a local file (protocol " + ms.Protocol + ")"
		case strings.HasSuffix(strings.ToLower(ms.Path), ".strm"):
			return false, ".strm sources are probed remotely when asked about"
		case !hasVideo(ms.MediaStreams):
			return false, "the media source has not been probed (no video stream yet)"
		}
		return true, ""
	}
	return false, "the item no longer has this media source"
}

// admissionStream is one stream of a source as the item listing names it.
type admissionStream struct {
	Type           string `json:"Type"`
	VideoRangeType string `json:"VideoRangeType"`
}

func hasVideo(ss []admissionStream) bool {
	for _, s := range ss {
		if s.Type == "Video" {
			return true
		}
	}
	return false
}

type playbackInfoRequest struct {
	UserID               string          `json:"UserId,omitempty"`
	MaxStreamingBitrate  int64           `json:"MaxStreamingBitrate,omitempty"`
	MediaSourceID        string          `json:"MediaSourceId,omitempty"`
	DeviceProfile        json.RawMessage `json:"DeviceProfile"`
	EnableDirectPlay     bool            `json:"EnableDirectPlay"`
	EnableDirectStream   bool            `json:"EnableDirectStream"`
	EnableTranscoding    bool            `json:"EnableTranscoding"`
	AllowVideoStreamCopy bool            `json:"AllowVideoStreamCopy"`
	AllowAudioStreamCopy bool            `json:"AllowAudioStreamCopy"`
	AutoOpenLiveStream   bool            `json:"AutoOpenLiveStream"`
}

type playbackInfoResponse struct {
	MediaSources []struct {
		ID                   string          `json:"Id"`
		SupportsDirectPlay   bool            `json:"SupportsDirectPlay"`
		SupportsDirectStream bool            `json:"SupportsDirectStream"`
		SupportsTranscoding  bool            `json:"SupportsTranscoding"`
		TranscodeReasons     json.RawMessage `json:"TranscodeReasons"`
		TranscodingURL       string          `json:"TranscodingUrl"`
	} `json:"MediaSources"`
	ErrorCode string `json:"ErrorCode"`
}

// Forecast asks Jellyfin what it would do if this profile played this file.
// It reads the item first and refuses (mediaserver.ErrNotAdmitted) whenever
// asking could make Jellyfin refresh metadata. No stream is opened.
func (c *Client) Forecast(ctx context.Context, r mediaserver.ForecastRequest) (mediaserver.Forecast, error) {
	if r.ItemID == "" || len(r.Profile) == 0 || (r.UserID == "" && r.DeviceID == "") {
		return mediaserver.Forecast{}, fmt.Errorf("jellyfin: forecast needs an item, a profile and a user or device")
	}
	item, err := c.admissionItem(ctx, r.ItemID)
	if err != nil {
		return mediaserver.Forecast{}, err
	}
	if ok, why := admit(item, r.SourceID); !ok {
		return mediaserver.Forecast{}, fmt.Errorf("%w: %s", mediaserver.ErrNotAdmitted, why)
	}
	user := r.UserID
	if user == "" {
		u, err := c.deviceUser(ctx, r.DeviceID)
		if err != nil {
			return mediaserver.Forecast{}, err
		}
		user = u
	}
	body := playbackInfoRequest{UserID: user, MaxStreamingBitrate: r.MaxBitrate, MediaSourceID: r.SourceID,
		DeviceProfile: r.Profile, EnableDirectPlay: true, EnableDirectStream: true, EnableTranscoding: true,
		AllowVideoStreamCopy: true, AllowAudioStreamCopy: true, AutoOpenLiveStream: false}
	var resp playbackInfoResponse
	if err := c.do(ctx, "POST", "/Items/"+url.PathEscape(r.ItemID)+"/PlaybackInfo", nil, body, &resp); err != nil {
		return mediaserver.Forecast{}, err
	}
	if resp.ErrorCode != "" {
		return mediaserver.Forecast{}, fmt.Errorf("jellyfin: playback info refused: %s", resp.ErrorCode)
	}
	for _, ms := range resp.MediaSources {
		if r.SourceID != "" && ms.ID != r.SourceID {
			continue
		}
		f := mediaserver.Forecast{DirectPlay: ms.SupportsDirectPlay, DirectStream: !ms.SupportsDirectPlay && ms.SupportsDirectStream,
			Reasons: reasons(ms.TranscodeReasons)}
		if len(f.Reasons) == 0 {
			// Jellyfin 12.4 leaves MediaSource.TranscodeReasons empty and puts
			// the reasons in the TranscodingUrl query (measured 2026-11-30).
			f.Reasons = urlReasons(ms.TranscodingURL)
		}
		f.Transcode = !f.DirectPlay && !f.DirectStream
		if f.DirectPlay {
			f.HDROutcome = diagnose.HDRNone
		} else {
			f.VideoCodec, f.HDROutcome = transcodeTarget(ms.TranscodingURL, f.Reasons, item.videoRange(r.SourceID))
		}
		return f, nil
	}
	return mediaserver.Forecast{}, fmt.Errorf("jellyfin: playback info has no media source %s", r.SourceID)
}

// admissionList is the answer of GET /Items?Ids=<one item>.
type admissionList struct {
	Items []admissionItem `json:"Items"`
}

// admissionItem reads one item the way the admission rule needs it; an item
// the server does not list is mediaserver.ErrNotAdmitted.
func (c *Client) admissionItem(ctx context.Context, id string) (admissionItem, error) {
	var list admissionList
	q := url.Values{"Ids": {id}, "Fields": {"MediaSources,Path"}}
	if err := c.get(ctx, "/Items", q, &list); err != nil {
		return admissionItem{}, err
	}
	if len(list.Items) != 1 || list.Items[0].ID != id {
		return admissionItem{}, fmt.Errorf("%w: the item was not found", mediaserver.ErrNotAdmitted)
	}
	return list.Items[0], nil
}

// deviceUserInfo is the part of GET /Devices/Info the forecast reads.
type deviceUserInfo struct {
	LastUserID string `json:"LastUserId"`
}

// deviceUser is the user Jellyfin last saw on the device. A PlaybackInfo call
// that sends a device profile needs a user, and an API key has none of its
// own: without one Jellyfin 12.4 fails the call (MediaInfoHelper looks the
// user up and rejects an empty id). The device's last user is also the one
// whose limits the answer should reflect. Only LastUserId is decoded. It is
// the fallback for a player no session has named a user for yet: Jellyfin
// files a device under the id it logged in with, and an app may play under
// another (the Android TV app derives one from the user name to log in and
// one from the user id to play), so this read can find nothing.
func (c *Client) deviceUser(ctx context.Context, deviceID string) (string, error) {
	var dev deviceUserInfo
	err := c.get(ctx, "/Devices/Info", url.Values{"id": {deviceID}}, &dev)
	var se *mediaserver.StatusError
	if errors.As(err, &se) && se.Code == http.StatusNotFound {
		return "", fmt.Errorf("%w: jellyfin has no device %s", mediaserver.ErrNoUser, deviceID)
	}
	if err != nil {
		return "", err
	}
	if id := strings.Trim(dev.LastUserID, "0-"); id == "" {
		return "", fmt.Errorf("%w: jellyfin names no user for device %s", mediaserver.ErrNoUser, deviceID)
	}
	return dev.LastUserID, nil
}

// transcodeTarget reads what a transcode would produce from the query of the
// answer's TranscodingUrl: the target video codec (the first of VideoCodec, in
// the server's order of preference) and what becomes of HDR. A range-type
// parameter lists the ranges the player takes in that codec ("hevc-rangetype"
// is this codec's own and wins over a general one). Measured on Jellyfin 12.4
// (docs/measurements/2026-11-30-client-report-forecast-matches-observed-playback.md):
// with HEVC first and HDR10 among "Unknown,SDR,HDR10,…" the transcode kept
// HDR10, so an HDR range in the list of an HDR-capable codec means kept; H.264
// first, or a list with no HDR range, means SDR. No range parameter at all
// says nothing, and stays unknown. The URL is never opened.
//
// The codec list is what the player accepts, not what the server will encode
// to: Jellyfin does not encode HEVC unless the administrator allows it (off by
// default), so when the reasons say the video itself may be re-encoded, or
// give no reason at all, the outcome is unknown. Kept stands only when every
// reason leaves the video stream to be copied, as in the measured case.
// source is the range type of the file's own video (Jellyfin's name for it).
func transcodeTarget(raw string, reasons []string, source string) (codec, hdr string) {
	u, err := url.Parse(raw)
	if raw == "" || err != nil {
		return "", diagnose.HDRUnknown
	}
	q := map[string]string{}
	for k, v := range u.Query() {
		q[strings.ToLower(k)] = strings.ToLower(v[0])
	}
	codec, _, _ = strings.Cut(q["videocodec"], ",")
	codec = strings.TrimSpace(codec)
	own := codec // the name the server's own parameters use
	switch codec {
	case "h265":
		codec = "hevc"
	case "avc":
		codec = "h264"
	}
	if codec == "h264" {
		return codec, diagnose.HDRSDR
	}
	ranges, given := "", false
	for _, k := range []string{own + "-rangetype", own + "-videorangetype", "rangetype", "videorangetype"} {
		if v, ok := q[k]; ok {
			ranges, given = v, true
			break
		}
	}
	if !given || codec == "" || strings.TrimSpace(ranges) == "" {
		return codec, diagnose.HDRUnknown
	}
	high, hdr10 := false, false
	for _, r := range strings.FieldsFunc(ranges, func(c rune) bool { return c == ',' || c == '|' }) {
		switch r = strings.TrimSpace(r); r {
		case "", "unknown", "sdr":
		default:
			high = true
			hdr10 = hdr10 || r == "hdr10"
		}
	}
	switch {
	case !high:
		return codec, diagnose.HDRSDR
	case (codec == "hevc" || codec == "av1") && len(reasons) > 0 && videoCopied(reasons, source, hdr10):
		return codec, diagnose.HDRKept
	}
	return codec, diagnose.HDRUnknown
}

// videoCopied says whether every transcode reason leaves the video stream to
// be copied: the audio or container changes, or the range type is refused but
// the file is Dolby Vision over an HDR10 base layer and the player takes HDR10,
// so the server can drop to the base layer without re-encoding (measured on
// Jellyfin 12.4 for profile 7). Any other reason may mean a re-encode:
// subtitles may be burnt in, and a range with no such fallback is tone-mapped.
func videoCopied(reasons []string, source string, hdr10 bool) bool {
	for _, r := range reasons {
		switch r = strings.ToLower(r); {
		case strings.HasPrefix(r, "audio"), strings.HasPrefix(r, "secondaryaudio"), strings.HasPrefix(r, "unknownaudio"),
			r == "containernotsupported":
		case r == "videorangetypenotsupported" && hdr10 && hdr10Base(source):
		default:
			return false
		}
	}
	return true
}

// hdr10Base says whether Jellyfin's range type names Dolby Vision carried over
// an HDR10 base layer (profile 7, and profile 8.1 with or without HDR10+).
func hdr10Base(source string) bool {
	switch strings.ToLower(source) {
	case "doviwithel", "doviwithelhdr10plus", "doviwithhdr10", "doviwithhdr10plus":
		return true
	}
	return false
}

// urlReasons reads the TranscodeReasons parameter of a TranscodingUrl, a
// comma-separated list of names. The URL is never opened.
func urlReasons(raw string) []string {
	u, err := url.Parse(raw)
	if raw == "" || err != nil {
		return nil
	}
	var list []string
	for k, v := range u.Query() {
		if !strings.EqualFold(k, "TranscodeReasons") {
			continue
		}
		for _, one := range v {
			for _, p := range strings.Split(one, ",") {
				if p = strings.TrimSpace(p); p != "" {
					list = append(list, p)
				}
			}
		}
	}
	return list
}

// reasons reads TranscodeReasons as Jellyfin sends it: a list of names, or
// one comma-separated string from older servers.
func reasons(raw json.RawMessage) []string {
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var one string
	if json.Unmarshal(raw, &one) == nil && one != "" {
		for _, p := range strings.Split(one, ",") {
			if p = strings.TrimSpace(p); p != "" {
				list = append(list, p)
			}
		}
	}
	return list
}
