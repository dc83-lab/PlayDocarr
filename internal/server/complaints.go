package server

import (
	"errors"
	"net/http"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
)

// dismissComplaint: a person closes one "something was wrong" about a
// published copy (docs/decisions/2026-12-18-held-original-purge-evidence.md,
// item 2a). It ends the hold that one complaint puts on the copy's held
// original and nothing else: it deletes nothing, confirms no kind and is never
// "it played right". A person only: an agent, or anything through the MCP
// bridge, is refused whatever token it carries.
func (s *Server) dismissComplaint(w http.ResponseWriter, r *http.Request) {
	by := s.actor(r)
	if !by.Person() {
		s.planError(w, plans.ErrOwnerOnly, "")
		return
	}
	if s.cfg.Fixes == nil {
		writeErr(w, 503, "fixes_unavailable", "this server runs without fixes")
		return
	}
	var req struct {
		Note string `json:"note"`
	}
	if !decodePlanBody(w, r, &req, true) {
		return
	}
	if utf8.RuneCountInString(req.Note) > 500 {
		writeErr(w, 400, "bad_request", "a note is at most 500 characters")
		return
	}
	rec, err := s.cfg.Fixes.DismissComplaint(r.PathValue("id"), r.PathValue("complaint"), nonEmpty(by.TokenName, by.Role), req.Note)
	switch {
	case errors.Is(err, fixqueue.ErrNotFound):
		writeErr(w, 404, "not_found", "no such fix")
	case errors.Is(err, fixqueue.ErrNoComplaint):
		writeErr(w, 404, "not_found", "no such complaint on this fix (GET /fixes lists them under complaints)")
	case errors.Is(err, fixqueue.ErrComplaintClosed):
		writeErr(w, 409, "complaint_closed", "this complaint was dismissed already")
	case err != nil:
		writeErr(w, 500, "store_error", err.Error())
	default:
		rec.Complaints = s.shownComplaints(rec)
		writeJSON(w, 200, rec)
	}
}

// shownComplaints are a fix's complaints as the API shows them: one read from
// a test that failed before complaints were kept is there too, so that a
// person can dismiss it, on the device of the fix's plan.
func (s *Server) shownComplaints(rec fixqueue.Record) []fixqueue.Complaint {
	out := rec.AllComplaints()
	for i := range out {
		if out[i].DeviceID == "" && s.cfg.Plans != nil {
			out[i].DeviceID = s.cfg.Plans.DeviceOf(rec)
		}
	}
	return out
}
