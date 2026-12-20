package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// DeviceStore keeps the named devices (design product-surface-v1 §2, §3).
type DeviceStore interface {
	Devices() ([]store.Device, error)
	Device(id string) (store.Device, error)
	CreateDevice(d store.Device, at time.Time) (store.Device, error)
	UpdateDevice(id string, c store.DeviceChange, at time.Time) (store.Device, error)
	DeleteDevice(id string) error
	SeedDevices(seeds []store.DeviceSeed, at time.Time) ([]store.Device, error)
}

// deviceSeeds are the players confirmed as the user's with a profile the
// catalogue still has: what the one-time seeding turns into devices.
func deviceSeeds(ps []players.Player, catalogue []diagnose.Profile) []store.DeviceSeed {
	known := map[string]bool{}
	for _, p := range catalogue {
		known[p.ID] = true
	}
	out := []store.DeviceSeed{}
	for _, p := range ps {
		if p.State != players.StateMine || p.ProfileID == "" || !known[p.ProfileID] {
			continue
		}
		out = append(out, store.DeviceSeed{PlayerID: p.ID, Device: p.Device, Client: p.Client,
			ProfileID: p.ProfileID, LastSeen: p.LastSeen})
	}
	return out
}

// SeedDevices is the start-up step after the upgrade to server-held devices:
// once, while there are no devices, every player confirmed as the user's with
// a catalogue profile becomes a device bound to it, the most recently seen the
// default. It returns how many devices it made; without a device store it
// does nothing.
func (s *Server) SeedDevices() (int, error) {
	if s.cfg.Devices == nil {
		return 0, nil
	}
	ps, err := s.playerList()
	if err != nil {
		return 0, err
	}
	made, err := s.cfg.Devices.SeedDevices(deviceSeeds(ps, s.cfg.Profiles), s.now())
	return len(made), err
}

// boundPlayer is a player bound to a device as the devices routes show it. A
// player no longer discovered (its playback records are gone) has only its id.
type boundPlayer struct {
	ID            string     `json:"id"`
	Device        string     `json:"device"`
	Client        string     `json:"client"`
	ClientVersion string     `json:"client_version"`
	LastSeen      *time.Time `json:"last_seen"`
	// KnownToServer: bound from the media server's device list and not seen
	// playing yet; named from that list as last read.
	KnownToServer bool `json:"known_to_server,omitempty"`
}

// deviceView is a device as the API answers it: the stored device with its
// profile's name and its bound players spelled out.
type deviceView struct {
	store.Device
	ProfileName string        `json:"profile_name"` // "" when the catalogue no longer has the profile
	Players     []boundPlayer `json:"players"`
}

func (s *Server) deviceViews(ds []store.Device) ([]deviceView, error) {
	ps, err := s.playerList()
	if err != nil {
		return nil, err
	}
	byID := make(map[string]players.Player, len(ps))
	for _, p := range ps {
		byID[p.ID] = p
	}
	var fromServer map[string]knownPlayer // read only when a bound player was not seen; never asks the server
	out := make([]deviceView, 0, len(ds))
	for _, d := range ds {
		v := deviceView{Device: d, Players: []boundPlayer{}}
		if i, ok := s.profile(d.ProfileID); ok {
			v.ProfileName = s.cfg.Profiles[i].Name
		}
		for _, id := range d.PlayerIDs {
			b := boundPlayer{ID: id}
			if p, ok := byID[id]; ok {
				seen := p.LastSeen
				b.Device, b.Client, b.ClientVersion, b.LastSeen = p.Device, p.Client, p.ClientVersion, &seen
			} else {
				if fromServer == nil {
					fromServer = s.lastKnownPlayers()
				}
				if k, ok := fromServer[id]; ok {
					b.Device, b.Client, b.ClientVersion, b.KnownToServer = k.Device, k.Client, k.ClientVersion, true
				}
			}
			v.Players = append(v.Players, b)
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) devicesOff(w http.ResponseWriter) bool {
	if s.cfg.Devices == nil {
		writeErr(w, 503, "devices_unavailable", "this server keeps no devices")
		return true
	}
	return false
}

// listDevices lists every device, oldest first; without a store there are none.
func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	ds := []store.Device{}
	if s.cfg.Devices != nil {
		var err error
		if ds, err = s.cfg.Devices.Devices(); err != nil {
			writeErr(w, 500, "store_error", err.Error())
			return
		}
	}
	vs, err := s.deviceViews(ds)
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"devices": vs, "recording": s.cfg.Devices != nil})
}

