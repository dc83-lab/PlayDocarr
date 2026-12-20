package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// mediaError marks a failure of the media server while a plan's files were
// looked up, as opposed to one of the local database.
type mediaError struct{ error }

func (e mediaError) Unwrap() error { return e.error }

// actor is the caller as a plan or decision records it: its token's name and
// role, and the client label it sent (a label, never a permission).
func (s *Server) actor(r *http.Request) plans.Actor {
	id := callerOf(r)
	return plans.Actor{TokenName: id.Name, Role: id.Role, Client: clientName(r)}
}

// plansReady answers 503 when this server keeps no plans.
func (s *Server) plansReady(w http.ResponseWriter) bool {
	if s.cfg.Plans == nil {
		writeErr(w, 503, "plans_unavailable", "this server runs without fixes, so it keeps no plans or decisions")
		return false
	}
	return true
}

// decodePlanBody reads a plan or decision request body into v: JSON, at most
// 64 KiB, no unknown field. An empty body is allowed only when optional.
func decodePlanBody(w http.ResponseWriter, r *http.Request, v any, optional bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if errors.Is(err, io.EOF) && optional {
		return true
	}
	if err != nil {
		writeErr(w, 400, "bad_request", "body must be JSON with only the fields this route takes: "+err.Error())
		return false
	}
	return true
}

// after is err's message without the sentinel's own words in front.
func after(err, sentinel error) string {
	return strings.TrimPrefix(strings.TrimPrefix(err.Error(), sentinel.Error()), ": ")
}

// planError answers a refusal of the plans service (and of the fix worker
// behind it) with its status and error code; notFound is the message of a
// bare "not found".
func (s *Server) planError(w http.ResponseWriter, err error, notFound string) {
	var changed *plans.ChangedError
	var unconfirmed *plans.UnconfirmedError
	var me mediaError
	var untested *UntestedServerError
	switch {
	case errors.As(err, &untested):
		writeErr(w, 409, RefuseServerVersionUntested, untested.Error())
	case errors.As(err, &changed):
		stale := changed.Stale
		if stale == nil {
			stale = []plans.Item{}
		}
		writeJSON(w, 409, map[string]any{"error": "plan_changed", "message": err.Error(),
			"plan": s.planView(changed.Plan, s.fixRecords()), "stale": stale})
	case errors.Is(err, plans.ErrPlanChanged):
		writeErr(w, 409, "plan_changed", err.Error())
	case errors.Is(err, plans.ErrBadRequest):
		writeErr(w, 400, "bad_request", after(err, plans.ErrBadRequest))
	case errors.Is(err, plans.ErrUnknownDevice):
		writeErr(w, 404, "unknown_device", "no device with this id or name (GET /devices lists them)")
	case errors.Is(err, plans.ErrNotFound):
		msg := after(err, plans.ErrNotFound)
		if msg == "" {
			msg = notFound
		}
		writeErr(w, 404, "not_found", msg)
	case errors.Is(err, plans.ErrPlanNotOpen):
		writeErr(w, 409, "plan_not_open", "the plan is not open any more: "+after(err, plans.ErrPlanNotOpen))
	case errors.Is(err, plans.ErrDecisionResolved):
		writeErr(w, 409, "decision_resolved", "this decision was resolved already")
	case errors.Is(err, plans.ErrBadResolution):
		writeErr(w, 400, "bad_resolution", after(err, plans.ErrBadResolution))
	case errors.Is(err, plans.ErrAgentSwitchOff):
		writeErr(w, 403, "agent_switch_off", agentLossyOff+"Nothing was approved.")
	case errors.Is(err, plans.ErrOwnerOnly):
		writeErr(w, 403, "role_forbidden", "this needs a token with role owner")
	case errors.As(err, &unconfirmed):
		u := unconfirmed
		writeJSON(w, 409, map[string]any{"error": "not_confirmed", "message": u.Words +
			" Nothing was remembered; the test stays open.", "unconfirmed_reason": u.Reason})
	case errors.Is(err, plans.ErrNoBoundClient):
		writeErr(w, 409, "no_bound_player", "the device has no player bound to it, so there is no app to remember this for (Devices → bind a player)")
	case errors.Is(err, fixqueue.ErrAgentUndoLimit):
		writeErr(w, 403, "agent_undo_limit", err.Error()+"; a person undoes more in the web page or with playdocarr fix undo")
	case errors.Is(err, fixqueue.ErrNotFound):
		writeErr(w, 404, "not_found", "no such fix")
	case errors.Is(err, fixqueue.ErrNotCanary):
		writeErr(w, 409, "not_awaiting_confirmation", err.Error())
	case errors.Is(err, fixqueue.ErrNotUndoable):
		writeErr(w, 409, "not_undoable", err.Error())
	case errors.Is(err, fixqueue.ErrBusy):
		writeErr(w, 409, "busy", err.Error())
	case errors.Is(err, fixqueue.ErrUndoOff):
		writeErr(w, 409, "fixes_off", err.Error())
	case errors.Is(err, fixqueue.ErrNotRetryable):
		writeErr(w, 409, "not_retryable", err.Error())
	case errors.Is(err, swap.ErrNoReplaceUnavailable), errors.Is(err, swap.ErrConflict):
		writeErr(w, 409, "refused", err.Error())
	case errors.As(err, &me):
		writeErr(w, 502, "media_server_error", err.Error())
	default:
		writeErr(w, 500, "store_error", err.Error())
	}
}

