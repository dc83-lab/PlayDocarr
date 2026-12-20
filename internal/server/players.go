package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/players"
)

// PlayersStore keeps what onboarding learns (decision 2026-11-21-onboarding).
type PlayersStore interface {
	ProfileSink
	ClientProfiles(withBody bool) ([]players.ClientProfile, error)
	SaveConfirmation(players.Confirmation) error
	Confirmations() ([]players.Confirmation, error)
	SaveSymptom(players.Symptom) error
	Symptoms() ([]players.Symptom, error)
}

func (s *Server) playerList() ([]players.Player, error) {
	if s.cfg.Players == nil {
		return []players.Player{}, nil
	}
	all, err := s.allObservations()
	if err != nil {
		return nil, err
	}
	cps, err := s.cfg.Players.ClientProfiles(true) // readiness looks into a bound report
	if err != nil {
		return nil, err
	}
	conf, err := s.cfg.Players.Confirmations()
	if err != nil {
		return nil, err
	}
	// A profile is suggested only from what the catalogue offers for the
	// connected kind: "AndroidTv" on Emby is not a Jellyfin app.
	out := players.Build(all, cps, conf, s.offeredProfiles())
	if out == nil {
		out = []players.Player{}
	}
	return out, nil
}

// serverCaps is what the connected kind of media server can tell the doctor,
// so the Devices screen can say why a column is empty.
func (s *Server) serverCaps() (string, *mediaserver.Capabilities) {
	kind := s.cfg.Media.Kind()
	if a, ok := s.cfg.Adapters.Lookup(kind); ok {
		c := a.Capabilities
		return kind, &c
	}
	return kind, nil
}

func (s *Server) listPlayers(w http.ResponseWriter, r *http.Request) {
	ps, err := s.playerList()
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	kind, caps := s.serverCaps()
	writeJSON(w, 200, map[string]any{"players": ps, "media_server_kind": kind, "capabilities": caps,
		"recording": s.cfg.Players != nil})
}

func (s *Server) findPlayer(id string) (players.Player, bool, error) {
	ps, err := s.playerList()
	if err != nil {
		return players.Player{}, false, err
	}
	for _, p := range ps {
		if p.ID == id {
			return p, true, nil
		}
	}
	return players.Player{}, false, nil
}

func (s *Server) putPlayer(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Players == nil {
		writeErr(w, 503, "no_store", "this server keeps no onboarding records")
		return
	}
	p, ok, err := s.findPlayer(r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "not_found", "no such player; players appear after something is watched on them")
		return
	}
	var req struct {
		State     *string `json:"state"`
		OpensIn   *string `json:"opens_in"`
		ProfileID *string `json:"profile_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "body must be JSON with any of state, opens_in, profile_id")
		return
	}
	c := players.Confirmation{ID: p.ID, DeviceID: p.DeviceID, Client: p.Client, State: p.State, OpensIn: p.OpensIn,
		ProfileID: p.ProfileID, UpdatedAt: time.Now().UTC()}
	if req.State != nil {
		c.State = *req.State
	}
	if req.OpensIn != nil {
		c.OpensIn = *req.OpensIn
	}
	if req.ProfileID != nil {
		c.ProfileID = *req.ProfileID
		if _, found := s.profile(c.ProfileID); c.ProfileID != "" && !found {
			writeErr(w, 400, "bad_profile", "no device profile "+c.ProfileID)
			return
		}
	}
	if err := c.Validate(); err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	if err := s.cfg.Players.SaveConfirmation(c); err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	p, _, err = s.findPlayer(p.ID)
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	writeJSON(w, 200, p)
}

// playerProfile returns the device profiles the player's app reported, newest
// first, exactly as the media server received them — for a community device
// report or for checking what the app claims.
func (s *Server) playerProfile(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Players == nil {
		writeErr(w, 503, "no_store", "this server keeps no onboarding records")
		return
	}
	p, ok, err := s.findPlayer(r.PathValue("id"))
	if err == nil && ok {
		var cps []players.ClientProfile
		cps, err = s.cfg.Players.ClientProfiles(true)
		out := []players.ClientProfile{}
		for _, cp := range cps {
			if players.ID(cp.DeviceID, cp.Client) == p.ID {
				out = append(out, cp)
			}
		}
		if err == nil {
			writeJSON(w, 200, map[string]any{"player_id": p.ID, "profiles": out})
			return
		}
	}
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	writeErr(w, 404, "not_found", "no such player")
}

func (s *Server) listSymptoms(w http.ResponseWriter, r *http.Request) {
	xs := []players.Symptom{}
	if s.cfg.Players != nil {
		got, err := s.cfg.Players.Symptoms()
		if err != nil {
			writeErr(w, 500, "store_error", err.Error())
			return
		}
		xs = append(xs, got...)
	}
	// Recently played files, so the form can offer "the film you just watched".
	recent := []map[string]any{}
	all, err := s.allObservations()
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	titles := s.titlesBySource()
	for i := range xs {
		if xs[i].Title == "" {
			xs[i].Title = titles[xs[i].SourceID]
		}
	}
	seen := map[string]bool{}
	for _, o := range all { // newest first
		if seen[o.SourceID] || len(recent) == 10 {
			continue
		}
		seen[o.SourceID] = true
		recent = append(recent, map[string]any{"item_id": o.ItemID, "source_id": o.SourceID, "title": titles[o.SourceID],
			"player_id": players.ID(o.DeviceID, o.Client), "device": o.Device, "client": o.Client,
			"method": o.Method, "last_seen": o.LastSeen})
	}
	writeJSON(w, 200, map[string]any{"symptoms": xs, "kinds": players.SymptomKinds, "recent": recent})
}

// titlesBySource names the files of the newest stored report by media source,
// so that a played file or a symptom can be shown with its title. Observations
// carry no title; a file not in that report (or no report yet) gets "".
func (s *Server) titlesBySource() map[string]string {
	out := map[string]string{}
	rows, err := s.cfg.Reports.Reports(1)
	if err != nil || len(rows) == 0 {
		return out
	}
	rep, err := s.cfg.Reports.Report(rows[0].ID)
	if err != nil || rep == nil {
		return out
	}
	for _, r := range rep.Results {
		out[r.File.SourceID] = r.File.Title
	}
	return out
}

func (s *Server) createSymptom(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Players == nil {
		writeErr(w, 503, "no_store", "this server keeps no onboarding records")
		return
	}
	var x players.Symptom
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&x); err != nil {
		writeErr(w, 400, "bad_request", "body must be JSON with item_id and kind")
		return
	}
	x.ID, x.CreatedAt = newID(), time.Now().UTC()
	x.Note, x.Title = strings.TrimSpace(x.Note), strings.TrimSpace(x.Title)
	if err := x.Validate(); err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	if x.PlayerID != "" {
		if _, ok, err := s.findPlayer(x.PlayerID); err != nil || !ok {
			writeErr(w, 400, "bad_player", "no such player "+x.PlayerID)
			return
		}
	}
	if err := s.cfg.Players.SaveSymptom(x); err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	writeJSON(w, 201, x)
}

func (s *Server) profile(id string) (int, bool) {
	for i, p := range s.cfg.Profiles {
		if p.ID == id {
			return i, true
		}
	}
	return -1, false
}
