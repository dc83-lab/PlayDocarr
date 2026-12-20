// Package plex is the Plex Media Server adapter. It only reads.
//
// Sources: Plex's own PMS API reference (developer.plex.tv/pms) and the field
// names two long-lived open-source Plex clients read (python-plexapi,
// Tautulli). What differs from Jellyfin and Emby:
//   - the token is a plex.tv account token sent as X-Plex-Token;
//   - a library listing carries no streams, so each item's streams come from
//     /library/metadata/{id}, always with skipRefresh=1 — without it Plex
//     may run a local media analysis when asked (PMS reference);
//   - a session says how each part is delivered but not why it transcodes;
//   - a session carries no device profile.
//
// Plex's transcode-decision endpoint (a dry-run) is not used: whether it
// leaves a session or other state on the server is unverified.
//
// Tested against a simulated API and, read-only, against a real Plex Media
// Server 1.43.6 with one Android TV player (Capabilities.Verified = "live", 2026-12-09).
package plex

import (
	"context"
	"encoding/json"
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

// Adapter registers Plex with the core.
var Adapter = mediaserver.Adapter{
	Kind: "plex", Name: "Plex", URLExample: "http://plex:32400", TokenName: "Plex token",
	TokenHelp: "Your account token: Plex Web → any film → ⋯ → Get Info → View XML; the address bar ends in X-Plex-Token=… — copy that value. The server's own token cannot see what is playing. Treat it like a password.",
	// The server's own token (PlexOnlineToken in Preferences.xml) reads the
	// library but answers 403 on /status/sessions; the account owner's token
	// answers 200 (live, Plex Media Server 1.43.6, 2026-12-09).
	SessionsRefusedHelp: "This Plex key cannot see what is playing. Use your account token (Plex Web → any item → Get Info → View XML → the X-Plex-Token in the address).",
	Capabilities:        mediaserver.Capabilities{Sessions: true, ReportsHDR10Plus: true, Verified: "live"},
	New:                 func(u, k string) mediaserver.Server { return New(u, k) },
}

type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
	// ClientID identifies this service to Plex (X-Plex-Client-Identifier).
	ClientID string
}

