package server

import (
	"encoding/json"
	"net/http"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// SubtitlePickStore keeps the subtitle track a person picked for a file whose
// evidence does not say which one was on (*store.Store in production).
type SubtitlePickStore interface {
	SaveSubtitlePick(diagnose.SubtitlePick) error
	SubtitlePicks() ([]diagnose.SubtitlePick, error)
	ClearSubtitlePick(sourceID string) (bool, error)
	DropSubtitlePick(diagnose.SubtitlePick) error
}

// Refusals of a pick.
const (
	RefuseNothingToPick  = "nothing_to_pick" // the file's subtitle finding does not ask which track
	RefuseNotAChoice     = "not_a_choice"    // the track is not one of those offered
	picksUnavailable     = "picks_unavailable"
	subtitlePickShape    = "body must be JSON with index (the track, as subtitle_choices lists it) and optionally report_id"
	explainNothingToPick = "nothing is to be picked for this file: its report does not ask which subtitle track is turned on"
)

// applySubtitlePicks puts the picks people made into results as a reader gets
// them (diagnose.ApplySubtitlePicks). Nothing is asked while the SRT sidecar
// cannot run here or no pick can be kept. Picks that cannot be read count as
// none: the finding then asks again and nothing is offered.
func (s *Server) applySubtitlePicks(results []diagnose.Result) {
	on := s.cfg.SubtitlePicks != nil && s.remedyOff(fixqueue.RemedySRTSidecar) == ""
	by := map[string]diagnose.SubtitlePick{}
	if on {
		picks, err := s.cfg.SubtitlePicks.SubtitlePicks()
		if err != nil {
			s.logf("subtitle picks could not be read: %v", err)
		}
		for _, p := range picks {
			by[p.SourceID] = p
		}
	}
	diagnose.ApplySubtitlePicks(results, on, func(f diagnose.File) (diagnose.SubtitleTrack, bool) {
		p, ok := by[f.SourceID]
		return p.Track, ok && p.Fits(f)
	})
}

// dropOutdatedPicks forgets the picks of files that results, just read from
// the media server, show to be other files now. A failure is logged only: such
// a pick never counts anyway (SubtitlePick.Fits).
func (s *Server) dropOutdatedPicks(results []diagnose.Result) {
	if s.cfg.SubtitlePicks == nil {
		return
	}
	picks, err := s.cfg.SubtitlePicks.SubtitlePicks()
	if err != nil {
		s.logf("subtitle picks could not be read: %v", err)
		return
	}
	if len(picks) == 0 {
		return
	}
	files := make(map[string]diagnose.File, len(results))
	for _, x := range results {
		files[x.File.SourceID] = x.File
	}
	for _, p := range picks {
		if f, ok := files[p.SourceID]; ok && p.Outdated(f) {
			if err := s.cfg.SubtitlePicks.DropSubtitlePick(p); err != nil {
				s.logf("the subtitle pick of a changed file (%s) could not be dropped: %v", p.SourceID, err)
			}
		}
	}
}

// subtitleRow is the file id of rep and its subtitle_burn_in finding; ok is
// false when the report has no such file. The finding is the zero value when
// the file has none.
func subtitleRow(rep *Report, id string) (x diagnose.Result, fd diagnose.Finding, ok bool) {
	for _, x := range rep.Results {
		if x.File.SourceID != id || id == "" {
			continue
		}
		for _, f := range x.Findings {
			if f.Code == diagnose.FindingSubtitleBurnIn {
				return x, f, true
			}
		}
		return x, diagnose.Finding{}, true
	}
	return diagnose.Result{}, diagnose.Finding{}, false
}

// putSubtitlePick keeps the subtitle track a person says they turn on in one
// film (owner), from the tracks the film's finding offers in the named report
// (else the latest). It answers the finding as reports read it from now on.
func (s *Server) putSubtitlePick(w http.ResponseWriter, r *http.Request) {
	if s.cfg.SubtitlePicks == nil {
		writeErr(w, 503, picksUnavailable, "this server keeps no subtitle picks")
		return
	}
	var req struct {
		Index    *int   `json:"index"`
		ReportID string `json:"report_id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Index == nil {
		writeErr(w, 400, "bad_request", subtitlePickShape)
		return
	}
	rep, code, msg := s.reportFor(req.ReportID)
	if rep == nil {
		kind := "not_found"
		if code >= 500 {
			kind = "store_error"
		}
		writeErr(w, code, kind, msg)
		return
	}
	id := r.PathValue("id")
	x, fd, ok := subtitleRow(rep, id)
	if !ok {
		writeErr(w, 404, RefuseNotInReport, "not a file of this report")
		return
	}
	if len(fd.SubtitleChoices) == 0 {
		if why := s.remedyOff(fixqueue.RemedySRTSidecar); fd.Remedy == diagnose.RemedyReportOnly && why != "" {
			writeErr(w, 409, fixqueue.RefuseRemedyOff, why)
			return
		}
		writeErr(w, 409, RefuseNothingToPick, explainNothingToPick)
		return
	}
	// The pick is for the file there now, so it is made only from a report of
	// that file: an older one may list the tracks of a file since replaced, and
	// one made while the file could not be reached does not say which it was.
	now := []diagnose.File{x.File}
	s.stampMTimes(now)
	if now[0].MTime != 0 && now[0].MTime != x.File.MTime {
		writeErr(w, 409, RefuseReportOutdated, "this report is not about the file as it is now; make a new report and pick the track there")
		return
	}
	offered := false
	for _, c := range fd.SubtitleChoices {
		offered = offered || c.Index == *req.Index
	}
	pick, ok := diagnose.NewSubtitlePick(x.File, *req.Index, s.now().UTC())
	if !offered || !ok {
		writeErr(w, 400, RefuseNotAChoice, "this track is not one of the film's own ASS/SSA tracks; pick one that subtitle_choices lists")
		return
	}
	if err := s.cfg.SubtitlePicks.SaveSubtitlePick(pick); err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	s.answerSubtitlePick(w, rep.ID, id)
}

// answerSubtitlePick answers a kept pick: the file's finding as the report
// reads now.
func (s *Server) answerSubtitlePick(w http.ResponseWriter, reportID, id string) {
	rep, code, msg := s.reportFor(reportID)
	if rep == nil {
		writeErr(w, code, "store_error", msg)
		return
	}
	_, fd, _ := subtitleRow(rep, id)
	writeJSON(w, 200, map[string]any{"source_id": id, "report_id": rep.ID, "subtitle_track": fd.SubtitleTrack, "finding": fd})
}

// clearSubtitlePick forgets the pick for one film (owner): its finding asks
// again which track is turned on.
func (s *Server) clearSubtitlePick(w http.ResponseWriter, r *http.Request) {
	if s.cfg.SubtitlePicks == nil {
		writeErr(w, 503, picksUnavailable, "this server keeps no subtitle picks")
		return
	}
	id := r.PathValue("id")
	had, err := s.cfg.SubtitlePicks.ClearSubtitlePick(id)
	switch {
	case err != nil:
		writeErr(w, 500, "store_error", err.Error())
	case !had:
		writeErr(w, 404, "not_found", "no subtitle track is picked for this file")
	default:
		writeJSON(w, 200, map[string]any{"source_id": id, "cleared": true})
	}
}
