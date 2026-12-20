package server

// The retention purge as the API offers it
// (docs/decisions/2026-12-06-retention-purge-open-questions.md). GET /purge is
// always a dry run: the list of hidden names the service left behind, each
// with its state and reason. POST /purge/runs is a person's run. The only
// runs no person starts are the fix worker's automatic ones (fixqueue
// autopurge.go): on a library whose person gave the consent in advance, and,
// on any library, of an original a person asked to delete that could not go
// at once. They are kept and told through AutoPurgeFinished. A request labelled as the agent client is refused: agents
// get no way to delete. The label is not enforcement — any caller holding the
// token can leave it out — and real enforcement comes with roles.

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// PurgeRunStore keeps the summary of each purge run (*store.Store in
// production). The jobs journal records every name a run acted on.
type PurgeRunStore interface {
	SavePurgeRun(store.PurgeRunRow) (store.PurgeRunRow, error)
	LastPurgeRun() (store.PurgeRunRow, bool, error)
}

var _ PurgeRunStore = (*store.Store)(nil)

// purgeOff says whether a run would be refused for fixes being off, and why;
// it is the undo's rule (PLAYDOCARR_FIX=off), not the fix worker's whole status:
// the purge needs no media tool.
func (s *Server) purgeOff() []fixqueue.OffReason {
	off := []fixqueue.OffReason{}
	for _, o := range s.fixStatus().Off {
		if o.Code == fixqueue.OffDisabled || o.Code == OffNotConfigured {
			off = append(off, o)
		}
	}
	return off
}

// undoOff says whether every undo is refused now (fixqueue.ErrUndoOff), so that
// none is offered.
func (s *Server) undoOff() bool { return len(s.purgeOff()) > 0 }

// UndoOff is undoOff for the Telegram notifier (Notifier.UseUndoOff).
func (s *Server) UndoOff() bool { return s.undoOff() }

// lastPurgeRun is the newest run's summary, nil when none was kept.
func (s *Server) lastPurgeRun() (*store.PurgeRunRow, error) {
	if s.cfg.PurgeRuns == nil {
		return nil, nil
	}
	r, ok, err := s.cfg.PurgeRuns.LastPurgeRun()
	if err != nil || !ok {
		return nil, err
	}
	return &r, nil
}

// AutoPurgeRoute is the audit row's route of an automatic purge run: the
// server's own act, started by no request.
const AutoPurgeRoute = "automatic purge"

// AutoPurgeFinished keeps and tells an automatic purge run
// (fixqueue.Config.OnAutoPurge): its summary (who "automatic"), one audit row
// as the server's own act that names the library and the consent it acted on,
// and the purge notification when it removed a name or stopped at a conflict.
// A conflict's decision is the plans service's (plans.AutoPurgeStopped).
func (s *Server) AutoPurgeFinished(run fixqueue.PurgeRun) {
	if s.cfg.Notifier != nil && (run.Removed > 0 || run.Conflict) {
		s.cfg.Notifier.AutoPurgeFinished(run)
	}
	if s.cfg.PurgeRuns != nil {
		if _, err := s.cfg.PurgeRuns.SavePurgeRun(store.PurgeRunSummary(run, store.PurgeWhoAutomatic)); err != nil {
			s.logf("automatic purge: the run summary was not saved (the placement journal records every name): %v", err)
		}
	}
	if s.cfg.Audit != nil {
		row := store.AuditRow{At: run.At, TokenName: run.AutoBy(), Role: plans.RoleServer, Method: "SERVER",
			Route: AutoPurgeRoute, Target: run.Root, Outcome: store.AuditOK, Status: 200, Code: run.StopCode}
		if run.StopCode == fixqueue.PurgeStopRefused || run.StopCode == fixqueue.PurgeStopFailed {
			row.Outcome, row.Status = store.AuditError, 500
		}
		if _, err := s.cfg.Audit.AppendAudit(row); err != nil {
			s.logf("automatic purge: the audit row was not kept: %v", err)
		}
	}
}