// findDevice is the device the path names; it answers the request itself
// (404 or 500) and returns false when there is none.
func (s *Server) findDevice(w http.ResponseWriter, id string) (store.Device, bool) {
	if s.cfg.Devices == nil || !store.ValidDeviceID(id) {
		writeErr(w, 404, "not_found", "no device with this id")
		return store.Device{}, false
	}
	d, err := s.cfg.Devices.Device(id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, 404, "not_found", "no device with this id")
		return store.Device{}, false
	}
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return store.Device{}, false
	}
	return d, true
}

func (s *Server) writeDevice(w http.ResponseWriter, code int, d store.Device) {
	vs, err := s.deviceViews([]store.Device{d})
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	writeJSON(w, code, vs[0])
}

func (s *Server) getDevice(w http.ResponseWriter, r *http.Request) {
	if d, ok := s.findDevice(w, r.PathValue("id")); ok {
		s.writeDevice(w, 200, d)
	}
}

// deviceRequest is the body of a device creation or change; a field left out
// stays as it is (on creation: no players, not asked to be the default).
type deviceRequest struct {
	Name      *string   `json:"name"`
	ProfileID *string   `json:"profile_id"`
	PlayerIDs *[]string `json:"player_ids"`
	Default   *bool     `json:"default"`
}

const deviceBodyHelp = "body must be JSON with any of name, profile_id, player_ids, default"

func decodeDeviceRequest(w http.ResponseWriter, r *http.Request) (deviceRequest, bool) {
	var req deviceRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", deviceBodyHelp)
		return req, false
	}
	return req, true
}

// checkDeviceRequest refuses a request the store would accept but the
// catalogue or the discovered players do not: an unknown profile, a player
// that was never discovered and that the media server's device list does not
// name either (one already bound to the device may stay, even when its
// playback records are gone). It answers the request itself.
func (s *Server) checkDeviceRequest(ctx context.Context, w http.ResponseWriter, req deviceRequest, current store.Device) bool {
	if req.Name != nil && !store.ValidDeviceName(*req.Name) {
		writeErr(w, 400, "bad_device_name", store.ErrDeviceName.Error())
		return false
	}
	if req.ProfileID != nil {
		if _, ok := s.profile(*req.ProfileID); !ok {
			writeErr(w, 400, "unknown_profile", "no device profile "+quoteID(*req.ProfileID)+" in the catalogue")
			return false
		}
	}
	if req.PlayerIDs == nil {
		return true
	}
	ps, err := s.playerList()
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return false
	}
	known := map[string]bool{}
	for _, p := range ps {
		known[p.ID] = true
	}
	for _, id := range current.PlayerIDs {
		known[id] = true
	}
	asked := false // the media server's device list is read once, and only when needed
	for _, id := range *req.PlayerIDs {
		if known[id] {
			continue
		}
		if !asked {
			asked = true
			ks, err := s.readKnownPlayers(ctx)
			switch {
			case err == nil:
				for _, k := range ks {
					known[k.ID] = true
				}
			case !errors.Is(err, ErrNoMediaServer) && !errors.Is(err, ErrNoDeviceList):
				writeErr(w, 502, "media_server_error", "the media server's device list could not be read to check player "+quoteID(id)+": "+err.Error())
				return false
			}
		}
		if !known[id] {
			writeErr(w, 400, "unknown_player", "no player "+quoteID(id)+"; players appear after something is watched on them, or from the media server's device list")
			return false
		}
	}
	return true
}

// quoteID quotes an id from a request for a message, cut short.
func quoteID(id string) string {
	return `"` + store.AuditText(id, 80) + `"`
}

// deviceStoreErr answers a store refusal with its code; false when err is nil.
func deviceStoreErr(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrDeviceName):
		writeErr(w, 400, "bad_device_name", err.Error())
	case errors.Is(err, store.ErrDeviceNameTaken):
		writeErr(w, 409, "device_name_taken", err.Error())
	case errors.Is(err, store.ErrUnknownProfile):
		writeErr(w, 400, "unknown_profile", err.Error())
	case errors.Is(err, store.ErrPlayerBoundElsewhere):
		writeErr(w, 409, "player_bound_elsewhere", err.Error())
	case errors.Is(err, store.ErrBadPlayerID):
		writeErr(w, 400, "unknown_player", err.Error())
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, 404, "not_found", "no device with this id")
	default:
		writeErr(w, 500, "store_error", "the device could not be stored")
	}
	return true
}

