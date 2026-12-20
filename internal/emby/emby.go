// Package emby is the Emby adapter. It only reads.
//
// Emby and Jellyfin share an ancestor, so the shapes are close, with three
// differences that matter here (Emby's OpenAPI document, server 4.10):
// the token goes in X-Emby-Token; Dolby Vision is reported as one
// ExtendedVideoSubType value such as "DoviProfile81" rather than separate
// fields; and a session does not carry the device profile the app reported.
// Emby's PlaybackInfo dry-run is not used: whether its answer follows the
// posted profile, and whether current servers refresh unprobed items when
// asked (the last open-source Emby did), is unverified.
//
// Tested against a simulated API and, read-only, against a real Emby Server
// 4.10.3 with one Android TV player (Capabilities.Verified = "live", 2026-12-09).
package emby

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

// Adapter registers Emby with the core.
var Adapter = mediaserver.Adapter{
	Kind: "emby", Name: "Emby", URLExample: "http://emby:8096", TokenName: "API key",
	TokenHelp: "Emby server dashboard → Advanced → Security → API Keys → New API Key.",
	// ReportsHDR10Plus is false: Emby 4.10 sends an HDR10+ stream as VideoRange "HDR 10",
	// ExtendedVideoType and ExtendedVideoSubType "Hdr10", the same as plain HDR10 (live, 2026-12-09).
	Capabilities: mediaserver.Capabilities{Sessions: true, TranscodeReasons: true, ReportsHDR10Plus: false, Verified: "live"},
	New:          func(u, k string) mediaserver.Server { return New(u, k) },
}

type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

func New(baseURL, apiKey string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), APIKey: apiKey,
		HTTP: &http.Client{Timeout: 60 * time.Second}}
}

func (c *Client) Kind() string { return Adapter.Kind }

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	u := c.BaseURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Emby-Token", c.APIKey)
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("emby: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return &mediaserver.StatusError{Kind: Adapter.Kind, Method: http.MethodGet, Path: path, Code: resp.StatusCode}
	}
	return decodeJSON(resp.Body, out)
}

// systemInfo is the part of GET /System/Info the adapter reads.
type systemInfo struct {
	ServerName string `json:"ServerName"`
	Version    string `json:"Version"`
}

func (c *Client) Info(ctx context.Context) (mediaserver.Info, error) {
	var s systemInfo
	if err := c.get(ctx, "/System/Info", nil, &s); err != nil {
		return mediaserver.Info{}, err
	}
	return mediaserver.Info{Kind: Adapter.Kind, Name: s.ServerName, Version: s.Version}, nil
}

type stream struct {
	Type                 string `json:"Type"`
	Codec                string `json:"Codec"`
	Profile              string `json:"Profile"`
	Language             string `json:"Language"`
	Title                string `json:"Title"` // the track's own title tag
	Channels             int    `json:"Channels"`
	IsDefault            bool   `json:"IsDefault"`
	IsForced             bool   `json:"IsForced"`
	IsExternal           bool   `json:"IsExternal"`
	Path                 string `json:"Path"` // an external track's file; empty for a track inside the film
	Index                int    `json:"Index"`
	Width                int    `json:"Width"`
	Height               int    `json:"Height"`
	BitDepth             int    `json:"BitDepth"`
	VideoRange           string `json:"VideoRange"`
	ExtendedVideoType    string `json:"ExtendedVideoType"`
	ExtendedVideoSubType string `json:"ExtendedVideoSubType"`
}

// listed is the stream list as the conversion to the film's own numbers reads
// it (mediaserver.FilmIndex).
func listed(streams []stream) []mediaserver.Stream {
	out := make([]mediaserver.Stream, len(streams))
	for i, s := range streams {
		out[i] = mediaserver.Stream{Type: s.Type, Index: s.Index, External: s.IsExternal}
	}
	return out
}

type item struct {
	ID           string `json:"Id"`
	Name         string `json:"Name"`
	Type         string `json:"Type"`
	Path         string `json:"Path"`
	SeriesName   string `json:"SeriesName"`
	MediaSources []struct {
		ID           string   `json:"Id"`
		Path         string   `json:"Path"`
		Container    string   `json:"Container"`
		Size         int64    `json:"Size"`
		MediaStreams []stream `json:"MediaStreams"`
	} `json:"MediaSources"`
}

