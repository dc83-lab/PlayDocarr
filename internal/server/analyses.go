package server

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// Analyser is the file-analysis worker as the API needs it
// (*analysis.Worker in production). The API only names files of a report;
// where a file lives on this machine is decided by the worker's path rules,
// never by a caller.
type Analyser interface {
	Status() analysis.Status
	Enqueue([]analysis.Target) (analysis.EnqueueResult, error)
	// Result answers only while the analysis is done and the file on disk is
	// still the one it read; a file changed since is analysed again.
	Result(sourceID string) (analysis.Record, bool, error)
	Records() ([]analysis.Record, error)
	Stop() (int, error)
}

var _ Analyser = (*analysis.Worker)(nil)

// OffNotConfigured: this server was built without a file-analysis worker.
const OffNotConfigured = "not_configured"

// Refusals of a named file before it reaches the worker.
const (
	RefuseNotInReport    = "not_in_report"
	RefuseNotAnalysable  = "not_analysable"
	RefuseNoSourceID     = "no_source_id"
	analysisRequestShape = "body must be JSON with report_id, source_ids or both (a path is never accepted)"
)

func (s *Server) workerStatus() analysis.Status {
	if s.cfg.Analysis == nil {
		return analysis.Status{Off: []analysis.OffReason{{Code: OffNotConfigured, Reason: "this server runs without file analysis"}}}
	}
	return s.cfg.Analysis.Status()
}

// analysedLookup returns a file's valid profile 7 analysis for
// diagnose.ApplyAnalyses. The record must be for the same media-server path
// the report names.
func (s *Server) analysedLookup(f diagnose.File) (diagnose.Analysed, bool) {
	if s.cfg.Analysis == nil || f.SourceID == "" {
		return diagnose.Analysed{}, false
	}
	rec, ok, err := s.cfg.Analysis.Result(f.SourceID)
	if err != nil || !ok || rec.ServerPath != f.Path || analysis.KindOf(rec) != diagnose.AnalysisDVProfile7 {
		return diagnose.Analysed{}, false
	}
	return diagnose.Analysed{Loss: rec.Loss, Reason: rec.Reason}, true
}

// remedyOff is why the fix worker refuses a remedy, "" when it runs it (or
// would, once fixes are on).
func (s *Server) remedyOff(remedy string) string {
	if s.cfg.Fixes == nil {
		return "this server runs without fixes"
	}
	for _, o := range s.cfg.Fixes.Status().RemediesOff {
		if o.Remedy == remedy {
			return o.Reason
		}
	}
	return ""
}

