package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/agentview"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// The agent operations (design product-surface-v1 §5–§7): one route under
// /api/v1/agent/ per MCP tool, role agent. Each calls the services the other
// routes use — plans, undo, symptoms, reports — so the policy and its
// refusals stay in one place; what differs is the answer: every one goes
// through agentview, which never carries a path, a raw title, a tag or a
// sentence a media server or a person wrote, and every error is a static
// {code, message}.

// AgentOperation is one agent operation: the frozen tool name (also its
// OpenAPI operationId), its method and its path under /api/v1/agent/.
type AgentOperation struct {
	Tool   string
	Method string
	Path   string
}

type agentOp struct {
	AgentOperation
	handler http.HandlerFunc
}

// agentOps is the one list of agent operations; the MCP tool list, the agent
// OpenAPI and the route table all follow it.
func (s *Server) agentOps() []agentOp {
	op := func(tool, method, path string, h http.HandlerFunc) agentOp {
		return agentOp{AgentOperation{tool, method, path}, h}
	}
	return []agentOp{
		op("status", "GET", "status", s.agentStatus),
		op("list_devices", "GET", "devices", s.agentDevices),
		op("diagnose", "POST", "diagnose", s.agentDiagnose),
		op("get_file", "GET", "files/{id}", s.agentGetFile),
		op("propose_plan", "POST", "plans", s.agentProposePlan),
		op("get_plan", "GET", "plans/{id}", s.agentGetPlan),
		op("approve_lossy", "POST", "plans/{id}/approve-lossy", s.agentApproveLossy),
		op("cancel_plan", "POST", "plans/{id}/cancel", s.agentCancelPlan),
		op("undo_fix", "POST", "fixes/{id}/undo", s.agentUndoFix),
		op("list_activity", "GET", "activity", s.agentActivity),
		op("report_symptom", "POST", "symptoms", s.agentReportSymptom),
	}
}

// AgentOperations lists the agent operations in their fixed order.
func AgentOperations() []AgentOperation {
	var out []AgentOperation
	for _, op := range (&Server{}).agentOps() {
		out = append(out, op.AgentOperation)
	}
	return out
}

// agentErr answers an agent with a static error.
func agentErr(w http.ResponseWriter, status int, code string) { agentview.WriteError(w, status, code) }

// agentBodyMax caps an agent operation's request body.
const agentBodyMax = 1 << 16

// agentDecode reads an agent request body into v: JSON, at most agentBodyMax,
// no unknown field (a path among them). An empty body is allowed only when
// optional. False after the error was written.
func agentDecode(w http.ResponseWriter, r *http.Request, v any, optional bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, agentBodyMax))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	var tooLarge *http.MaxBytesError
	switch {
	case err == nil, errors.Is(err, io.EOF) && optional:
		return true
	case errors.As(err, &tooLarge):
		agentErr(w, http.StatusRequestEntityTooLarge, agentview.ErrRequestTooLarge)
	default:
		agentErr(w, http.StatusBadRequest, agentview.ErrBadRequest)
	}
	return false
}

// agentPage reads page (1 or more, default 1) and page_size (1-100, default
// 50) from the query; false after a 400 was written.
func agentPage(w http.ResponseWriter, r *http.Request) (page, size int, ok bool) {
	q := r.URL.Query()
	page, size = 1, 50
	for _, p := range []struct {
		name string
		to   *int
		max  int
	}{{"page", &page, 1 << 20}, {"page_size", &size, 100}} {
		if v := q.Get(p.name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > p.max {
				agentErr(w, http.StatusBadRequest, agentview.ErrBadRequest)
				return 0, 0, false
			}
			*p.to = n
		}
	}
	return page, size, true
}

