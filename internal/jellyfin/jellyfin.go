// Package jellyfin is the Jellyfin adapter. It only reads, with one guarded
// exception: the dry-run (Forecast) is a POST that asks the server what it
// would do, admitted only for items where asking cannot start a metadata
// refresh (onboarding decision, rule 5).
package jellyfin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// Adapter registers Jellyfin with the core.
var Adapter = mediaserver.Adapter{
	Kind: "jellyfin", Name: "Jellyfin", URLExample: "http://jellyfin:8096", TokenName: "API key",
	TokenHelp: "Jellyfin dashboard → API Keys → +; give it a name such as playdocarr.",
	Capabilities: mediaserver.Capabilities{Sessions: true, TranscodeReasons: true, ClientProfiles: true,
		DryRun: true, DryRunEnabled: false, ReportsHDR10Plus: true, Verified: "live"},
	New: func(u, k string) mediaserver.Server { return New(u, k) },
}

func (c *Client) Kind() string { return Adapter.Kind }

type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

func New(baseURL, apiKey string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), APIKey: apiKey,
		HTTP: &http.Client{Timeout: 60 * time.Second}}
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, q, nil, out)
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body any, out any) error {
	u := c.BaseURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", `MediaBrowser Token="`+c.APIKey+`"`)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("jellyfin: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return &mediaserver.StatusError{Kind: Adapter.Kind, Method: method, Path: path, Code: resp.StatusCode}
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// ServerInfo is what the UI shows to confirm the connection.
type ServerInfo struct {
	ServerName string `json:"ServerName"`
	Version    string `json:"Version"`
}

func (c *Client) Info(ctx context.Context) (mediaserver.Info, error) {
	var s ServerInfo
	if err := c.get(ctx, "/System/Info", nil, &s); err != nil {
		return mediaserver.Info{}, err
	}
	return mediaserver.Info{Kind: Adapter.Kind, Name: s.ServerName, Version: s.Version}, nil
}

type stream struct {
	Type           string  `json:"Type"`
	Codec          string  `json:"Codec"`
	Profile        string  `json:"Profile"`
	Language       string  `json:"Language"`
	Title          string  `json:"Title"` // the track's own title tag
	Channels       int     `json:"Channels"`
	IsDefault      bool    `json:"IsDefault"`
	IsForced       bool    `json:"IsForced"`
	IsExternal     bool    `json:"IsExternal"`
	Path           string  `json:"Path"` // an external track's file; empty for a track inside the film
	Index          int     `json:"Index"`
	Width          int     `json:"Width"`
	Height         int     `json:"Height"`
	BitDepth       int     `json:"BitDepth"`
	VideoRangeType string  `json:"VideoRangeType"`
	DvProfile      *int    `json:"DvProfile"`
	ElPresentFlag  *int    `json:"ElPresentFlag"`
	DvCompatID     *int    `json:"DvBlSignalCompatibilityId"`
	FrameRate      float64 `json:"RealFrameRate"`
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

// Files lists every playable file (movies and episodes) with the facts the
// diagnosis needs. Paging keeps one response small on large libraries.
// Files lists every movie and episode file. Jellyfin answers a listing asked
// without a user from a view that, measured on 12.4, left out 11 of 114 movies
// a user sees and kept 5 stale entries; so the library is listed as a user who
// sees every folder, or, when no user does, as each user in turn.
func (c *Client) Files(ctx context.Context) ([]diagnose.File, error) {
	users, err := c.listingUsers(ctx)
	if err != nil {
		return nil, err
	}
	var out []diagnose.File
	seen := map[string]bool{}
	for _, u := range users {
		files, err := c.filesAs(ctx, u)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if k := f.ItemID + "\x00" + f.SourceID; !seen[k] {
				seen[k] = true
				out = append(out, f)
			}
		}
	}
	return out, nil
}

type user struct {
	ID     string `json:"Id"`
	Policy struct {
		IsAdministrator  bool `json:"IsAdministrator"`
		IsDisabled       bool `json:"IsDisabled"`
		EnableAllFolders bool `json:"EnableAllFolders"`
	} `json:"Policy"`
}

// listingUsers picks who the library is listed as: one enabled user who sees
// every folder (an administrator first), else every enabled user. A server
// without a user list is listed without a user, as before.
func (c *Client) listingUsers(ctx context.Context) ([]string, error) {
	var all []user
	err := c.get(ctx, "/Users", nil, &all)
	var se *mediaserver.StatusError
	if errors.As(err, &se) && se.Code == http.StatusNotFound {
		return []string{""}, nil
	}
	if err != nil {
		return nil, err
	}
	var enabled []string
	admin, seesAll := "", ""
	for _, u := range all {
		if u.Policy.IsDisabled || u.ID == "" {
			continue
		}
		enabled = append(enabled, u.ID)
		if u.Policy.EnableAllFolders && seesAll == "" {
			seesAll = u.ID
		}
		if u.Policy.EnableAllFolders && u.Policy.IsAdministrator && admin == "" {
			admin = u.ID
		}
	}
	switch {
	case admin != "":
		return []string{admin}, nil
	case seesAll != "":
		return []string{seesAll}, nil
	case len(enabled) > 0:
		return enabled, nil
	}
	return nil, fmt.Errorf("jellyfin: no enabled user to list the library as")
}

// itemsPage is one page of the library listing.
type itemsPage struct {
	Items            []item `json:"Items"`
	TotalRecordCount int    `json:"TotalRecordCount"`
}

func (c *Client) filesAs(ctx context.Context, userID string) ([]diagnose.File, error) {
	const page = 200
	var out []diagnose.File
	for start := 0; ; start += page {
		var resp itemsPage
		q := url.Values{
			"IncludeItemTypes": {"Movie,Episode"}, "Recursive": {"true"},
			"Fields": {"MediaSources,Path"}, "SortBy": {"SortName"},
			"StartIndex": {strconv.Itoa(start)}, "Limit": {strconv.Itoa(page)},
		}
		if userID != "" {
			q.Set("UserId", userID)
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
					continue // cover art and secondary video streams
				}
				v := diagnose.Video{Codec: strings.ToLower(s.Codec), Range: s.VideoRangeType,
					Width: s.Width, Height: s.Height, BitDepth: s.BitDepth}
				if s.DvProfile != nil {
					v.DVProfile = *s.DvProfile
					v.DVEnhancementLayer = s.ElPresentFlag != nil && *s.ElPresentFlag == 1
					if s.DvCompatID != nil {
						v.DVCompatID = *s.DvCompatID
					}
				}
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

type session struct {
	DeviceID           string `json:"DeviceId"`
	UserID             string `json:"UserId"`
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
	// Capabilities holds the device profile the app sent when it connected.
	// Jellyfin keeps it in memory only, so it is lost on a server restart.
	Capabilities *struct {
		DeviceProfile json.RawMessage `json:"DeviceProfile"`
	} `json:"Capabilities"`
}

// Sessions is one read of the open sessions: what plays and how, what is
// open at all, and the device profiles the connected apps reported.
func (c *Client) Sessions(ctx context.Context) (mediaserver.Snapshot, error) {
	var ss []session
	if err := c.get(ctx, "/Sessions", url.Values{"activeWithinSeconds": {"120"}}, &ss); err != nil {
		return mediaserver.Snapshot{}, err
	}
	now := mediaserver.Now()
	snap := mediaserver.Snapshot{Playing: observations(ss, now), Busy: busy(ss, now)}
	for _, s := range ss {
		if s.Capabilities == nil || len(s.Capabilities.DeviceProfile) == 0 || s.DeviceID == "" {
			continue
		}
		snap.Profiles = append(snap.Profiles, mediaserver.ReportedProfile{DeviceID: s.DeviceID, Device: s.DeviceName,
			Client: s.Client, ClientVersion: s.ApplicationVersion, Profile: s.Capabilities.DeviceProfile})
	}
	return snap, nil
}

// Playing returns what is being played right now and how the server delivers
// it. The server keeps no history of this, so the doctor has to watch.
func (c *Client) Playing(ctx context.Context) ([]diagnose.Observation, error) {
	s, err := c.Sessions(ctx)
	return s.Playing, err
}

// Busy returns every session that has an item open — video, music or anything
// else, paused or not. Playing is for diagnosing video; this is for deciding
// whether the server may be given background work, so it filters nothing.
func (c *Client) Busy(ctx context.Context) ([]diagnose.Observation, error) {
	s, err := c.Sessions(ctx)
	return s.Busy, err
}

func busy(ss []session, now time.Time) []diagnose.Observation {
	var out []diagnose.Observation
	for _, s := range ss {
		if s.NowPlayingItem == nil {
			continue
		}
		out = append(out, diagnose.Observation{DeviceID: s.DeviceID, Device: s.DeviceName, Client: s.Client,
			ItemID: s.NowPlayingItem.ID, Method: s.PlayState.PlayMethod, LastSeen: now})
	}
	return out
}

func observations(ss []session, now time.Time) []diagnose.Observation {
	var out []diagnose.Observation
	for _, s := range ss {
		if s.NowPlayingItem == nil || s.PlayState.PlayMethod == "" || !strings.EqualFold(s.NowPlayingItem.MediaType, "Video") {
			continue
		}
		o := diagnose.Observation{DeviceID: s.DeviceID, UserID: s.UserID, Device: s.DeviceName, Client: s.Client,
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
		}
		out = append(out, o)
	}
	return out
}
