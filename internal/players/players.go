// Package players is what onboarding knows about the user's playback devices:
// the players discovered from ordinary viewing, what the user confirmed about
// them, the device profiles their apps reported, and the problems the user
// saw. It holds no media-server code and changes nothing on disk.
//
// Decision: docs/decisions/2026-11-21-onboarding.md.
package players

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/profilereport"
)

// ID names a player: one app on one device. One box can be several players
// (two apps), and the user confirms each separately.
func ID(deviceID, client string) string {
	h := sha256.Sum256([]byte(deviceID + "\x00" + client))
	return hex.EncodeToString(h[:8])
}

// ClientProfile is the device profile an app sent to the media server when it
// connected. Media servers that expose it (Jellyfin, Emby) keep it only in
// memory and forget it on restart, so the doctor keeps a copy. It is the app's own claim about itself — tier 3 evidence,
// and wrong both ways often enough that it never decides a change on its own.
type ClientProfile struct {
	DeviceID      string          `json:"device_id"`
	Device        string          `json:"device"`
	Client        string          `json:"client"`
	ClientVersion string          `json:"client_version"`
	Hash          string          `json:"hash"`
	Profile       json.RawMessage `json:"profile"`
	FirstSeen     time.Time       `json:"first_seen"`
	LastSeen      time.Time       `json:"last_seen"`

	// Origin says how the doctor got the profile: OriginSession (the media
	// server passed it in the app's session) or OriginClientReport (the app's
	// own device report, bound to one player in a capture window).
	Origin string `json:"origin"`
	// Model, ServerCompat, Captured and PlayerID are set for a client report:
	// the device model the report names, the server version the app built the
	// profile for, when the user confirmed it, and the player it is bound to.
	Model        string    `json:"model"`
	ServerCompat string    `json:"server_compat"`
	Captured     time.Time `json:"captured"`
	PlayerID     string    `json:"player_id"`
	// StaleReason is not empty once the profile no longer describes the
	// player (for example, a newer app version was observed); a stale profile
	// is kept for history but forecasts nothing.
	StaleReason string `json:"stale_reason"`
}

// Where a stored device profile came from.
const (
	OriginSession      = "session"
	OriginClientReport = "client-report"
)

// NewClientProfile returns false when the app sent no profile.
func NewClientProfile(deviceID, device, client, version string, raw json.RawMessage, now time.Time) (ClientProfile, bool) {
	var buf bytes.Buffer
	if len(raw) == 0 || json.Compact(&buf, raw) != nil {
		return ClientProfile{}, false
	}
	if s := buf.String(); s == "null" || s == "{}" {
		return ClientProfile{}, false
	}
	h := sha256.Sum256(buf.Bytes())
	return ClientProfile{DeviceID: deviceID, Device: device, Client: client, ClientVersion: version,
		Hash: hex.EncodeToString(h[:]), Profile: json.RawMessage(buf.Bytes()), FirstSeen: now, LastSeen: now,
		Origin: OriginSession}, true
}

// What the user can say about a player.
const (
	StateUnasked = ""
	StateMine    = "mine"
	StateNotMine = "not_mine"

	// Where a film opens when started from this app. Only "in_app" lets the
	// app's own profile describe the playback: an external player launched from
	// the app is a different decoder the profile does not describe.
	OpensUnasked  = ""
	OpensInApp    = "in_app"
	OpensOtherApp = "other_app"
	OpensVaries   = "varies"
	OpensUnknown  = "unknown"
)

var (
	states = map[string]bool{StateUnasked: true, StateMine: true, StateNotMine: true}
	opens  = map[string]bool{OpensUnasked: true, OpensInApp: true, OpensOtherApp: true, OpensVaries: true, OpensUnknown: true}
)

// Confirmation is what the user said about one player.
type Confirmation struct {
	ID        string    `json:"id"`
	DeviceID  string    `json:"device_id"`
	Client    string    `json:"client"`
	State     string    `json:"state"`
	OpensIn   string    `json:"opens_in"`
	ProfileID string    `json:"profile_id"` // catalogue profile the user accepted, "" = none
	UpdatedAt time.Time `json:"updated_at"`
}

func (c Confirmation) Validate() error {
	if !states[c.State] {
		return errors.New("state must be one of: mine, not_mine, or empty")
	}
	if !opens[c.OpensIn] {
		return errors.New("opens_in must be one of: in_app, other_app, varies, unknown, or empty")
	}
	return nil
}

// Symptom kinds a viewer can report. Each is recorded apart from what the
// server observed: a film can be direct-played and still stutter.
var SymptomKinds = []string{"stutter", "black_screen", "no_sound", "wrong_colours", "other"}

type Symptom struct {
	ID        string    `json:"id"`
	PlayerID  string    `json:"player_id"` // "" = the user did not say which player
	ItemID    string    `json:"item_id"`
	SourceID  string    `json:"source_id"`
	Title     string    `json:"title"`
	Kind      string    `json:"kind"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"created_at"`
}

func (s Symptom) Validate() error {
	ok := false
	for _, k := range SymptomKinds {
		ok = ok || s.Kind == k
	}
	switch {
	case !ok:
		return errors.New("kind must be one of: " + strings.Join(SymptomKinds, ", "))
	case s.ItemID == "":
		return errors.New("item_id is required: a problem is reported for a film or an episode")
	case len(s.Note) > 1000 || len(s.Title) > 300:
		return errors.New("note is limited to 1000 bytes and title to 300")
	}
	return nil
}