// agentFail answers an error of a service an agent operation called: plans,
// the fix worker, the stores. Nothing of the error's own text reaches the
// agent.
func (s *Server) agentFail(w http.ResponseWriter, err error) {
	var me mediaError
	var untested *UntestedServerError
	switch {
	case errors.As(err, &untested):
		agentErr(w, http.StatusConflict, agentview.ErrServerVersionUntested)
	case errors.Is(err, plans.ErrPlanChanged):
		agentErr(w, http.StatusConflict, agentview.ErrPlanChanged)
	case errors.Is(err, plans.ErrBadRequest), errors.Is(err, plans.ErrBadResolution):
		agentErr(w, http.StatusBadRequest, agentview.ErrBadRequest)
	case errors.Is(err, plans.ErrUnknownDevice):
		agentErr(w, http.StatusNotFound, agentview.ErrUnknownDevice)
	case errors.Is(err, plans.ErrNotFound), errors.Is(err, fixqueue.ErrNotFound):
		agentErr(w, http.StatusNotFound, agentview.ErrNotFound)
	case errors.Is(err, plans.ErrPlanNotOpen), errors.Is(err, plans.ErrDecisionResolved):
		agentErr(w, http.StatusConflict, agentview.ErrPlanNotOpen)
	case errors.Is(err, plans.ErrAgentSwitchOff), errors.Is(err, errAgentUndoOff):
		agentErr(w, http.StatusForbidden, agentview.ErrAgentSwitchOff)
	case errors.Is(err, plans.ErrOwnerOnly):
		agentErr(w, http.StatusForbidden, agentview.ErrRoleForbidden)
	case errors.Is(err, fixqueue.ErrAgentUndoLimit):
		agentErr(w, http.StatusForbidden, agentview.ErrAgentUndoLimit)
	case errors.Is(err, fixqueue.ErrNotUndoable), errors.Is(err, swap.ErrNoReplaceUnavailable), errors.Is(err, swap.ErrConflict):
		agentErr(w, http.StatusConflict, agentview.ErrNotUndoable)
	case errors.Is(err, fixqueue.ErrBusy):
		agentErr(w, http.StatusConflict, agentview.ErrBusy)
	case errors.Is(err, fixqueue.ErrUndoOff), errors.Is(err, ErrNoMediaServer):
		agentErr(w, http.StatusServiceUnavailable, agentview.ErrUnavailable)
	case errors.As(err, &me):
		agentErr(w, http.StatusBadGateway, agentview.ErrMediaServer)
	default:
		s.logf("agent: %v", err) // the owner reads it in the log; the agent gets the code
		agentErr(w, http.StatusInternalServerError, agentview.ErrInternal)
	}
}

// --- status ---

type agentWindow struct {
	Open     bool       `json:"open"`
	NextOpen *time.Time `json:"next_open,omitempty"`
}

type agentDecision struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	PlanID string `json:"plan_id,omitempty"`
	FixID  string `json:"fix_id,omitempty"`
	Link   string `json:"link"`
}

func agentDecisionOf(d plans.Decision) agentDecision {
	return agentDecision{ID: d.ID, Kind: agentview.Code(d.Kind), PlanID: d.PlanID, FixID: d.FixID,
		Link: "/#/decisions/" + url.PathEscape(d.ID)}
}

// agentDecisionsShown caps the decision links status lists.
const agentDecisionsShown = 20

type agentDecisions struct {
	Open  int             `json:"open"`
	Kinds map[string]int  `json:"kinds"`
	Links []agentDecision `json:"links"`
}

// agentWorker is one background worker's state as a code: off, idle,
// running or waiting, and the code of why when it is off or waiting.
type agentWorker struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

type agentToken struct {
	Name                 string   `json:"name"`
	Role                 string   `json:"role"`
	Libraries            []string `json:"libraries"`
	AgentMayApproveLossy bool     `json:"agent_may_approve_lossy"`
	AgentMayUndo         bool     `json:"agent_may_undo"`
}

// agentSeeding counts the copies waiting for seeding to end before they
// replace their originals, and the waits that ended in the last 7 days; of
// those, OriginalAway counts the replaces that did not end cleanly and left, or
// may have left, the original away from the film's name. Counts only: nothing
// about torrents or paths. Zero while the replace gate is shut.
type agentSeeding struct {
	Waiting      int `json:"waiting"`
	EndedRecent  int `json:"ended_recent"`
	OriginalAway int `json:"original_away"`
}

type agentStatus struct {
	Version   string                 `json:"version"`
	Mode      string                 `json:"mode"`
	Window    agentWindow            `json:"window"`
	Decisions agentDecisions         `json:"decisions"`
	Workers   map[string]agentWorker `json:"workers"`
	Seeding   agentSeeding           `json:"seeding"`
	Token     agentToken             `json:"token"`
}