// createDevice keeps a new device: a name and a profile are required.
func (s *Server) createDevice(w http.ResponseWriter, r *http.Request) {
	if s.devicesOff(w) {
		return
	}
	req, ok := decodeDeviceRequest(w, r)
	if !ok {
		return
	}
	if req.Name == nil {
		writeErr(w, 400, "bad_device_name", store.ErrDeviceName.Error())
		return
	}
	if req.ProfileID == nil {
		writeErr(w, 400, "unknown_profile", "profile_id is required: a device profile from the catalogue")
		return
	}
	if !s.checkDeviceRequest(r.Context(), w, req, store.Device{}) {
		return
	}
	d := store.Device{Name: *req.Name, ProfileID: *req.ProfileID, IsDefault: req.Default != nil && *req.Default}
	if req.PlayerIDs != nil {
		d.PlayerIDs = *req.PlayerIDs
	}
	made, err := s.cfg.Devices.CreateDevice(d, s.now().UTC())
	if deviceStoreErr(w, err) {
		return
	}
	s.writeDevice(w, 201, made)
}

// updateDevice changes a device. "default": true makes it the default;
// false changes nothing — a device stops being the default only when another
// one becomes it.
func (s *Server) updateDevice(w http.ResponseWriter, r *http.Request) {
	if s.devicesOff(w) {
		return
	}
	cur, ok := s.findDevice(w, r.PathValue("id"))
	if !ok {
		return
	}
	req, ok := decodeDeviceRequest(w, r)
	if !ok || !s.checkDeviceRequest(r.Context(), w, req, cur) {
		return
	}
	c := store.DeviceChange{Name: req.Name, ProfileID: req.ProfileID, PlayerIDs: req.PlayerIDs,
		MakeDefault: req.Default != nil && *req.Default}
	d, err := s.cfg.Devices.UpdateDevice(cur.ID, c, s.now().UTC())
	if deviceStoreErr(w, err) {
		return
	}
	s.writeDevice(w, 200, d)
}

// deleteDevice removes a device (its players stay) and answers with the
// devices left, so a client sees which one became the default.
func (s *Server) deleteDevice(w http.ResponseWriter, r *http.Request) {
	if s.devicesOff(w) {
		return
	}
	cur, ok := s.findDevice(w, r.PathValue("id"))
	if !ok {
		return
	}
	if deviceStoreErr(w, s.cfg.Devices.DeleteDevice(cur.ID)) {
		return
	}
	s.listDevices(w, r)
}

// reportTarget is the device or profile a report is asked for: profile_id,
// device_id, or neither (the default device). It answers the request itself
// when there is none.
func (s *Server) reportTarget(w http.ResponseWriter, r *http.Request) (*diagnose.Profile, *store.Device, bool) {
	var req struct {
		ProfileID string `json:"profile_id"`
		DeviceID  string `json:"device_id"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req)
	if err != nil && !errors.Is(err, io.EOF) { // an empty body asks for the default device
		writeErr(w, 400, "bad_request", "body must be JSON with profile_id or device_id (or neither, for the default device)")
		return nil, nil, false
	}
	if req.ProfileID != "" && req.DeviceID != "" {
		writeErr(w, 400, "bad_request", "send profile_id or device_id, not both")
		return nil, nil, false
	}
	if req.ProfileID != "" {
		i, ok := s.profile(req.ProfileID)
		if !ok {
			writeErr(w, 404, "unknown_profile", "no device profile with this id")
			return nil, nil, false
		}
		return &s.cfg.Profiles[i], nil, true
	}
	var dev store.Device
	switch {
	case req.DeviceID != "":
		if s.cfg.Devices == nil || !store.ValidDeviceID(req.DeviceID) {
			writeErr(w, 404, "unknown_device", "no device with this id")
			return nil, nil, false
		}
		dev, err = s.cfg.Devices.Device(req.DeviceID)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, 404, "unknown_device", "no device with this id")
			return nil, nil, false
		}
	default:
		var found bool
		dev, found, err = s.defaultDevice()
		if err == nil && !found {
			writeErr(w, 404, "unknown_profile", "no profile_id or device_id, and no device to use by default")
			return nil, nil, false
		}
	}
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return nil, nil, false
	}
	i, ok := s.profile(dev.ProfileID)
	if !ok {
		writeErr(w, 404, "unknown_profile", "the device's profile "+quoteID(dev.ProfileID)+" is no longer in the catalogue; choose another for the device")
		return nil, nil, false
	}
	return &s.cfg.Profiles[i], &dev, true
}

// defaultDevice is the default device; false when there is none.
func (s *Server) defaultDevice() (store.Device, bool, error) {
	if s.cfg.Devices == nil {
		return store.Device{}, false, nil
	}
	ds, err := s.cfg.Devices.Devices()
	if err != nil {
		return store.Device{}, false, err
	}
	for _, d := range ds {
		if d.IsDefault {
			return d, true, nil
		}
	}
	return store.Device{}, false, nil
}