// Player is one app on one device as the Devices screen shows it. Plays counts
// files, not playbacks: a file counts once for each delivery method and app
// version it was seen with, however often and with whatever subtitles it played.
type Player struct {
	ID               string         `json:"id"`
	DeviceID         string         `json:"device_id"`
	Device           string         `json:"device"`
	Client           string         `json:"client"`
	ClientVersion    string         `json:"client_version"`
	LastSeen         time.Time      `json:"last_seen"`
	Plays            map[string]int `json:"plays"` // delivery method → files seen that way
	LastReasons      []string       `json:"last_reasons,omitempty"`
	ProfileCaptured  bool           `json:"profile_captured"`
	ProfileSeen      *time.Time     `json:"profile_seen,omitempty"`
	SuggestedProfile string         `json:"suggested_profile,omitempty"` // catalogue match by app name
	State            string         `json:"state"`
	OpensIn          string         `json:"opens_in"`
	ProfileID        string         `json:"profile_id"`
	// ForecastReady says whether the app's own device report may describe this
	// player's playback (decision rule 2): confirmed as the user's, films open
	// in the app itself, and a report of the app's current version is bound to
	// the player and tells files apart. Why not, otherwise.
	ForecastReady bool   `json:"forecast_ready"`
	ForecastWhy   string `json:"forecast_why"`
	// UserID is the user last seen playing on this player; a forecast asks as
	// them. Never shown.
	UserID string `json:"-"`
}

// Build joins what was observed, what the apps reported and what the user
// said into one list, most recently seen first. The profiles must carry their
// bodies.
func Build(obs []diagnose.Observation, profiles []ClientProfile, conf []Confirmation, catalogue []diagnose.Profile) []Player {
	by := map[string]*Player{}
	get := func(deviceID, device, client, version string, seen time.Time) *Player {
		id := ID(deviceID, client)
		p := by[id]
		if p == nil {
			p = &Player{ID: id, DeviceID: deviceID, Client: client, Plays: map[string]int{}}
			by[id] = p
		}
		if !seen.Before(p.LastSeen) {
			p.LastSeen = seen
			if device != "" {
				p.Device = device
			}
			if version != "" {
				p.ClientVersion = version
			}
		}
		return p
	}
	newest, userSeen := map[string]time.Time{}, map[string]time.Time{}
	for _, o := range diagnose.NewestPerMethod(obs) { // a file counts once per method
		p := get(o.DeviceID, o.Device, o.Client, o.ClientVersion, o.LastSeen)
		p.Plays[o.Method]++
		if o.UserID != "" && !o.LastSeen.Before(userSeen[p.ID]) {
			userSeen[p.ID] = o.LastSeen
			p.UserID = o.UserID
		}
		if len(o.Reasons) > 0 && o.LastSeen.After(newest[p.ID]) {
			newest[p.ID] = o.LastSeen
			p.LastReasons = o.Reasons
		}
	}
	for _, cp := range profiles {
		p := get(cp.DeviceID, cp.Device, cp.Client, cp.ClientVersion, cp.LastSeen)
		p.ProfileCaptured = true
		if p.ProfileSeen == nil || cp.LastSeen.After(*p.ProfileSeen) {
			t := cp.LastSeen
			p.ProfileSeen = &t
		}
	}
	for _, c := range conf {
		if p := by[c.ID]; p != nil {
			p.State, p.OpensIn, p.ProfileID = c.State, c.OpensIn, c.ProfileID
		}
	}
	out := make([]Player, 0, len(by))
	for _, p := range by {
		p.SuggestedProfile = diagnose.SuggestFor(p.Client, catalogue)
		p.ForecastReady, p.ForecastWhy = forecastReady(*p, profiles)
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].LastSeen.After(out[j].LastSeen)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// BoundProfile is the newest device report bound to the player in a capture
// window. A newer binding replaces an older one even when it is unusable now.
func BoundProfile(p Player, cps []ClientProfile) (ClientProfile, bool) {
	var out ClientProfile
	found := false
	for _, cp := range cps {
		if cp.Origin == OriginClientReport && cp.PlayerID == p.ID && (!found || cp.Captured.After(out.Captured)) {
			out, found = cp, true
		}
	}
	return out, found
}

// ForecastProfile is the profile a forecast for this player may be asked
// with, or why there is none. The profiles must carry their bodies.
func ForecastProfile(p Player, cps []ClientProfile) (ClientProfile, string) {
	if !p.ForecastReady {
		return ClientProfile{}, p.ForecastWhy
	}
	return usableProfile(p, cps)
}

// usableProfile is the player's bound device report, or one sentence that
// says why it forecasts nothing.
func usableProfile(p Player, cps []ClientProfile) (ClientProfile, string) {
	cp, ok := BoundProfile(p, cps)
	switch {
	case !ok:
		return cp, "this app has not sent its device report yet — on the Android TV app: Settings › Playback › Advanced playback preferences › Troubleshooting › \"Report playback capabilities to server\" (other apps cannot send one; their verdicts come from what you watch)"
	case cp.StaleReason != "":
		return cp, cp.StaleReason
	case cp.ClientVersion != p.ClientVersion:
		return cp, StaleVersion(p.ClientVersion)
	case profilereport.Permissive(cp.Profile):
		return cp, "the app's device report accepts every file, so it forecasts nothing"
	}
	return cp, ""
}

// StaleVersion says that a device report is of another app version than the
// one seen now.
func StaleVersion(now string) string {
	return "the app now runs version " + now + ", but its device report is from another version; send a new report"
}

func forecastReady(p Player, cps []ClientProfile) (bool, string) {
	switch {
	case p.State != StateMine:
		return false, "not confirmed as one of your players"
	case p.OpensIn != OpensInApp:
		return false, "films may open in another app; this app's profile does not describe that player"
	}
	_, why := usableProfile(p, cps)
	return why == "", why
}
