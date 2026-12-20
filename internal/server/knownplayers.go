package server

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/players"
)

// knownPlayer is a player the media server remembers from its own device
// list but this service has not seen playing yet. Its id is the one it gets
// once it plays, so a device bound to it now keeps it then. Nothing about it
// is stored until the owner binds it to a device.
type knownPlayer struct {
	ID               string     `json:"id"`
	DeviceID         string     `json:"device_id"`
	Device           string     `json:"device"`
	Client           string     `json:"client"`
	ClientVersion    string     `json:"client_version"`
	LastUser         string     `json:"last_user"`
	LastActivity     *time.Time `json:"last_activity"`               // nil when the server does not say
	SuggestedProfile string     `json:"suggested_profile,omitempty"` // catalogue match by app name
}

// knownPlayers turns the server's device list into players not seen yet,
// newest activity first. seen holds the ids of the players already
// discovered; they are left out.
func knownPlayers(ds []mediaserver.KnownDevice, seen map[string]bool, offered []diagnose.Profile) []knownPlayer {
	out := []knownPlayer{}
	dup := map[string]bool{}
	for _, d := range ds {
		id := players.ID(d.DeviceID, d.App)
		if seen[id] || dup[id] {
			continue
		}
		dup[id] = true
		k := knownPlayer{ID: id, DeviceID: d.DeviceID, Device: d.Name, Client: d.App, ClientVersion: d.AppVersion, LastUser: d.LastUser}
		if !d.LastActivity.IsZero() {
			t := d.LastActivity
			k.LastActivity = &t
		}
		k.SuggestedProfile = diagnose.SuggestFor(d.App, offered)
		out = append(out, k)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].LastActivity, out[j].LastActivity
		switch {
		case a == nil || b == nil:
			return a != nil && b == nil
		case !a.Equal(*b):
			return a.After(*b)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// seenPlayerIDs is the set of players already discovered from playback.
func (s *Server) seenPlayerIDs() (map[string]bool, error) {
	ps, err := s.playerList()
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(ps))
	for _, p := range ps {
		seen[p.ID] = true
	}
	return seen, nil
}

// readKnownPlayers asks the connected server for its device list.
func (s *Server) readKnownPlayers(ctx context.Context) ([]knownPlayer, error) {
	ds, err := s.cfg.Media.KnownDevices(ctx)
	if err != nil {
		return nil, err
	}
	seen, err := s.seenPlayerIDs()
	if err != nil {
		return nil, err
	}
	return knownPlayers(ds, seen, s.offeredProfiles()), nil
}

// listKnownPlayers answers GET /players/known: the players the media server
// knows that this service has not seen playing. A server that keeps no
// device list (Plex) answers supported false and no players.
func (s *Server) listKnownPlayers(w http.ResponseWriter, r *http.Request) {
	kind := s.cfg.Media.Kind()
	ps, err := s.readKnownPlayers(r.Context())
	switch {
	case errors.Is(err, ErrNoMediaServer):
		writeErr(w, 503, "no_media_server", "no media server is configured — add its address and API key in Settings")
	case errors.Is(err, ErrNoDeviceList):
		writeJSON(w, 200, map[string]any{"supported": false, "media_server_kind": kind, "players": []knownPlayer{}})
	case err != nil:
		writeErr(w, 502, "media_server_error", "the media server's device list could not be read: "+err.Error())
	default:
		writeJSON(w, 200, map[string]any{"supported": true, "media_server_kind": kind, "players": ps})
	}
}

// lastKnownPlayers is the device list as last read, by player id, without
// asking the server: it names a bound player that has not played yet.
func (s *Server) lastKnownPlayers() map[string]knownPlayer {
	out := map[string]knownPlayer{}
	for _, k := range knownPlayers(s.cfg.Media.LastKnownDevices(), nil, nil) {
		out[k.ID] = k
	}
	return out
}