func workerOf(on bool, off []string, running bool, waiting string) agentWorker {
	switch {
	case !on:
		w := agentWorker{State: "off"}
		if len(off) > 0 {
			w.Reason = agentview.Code(off[0])
		}
		return w
	case running:
		return agentWorker{State: "running"}
	case waiting != "":
		return agentWorker{State: "waiting", Reason: agentview.Code(waiting)}
	}
	return agentWorker{State: "idle"}
}

func (s *Server) agentStatus(w http.ResponseWriter, r *http.Request) {
	ws, _, err := s.WorkSettings()
	if err != nil {
		s.agentFail(w, err)
		return
	}
	out := agentStatus{Version: s.cfg.Version, Mode: "report-only",
		Decisions: agentDecisions{Kinds: map[string]int{}, Links: []agentDecision{}}, Workers: map[string]agentWorker{}}
	if s.writesEnabled() {
		out.Mode = "keep-both"
	}
	open, _, next := work.Open(s.now(), ws)
	out.Window.Open = open
	if !open && !next.IsZero() {
		out.Window.NextOpen = &next
	}
	if s.cfg.Plans != nil {
		ds, err := s.cfg.Plans.Decisions(plans.DecisionFilter{State: store.DecisionOpen})
		if err != nil {
			s.agentFail(w, err)
			return
		}
		out.Decisions.Open = len(ds)
		for _, d := range ds {
			out.Decisions.Kinds[agentview.Code(d.Kind)]++
			if len(out.Decisions.Links) < agentDecisionsShown {
				out.Decisions.Links = append(out.Decisions.Links, agentDecisionOf(d))
			}
		}
	}
	fs := s.fixStatus()
	var fixOff []string
	for _, o := range fs.Off {
		fixOff = append(fixOff, o.Code)
	}
	fixWait := ""
	if fs.Waiting != nil {
		fixWait = fs.Waiting.Reason
	}
	out.Workers["fix"] = workerOf(fs.On, fixOff, fs.Running != nil, fixWait)
	as := s.workerStatus()
	var anOff []string
	for _, o := range as.Off {
		anOff = append(anOff, o.Code)
	}
	anWait := ""
	if as.Waiting != nil {
		anWait = as.Waiting.Reason
	}
	out.Workers["analysis"] = workerOf(as.On, anOff, as.Running != nil, anWait)
	fc := s.forecast.snapshot()
	fcWait := ""
	if fc.Waiting != nil {
		fcWait = fc.Waiting.Reason
	}
	out.Workers["forecast"] = workerOf(s.forecastOn(), []string{"off"}, false, fcWait)
	waiting, ended, err := s.seedingList(false)
	if err != nil {
		s.agentFail(w, err)
		return
	}
	out.Seeding = agentSeeding{Waiting: len(waiting), EndedRecent: len(ended)}
	for _, e := range ended {
		if e.OriginalAway {
			out.Seeding.OriginalAway++
		}
	}
	id := callerOf(r)
	out.Token = agentToken{Name: id.Name, Role: id.Role, Libraries: []string{},
		AgentMayApproveLossy: ws.AgentMayApproveLossy, AgentMayUndo: ws.AgentMayUndo}
	for _, root := range s.libraryRoots() {
		out.Token.Libraries = append(out.Token.Libraries, LibraryID(root))
	}
	writeJSON(w, 200, out)
}

// --- list_devices ---

func (s *Server) agentDevices(w http.ResponseWriter, r *http.Request) {
	out := []agentview.Device{}
	if s.cfg.Devices == nil {
		writeJSON(w, 200, map[string]any{"devices": out})
		return
	}
	ds, err := s.cfg.Devices.Devices()
	if err != nil {
		s.agentFail(w, err)
		return
	}
	ps, err := s.playerList()
	if err != nil {
		s.agentFail(w, err)
		return
	}
	byID := make(map[string]players.Player, len(ps))
	for _, p := range ps {
		byID[p.ID] = p
	}
	for _, d := range ds {
		name, verified := "", false
		if i, ok := s.profile(d.ProfileID); ok {
			name, verified = s.cfg.Profiles[i].Name, s.cfg.Profiles[i].Verified
		}
		bound := []agentview.Player{}
		for _, pid := range d.PlayerIDs {
			if p, ok := byID[pid]; ok {
				seen := p.LastSeen
				bound = append(bound, agentview.PlayerOf(pid, p.Device, p.Client, &seen))
			} else {
				bound = append(bound, agentview.PlayerOf(pid, "", "", nil))
			}
		}
		out = append(out, agentview.DeviceOf(d, name, verified, bound))
	}
	writeJSON(w, 200, map[string]any{"devices": out})
}