// itemsPage is one page of the library listing.
type itemsPage struct {
	Items            []item `json:"Items"`
	TotalRecordCount int    `json:"TotalRecordCount"`
}

// Files lists every movie and episode file, a page at a time. It asks without a user on purpose: on
// Emby the key-only listing is the complete one (measured 2026-12-16: 119 movies against 116 for an
// administrator, the 3 missing ones real files on disk, keep-both copies among them), the opposite of
// Jellyfin, whose adapter lists per user.
func (c *Client) Files(ctx context.Context) ([]diagnose.File, error) {
	const page = 200
	var out []diagnose.File
	for start := 0; ; start += page {
		var resp itemsPage
		q := url.Values{
			"IncludeItemTypes": {"Movie,Episode"}, "Recursive": {"true"},
			"Fields": {"MediaSources,MediaStreams,Path"}, "SortBy": {"SortName"},
			"StartIndex": {strconv.Itoa(start)}, "Limit": {strconv.Itoa(page)},
		}
		if err := c.get(ctx, "/Items", q, &resp); err != nil {
			return nil, err
		}
		for _, it := range resp.Items {
			out = append(out, convert(it)...)
		}
		if len(resp.Items) == 0 || start+len(resp.Items) >= resp.TotalRecordCount {
			return out, nil
		}
	}
}

func convert(it item) []diagnose.File {
	var files []diagnose.File
	title := it.Name
	if it.SeriesName != "" {
		title = it.SeriesName + " — " + it.Name
	}
	for i, ms := range it.MediaSources {
		f := diagnose.File{ItemID: it.ID, SourceID: ms.ID, Title: title, Kind: diagnose.KindOf(it.Type), SourceOrder: i, Path: ms.Path,
			Container: strings.ToLower(ms.Container), Size: ms.Size}
		if f.Path == "" {
			f.Path = it.Path
		}
		all := listed(ms.MediaStreams)
		for _, s := range ms.MediaStreams {
			if !s.IsExternal {
				s.Index = mediaserver.FilmIndex(all, s.Index)
			}
			switch s.Type {
			case "Video":
				if f.Video != nil {
					continue
				}
				v := diagnose.Video{Codec: strings.ToLower(s.Codec), Range: rangeLabel(s),
					Width: s.Width, Height: s.Height, BitDepth: s.BitDepth}
				v.DVProfile, v.DVCompatID = DolbyVision(s.ExtendedVideoSubType)
				// Profiles 4 and 7 are dual-layer by definition; Emby reports no
				// separate flag for the enhancement layer.
				v.DVEnhancementLayer = v.DVProfile == 4 || v.DVProfile == 7
				f.Video = &v
			case "Audio":
				f.Audio = append(f.Audio, diagnose.Audio{Index: s.Index, Codec: strings.ToLower(s.Codec),
					Profile: s.Profile, Channels: s.Channels, Language: s.Language, Default: s.IsDefault})
			case "Subtitle":
				f.Subtitles = append(f.Subtitles, diagnose.Subtitle{Index: s.Index, Codec: strings.ToLower(s.Codec),
					Language: s.Language, Title: s.Title, Default: s.IsDefault, Forced: s.IsForced, External: s.IsExternal, Path: s.Path})
			}
		}
		files = append(files, diagnose.NormalizeNames(f))
	}
	return files
}

func rangeLabel(s stream) string {
	if s.ExtendedVideoType != "" && s.ExtendedVideoType != "None" {
		return s.ExtendedVideoType
	}
	return s.VideoRange
}

// DolbyVision reads Emby's ExtendedVideoSubType: "DoviProfile81" is profile 8
// with base-layer compatibility 1, "DoviProfile76" profile 7 with 6,
// "DoviProfile50" profile 5. Anything else is not Dolby Vision (0, 0).
func DolbyVision(sub string) (profile, compat int) {
	d, ok := strings.CutPrefix(sub, "DoviProfile")
	if !ok || len(d) < 2 {
		return 0, 0
	}
	p, err1 := strconv.Atoi(d[:len(d)-1])
	c, err2 := strconv.Atoi(d[len(d)-1:])
	if err1 != nil || err2 != nil || p <= 0 {
		return 0, 0
	}
	return p, c
}

