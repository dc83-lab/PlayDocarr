package server

// "Delete original" for films kept as both
// (docs/decisions/2026-12-07-originals-choice-at-setup.md, item 4).
// GET /originals lists them, each with what deleting its original frees and
// a confirm token, or why it cannot be deleted now; the list has a token of
// its own. POST /fixes/{id}/delete-original deletes one film's original with
// that film's token; POST /originals deletes every eligible one with the
// list's token. The copy takes the original's name by the journaled exchange
// and the held original is purged at once, under every rule of a person's
// purge run. All three are the owner's; agents get no way to delete, and no
// MCP tool. While the replace gate is shut each answers 409
// replace_gate_closed.

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

const msgDeleteNotOffered = "deleting originals is not offered in this version: until the replace acceptance test passes, a fix only adds a verified copy next to the original (keep both)"

// msgWrongOpen is why a film whose kind a person reported wrong is not offered.
// The worker reads the same hold again at the exchange and at the purge.
const msgWrongOpen = fixqueue.ProblemOpenReason

// originalsList is GET /originals' list: the worker's, with the films whose
// kind has an open "something was wrong" held back.
func (s *Server) originalsList() ([]fixqueue.KeptOriginal, error) {
	list, err := s.cfg.Fixes.KeptOriginals()
	if err != nil || s.cfg.Plans == nil {
		return list, err
	}
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		return nil, err
	}
	wrong, err := s.cfg.Plans.OpenWrong(recs)
	if err != nil {
		return nil, err
	}
	for i, k := range list {
		if k.Eligible && wrong[k.FixID] {
			list[i].Eligible, list[i].ConfirmToken, list[i].Reason = false, "", msgWrongOpen
		}
	}
	return list, nil
}

// originalsBody splits the list for the API: the films whose original may go
// now, with their total and the list's token, and the others with why not.
func originalsBody(list []fixqueue.KeptOriginal) map[string]any {
	items, waiting := []fixqueue.KeptOriginal{}, []fixqueue.KeptOriginal{}
	var frees int64
	for _, k := range list {
		if k.Eligible {
			items, frees = append(items, k), frees+k.FreesBytes
		} else {
			waiting = append(waiting, k)
		}
	}
	return map[string]any{"replace_enabled": true, "items": items, "waiting": waiting, "frees_bytes": frees,
		"list_token": fixqueue.OriginalsToken(items), "max_per_request": fixqueue.PurgeMaxNames}
}

func gateClosed(w http.ResponseWriter) {
	writeJSON(w, 409, map[string]any{"error": "replace_gate_closed", "message": msgDeleteNotOffered, "replace_enabled": false})
}

// originalsReady answers what every originals route answers before anything
// else: 503 without fixes, 409 while the gate is shut, 403 for an agent's
// client.
func (s *Server) originalsReady(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case s.cfg.Fixes == nil:
		writeErr(w, 503, "fixes_unavailable", "this server runs without fixes")
	case !replaceEnabled():
		gateClosed(w)
	case clientName(r) == "mcp":
		writeErr(w, 403, "agents_cannot_delete", "agents get no way to delete: a person deletes an original from the web page, the CLI or the API")
	default:
		return true
	}
	return false
}

// originalsErr answers a failed listing; true when there was none.
func originalsErr(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, fixqueue.ErrReplaceGateClosed):
		gateClosed(w)
	default:
		writeErr(w, 500, "store_error", err.Error())
	}
	return false
}

func (s *Server) getOriginals(w http.ResponseWriter, r *http.Request) {
	if !s.originalsReady(w, r) {
		return
	}
	list, err := s.originalsList()
	if !originalsErr(w, err) {
		return
	}
	writeJSON(w, 200, originalsBody(list))
}