// --- diagnose ---

// agentSearchMax caps the title search an agent sends.
const agentSearchMax = 200

type agentDiagnoseAnswer struct {
	ReportID  string                    `json:"report_id"`
	CreatedAt time.Time                 `json:"report_created_at"`
	DeviceID  string                    `json:"device_id"`
	Refreshed bool                      `json:"refreshed"`
	Total     int                       `json:"total"`
	Page      int                       `json:"page"`
	PageSize  int                       `json:"page_size"`
	Counts    map[string]map[string]int `json:"counts"`
	Files     []agentview.FileRow       `json:"files"`
}

// agentDevice is the device an agent named by id or name, or the default
// device when it named none.
func (s *Server) agentDevice(ref string) (store.Device, error) {
	if ref != "" {
		return s.deviceByRef(ref)
	}
	d, found, err := s.defaultDevice()
	if err != nil {
		return d, storeError{err}
	}
	if !found {
		return d, plans.ErrUnknownDevice
	}
	return d, nil
}

// analysisStates is the analysis queue's state of every file it holds, by
// source id; none when the server runs without file analysis.
func (s *Server) analysisStates() map[string]string {
	out := map[string]string{}
	if s.cfg.Analysis == nil {
		return out
	}
	recs, err := s.cfg.Analysis.Records()
	if err != nil {
		s.logf("agent: reading the analysis records: %v", err)
		return out
	}
	for _, rec := range recs {
		out[rec.SourceID] = string(rec.State)
	}
	return out
}

// codeFilter reads one filter value: "" (none) or an enumerated code. False
// when the value is not a code.
func codeFilter(v string) (string, bool) {
	c := agentview.Code(v)
	return c, c == strings.ToLower(v)
}

func (s *Server) agentDiagnose(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Device   string `json:"device"`
		Verdict  string `json:"verdict"`
		Finding  string `json:"finding"`
		Remedy   string `json:"remedy"`
		FixKind  string `json:"fix_kind"`
		Search   string `json:"search"`
		Refresh  bool   `json:"refresh"`
		Page     int    `json:"page"`
		PageSize int    `json:"page_size"`
	}
	if !agentDecode(w, r, &req, true) {
		return
	}
	verdict, ok1 := codeFilter(req.Verdict)
	finding, ok2 := codeFilter(req.Finding)
	remedy, ok3 := codeFilter(req.Remedy)
	fixKind, ok4 := codeFilter(req.FixKind)
	if req.Page == 0 {
		req.Page = 1
	}
	if req.PageSize == 0 {
		req.PageSize = 50
	}
	if !ok1 || !ok2 || !ok3 || !ok4 || utf8.RuneCountInString(req.Search) > agentSearchMax || req.Page < 1 || req.PageSize < 1 || req.PageSize > 100 {
		agentErr(w, http.StatusBadRequest, agentview.ErrBadRequest)
		return
	}
	dev, err := s.agentDevice(req.Device)
	if err != nil {
		s.agentFail(w, err)
		return
	}
	var rep *Report
	if req.Refresh {
		i, ok := s.profile(dev.ProfileID)
		if !ok {
			agentErr(w, http.StatusNotFound, agentview.ErrNotFound)
			return
		}
		made, err := s.makeReport(r.Context(), &s.cfg.Profiles[i], &dev)
		if err != nil {
			s.agentFail(w, err)
			return
		}
		rep = &made
	} else if rep, err = s.planReport(dev, ""); errors.Is(err, plans.ErrNotFound) {
		agentErr(w, http.StatusNotFound, agentview.ErrNoReport)
		return
	} else if err != nil {
		s.agentFail(w, err)
		return
	}
	search := strings.ToLower(strings.TrimSpace(req.Search))
	states := s.analysisStates()
	out := agentDiagnoseAnswer{ReportID: rep.ID, CreatedAt: rep.CreatedAt, DeviceID: dev.ID, Refreshed: req.Refresh,
		Page: req.Page, PageSize: req.PageSize, Files: []agentview.FileRow{},
		Counts: map[string]map[string]int{"verdict": {}, "finding": {}}}
	skip := (req.Page - 1) * req.PageSize
	for _, x := range rep.Results {
		row := agentview.Row(x, agentview.AnalysisState(states[x.File.SourceID], agentview.NeedsAnalysis(x)))
		if !rowMatches(row, x, verdict, finding, remedy, fixKind, search) {
			continue
		}
		out.Total++
		out.Counts["verdict"][row.Verdict]++
		for _, f := range uniq(row.Findings) {
			out.Counts["finding"][f]++
		}
		if out.Total > skip && len(out.Files) < req.PageSize {
			out.Files = append(out.Files, row)
		}
	}
	writeJSON(w, 200, out)
}