func nonNilItems(items []purge.Candidate) []purge.Candidate {
	if items == nil {
		return []purge.Candidate{}
	}
	return items
}

// getPurge is the dry run: what a run would act on now, and why every other
// name waits or is never removed. It changes nothing in the library; building
// the list may record on a fix that its replaced copy was superseded before
// it was seen playing (superseded_unseen_at, which holds that original for
// good).
func (s *Server) getPurge(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Fixes == nil {
		writeErr(w, 503, "fixes_unavailable", "this server runs without fixes")
		return
	}
	items, err := s.cfg.Fixes.PurgePlan()
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	last, err := s.lastPurgeRun()
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	totals, err := s.cfg.Fixes.KeptTotals()
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	off := s.purgeOff()
	writeJSON(w, 200, map[string]any{"on": len(off) == 0, "off_reasons": off, "last_run": last,
		"plan_hash": purge.PlanHash(items), "totals": totals, "items": nonNilItems(items)})
}

// startPurge is a person's run, or with dry_run the same list as GET /purge.
// dry_run must be given: a body that does not say which is refused, so no
// client deletes by leaving a field out.
func (s *Server) startPurge(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Fixes == nil {
		writeErr(w, 503, "fixes_unavailable", "this server runs without fixes")
		return
	}
	who := clientName(r)
	if who == "mcp" {
		writeErr(w, 403, "agents_cannot_purge",
			"agents get no way to delete: the retention purge is started by a person, from the web page, the CLI or the API")
		return
	}
	var req struct {
		DryRun   *bool  `json:"dry_run"`
		PlanHash string `json:"plan_hash"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.DryRun == nil || (!*req.DryRun && req.PlanHash == "") {
		writeErr(w, 400, "bad_request", `body must be JSON {"dry_run": true}, or {"dry_run": false, "plan_hash": …} `+
			`with the plan_hash of the list a person saw (GET /purge)`)
		return
	}
	if *req.DryRun {
		items, err := s.cfg.Fixes.PurgePlan()
		if err != nil {
			writeErr(w, 500, "store_error", err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"run": nil, "plan_hash": purge.PlanHash(items), "items": nonNilItems(items)})
		return
	}

	run, err := s.cfg.Fixes.Purge(r.Context(), req.PlanHash)
	items := nonNilItems(run.Items)
	run.Items = nil // the body carries the list once, beside the run
	switch {
	case errors.Is(err, fixqueue.ErrPurgeOff):
		writeJSON(w, 409, map[string]any{"error": "fixes_off", "message": err.Error(), "off_reasons": s.purgeOff()})
		return
	case errors.Is(err, fixqueue.ErrPurgeChanged):
		writeJSON(w, 409, map[string]any{"error": "plan_changed", "message": err.Error(),
			"plan_hash": purge.PlanHash(items), "items": items})
		return
	case errors.Is(err, fixqueue.ErrPurgeRunning):
		writeErr(w, 409, "busy", err.Error())
		return
	case errors.Is(err, fixqueue.ErrPurgeWaiting):
		writeJSON(w, 409, map[string]any{"error": "waiting_idle", "message": err.Error(), "waiting": run.Waiting, "items": items})
		return
	case err != nil && len(run.Acted) == 0:
		writeErr(w, 500, "purge_failed", err.Error())
		return
	}
	// The run got past every refusal: it is kept, also when it acted on
	// nothing or failed part way (the journal holds each name it acted on),
	// and told as counts only.
	if s.cfg.Notifier != nil {
		s.cfg.Notifier.PurgeFinished(run)
	}
	if s.cfg.PurgeRuns != nil {
		if _, serr := s.cfg.PurgeRuns.SavePurgeRun(store.PurgeRunSummary(run, who)); serr != nil {
			writeJSON(w, 500, map[string]any{"error": "store_error", "message": "the run ended (the placement journal " +
				"records every name it acted on), but its summary was not saved: " + serr.Error(), "run": run, "items": items})
			return
		}
	}
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "purge_failed", "message": err.Error(), "run": run, "items": items})
		return
	}
	writeJSON(w, 200, map[string]any{"run": run, "items": items})
}
