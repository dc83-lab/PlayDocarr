package server

import (
	"net/http"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// PlayerSettings are where the player app of a device keeps its own settings,
// as the device's profile names them: the zero value for an unknown device, a
// profile no longer in the catalogue, or one that names none. Plans name them
// first in a problem's advice.
func (s *Server) PlayerSettings(deviceID string) diagnose.PlayerSettings {
	if s.cfg.Devices == nil {
		return diagnose.PlayerSettings{}
	}
	d, err := s.cfg.Devices.Device(deviceID)
	if err != nil {
		return diagnose.PlayerSettings{}
	}
	i, ok := s.profile(d.ProfileID)
	if !ok || s.cfg.Profiles[i].PlayerSettings == nil {
		return diagnose.PlayerSettings{}
	}
	return *s.cfg.Profiles[i].PlayerSettings
}

// BoundClients names the player apps bound to a device now: the client name
// of each bound player the server has discovered (a bound player no longer
// discovered has no name and is left out). An unknown device is
// store.ErrNotFound. Plans count a device's memory of a kind of fix only for
// these apps.
func (s *Server) BoundClients(deviceID string) ([]string, error) {
	if s.cfg.Devices == nil {
		return nil, store.ErrNotFound
	}
	d, err := s.cfg.Devices.Device(deviceID)
	if err != nil {
		return nil, err
	}
	ps, err := s.playerList()
	if err != nil {
		return nil, err
	}
	client := make(map[string]string, len(ps))
	for _, p := range ps {
		client[p.ID] = p.Client
	}
	seen := map[string]bool{}
	out := []string{}
	for _, id := range d.PlayerIDs {
		if c := client[id]; c != "" && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out, nil
}

// getDeviceKinds answers what a device remembers about each kind of fix:
// the status of every recipe and every record, each marked whether it counts
// now (its app is bound and its revision current).
func (s *Server) getDeviceKinds(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	d, ok := s.findDevice(w, r.PathValue("id"))
	if !ok {
		return
	}
	dk, err := s.cfg.Plans.DeviceKinds(d.ID)
	if err != nil {
		s.planError(w, err, "no device with this id")
		return
	}
	writeJSON(w, 200, dk)
}

// clearDeviceKind forgets one record of a device (owner): the next plan with
// that kind offers a test again. It answers the device's kinds as now kept,
// with the record it cleared.
func (s *Server) clearDeviceKind(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	d, ok := s.findDevice(w, r.PathValue("id"))
	if !ok {
		return
	}
	gone, err := s.cfg.Plans.ClearKind(s.actor(r), d.ID, r.PathValue("kindID"))
	if err != nil {
		s.planError(w, err, "no such fix kind record on this device")
		return
	}
	dk, err := s.cfg.Plans.DeviceKinds(d.ID)
	if err != nil {
		s.planError(w, err, "no device with this id")
		return
	}
	writeJSON(w, 200, map[string]any{"device_id": dk.DeviceID, "kinds": dk.Kinds, "records": dk.Records, "cleared": gone})
}