// rowMatches: the row passes every filter given ("" = none). The title
// search reads the raw title on the server; it never leaves it.
func rowMatches(row agentview.FileRow, x diagnose.Result, verdict, finding, remedy, fixKind, search string) bool {
	if verdict != "" && row.Verdict != verdict {
		return false
	}
	if finding != "" && !has(row.Findings, finding) {
		return false
	}
	if remedy != "" && !has(row.Remedies, remedy) {
		return false
	}
	if fixKind != "" {
		found := false
		for _, f := range x.Findings {
			found = found || agentview.Code(f.Action) == fixKind
		}
		if !found {
			return false
		}
	}
	return search == "" || strings.Contains(strings.ToLower(x.File.Title), search)
}

func has(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func uniq(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range list {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// --- get_file ---

// agentReportScan is how many of the newest reports get_file and
// report_symptom look through for a file not in the device's latest report.
const agentReportScan = 20

// agentFileResult finds a file by source id: in the named device's latest
// report, or (no device named) in the default device's latest report and
// then the newest reports.
func (s *Server) agentFileResult(devRef, sourceID string) (diagnose.Result, *Report, error) {
	find := func(rep *Report) (diagnose.Result, bool) {
		for _, x := range rep.Results {
			if x.File.SourceID == sourceID {
				return x, true
			}
		}
		return diagnose.Result{}, false
	}
	if sourceID == "" {
		return diagnose.Result{}, nil, plans.ErrNotFound
	}
	dev, err := s.agentDevice(devRef)
	switch {
	case err == nil:
		rep, err := s.planReport(dev, "")
		if err == nil {
			if x, ok := find(rep); ok {
				return x, rep, nil
			}
		} else if !errors.Is(err, plans.ErrNotFound) {
			return diagnose.Result{}, nil, err
		}
		if devRef != "" {
			return diagnose.Result{}, nil, plans.ErrNotFound
		}
	case devRef != "" || !errors.Is(err, plans.ErrUnknownDevice):
		return diagnose.Result{}, nil, err
	}
	rows, err := s.cfg.Reports.Reports(agentReportScan)
	if err != nil {
		return diagnose.Result{}, nil, storeError{err}
	}
	for _, row := range rows {
		rep, err := s.cfg.Reports.Report(row.ID)
		if err != nil {
			return diagnose.Result{}, nil, storeError{err}
		}
		if rep == nil {
			continue
		}
		if x, ok := find(rep); ok {
			return x, rep, nil
		}
	}
	return diagnose.Result{}, nil, plans.ErrNotFound
}

func (s *Server) agentGetFile(w http.ResponseWriter, r *http.Request) {
	x, rep, err := s.agentFileResult(r.URL.Query().Get("device"), r.PathValue("id"))
	if err != nil {
		s.agentFail(w, err)
		return
	}
	state := s.analysisStates()[x.File.SourceID]
	writeJSON(w, 200, map[string]any{"report_id": rep.ID, "device_id": rep.DeviceID,
		"file": agentview.FileOf(x, agentview.AnalysisState(state, agentview.NeedsAnalysis(x)))})
}

// --- plans ---

// agentPlan is a plan as an agent reads it: the projection, how far it got
// by item state, whether the server approved it or it needs the owner, and
// links to its open decisions.
type agentPlan struct {
	agentview.Plan
	Progress  map[string]int  `json:"progress"`
	Approval  string          `json:"approval,omitempty"`
	Decisions []agentDecision `json:"decisions"`
}

func (s *Server) agentPlanOf(p plans.Plan, recs []fixqueue.Record) agentPlan {
	v := s.planView(p, recs)
	out := agentPlan{Plan: agentview.PlanOf(p), Progress: map[string]int{}, Approval: agentview.Code(v.Approval),
		Decisions: []agentDecision{}}
	for state, n := range v.Progress {
		out.Progress[agentview.Code(state)] += n
	}
	for _, d := range v.Decisions {
		out.Decisions = append(out.Decisions, agentDecisionOf(d.Decision))
	}
	return out
}

type agentProposal struct {
	Plan           *agentPlan `json:"plan"`
	AnalysisQueued []string   `json:"analysis_queued"`
	// AnalysisNeeded lists, for a dry run, the files a proposal would queue
	// for analysis (a dry run queues nothing).
	AnalysisNeeded []string `json:"analysis_needed,omitempty"`
	Code           string   `json:"code,omitempty"`
	DryRun         bool     `json:"dry_run,omitempty"`
}

// awaitingAnalysis lists the files of rep — the named ones, or every one —
// whose remedy depends on file analysis that has not read them yet.
func (s *Server) awaitingAnalysis(rep *Report, named []string) []string {
	want := map[string]bool{}
	for _, id := range named {
		want[id] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, x := range rep.Results {
		id := x.File.SourceID
		if id == "" || seen[id] || (len(named) > 0 && !want[id]) || !diagnose.NeedsAnalysis(x) {
			continue
		}
		seen[id] = true
		if _, ok := s.analysedFor(x); !ok {
			out = append(out, id)
		}
	}
	return out
}

func (s *Server) agentProposePlan(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Plans == nil {
		agentErr(w, http.StatusServiceUnavailable, agentview.ErrUnavailable)
		return
	}
	var req struct {
		Device         string     `json:"device"`
		FileIDs        []string   `json:"file_ids"`
		ReportID       string     `json:"report_id"`
		When           string     `json:"when"`
		Mode           string     `json:"mode"`
		TestWhen       string     `json:"test_when"`
		Deadline       *time.Time `json:"deadline"`
		IdempotencyKey string     `json:"idempotency_key"`
		DryRun         bool       `json:"dry_run"`
	}
	if !agentDecode(w, r, &req, false) {
		return
	}
	// Checked before anything is queued, so a refused proposal queues no analysis.
	when := map[string]bool{"": true, plans.WhenTonight: true, plans.WhenNow: true}
	if req.Device == "" || !when[req.When] || !when[req.TestWhen] || utf8.RuneCountInString(req.IdempotencyKey) > 200 ||
		(req.Mode != "" && req.Mode != plans.ModeTestFirst && req.Mode != plans.ModeUntested) ||
		(req.Deadline != nil && !req.Deadline.After(s.now())) || (req.FileIDs != nil && len(req.FileIDs) == 0) {
		agentErr(w, http.StatusBadRequest, agentview.ErrBadRequest)
		return
	}
	dev, err := s.deviceByRef(req.Device)
	if err != nil {
		s.agentFail(w, err)
		return
	}
	rep, err := s.planReport(dev, req.ReportID)
	if errors.Is(err, plans.ErrNotFound) && req.ReportID == "" {
		agentErr(w, http.StatusNotFound, agentview.ErrNoReport)
		return
	} else if err != nil {
		s.agentFail(w, err)
		return
	}
	if len(req.FileIDs) > 0 && req.ReportID != "" {
		// The plans service takes source ids of the device's latest report; a
		// named report must be that one. Checked before anything is queued.
		if latest, err := s.planReport(dev, ""); err != nil || latest.ID != rep.ID {
			agentErr(w, http.StatusBadRequest, agentview.ErrBadRequest)
			return
		}
	}
	out := agentProposal{AnalysisQueued: []string{}, DryRun: req.DryRun}
	// Files whose remedy waits for analysis are queued for it (analysis only
	// reads; its queue's rules apply), and proposed again once it is done.
	queued := map[string]bool{}
	if needs := s.awaitingAnalysis(rep, req.FileIDs); len(needs) > 0 && s.cfg.Analysis != nil && s.cfg.Analysis.Status().On {
		if req.DryRun {
			out.AnalysisNeeded = needs
		} else {
			res, err := s.enqueueAnalyses(rep, needs)
			if err != nil {
				s.agentFail(w, err)
				return
			}
			refused := map[string]bool{}
			for _, x := range res.Refused {
				refused[x.SourceID] = true
			}
			for _, id := range needs {
				if !refused[id] {
					queued[id] = true
					out.AnalysisQueued = append(out.AnalysisQueued, id)
				}
			}
		}
	}
	if len(out.AnalysisQueued) > 0 || len(out.AnalysisNeeded) > 0 {
		out.Code = agentview.ErrProposeAfterAnalysis
	}
	q := plans.ProposeRequest{BuildRequest: plans.BuildRequest{Device: dev.ID}, When: req.When, Mode: req.Mode,
		TestWhen: req.TestWhen, IdempotencyKey: req.IdempotencyKey, By: s.actor(r), DryRun: req.DryRun}
	if req.Deadline != nil {
		q.Deadline = req.Deadline.UTC()
	}
	if len(req.FileIDs) == 0 {
		q.ReportID = rep.ID
	} else {
		for _, id := range req.FileIDs {
			if !queued[id] {
				q.SourceIDs = append(q.SourceIDs, id)
			}
		}
		if len(q.SourceIDs) == 0 {
			// Every named file went to analysis: there is nothing to propose yet.
			writeJSON(w, http.StatusAccepted, out)
			return
		}
	}
	p, created, err := s.cfg.Plans.Propose(r.Context(), q)
	if err != nil {
		s.agentFail(w, err)
		return
	}
	status := http.StatusOK
	if req.DryRun {
		auditDryRun(w)
		v := s.agentPlanOf(p, nil)
		out.Plan = &v
	} else {
		auditPlan(w, p.ID, p.PlanHash)
		if created {
			status = http.StatusCreated
		}
		v := s.agentPlanOf(p, s.fixRecords())
		out.Plan = &v
	}
	writeJSON(w, status, out)
}

func (s *Server) agentGetPlan(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Plans == nil {
		agentErr(w, http.StatusServiceUnavailable, agentview.ErrUnavailable)
		return
	}
	p, err := s.cfg.Plans.Get(r.PathValue("id"))
	if err != nil {
		s.agentFail(w, err)
		return
	}
	writeJSON(w, 200, s.agentPlanOf(p, s.fixRecords()))
}

// agentNoteMax caps the note an agent sends with a lossy approval.
const agentNoteMax = 500

// agentSymptomNoteMax caps a symptom's note in characters, so that it always
// fits the symptom's own 1000-byte cap (four bytes at most per character).
const agentSymptomNoteMax = 250

func (s *Server) agentApproveLossy(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Plans == nil {
		agentErr(w, http.StatusServiceUnavailable, agentview.ErrUnavailable)
		return
	}
	var b struct {
		PlanHash string `json:"plan_hash"`
		Note     string `json:"note"`
	}
	if !agentDecode(w, r, &b, false) {
		return
	}
	if b.PlanHash == "" || utf8.RuneCountInString(b.Note) > agentNoteMax {
		agentErr(w, http.StatusBadRequest, agentview.ErrBadRequest)
		return
	}
	p, err := s.cfg.Plans.ApproveLossy(r.PathValue("id"), b.PlanHash, s.actor(r), b.Note)
	if err != nil {
		s.agentFail(w, err)
		return
	}
	writeJSON(w, 200, s.agentPlanOf(p, s.fixRecords()))
}

func (s *Server) agentCancelPlan(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Plans == nil {
		agentErr(w, http.StatusServiceUnavailable, agentview.ErrUnavailable)
		return
	}
	var none struct{}
	if !agentDecode(w, r, &none, true) {
		return
	}
	p, err := s.cfg.Plans.Cancel(r.PathValue("id"), s.actor(r))
	if err != nil {
		s.agentFail(w, err)
		return
	}
	writeJSON(w, 200, s.agentPlanOf(p, s.fixRecords()))
}

// --- undo_fix ---

func (s *Server) agentUndoFix(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Fixes == nil {
		agentErr(w, http.StatusServiceUnavailable, agentview.ErrUnavailable)
		return
	}
	var none struct{}
	if !agentDecode(w, r, &none, true) {
		return
	}
	rec, u, err := s.undoAs(r, r.PathValue("id"))
	if err != nil {
		s.agentFail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"fix": agentview.FixOf(rec, s.purgeDates()[rec.ID]),
		"undo": agentview.JournalOf(u)})
}

// purgeDates is when each undone fix's copy may be purged, by fix id; none
// when they cannot be read.
func (s *Server) purgeDates() map[string]time.Time {
	if s.cfg.Fixes == nil {
		return nil
	}
	m, err := s.cfg.Fixes.PurgeDates()
	if err != nil {
		s.logf("agent: reading the purge dates: %v", err)
		return nil
	}
	return m
}

// --- list_activity ---

type agentActivityPlan struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	DeviceID  string    `json:"device_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s *Server) agentActivity(w http.ResponseWriter, r *http.Request) {
	page, size, ok := agentPage(w, r)
	if !ok {
		return
	}
	offset := (page - 1) * size
	out := struct {
		Page     int                      `json:"page"`
		PageSize int                      `json:"page_size"`
		Plans    []agentActivityPlan      `json:"plans"`
		Fixes    []agentview.Fix          `json:"fixes"`
		Journal  []agentview.JournalEntry `json:"journal"`
	}{Page: page, PageSize: size, Plans: []agentActivityPlan{}, Fixes: []agentview.Fix{}, Journal: []agentview.JournalEntry{}}
	if s.cfg.Plans != nil {
		ps, err := s.cfg.Plans.List("", size, offset)
		if err != nil {
			s.agentFail(w, err)
			return
		}
		for _, p := range ps {
			out.Plans = append(out.Plans, agentActivityPlan{ID: p.ID, State: agentview.Code(p.State), DeviceID: p.DeviceID,
				CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt})
		}
	}
	if s.cfg.Fixes != nil {
		recs, err := s.cfg.Fixes.Records()
		if err != nil {
			s.agentFail(w, err)
			return
		}
		sort.SliceStable(recs, func(i, j int) bool { return recs[i].QueuedAt.After(recs[j].QueuedAt) })
		dates := s.purgeDates()
		for i := offset; i < len(recs) && i < offset+size; i++ {
			out.Fixes = append(out.Fixes, agentview.FixOf(recs[i], dates[recs[i].ID]))
		}
	}
	if s.cfg.Journal != nil && offset < journalMaxLimit {
		recs, err := s.cfg.Journal.Jobs(min(offset+size, journalMaxLimit), "")
		if err != nil {
			s.agentFail(w, err)
			return
		}
		for i := offset; i < len(recs); i++ {
			out.Journal = append(out.Journal, agentview.JournalOf(recs[i]))
		}
	}
	writeJSON(w, 200, out)
}

// --- report_symptom ---

func (s *Server) agentReportSymptom(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Players == nil {
		agentErr(w, http.StatusServiceUnavailable, agentview.ErrUnavailable)
		return
	}
	var req struct {
		FileID   string `json:"file_id"`
		Device   string `json:"device"`
		PlayerID string `json:"player_id"`
		Kind     string `json:"kind"`
		Note     string `json:"note"`
	}
	if !agentDecode(w, r, &req, false) {
		return
	}
	x, _, err := s.agentFileResult(req.Device, req.FileID)
	if err != nil {
		s.agentFail(w, err)
		return
	}
	sym := players.Symptom{ID: newID(), PlayerID: req.PlayerID, ItemID: x.File.ItemID, SourceID: x.File.SourceID,
		Title: strings.TrimSpace(x.File.Title), Kind: req.Kind, Note: strings.TrimSpace(req.Note), CreatedAt: time.Now().UTC()}
	sym.Title = cutUTF8(sym.Title, 300) // the symptom's cap; the title is only a label for people
	if utf8.RuneCountInString(req.Note) > agentSymptomNoteMax || sym.Validate() != nil {
		agentErr(w, http.StatusBadRequest, agentview.ErrBadRequest)
		return
	}
	if sym.PlayerID != "" {
		if _, ok, err := s.findPlayer(sym.PlayerID); err != nil || !ok {
			agentErr(w, http.StatusBadRequest, agentview.ErrBadRequest)
			return
		}
	}
	if err := s.cfg.Players.SaveSymptom(sym); err != nil {
		s.agentFail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, agentview.SymptomOf(sym))
}

// cutUTF8 cuts s to at most n bytes without splitting a character.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