type session struct {
	DeviceID           string `json:"DeviceId"`
	DeviceName         string `json:"DeviceName"`
	Client             string `json:"Client"`
	ApplicationVersion string `json:"ApplicationVersion"`
	// LastPlaybackCheckIn moves only when the app reports its playback.
	LastPlaybackCheckIn string `json:"LastPlaybackCheckIn"`
	NowPlayingItem      *struct {
		ID        string `json:"Id"`
		MediaType string `json:"MediaType"`
		// MediaStreams are the streams of the file being played, under the
		// numbers SubtitleStreamIndex uses.
		MediaStreams []mediaserver.Stream `json:"MediaStreams"`
	} `json:"NowPlayingItem"`
	PlayState struct {
		PlayMethod    string `json:"PlayMethod"`
		MediaSourceID string `json:"MediaSourceId"`
		IsPaused      bool   `json:"IsPaused"`
		PositionTicks int64  `json:"PositionTicks"` // 100 ns ticks
		// SubtitleStreamIndex is the subtitle track that is on, by its
		// MediaStreams index; -1 when subtitles are off, absent when the app
		// did not say.
		SubtitleStreamIndex *int `json:"SubtitleStreamIndex"`
	} `json:"PlayState"`
	TranscodingInfo *struct {
		IsVideoDirect    bool     `json:"IsVideoDirect"`
		IsAudioDirect    bool     `json:"IsAudioDirect"`
		TranscodeReasons []string `json:"TranscodeReasons"`
	} `json:"TranscodingInfo"`
}

// Sessions is one read of the open sessions. Emby does not expose the device
// profile an app reported, so Snapshot.Profiles stays empty.
func (c *Client) Sessions(ctx context.Context) (mediaserver.Snapshot, error) {
	var ss []session
	if err := c.get(ctx, "/Sessions", nil, &ss); err != nil {
		return mediaserver.Snapshot{}, err
	}
	now := mediaserver.Now()
	var snap mediaserver.Snapshot
	for _, s := range ss {
		if s.NowPlayingItem == nil {
			continue
		}
		snap.Busy = append(snap.Busy, diagnose.Observation{DeviceID: s.DeviceID, Device: s.DeviceName, Client: s.Client,
			ItemID: s.NowPlayingItem.ID, Method: s.PlayState.PlayMethod, LastSeen: now})
		if s.PlayState.PlayMethod == "" || !strings.EqualFold(s.NowPlayingItem.MediaType, "Video") {
			continue
		}
		o := diagnose.Observation{DeviceID: s.DeviceID, Device: s.DeviceName, Client: s.Client,
			ClientVersion: s.ApplicationVersion, ItemID: s.NowPlayingItem.ID, SourceID: s.PlayState.MediaSourceID,
			Method: s.PlayState.PlayMethod, VideoDirect: true, AudioDirect: true, LastSeen: now,
			Paused: s.PlayState.IsPaused, Position: time.Duration(s.PlayState.PositionTicks) * 100,
			CheckIn: mediaserver.ServerTime(s.LastPlaybackCheckIn)}
		o.SubtitleIndex, o.Selection = mediaserver.FilmSubtitle(s.NowPlayingItem.MediaStreams, s.PlayState.SubtitleStreamIndex)
		if o.SourceID == "" {
			o.SourceID = o.ItemID
		}
		if t := s.TranscodingInfo; t != nil {
			o.VideoDirect, o.AudioDirect, o.Reasons = t.IsVideoDirect, t.IsAudioDirect, t.TranscodeReasons
		} else if strings.EqualFold(o.Method, "DirectStream") {
			// Emby's apps report DirectStream when the server sends the original
			// file over HTTP unchanged: no TranscodingInfo, nothing remuxed or
			// converted (live, Emby 4.10.3 and Emby for Android TV, 2026-12-09).
			// For the doctor that is direct play.
			o.Method = "DirectPlay"
		}
		snap.Playing = append(snap.Playing, o)
	}
	return snap, nil
}

var _ mediaserver.Sessions = (*Client)(nil)