// queueAnalyses queues the files of a report whose fix depends on file
// analysis: profile 7 files, and HDR10+, remux and added-track files while
// their fix is on. The request names a
// report or source ids of the latest report — never a path: unknown fields,
// "path" among them, are refused.
func (s *Server) queueAnalyses(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Analysis == nil {
		writeErr(w, 503, "analysis_unavailable", "this server runs without file analysis")
		return
	}
	var req struct {
		ReportID  string   `json:"report_id"`
		SourceIDs []string `json:"source_ids"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || (req.ReportID == "" && len(req.SourceIDs) == 0) || (req.SourceIDs != nil && len(req.SourceIDs) == 0) {
		writeErr(w, 400, "bad_request", analysisRequestShape)
		return
	}
	if st := s.cfg.Analysis.Status(); !st.On {
		var why []string
		for _, o := range st.Off {
			why = append(why, o.Reason)
		}
		writeJSON(w, 409, map[string]any{"error": "analysis_off", "message": "file analysis is off: " + strings.Join(why, "; "),
			"off_reasons": st.Off})
		return
	}
	rep, code, msg := s.reportFor(req.ReportID)
	if rep == nil {
		writeErr(w, code, "not_found", msg)
		return
	}
	res, err := s.enqueueAnalyses(rep, req.SourceIDs)
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	writeJSON(w, 200, struct {
		ReportID string `json:"report_id"`
		analysis.EnqueueResult
	}{rep.ID, res})
}

// enqueueAnalyses queues files of rep for file analysis: the named source
// ids, or (none named) every file of it whose fix depends on analysis. Files
// that cannot be read are refused with the reason; the worker must be on.
func (s *Server) enqueueAnalyses(rep *Report, sourceIDs []string) (analysis.EnqueueResult, error) {
	var targets []analysis.Target
	sizes := map[string]int64{}
	refused := []analysis.Refused{}
	// An HDR10+ file is read only while its fix can run: reading a whole
	// film for a fix that is switched off would only cost disk time.
	// A remux candidate is likewise probed only while the remux runs: its
	// answer serves nothing else; so is a file an audio track may be added to.
	off := map[string]string{
		diagnose.AnalysisHDR10Plus: s.remedyOff(fixqueue.RemedyHDR10PlusToHDR10),
		diagnose.AnalysisRemux:     s.remedyOff(fixqueue.RemedyRemuxToMKV),
		diagnose.AnalysisAudio:     s.remedyOff(fixqueue.RemedyAddEAC3Track),
		diagnose.AnalysisSubtitle:  s.remedyOff(fixqueue.RemedySRTSidecar),
	}
	add := func(x diagnose.Result, named bool) {
		kind := diagnose.AnalysisKind(x)
		switch {
		case x.File.SourceID == "":
			refused = append(refused, analysis.Refused{Title: x.File.Title, Code: RefuseNoSourceID,
				Reason: "the media server gave this file no source id"})
			return
		case off[kind] != "":
			if named {
				refused = append(refused, analysis.Refused{SourceID: x.File.SourceID, Title: x.File.Title,
					Code: fixqueue.RefuseRemedyOff, Reason: off[kind]})
			}
			return
		}
		t := analysis.Target{SourceID: x.File.SourceID, ItemID: x.File.ItemID,
			Title: x.File.Title, ServerPath: x.File.Path, Kind: kind}
		if kind == diagnose.AnalysisSubtitle {
			// A file may have a sidecar offered beside another finding; an
			// analysis of its video is not about any subtitle track.
			t.SubtitleTrack = diagnose.FixTrack(x)
		}
		targets = append(targets, t)
		sizes[t.SourceID] = x.File.Size
	}
	// Source ids are judged against the named report (the one a screen has
	// open), else the latest; a report alone queues every file of it.
	if len(sourceIDs) == 0 {
		for _, x := range rep.Results {
			if diagnose.NeedsAnalysis(x) {
				add(x, false)
			}
		}
		targets = smallestOfEachKindFirst(targets, sizes)
	} else {
		byID := map[string]diagnose.Result{}
		for _, x := range rep.Results {
			if x.File.SourceID != "" {
				byID[x.File.SourceID] = x
			}
		}
		seen := map[string]bool{}
		for _, id := range sourceIDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			x, ok := byID[id]
			switch {
			case !ok:
				refused = append(refused, analysis.Refused{SourceID: id, Code: RefuseNotInReport,
					Reason: "not a file of this report"})
			case !diagnose.NeedsAnalysis(x):
				code, why := s.heldBack(x, RefuseNotAnalysable)
				if code == "" {
					code, why = RefuseNotAnalysable, "Analysis only settles a Dolby Vision profile 7 finding, or an HDR10+, file type (remux) "+
						"or audio format (added track) finding whose fix is on, for this device; this file has none."
				}
				refused = append(refused, analysis.Refused{SourceID: id, Title: x.File.Title, Code: code, Reason: why})
			default:
				add(x, true)
			}
		}
	}
	res, err := s.cfg.Analysis.Enqueue(targets)
	if err != nil {
		return res, err
	}
	res.Refused = append(refused, res.Refused...)
	return res, nil
}

// smallestOfEachKindFirst orders a whole report's files: the smallest file of
// each kind of question, then the rest by size. A person who waits for a first
// test film then waits for a short read, not for whatever the report lists first.
func smallestOfEachKindFirst(targets []analysis.Target, sizes map[string]int64) []analysis.Target {
	slices.SortStableFunc(targets, func(a, b analysis.Target) int { return cmp.Compare(sizes[a.SourceID], sizes[b.SourceID]) })
	seen := map[string]bool{}
	first, rest := make([]analysis.Target, 0, len(targets)), []analysis.Target{}
	for _, t := range targets {
		if seen[t.Kind] {
			rest = append(rest, t)
			continue
		}
		seen[t.Kind] = true
		first = append(first, t)
	}
	return append(first, rest...)
}

// reportFor returns the named report, or the latest one when id is empty.
func (s *Server) reportFor(id string) (*Report, int, string) {
	if id == "" {
		list, err := s.cfg.Reports.Reports(1)
		if err != nil {
			return nil, 500, err.Error()
		}
		if len(list) == 0 {
			return nil, 404, "there is no report yet — build one first"
		}
		id = list[0].ID
	}
	rep, err := s.cfg.Reports.Report(id)
	if err != nil {
		return nil, 500, err.Error()
	}
	if rep == nil {
		return nil, 404, "no such report"
	}
	return rep, 0, ""
}

func (s *Server) listAnalyses(w http.ResponseWriter, r *http.Request) {
	recs := []analysis.Record{}
	if s.cfg.Analysis != nil {
		got, err := s.cfg.Analysis.Records()
		if err != nil {
			writeErr(w, 500, "store_error", err.Error())
			return
		}
		recs = append(recs, got...)
	}
	counts := map[string]int{}
	for _, st := range []analysis.State{analysis.StateQueued, analysis.StateRunning, analysis.StateDone, analysis.StateFailed, analysis.StateRefused} {
		counts[string(st)] = 0
	}
	for _, x := range recs {
		counts[string(x.State)]++
	}
	writeJSON(w, 200, map[string]any{"worker": s.workerStatus(), "counts": counts, "analyses": recs})
}

func (s *Server) clearAnalysisQueue(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Analysis == nil {
		writeErr(w, 503, "analysis_unavailable", "this server runs without file analysis")
		return
	}
	n, err := s.cfg.Analysis.Stop()
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"dropped": n})
}

// healthAnalysis is the unauthenticated view of the worker: on or off and the
// reason codes. The sentences (which may name directories) are behind the
// token, in GET /analyses.
func (s *Server) healthAnalysis() map[string]any {
	st := s.workerStatus()
	off := []string{}
	for _, o := range st.Off {
		off = append(off, o.Code)
	}
	return map[string]any{"on": st.On, "off": off}
}

// healthTools says which media tools were found and their versions; paths
// stay out of the unauthenticated answer.
func (s *Server) healthTools() []map[string]any {
	out := []map[string]any{}
	for _, t := range s.cfg.Tools {
		out = append(out, map[string]any{"name": t.Name, "found": t.Found, "version": t.Version})
	}
	return out
}