// deleteOriginal is one film, with its confirm token from GET /originals.
func (s *Server) deleteOriginal(w http.ResponseWriter, r *http.Request) {
	if !s.originalsReady(w, r) {
		return
	}
	var req struct {
		ConfirmToken string `json:"confirm_token"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.ConfirmToken == "" {
		writeErr(w, 400, "bad_request", `body must be JSON {"confirm_token": …} with the film's confirm_token from GET /originals`)
		return
	}
	id := r.PathValue("id")
	list, err := s.originalsList()
	if !originalsErr(w, err) {
		return
	}
	for _, k := range list {
		if k.FixID == id && !k.Eligible {
			writeJSON(w, 409, map[string]any{"error": "not_deletable", "message": k.Reason, "item": k})
			return
		}
	}
	s.runDeleteOriginals(w, r, map[string]string{id: req.ConfirmToken}, list)
}

// deleteOriginals is every eligible film of the list a person saw.
func (s *Server) deleteOriginals(w http.ResponseWriter, r *http.Request) {
	if !s.originalsReady(w, r) {
		return
	}
	var req struct {
		ListToken string `json:"list_token"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.ListToken == "" {
		writeErr(w, 400, "bad_request", `body must be JSON {"list_token": …} with the list_token of GET /originals`)
		return
	}
	list, err := s.originalsList()
	if !originalsErr(w, err) {
		return
	}
	body := originalsBody(list)
	if body["list_token"] != req.ListToken {
		body["error"], body["message"] = "list_changed", fixqueue.ErrOriginalsChanged.Error()
		writeJSON(w, 409, body)
		return
	}
	want := map[string]string{}
	for _, k := range body["items"].([]fixqueue.KeptOriginal) {
		want[k.FixID] = k.ConfirmToken
	}
	s.runDeleteOriginals(w, r, want, list)
}

// runDeleteOriginals hands the confirmed films to the worker and answers. A
// run that got as far as a purge is kept and told like a person's purge run.
func (s *Server) runDeleteOriginals(w http.ResponseWriter, r *http.Request, want map[string]string, list []fixqueue.KeptOriginal) {
	by := callerOf(r).Name
	if by == "" {
		by = clientName(r)
	}
	run, err := s.cfg.Fixes.DeleteOriginals(r.Context(), want, by)
	var nd *fixqueue.NotDeletableError
	switch {
	case errors.As(err, &nd):
		writeJSON(w, 409, map[string]any{"error": "not_deletable", "message": nd.Reason, "fix_id": nd.FixID})
		return
	case errors.Is(err, fixqueue.ErrReplaceGateClosed):
		gateClosed(w)
		return
	case errors.Is(err, fixqueue.ErrNotFound):
		writeErr(w, 404, "not_found", "no such fix")
		return
	case errors.Is(err, fixqueue.ErrOriginalsChanged):
		body := originalsBody(list)
		body["error"], body["message"] = "list_changed", err.Error()
		writeJSON(w, 409, body)
		return
	case errors.Is(err, fixqueue.ErrPurgeOff):
		writeJSON(w, 409, map[string]any{"error": "fixes_off", "message": err.Error(), "off_reasons": s.purgeOff()})
		return
	case errors.Is(err, fixqueue.ErrPurgeRunning):
		writeErr(w, 409, "busy", err.Error())
		return
	case errors.Is(err, fixqueue.ErrPurgeWaiting):
		writeJSON(w, 409, map[string]any{"error": "waiting_idle", "message": err.Error(), "waiting": run.Waiting})
		return
	case err != nil && len(run.Films) == 0:
		writeErr(w, 500, "delete_failed", err.Error())
		return
	}
	if run.Purge != nil {
		run.Purge.Items = nil
		if s.cfg.Notifier != nil {
			s.cfg.Notifier.PurgeFinished(*run.Purge)
		}
		if s.cfg.PurgeRuns != nil {
			if _, serr := s.cfg.PurgeRuns.SavePurgeRun(store.PurgeRunSummary(*run.Purge, clientName(r))); serr != nil {
				s.logf("delete original: the run summary was not saved (the placement journal records every name): %v", serr)
			}
		}
	}
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "delete_failed", "message": err.Error(), "run": run})
		return
	}
	writeJSON(w, 200, map[string]any{"run": run})
}