// fixRecords is every fix record, none when they cannot be read (a view then
// shows no per-item result; the plan itself is still right).
func (s *Server) fixRecords() []fixqueue.Record {
	if s.cfg.Fixes == nil {
		return nil
	}
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		s.logf("plans: reading the fix records: %v", err)
		return nil
	}
	return recs
}

// Approval outcomes of a plan view.
const (
	planAutoApproved = "auto_approved" // the server approved it; nothing waits for a person
	planNeedsOwner   = "needs_owner"   // items wait for a person's decision (decisions has the links)
)

// planItemResult is the fix behind a queued item, as the fix list shows it.
type planItemResult struct {
	State       string    `json:"state"`
	Canary      bool      `json:"canary,omitempty"`
	CanaryState string    `json:"canary_state,omitempty"`
	CanaryBy    string    `json:"canary_by,omitempty"`
	Sibling     string    `json:"sibling,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	Error       string    `json:"error,omitempty"`
	FinishedAt  time.Time `json:"finished_at,omitzero"`
}

type planItemView struct {
	plans.Item
	Result *planItemResult `json:"result,omitempty"`
	// Estimate is how long the item's fix is expected to take and the most
	// space it is expected to use, from this server's finished fixes of the
	// same recipe (fixqueue.LearnHistory); from "none" with too few of them.
	Estimate fixqueue.Estimate `json:"estimate"`
}

// planCanary is a plan's first copy and how its check stands.
type planCanary struct {
	FixID    string `json:"fix_id"`
	SourceID string `json:"source_id"`
	Title    string `json:"title,omitempty"`
	State    string `json:"state"` // waiting, passed or failed
	By       string `json:"by,omitempty"`
	FixState string `json:"fix_state"`
}

// decisionView is a decision with the web page's link to it.
type decisionView struct {
	plans.Decision
	Link string `json:"link"`
}

func viewDecision(d plans.Decision) decisionView {
	return decisionView{Decision: d, Link: "/#/decisions/" + url.PathEscape(d.ID)}
}

// planView is a plan as the API answers it: its items with their fixes'
// results, progress by item state, its canary, its open decisions and
// whether the server approved it or it needs the owner.
type planView struct {
	plans.Plan
	Items     []planItemView `json:"items"`
	Progress  map[string]int `json:"progress"`
	Canary    *planCanary    `json:"canary,omitempty"`
	Approval  string         `json:"approval,omitempty"`
	Decisions []decisionView `json:"decisions"`
	DryRun    bool           `json:"dry_run,omitempty"`
}

func (s *Server) planView(p plans.Plan, recs []fixqueue.Record) planView {
	return s.planViewWith(p, recs, fixqueue.LearnHistory(recs))
}

// planViewWith is planView with the history the item estimates read, for a
// caller that views several plans (one history for all) or views a plan
// apart from the fix records (a dry run).
func (s *Server) planViewWith(p plans.Plan, recs []fixqueue.Record, hist fixqueue.History) planView {
	v := planView{Plan: p, Items: []planItemView{}, Progress: map[string]int{"total": len(p.Items)}, Decisions: []decisionView{}}
	byID := map[string]fixqueue.Record{}
	for _, r := range recs {
		byID[r.ID] = r
		if (r.PlanID == p.ID || r.Batch == p.ID) && r.Canary { // a per-kind plan: its latest test copy
			v.Canary = &planCanary{FixID: r.ID, SourceID: r.SourceID, Title: r.Title, State: r.CanaryStatus(),
				By: r.CanaryBy, FixState: string(r.State)}
		}
	}
	waits, byServer := false, false
	for _, it := range p.Items {
		iv := planItemView{Item: it, Estimate: hist.Estimate(it.Remedy, it.Size)}
		if r, ok := byID[it.FixID]; ok && it.FixID != "" {
			iv.Result = &planItemResult{State: string(r.State), Canary: r.Canary, CanaryState: r.CanaryStatus(),
				CanaryBy: r.CanaryBy, Reason: r.Reason, Error: r.Error, FinishedAt: r.FinishedAt}
			if r.Result != nil {
				iv.Result.Sibling = r.Result.Sibling
			}
		}
		v.Items = append(v.Items, iv)
		v.Progress[it.State]++
		waits = waits || it.State == plans.ItemPending
		byServer = byServer || it.ApprovedBy == plans.RoleServer
	}
	if p.Open() {
		// Films held for a test wait for the test copy to be watched, not for a
		// decision: that alone does not make a plan need the owner.
		switch {
		case waits || (p.Waiting != nil && p.Waiting.Reason != plans.WaitTest):
			v.Approval = planNeedsOwner
		case byServer:
			v.Approval = planAutoApproved
		}
	}
	// A dry run's plan has no id and no decisions; an empty PlanID would match every plan's.
	if s.cfg.Plans != nil && p.ID != "" {
		ds, err := s.cfg.Plans.Decisions(plans.DecisionFilter{State: store.DecisionOpen, PlanID: p.ID})
		if err != nil {
			s.logf("plans: reading the decisions of plan %s: %v", p.ID, err)
		}
		for _, d := range ds {
			v.Decisions = append(v.Decisions, viewDecision(d))
		}
	}
	return v
}

// planStates are the states GET /plans filters by.
var planStates = map[string]bool{plans.StateProposed: true, plans.StateApproved: true, plans.StateRunning: true,
	plans.StateDone: true, plans.StateCancelled: true, plans.StateRejected: true, plans.StateExpired: true}

// pageOf reads limit (1-200, default 50) and offset (0 or more) from the
// query; false after a 400 was written.
func pageOf(w http.ResponseWriter, r *http.Request) (limit, offset int, ok bool) {
	limit = 50
	q := r.URL.Query()
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			writeErr(w, 400, "bad_request", "limit must be a whole number from 1 to 200")
			return 0, 0, false
		}
		limit = n
	}
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeErr(w, 400, "bad_request", "offset must be a whole number, 0 or more")
			return 0, 0, false
		}
		offset = n
	}
	return limit, offset, true
}

// createPlan proposes a plan (agent): a device by id or name, and a report
// (its fixable rows) or source ids of the device's latest report. Its
// lossless part is approved by the server when the owner's standing rules
// allow it; a lossy item never is. The same idempotency key answers the plan
// it made before (200).
func (s *Server) createPlan(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	var req struct {
		Device         string     `json:"device"`
		ReportID       string     `json:"report_id"`
		SourceIDs      []string   `json:"source_ids"`
		When           string     `json:"when"`
		Mode           string     `json:"mode"`
		TestWhen       string     `json:"test_when"`
		Deadline       *time.Time `json:"deadline"`
		IdempotencyKey string     `json:"idempotency_key"`
		DryRun         bool       `json:"dry_run"`
	}
	if !decodePlanBody(w, r, &req, false) {
		return
	}
	if req.Device == "" {
		writeErr(w, 400, "bad_request", "device is required: a device id or name from GET /devices")
		return
	}
	// whole_plan is the server's own fallback, not a caller's choice.
	if req.Mode != "" && req.Mode != plans.ModeTestFirst && req.Mode != plans.ModeUntested {
		writeErr(w, 400, "bad_request", "mode must be test_first or untested")
		return
	}
	q := plans.ProposeRequest{BuildRequest: plans.BuildRequest{Device: req.Device, ReportID: req.ReportID,
		SourceIDs: req.SourceIDs}, When: req.When, Mode: req.Mode, TestWhen: req.TestWhen,
		IdempotencyKey: req.IdempotencyKey, By: s.actor(r), DryRun: req.DryRun}
	if req.Deadline != nil {
		if !req.Deadline.After(s.now()) {
			writeErr(w, 400, "bad_request", "deadline must be in the future")
			return
		}
		q.Deadline = req.Deadline.UTC()
	}
	p, created, err := s.cfg.Plans.Propose(r.Context(), q)
	if err != nil {
		s.planError(w, err, "no such report")
		return
	}
	if req.DryRun {
		// The plan as it would be made, with no fix records of its own: it
		// changed nothing, so the audit journal keeps no row for it.
		auditDryRun(w)
		// No records for its items or canary (it has no id), but the history
		// for its estimates.
		v := s.planViewWith(p, nil, fixqueue.LearnHistory(s.fixRecords()))
		v.DryRun = true
		writeJSON(w, 200, v)
		return
	}
	auditPlan(w, p.ID, p.PlanHash)
	code := 200
	if created {
		code = 201
	}
	writeJSON(w, code, s.planView(p, s.fixRecords()))
}

func (s *Server) listPlans(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	state := r.URL.Query().Get("state")
	if state != "" && !planStates[state] {
		writeErr(w, 400, "bad_request", "state must be one of proposed, approved, running, done, cancelled, rejected, expired")
		return
	}
	limit, offset, ok := pageOf(w, r)
	if !ok {
		return
	}
	ps, err := s.cfg.Plans.List(state, limit, offset)
	if err != nil {
		s.planError(w, err, "")
		return
	}
	recs := s.fixRecords()
	hist := fixqueue.LearnHistory(recs)
	out := make([]planView, 0, len(ps))
	for _, p := range ps {
		out = append(out, s.planViewWith(p, recs, hist))
	}
	writeJSON(w, 200, map[string]any{"plans": out})
}

func (s *Server) getPlan(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	p, err := s.cfg.Plans.Get(r.PathValue("id"))
	if err != nil {
		s.planError(w, err, "no such plan")
		return
	}
	writeJSON(w, 200, s.planView(p, s.fixRecords()))
}

// planApproval is the body of a plan approval: the plan_hash the caller
// read, lossless_only (approve only), and a note kept with a lossy approval.
type planApproval struct {
	PlanHash     string `json:"plan_hash"`
	LosslessOnly *bool  `json:"lossless_only"`
	Note         string `json:"note"`
}

// readApproval reads a plan approval; lossless_only is taken only where
// allowLosslessOnly is set. False after a 400 was written.
func readApproval(w http.ResponseWriter, r *http.Request, allowLosslessOnly bool) (planApproval, bool) {
	var b planApproval
	if !decodePlanBody(w, r, &b, false) {
		return b, false
	}
	switch {
	case b.LosslessOnly != nil && !allowLosslessOnly:
		writeErr(w, 400, "bad_request", "lossless_only goes with POST /plans/{id}/approve only")
	case b.PlanHash == "":
		writeErr(w, 400, "bad_request", "plan_hash is required: the plan_hash of the plan as you read it (GET /plans/{id})")
	default:
		return b, true
	}
	return b, false
}

// approvePlan approves a plan's waiting items (owner): all of them, or with
// lossless_only every one that loses nothing (lossless, or an added audio track). plan_hash must be the plan's current
// hash, and every file is checked again first.
func (s *Server) approvePlan(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	b, ok := readApproval(w, r, true)
	if !ok {
		return
	}
	losslessOnly := b.LosslessOnly != nil && *b.LosslessOnly
	p, err := s.cfg.Plans.Approve(r.PathValue("id"), b.PlanHash, losslessOnly, s.actor(r), b.Note)
	if err != nil {
		s.planError(w, err, "no such plan")
		return
	}
	writeJSON(w, 200, s.planView(p, s.fixRecords()))
}

// approveLossyPlan approves a plan's waiting lossy items (agent, while the
// owner's agent_may_approve_lossy switch is on; the owner always).
func (s *Server) approveLossyPlan(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	b, ok := readApproval(w, r, false)
	if !ok {
		return
	}
	p, err := s.cfg.Plans.ApproveLossy(r.PathValue("id"), b.PlanHash, s.actor(r), b.Note)
	if err != nil {
		s.planError(w, err, "no such plan")
		return
	}
	writeJSON(w, 200, s.planView(p, s.fixRecords()))
}

// rejectPlan rejects an open plan (owner); cancelPlan cancels one (agent).
// Either way its queued fixes are cancelled and a running one finishes.
func (s *Server) rejectPlan(w http.ResponseWriter, r *http.Request) { s.endPlan(w, r, true) }
func (s *Server) cancelPlan(w http.ResponseWriter, r *http.Request) { s.endPlan(w, r, false) }

func (s *Server) endPlan(w http.ResponseWriter, r *http.Request, reject bool) {
	if !s.plansReady(w) {
		return
	}
	var none struct{}
	if !decodePlanBody(w, r, &none, true) {
		return
	}
	var p plans.Plan
	var err error
	if reject {
		p, err = s.cfg.Plans.Reject(r.PathValue("id"), s.actor(r))
	} else {
		p, err = s.cfg.Plans.Cancel(r.PathValue("id"), s.actor(r))
	}
	if err != nil {
		s.planError(w, err, "no such plan")
		return
	}
	writeJSON(w, 200, s.planView(p, s.fixRecords()))
}

// swapTestItem makes another held film of a kind its test (owner), before
// the current test starts.
func (s *Server) swapTestItem(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	var b struct {
		SourceID string `json:"source_id"`
	}
	if !decodePlanBody(w, r, &b, false) {
		return
	}
	if b.SourceID == "" {
		writeErr(w, 400, "bad_request", "source_id is required: a held film of the plan")
		return
	}
	p, err := s.cfg.Plans.SwapTest(r.PathValue("id"), b.SourceID, s.actor(r))
	if err != nil {
		s.planError(w, err, "no such plan")
		return
	}
	writeJSON(w, 200, s.planView(p, s.fixRecords()))
}

// releaseUntested: "fix the remaining films of this kind anyway, untested"
// on a plan's kind (owner). It works from the moment the kind's test copy is
// made, also while the media server has not listed it and the test's
// question has not opened; an open question closes with it.
func (s *Server) releaseUntested(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	var b struct {
		Recipe   string   `json:"recipe"`
		When     string   `json:"when"`
		LossyYes []string `json:"lossy_yes"`
		Note     string   `json:"note"`
	}
	if !decodePlanBody(w, r, &b, false) {
		return
	}
	if b.Recipe == "" {
		writeErr(w, 400, "bad_request", "recipe is required: the kind of fix whose remaining films go without a test")
		return
	}
	id := r.PathValue("id")
	auditPlan(w, id, "")
	p, err := s.cfg.Plans.ReleaseUntested(id, b.Recipe, plans.Answer{When: b.When, LossyYes: b.LossyYes, Note: b.Note}, s.actor(r))
	if err != nil {
		s.planError(w, err, "no such plan")
		return
	}
	writeJSON(w, 200, s.planView(p, s.fixRecords()))
}

// decisionStates are the states GET /decisions filters by.
var decisionStates = map[string]bool{store.DecisionOpen: true, store.DecisionResolved: true}

func (s *Server) listDecisions(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	q := r.URL.Query()
	f := plans.DecisionFilter{State: q.Get("state"), Kind: q.Get("kind"), PlanID: q.Get("plan_id"), FixID: q.Get("fix_id"), Order: q.Get("order")}
	if f.State != "" && !decisionStates[f.State] {
		writeErr(w, 400, "bad_request", "state must be open or resolved")
		return
	}
	if f.Order != "" && f.Order != store.OrderNewest && f.Order != store.OrderOldest {
		writeErr(w, 400, "bad_request", "order must be newest or oldest")
		return
	}
	if _, known := plans.Resolutions[f.Kind]; f.Kind != "" && !known {
		writeErr(w, 400, "bad_request", "kind must be one of plan, lossy, when_now, canary, regression, error, release, wrong")
		return
	}
	limit, offset, ok := pageOf(w, r)
	if !ok {
		return
	}
	f.Limit, f.Offset = limit, offset
	ds, err := s.cfg.Plans.Decisions(f)
	if err != nil {
		s.planError(w, err, "")
		return
	}
	// The true total the filter selects, so a list cut at limit can say
	// "200 of N" (Overview's inbox).
	total, err := s.cfg.Plans.DecisionCount(f)
	if err != nil {
		s.planError(w, err, "")
		return
	}
	// Each with the resolutions it takes, so a list (Overview's inbox) can
	// offer an answer without reading every decision.
	out, off := make([]decisionAnswer, 0, len(ds)), s.undoOff()
	for _, d := range ds {
		out = append(out, listedDecision(d, off))
	}
	writeJSON(w, 200, map[string]any{"decisions": out, "total": total})
}

// decisionAnswer is one decision with the resolutions it takes and the plan
// it is about, if any.
type decisionAnswer struct {
	decisionView
	Resolutions []string  `json:"resolutions"`
	Plan        *planView `json:"plan,omitempty"`
}

// listedDecision is a decision with its resolutions, without its plan. undoOff
// leaves out those that undo a copy: while fixes are switched off each is
// refused (fixes_off).
func listedDecision(d plans.Decision, undoOff bool) decisionAnswer {
	out := decisionAnswer{decisionView: viewDecision(d), Resolutions: []string{}}
	for _, r := range plans.Resolutions[d.Kind] {
		undoes := r == plans.ResolutionUndo || r == plans.ResolutionHideCopy || r == plans.ResolutionHideKind
		if !undoes || !undoOff {
			out.Resolutions = append(out.Resolutions, r)
		}
	}
	return out
}

func (s *Server) answerDecision(d plans.Decision) decisionAnswer {
	out := listedDecision(d, s.undoOff())
	if d.PlanID != "" {
		if p, err := s.cfg.Plans.Get(d.PlanID); err == nil {
			v := s.planView(p, s.fixRecords())
			out.Plan = &v
			// Reading the plan brings it up to date, which may close this
			// decision (an expired or stopped plan): show it as it is now.
			if fresh, err := s.cfg.Plans.Decision(d.ID); err == nil {
				out.decisionView = viewDecision(fresh)
			}
		}
	}
	return out
}

func (s *Server) getDecision(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	d, err := s.cfg.Plans.Decision(r.PathValue("id"))
	if err != nil {
		s.planError(w, err, "no such decision")
		return
	}
	writeJSON(w, 200, s.answerDecision(d))
}

// resolveDecision answers an open decision (owner) and runs its action
// through the same code as the routes: approve → plan approve, stop → canary
// reject, undo → undo of the fix, and so on (plans.Service.Resolve). The
// audit row names the decision's plan.
func (s *Server) resolveDecision(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	var req struct {
		Resolution string    `json:"resolution"`
		PlanHash   string    `json:"plan_hash"`
		Note       string    `json:"note"`
		Symptom    string    `json:"symptom"`
		RemindOn   time.Time `json:"remind_on"`
		When       string    `json:"when"`
		LossyYes   []string  `json:"lossy_yes"`
	}
	if !decodePlanBody(w, r, &req, false) {
		return
	}
	if req.Resolution == "" {
		writeErr(w, 400, "bad_resolution", "resolution is required: one of the decision's resolutions (GET /decisions/{id})")
		return
	}
	if utf8.RuneCountInString(req.Note) > 500 {
		writeErr(w, 400, "bad_request", "a note is at most 500 characters")
		return
	}
	id := r.PathValue("id")
	if d, err := s.cfg.Plans.Decision(id); err == nil && d.PlanID != "" {
		auditPlan(w, d.PlanID, "")
	}
	d, err := s.cfg.Plans.ResolveWith(id, plans.Answer{Resolution: req.Resolution, PlanHash: req.PlanHash, Note: req.Note,
		Symptom: req.Symptom, RemindOn: req.RemindOn, When: req.When, LossyYes: req.LossyYes}, s.actor(r))
	if err != nil {
		s.planError(w, err, "no such decision")
		return
	}
	writeJSON(w, 200, s.answerDecision(d))
}

// reportProblem: a person says a published copy was not right on its plan's
// device (owner). The kind holds there and a wrong decision says what may
// help; a test waiting for its answer is answered something_wrong.
func (s *Server) reportProblem(w http.ResponseWriter, r *http.Request) {
	if !s.plansReady(w) {
		return
	}
	var req struct {
		Symptom string `json:"symptom"`
	}
	if !decodePlanBody(w, r, &req, false) {
		return
	}
	dev, why, err := s.directCopyDevice(r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	if why != "" {
		writeErr(w, 400, "device_unknown", why)
		return
	}
	d, err := s.cfg.Plans.ReportProblemOn(r.PathValue("id"), req.Symptom, dev, s.actor(r))
	if err != nil {
		s.planError(w, err, "no such fix")
		return
	}
	if d.PlanID != "" {
		auditPlan(w, d.PlanID, "")
	}
	writeJSON(w, 200, s.answerDecision(d))
}

// directCopyDevice: the device a published copy no plan made (queued
// directly) was for — the device of the report it was asked from while that
// device is kept, else the only device the server keeps. why says, in words
// for the page, why no device is known; a plan's copy, a fix not found or
// one not published yet gives neither (the plans layer answers those).
func (s *Server) directCopyDevice(fixID string) (dev, why string, err error) {
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		return "", "", err
	}
	var rec *fixqueue.Record
	for i := range recs {
		if recs[i].ID == fixID {
			rec = &recs[i]
			break
		}
	}
	if rec == nil || rec.PlanID != "" || rec.State != fixqueue.StateDone || rec.AwaitsCanaryAnswer() {
		return "", "", nil
	}
	var ds []store.Device
	if s.cfg.Devices != nil {
		if ds, err = s.cfg.Devices.Devices(); err != nil {
			return "", "", err
		}
	}
	for _, d := range ds {
		if rec.DeviceID != "" && d.ID == rec.DeviceID {
			return d.ID, "", nil
		}
	}
	switch len(ds) {
	case 1:
		return ds[0].ID, "", nil
	case 0:
		return "", copyDeviceWhy + "the server keeps no device. Name your device under Devices first.", nil
	}
	return "", copyDeviceWhy + "the server keeps more than one device and cannot tell which one it was for.", nil
}

// copyDeviceWhy opens the reason "Something was wrong" is refused on a copy
// no plan made; the page says the same (app.js problemWhy).
const copyDeviceWhy = "This copy was not made by a plan, and "
