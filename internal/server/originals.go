package server

// What happens to the original of a fixed file, per library: the person's
// choice (docs/decisions/2026-12-07-originals-choice-at-setup.md). It is a
// simple view over the placement settings, not a second document, and the
// web page's one control of a library's preset: report only is the
// report-only preset; keep both is side by side with no consent to purge; replace is one of the two
// replace presets (film by film as seeding allows, recommended, or every film at once;
// docs/decisions/2026-12-22-replace-per-film-by-seeding.md), the days the original is held for undo as the
// retention period, and the purge consent on. The first-run wizard asks it;
// Settings changes it. The routes are the owner's, like the placement route:
// an agent never gives the consent to delete.

import (
	"encoding/json"
	"net/http"

	"github.com/dc83-lab/playdocarr/internal/placement"
)

// cleanerMeasurementPassed says whether a replace choice may mean `replace,
// keep while seeding`. The cleanup-tool measurement (M1) passed on 2026-12-17
// (release plan G1), but the owner's decision 2026-11-22 (item 5) keeps
// `copy now, replace after seeding` (`wait for one link`) as what a replace
// choice means and the recommended preset once the gate opens: the exchange
// then happens only after the torrent is gone. So it stays false; turning it
// on is the owner's call.
const cleanerMeasurementPassed = false

// SuggestedKeepDays are the hold periods a person picks from (any 0 to
// placement.MaxRetentionDays is accepted): at once, 3 days, 14 days.
var SuggestedKeepDays = []int{0, 3, 14}

// replaceWay is one way to replace originals, as every client offers it.
type replaceWay struct {
	Way         string           `json:"way"`
	Preset      placement.Preset `json:"preset"`
	Recommended bool             `json:"recommended"`
	Text        string           `json:"text"`
}

var replaceWays = []replaceWay{
	{placement.PerFilm, placement.WaitOneLink, true,
		"Films that are not seeding are replaced at once; a film still seeding gets a copy beside it and is replaced when seeding ends"},
	{placement.AtOnce, placement.ReplaceKeep, false,
		"Replace every film at once; seeding continues from the hidden original"},
}

const msgReplaceNotOffered = "replacing originals is not offered in this version: until the replace acceptance test passes, a fix only adds a verified copy next to the original (keep both)"

func (s *Server) originalsView(root string) (map[string]any, error) {
	ps, saved, err := s.PlacementSettings(root)
	if err != nil {
		return nil, err
	}
	card, err := s.consentCard()
	if err != nil {
		return nil, err
	}
	ws, _, err := s.WorkSettings()
	if err != nil {
		return nil, err
	}
	v := map[string]any{"id": LibraryID(root), "root": root, "saved": saved, "delete_waits": card.deleteWaits(ws, ps), "undone_copies_purge": card.purgeConsent(ws, ps).UndoneCopies, "originals": placement.OriginalsOf(ps),
		"preset": ps.Preset, "replace_enabled": replaceEnabled(), "shared_path": ps.SharedPath, "member_disk_replace": ps.MemberDiskReplace}
	rec, probed, err := s.StoredProbe(root)
	if err != nil {
		return nil, err
	}
	var p *RootProbe
	if probed {
		p = &rec
	}
	if m := memberDiskView(p, ps); m != nil {
		v["member_disk"] = m
	}
	if !replaceEnabled() {
		v["replace_note"] = msgReplaceNotOffered
		return v, nil
	}
	if note := sideBySideNote(p, ps); note != "" {
		v["replace_note"] = note
	} else if ps.ReplaceUnconfirmed {
		v["replace_note"] = placement.ReplaceUnconfirmedNote
	}
	return v, nil
}

func (s *Server) originalsLists() map[string]any {
	return map[string]any{"choices": []string{placement.NotFixing, placement.KeepBoth, placement.Replace},
		"suggested_keep_days": SuggestedKeepDays, "replace_enabled": replaceEnabled(), "replace_ways": replaceWays}
}

func (s *Server) getOriginalsSettings(w http.ResponseWriter, r *http.Request) {
	libs := []map[string]any{}
	for _, root := range s.libraryRoots() {
		v, err := s.originalsView(root)
		if err != nil {
			writeErr(w, 500, "store_error", "the placement settings could not be read")
			return
		}
		libs = append(libs, v)
	}
	out := s.originalsLists()
	out["libraries"] = libs
	writeJSON(w, 200, out)
}

func (s *Server) getOriginalsSetting(w http.ResponseWriter, r *http.Request) {
	root := s.libraryRoot(w, r, "/api/v1/settings/originals")
	if root == "" {
		return
	}
	v, err := s.originalsView(root)
	if err != nil {
		writeErr(w, 500, "store_error", "the placement settings could not be read")
		return
	}
	writeJSON(w, 200, v)
}

// originalsUpdate is the PUT body. keep_original_days, when absent, keeps the
// library's retention days; replace_when, when absent, the way it replaces by.
// shared_path and member_disk_replace are the two
// answers replacing may need first, saved with the choice in one step; absent
// they stay as saved.
type originalsUpdate struct {
	Choice            string `json:"choice"`
	ReplaceWhen       string `json:"replace_when"`
	KeepOriginalDays  *int   `json:"keep_original_days"`
	SharedPath        *bool  `json:"shared_path"`
	MemberDiskReplace *bool  `json:"member_disk_replace"`
}

func (s *Server) putOriginalsSetting(w http.ResponseWriter, r *http.Request) {
	root := s.libraryRoot(w, r, "/api/v1/settings/originals")
	if root == "" {
		return
	}
	var u originalsUpdate
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil {
		writeErr(w, 400, "bad_request", "body must be a JSON object: choice (report_only, keep_both or replace) and, for replace, replace_when (per_film or at_once), keep_original_days, shared_path and member_disk_replace")
		return
	}
	if u.Choice == placement.Replace && !replaceEnabled() {
		writeJSON(w, 409, map[string]any{"error": "replace_gate_closed", "fields": []string{"choice"}, "message": msgReplaceNotOffered})
		return
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	prev, _, err := s.PlacementSettings(root)
	if err != nil {
		writeErr(w, 500, "store_error", "the placement settings could not be read")
		return
	}
	days := prev.RetentionDays
	if u.KeepOriginalDays != nil {
		days = *u.KeepOriginalDays
	}
	next, err := placement.WithOriginals(prev, u.Choice, u.ReplaceWhen, days, cleanerMeasurementPassed, s.now())
	if err != nil {
		invalidSettings(w, err)
		return
	}
	if u.SharedPath != nil {
		next.SharedPath = u.SharedPath
	}
	if u.MemberDiskReplace != nil {
		next.MemberDiskReplace = *u.MemberDiskReplace
	}
	if !s.savePlacement(w, r, root, prev, next, true) {
		return
	}
	v, err := s.originalsView(root)
	if err != nil {
		writeErr(w, 500, "store_error", "the placement settings could not be read")
		return
	}
	writeJSON(w, 200, v)
}
