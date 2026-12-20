// Package mediaserver is the contract every media-server adapter meets. The
// core (diagnosis, analysis, the API) talks to a media server only through
// these types, never through an adapter package, so Jellyfin, Emby and Plex
// are interchangeable and a new server is one new package.
//
// Every adapter only reads. Nothing here may change the media server's
// library, settings or metadata; a dry-run that the server could turn into a
// metadata refresh is guarded by the adapter (onboarding decision, rule 5).
package mediaserver

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// Capabilities is what an adapter can do. The UI shows it, and the core asks
// for nothing an adapter has not declared.
type Capabilities struct {
	// Sessions: the server can say what is playing now and how it is delivered
	// (direct play, direct stream, transcode). The best evidence there is.
	Sessions bool `json:"sessions"`
	// TranscodeReasons: a transcoding session says why.
	TranscodeReasons bool `json:"transcode_reasons"`
	// ClientProfiles: a session carries the device profile the app reported.
	ClientProfiles bool `json:"client_profiles"`
	// DryRun: the server can answer "would this file direct-play for this
	// profile" without playing it. Declared only once verified for the server.
	DryRun bool `json:"dry_run"`
	// DryRunEnabled: the dry-run passed its trial and may run unattended.
	// Off in every adapter until that trial (onboarding decision, rule 7).
	DryRunEnabled bool `json:"dry_run_enabled"`
	// ReportsHDR10Plus: the server tells an HDR10+ stream from plain HDR10.
	// Without it a file that fails only because of HDR10+ cannot be found, and
	// the page says so once (Emby 4.10 reports both as "HDR 10").
	ReportsHDR10Plus bool `json:"reports_hdr10plus"`
	// Verified says what this support rests on: "live" (tested against a real
	// server) or "fake" (tested only against a recorded or simulated API).
	Verified string `json:"verified"`
}

// Info is what the server says about itself when the connection is tested.
type Info struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

func (i Info) String() string {
	if i.Version == "" {
		return i.Name
	}
	return i.Name + " " + i.Version
}

// Server is a connected media server.
type Server interface {
	Kind() string
	Info(ctx context.Context) (Info, error)
	// Files lists every playable movie and episode file with the facts the
	// diagnosis needs.
	Files(ctx context.Context) ([]diagnose.File, error)
}

// Snapshot is one look at the server's open sessions.
type Snapshot struct {
	// Playing: video being played, with how it is delivered. Diagnosis
	// evidence.
	Playing []diagnose.Observation
	// Busy: every open item of any kind, paused or not. Used only to decide
	// whether the server may be given background work.
	Busy []diagnose.Observation
	// Profiles: device profiles the connected apps reported, when the server
	// exposes them (Capabilities.ClientProfiles).
	Profiles []ReportedProfile
}

// ReportedProfile is a device profile exactly as an app sent it to the
// server. Its shape is the server's own; the doctor stores it untouched and
// hands it back to the same kind of server for a dry-run.
type ReportedProfile struct {
	DeviceID      string
	Device        string
	Client        string
	ClientVersion string
	Profile       json.RawMessage
}

// Sessions is implemented by adapters whose Capabilities.Sessions is true.
type Sessions interface {
	Sessions(ctx context.Context) (Snapshot, error)
}

// ForecastRequest asks a server's dry-run about one file for one profile.
type ForecastRequest struct {
	ItemID   string
	SourceID string
	UserID   string // some servers answer per user (parental limits, bitrate)
	// DeviceID is the player's device; with no UserID the server's own
	// record of who last used that device names the user.
	DeviceID string
	Profile  json.RawMessage
	// MaxBitrate is the player's streaming limit in bits per second, 0 = none.
	MaxBitrate int64
}

// Forecast is the server's own answer: what it would do if this file were
// played by this profile. It is one source of evidence, never a verdict alone.
type Forecast struct {
	DirectPlay   bool     `json:"direct_play"`
	DirectStream bool     `json:"direct_stream"`
	Transcode    bool     `json:"transcode"`
	Reasons      []string `json:"reasons,omitempty"`
	// VideoCodec is the codec a transcode would produce, "" when there is none
	// or the answer does not say.
	VideoCodec string `json:"video_codec,omitempty"`
	// HDROutcome is one of the diagnose.HDR* values.
	HDROutcome string `json:"hdr_outcome,omitempty"`
}

// ErrNotAdmitted is returned by a dry-run that refused to ask the server
// because asking could change something there (for example start a metadata
// refresh). The verdict for that file stays "unknown".
var ErrNotAdmitted = errors.New("dry-run not admitted for this item")