func New(baseURL, token string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, ClientID: "playdocarr",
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
	req.Header.Set("X-Plex-Token", c.Token)
	req.Header.Set("X-Plex-Client-Identifier", c.ClientID)
	req.Header.Set("X-Plex-Product", "PlayDocarr")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("plex: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return &mediaserver.StatusError{Kind: Adapter.Kind, Method: http.MethodGet, Path: path, Code: resp.StatusCode}
	}
	var wrap struct {
		MediaContainer json.RawMessage `json:"MediaContainer"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<20)).Decode(&wrap); err != nil {
		return fmt.Errorf("plex: GET %s: %w", path, err)
	}
	if len(wrap.MediaContainer) == 0 {
		return fmt.Errorf("plex: GET %s: no MediaContainer in the answer", path)
	}
	return json.Unmarshal(wrap.MediaContainer, out)
}

// identity is the part of GET / the adapter reads.
type identity struct {
	FriendlyName string `json:"friendlyName"`
	Version      string `json:"version"`
}

func (c *Client) Info(ctx context.Context) (mediaserver.Info, error) {
	var s identity
	if err := c.get(ctx, "/", nil, &s); err != nil {
		return mediaserver.Info{}, err
	}
	return mediaserver.Info{Kind: Adapter.Kind, Name: s.FriendlyName, Version: s.Version}, nil
}

// flex reads a Plex attribute that arrives as a number, a boolean or a
// string depending on the server version ("1", 1, true).
type flex string

func (f *flex) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*f = flex(s)
		return nil
	}
	*f = flex(strings.TrimSpace(string(b)))
	return nil
}

func (f flex) Int() int {
	n, _ := strconv.Atoi(string(f))
	return n
}

func (f flex) Bool() bool { return f == "1" || f == "true" }

type stream struct {
	StreamType   int    `json:"streamType"` // 1 video, 2 audio, 3 subtitle
	Index        int    `json:"index"`
	Codec        string `json:"codec"`
	Profile      string `json:"profile"`
	BitDepth     int    `json:"bitDepth"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Channels     int    `json:"channels"`
	LanguageCode string `json:"languageCode"`
	Title        string `json:"title"` // the track's own title tag
	Default      bool   `json:"default"`
	Forced       bool   `json:"forced"`
	// Selected marks the stream of its type that plays (in a session).
	Selected flex `json:"selected"`
	// Key is set only for a subtitle in a separate file beside the film.
	Key           string `json:"key"`
	ColorTrc      string `json:"colorTrc"`
	DOVIPresent   flex   `json:"DOVIPresent"`
	DOVIProfile   flex   `json:"DOVIProfile"`
	DOVIBLCompat  flex   `json:"DOVIBLCompatID"`
	DOVIELPresent flex   `json:"DOVIELPresent"`
	HDR10Plus     flex   `json:"HDR10PlusPresent"`
}

type part struct {
	ID        flex     `json:"id"`
	File      string   `json:"file"`
	Size      int64    `json:"size"`
	Container string   `json:"container"`
	Decision  string   `json:"decision"`
	Stream    []stream `json:"Stream"`
}

type media struct {
	ID        flex   `json:"id"`
	Container string `json:"container"`
	Part      []part `json:"Part"`
}

type metadata struct {
	RatingKey        string  `json:"ratingKey"`
	Type             string  `json:"type"`
	Title            string  `json:"title"`
	GrandparentTitle string  `json:"grandparentTitle"`
	ViewOffset       int64   `json:"viewOffset"` // milliseconds into the file, in a session
	Media            []media `json:"Media"`
	Player           *struct {
		MachineIdentifier string `json:"machineIdentifier"`
		Title             string `json:"title"`
		Product           string `json:"product"`
		Version           string `json:"version"`
		State             string `json:"state"`
	} `json:"Player"`
	TranscodeSession *struct {
		VideoDecision string `json:"videoDecision"`
		AudioDecision string `json:"audioDecision"`
	} `json:"TranscodeSession"`
}

// sectionList is the answer of GET /library/sections.
type sectionList struct {
	Directory []struct {
		Key  string `json:"key"`
		Type string `json:"type"`
	} `json:"Directory"`
}

// sectionPage is one page of a section's listing: only the items' keys are
// read from it, as it carries no streams.
type sectionPage struct {
	Metadata []struct {
		RatingKey string `json:"ratingKey"`
	} `json:"Metadata"`
	TotalSize int `json:"totalSize"`
}

// metadataList is the answer of GET /library/metadata/{id} and of GET
// /status/sessions.
type metadataList struct {
	Metadata []metadata `json:"Metadata"`
}

// Files lists every movie and episode file. Plex's section listing has no
// streams, so each item is read once more, with skipRefresh=1.
func (c *Client) Files(ctx context.Context) ([]diagnose.File, error) {
	var secs sectionList
	if err := c.get(ctx, "/library/sections", nil, &secs); err != nil {
		return nil, err
	}
	var out []diagnose.File
	for _, d := range secs.Directory {
		typ := map[string]string{"movie": "1", "show": "4"}[d.Type] // 1 movie, 4 episode
		if typ == "" {
			continue
		}
		const page = 200
		for start := 0; ; start += page {
			var list sectionPage
			q := url.Values{"type": {typ}, "X-Plex-Container-Start": {strconv.Itoa(start)}, "X-Plex-Container-Size": {strconv.Itoa(page)}}
			if err := c.get(ctx, "/library/sections/"+url.PathEscape(d.Key)+"/all", q, &list); err != nil {
				return nil, err
			}
			for _, m := range list.Metadata {
				var full metadataList
				if err := c.get(ctx, "/library/metadata/"+url.PathEscape(m.RatingKey), url.Values{"skipRefresh": {"1"}}, &full); err != nil {
					return nil, err
				}
				for _, fm := range full.Metadata {
					out = append(out, convert(fm)...)
				}
			}
			if len(list.Metadata) == 0 || (list.TotalSize > 0 && start+len(list.Metadata) >= list.TotalSize) || (list.TotalSize == 0 && len(list.Metadata) < page) {
				break
			}
		}
	}
	return out, nil
}

func convert(m metadata) []diagnose.File {
	title := m.Title
	if m.GrandparentTitle != "" {
		title = m.GrandparentTitle + " — " + m.Title
	}
	var files []diagnose.File
	for i, md := range m.Media {
		for _, p := range md.Part {
			f := diagnose.File{ItemID: m.RatingKey, SourceID: string(md.ID), Title: title, Kind: diagnose.KindOf(m.Type), SourceOrder: i, Path: p.File, Size: p.Size,
				Container: strings.ToLower(firstNonEmpty(p.Container, md.Container))}
			if len(md.Part) > 1 {
				f.SourceID = string(md.ID) + "/" + string(p.ID) // a version stored as several files
			}
			for _, s := range p.Stream {
				switch s.StreamType {
				case 1:
					if f.Video != nil {
						continue
					}
					v := diagnose.Video{Codec: strings.ToLower(s.Codec), Width: s.Width, Height: s.Height, BitDepth: s.BitDepth, Range: rangeLabel(s)}
					if s.hasDOVI() {
						v.DVProfile, v.DVCompatID, v.DVEnhancementLayer = s.DOVIProfile.Int(), s.DOVIBLCompat.Int(), s.DOVIELPresent.Bool()
					}
					f.Video = &v
				case 2:
					f.Audio = append(f.Audio, diagnose.Audio{Index: s.Index, Codec: strings.ToLower(s.Codec), Profile: s.Profile,
						Channels: s.Channels, Language: s.LanguageCode, Default: s.Default})
				case 3:
					f.Subtitles = append(f.Subtitles, diagnose.Subtitle{Index: s.Index, Codec: strings.ToLower(s.Codec),
						Language: s.LanguageCode, Title: s.Title, Default: s.Default, Forced: s.Forced, External: s.Key != ""})
				}
			}
			files = append(files, diagnose.NormalizeNames(f))
		}
	}
	return files
}

// hasDOVI says whether Plex reports Dolby Vision on the stream.
func (s stream) hasDOVI() bool { return s.DOVIPresent.Bool() || s.DOVIProfile.Int() > 0 }

// rangeLabel names the stream's range the way Jellyfin's VideoRangeType does,
// so that a profile's dolby_vision_range_types and refused_range_types mean
// the same thing on every server.
func rangeLabel(s stream) string {
	hdr10Plus := s.HDR10Plus.Bool()
	switch {
	case s.hasDOVI():
		return doviRangeLabel(s.DOVIProfile.Int(), s.DOVIBLCompat.Int(), s.DOVIELPresent.Bool(), hdr10Plus)
	case hdr10Plus:
		return "HDR10Plus"
	case s.ColorTrc == "smpte2084":
		return "HDR10"
	case s.ColorTrc == "arib-std-b67":
		return "HLG"
	}
	return "SDR"
}

// doviRangeLabel builds Jellyfin's Dolby Vision range type from the profile,
// the base layer's compatibility ID, the enhancement layer and HDR10+
// metadata: profile 7 with its second layer is DOVIWithEL, a base layer that
// is HDR10 (compatibility 1 or 6) is DOVIWithHDR10, and HDR10+ metadata adds
// "HDR10Plus" to either. Anything Plex does not describe further is DOVI.
func doviRangeLabel(profile, compat int, el, hdr10Plus bool) string {
	label := "DOVI"
	switch {
	case profile == 7 && el:
		label = "DOVIWithEL"
	case compat == 1 || compat == 6:
		label = "DOVIWithHDR10"
	case compat == 4:
		label = "DOVIWithHLG"
	case compat == 2:
		label = "DOVIWithSDR"
	}
	if hdr10Plus {
		switch label {
		case "DOVIWithEL":
			return "DOVIWithELHDR10Plus"
		case "DOVIWithHDR10":
			return "DOVIWithHDR10Plus"
		}
	}
	return label
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

// method maps Plex's delivery decision onto the names the core uses
// (Jellyfin's: DirectPlay, DirectStream, Transcode).
func method(m metadata) string {
	for _, md := range m.Media {
		for _, p := range md.Part {
			switch p.Decision {
			case "directplay":
				return "DirectPlay"
			case "copy":
				return "DirectStream"
			case "transcode":
				return "Transcode"
			}
		}
	}
	t := m.TranscodeSession
	switch {
	case t == nil:
		return "DirectPlay"
	case t.VideoDecision == "transcode" || t.AudioDecision == "transcode":
		return "Transcode"
	}
	return "DirectStream"
}

// subtitleOn is the subtitle track a session has on, by the index convert
// gives the file's tracks; nil when none is selected, or the selected one is a
// separate file, which has no index. Plex's index is already the stream's own
// place in the film (diagnose.Subtitle.Index): a file beside the film is not
// counted, so nothing is converted here. Observation.Selection stays not known:
// "none selected" does not tell subtitles off from a file beside the film.
func subtitleOn(m metadata) *int {
	if len(m.Media) == 0 {
		return nil
	}
	for _, p := range m.Media[0].Part { // the version being played, as SourceID reads it
		for _, s := range p.Stream {
			if s.StreamType == 3 && s.Selected.Bool() && s.Key == "" && s.Index > 0 {
				i := s.Index
				return &i
			}
		}
	}
	return nil
}

// Sessions is one read of /status/sessions. Plex gives no transcode reason
// and no device profile, so Reasons and Snapshot.Profiles stay empty.
func (c *Client) Sessions(ctx context.Context) (mediaserver.Snapshot, error) {
	var mc metadataList
	if err := c.get(ctx, "/status/sessions", nil, &mc); err != nil {
		return mediaserver.Snapshot{}, err
	}
	now := mediaserver.Now()
	var snap mediaserver.Snapshot
	for _, m := range mc.Metadata {
		if m.Player == nil {
			continue
		}
		p := m.Player
		meth := method(m)
		snap.Busy = append(snap.Busy, diagnose.Observation{DeviceID: p.MachineIdentifier, Device: p.Title, Client: p.Product,
			ItemID: m.RatingKey, Method: meth, LastSeen: now})
		if m.Type != "movie" && m.Type != "episode" {
			continue
		}
		o := diagnose.Observation{DeviceID: p.MachineIdentifier, Device: p.Title, Client: p.Product, ClientVersion: p.Version,
			ItemID: m.RatingKey, SourceID: m.RatingKey, Method: meth, VideoDirect: true, AudioDirect: true, LastSeen: now,
			Paused: p.State != "" && p.State != "playing", Position: time.Duration(m.ViewOffset) * time.Millisecond}
		// The session lists the version being played first (inferred from
		// python-plexapi; unverified on a live server while transcoding).
		if len(m.Media) > 0 && m.Media[0].ID != "" {
			o.SourceID = string(m.Media[0].ID)
		}
		o.SubtitleIndex = subtitleOn(m)
		if t := m.TranscodeSession; t != nil {
			o.VideoDirect, o.AudioDirect = t.VideoDecision != "transcode", t.AudioDecision != "transcode"
		}
		snap.Playing = append(snap.Playing, o)
	}
	return snap, nil
}

var _ mediaserver.Sessions = (*Client)(nil)