// ErrNoUser is returned by a dry-run that has no user to ask as: no session
// named one for the player, and the server names none for its device either.
// Every file of that player would fail the same way, so the caller waits for
// a play on the player instead of asking about the next file.
var ErrNoUser = errors.New("no user is known for this player")

// DryRun is implemented by adapters whose Capabilities.DryRun is true.
type DryRun interface {
	Forecast(ctx context.Context, r ForecastRequest) (Forecast, error)
}

// LogFile is one file in the media server's log folder, as its listing
// names it. Some apps upload documents there (a device report), which is the
// only reason the doctor reads it.
type LogFile struct {
	Name     string    `json:"name"`
	Created  time.Time `json:"created"`
	Modified time.Time `json:"modified"`
	Size     int64     `json:"size"`
}

// MaxLogRead is the most a LogReader reads of one log file: the media
// server's own cap on an uploaded document. A larger file is refused.
const MaxLogRead = 1_000_000

// ErrLogTooLarge is returned for a log file over MaxLogRead.
var ErrLogTooLarge = errors.New("the log file is larger than 1,000,000 bytes")

// LogReader is implemented by adapters that can list and read the server's
// log folder with the admin key. Servers without it cannot take part in the
// guided device-report capture.
type LogReader interface {
	Logs(ctx context.Context) ([]LogFile, error)
	// Log reads one file by the name the listing gave. Names with a path
	// separator or ".." are refused before any request.
	Log(ctx context.Context, name string) ([]byte, error)
}

// KnownDevice is one player the media server remembers from its own sign-ins:
// an app on a device that has connected to it at some time, whether or not
// the doctor has seen it play. DeviceID and App are the same strings a
// session of that player carries, so the player it becomes once it plays has
// the same id (players.ID(DeviceID, App)).
type KnownDevice struct {
	DeviceID     string
	Name         string
	App          string
	AppVersion   string
	LastUser     string
	LastActivity time.Time // zero when the server does not say
}

// DeviceLister is implemented by adapters whose server keeps a list of the
// devices that ever connected (Jellyfin and Emby: GET /Devices). Plex keeps
// none, so a player there is known only once it plays.
type DeviceLister interface {
	KnownDevices(ctx context.Context) ([]KnownDevice, error)
}

// Adapter describes one kind of media server.
type Adapter struct {
	Kind string `json:"kind"` // "jellyfin", "emby", "plex"
	Name string `json:"name"`
	// URLExample is shown as the placeholder of the address field.
	URLExample string `json:"url_example"`
	// TokenName is what this server calls the secret (API key, token).
	TokenName string `json:"token_name"`
	// TokenHelp says where the user finds it, in one sentence.
	TokenHelp string `json:"token_help"`
	// SessionsRefusedHelp is what the page says when the server accepted the
	// key but refused it the sessions read (Plex: the server's own token sees
	// the library but not what is playing). "" = a general sentence.
	SessionsRefusedHelp string       `json:"sessions_refused_help,omitempty"`
	Capabilities        Capabilities `json:"capabilities"`
	// New builds a client; it must not contact the server.
	New func(url, token string) Server `json:"-"`
}

// Registry is the set of adapters a build knows.
type Registry []Adapter

func (r Registry) Lookup(kind string) (Adapter, bool) {
	for _, a := range r {
		if a.Kind == kind {
			return a, true
		}
	}
	return Adapter{}, false
}

func (r Registry) Kinds() []string {
	out := make([]string, 0, len(r))
	for _, a := range r {
		out = append(out, a.Kind)
	}
	sort.Strings(out)
	return out
}

// Connect builds a client of the given kind and proves the address and token
// with one read before anything uses them.
func (r Registry) Connect(ctx context.Context, kind, url, token string) (Server, Info, error) {
	a, ok := r.Lookup(kind)
	if !ok {
		return nil, Info{}, errors.New("unknown media server kind " + kind)
	}
	s := a.New(url, token)
	info, err := s.Info(ctx)
	if err != nil {
		return nil, Info{}, err
	}
	if info.Name == "" && info.Version == "" {
		// A 200 with JSON that names nothing (a proxy's "{}", another
		// application): every media server names itself and its version.
		return nil, Info{}, ErrNotMediaServer
	}
	return s, info, nil
}

// Now is the clock adapters stamp observations with; tests replace it.
var Now = func() time.Time { return time.Now().UTC() }

// ServerTime reads a date as Jellyfin and Emby write them ("2026-12-07T20:00:00.1234567Z",
// sometimes without the zone, which is UTC). The zero date they send for
// "never", or anything unreadable, is the zero time.
func ServerTime(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.9999999"} {
		if t, err := time.Parse(layout, s); err == nil {
			if t.Year() <= 1 {
				return time.Time{}
			}
			return t.UTC()
		}
	}
	return time.Time{}
}
