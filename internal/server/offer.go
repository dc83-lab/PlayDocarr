package server

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/libpath"
)

// offer is one fix a report may offer, with the fix queue's remedy that runs
// it: the gate as it holds on this server now.
type offer struct {
	gate   diagnose.Gate
	remedy string
	// anyReportOnly: every report-only finding of the gate's code is one this
	// fix was held back from (a container finding has no other fix); else
	// only one whose explanation is the gate's ExplainOff.
	anyReportOnly bool
}

// offers is the table of every fix a stored report may offer, settled
// against what holds on this server now: whether the fix worker runs each
// remedy (its switch, its tools, fixes configured) and what a current
// analysis of a file refused.
func (s *Server) offers() []offer {
	return []offer{
		{diagnose.RemuxGate(s.remedyOff(fixqueue.RemedyRemuxToMKV) == "", s.remuxRefusal), fixqueue.RemedyRemuxToMKV, true},
		{diagnose.HDR10PlusGate(s.remedyOff(fixqueue.RemedyHDR10PlusToHDR10) == ""), fixqueue.RemedyHDR10PlusToHDR10, false},
		{diagnose.AudioGate(s.remedyOff(fixqueue.RemedyAddEAC3Track) == "", s.audioRefusal), fixqueue.RemedyAddEAC3Track, true},
		{diagnose.SubtitleGate(s.remedyOff(fixqueue.RemedySRTSidecar) == "", s.subtitleRefusal), fixqueue.RemedySRTSidecar, true},
	}
}

// subtitleRefusal is why the SRT sidecar is not offered for the file now: a
// finished subtitle analysis that still matches the file under the report's
// media-server path, and was about the same track, refused it. "" otherwise.
func (s *Server) subtitleRefusal(f diagnose.File, track *diagnose.SubtitleTrack) string {
	if s.cfg.Analysis == nil || f.SourceID == "" {
		return ""
	}
	rec, ok, err := s.cfg.Analysis.Result(f.SourceID)
	if err == nil && ok && rec.ServerPath == f.Path && analysis.KindOf(rec) == diagnose.AnalysisSubtitle &&
		diagnose.SameTrack(rec.SubtitleTrack, track) {
		return rec.SubtitleRefusal
	}
	return ""
}

// audioRefusal is why the added track is not offered for the file now,
// worded for the report: a finished audio analysis that still matches the
// file under the report's media-server path refused it; else the file's
// library is not approved for added tracks. "" when neither holds. A path no
// library root holds (or the path rules refuse) is not judged here: the fix
// queue refuses it with its own reason, as for every fix.
func (s *Server) audioRefusal(f diagnose.File) string {
	if s.cfg.Analysis != nil && f.SourceID != "" {
		rec, ok, err := s.cfg.Analysis.Result(f.SourceID)
		if err == nil && ok && rec.ServerPath == f.Path && analysis.KindOf(rec) == diagnose.AnalysisAudio && rec.AudioRefusal != "" {
			return diagnose.ExplainAudioRefused(rec.AudioRefusal)
		}
	}
	root := s.libraryRootOf(f.Path)
	if root == "" {
		return ""
	}
	ps, _, err := s.PlacementSettings(root)
	if err != nil || !ps.AddAudioTracks {
		// Settings that cannot be read approve nothing.
		return diagnose.ExplainAudioNotApproved
	}
	return ""
}

// libraryRootOf is the configured library root that holds the media-server
// path p on this machine (the longest, when roots nest), "" when none does
// or the path rules refuse it.
func (s *Server) libraryRootOf(p string) string {
	local := s.localOf(p)
	if local == "" {
		return ""
	}
	best := ""
	for _, r := range s.libraryRoots() {
		c := libpath.Canonical(r)
		if (local == c || strings.HasPrefix(local, c+string(filepath.Separator))) && len(r) > len(best) {
			best = r
		}
	}
	return best
}

// gates is the table's gates alone.
func (s *Server) gates() []diagnose.Gate {
	var out []diagnose.Gate
	for _, o := range s.offers() {
		out = append(out, o.gate)
	}
	return out
}

// remuxRefusal is the refusal a finished remux analysis of the file recorded,
// while it still matches the file (Analyser.Result) under the report's
// media-server path; "" when there is none or the file can be remuxed.
func (s *Server) remuxRefusal(f diagnose.File) string {
	if s.cfg.Analysis == nil || f.SourceID == "" {
		return ""
	}
	rec, ok, err := s.cfg.Analysis.Result(f.SourceID)
	if err != nil || !ok || rec.ServerPath != f.Path || analysis.KindOf(rec) != diagnose.AnalysisRemux {
		return ""
	}
	return rec.RemuxRefusal
}

// settled is rep as the server reads it: a copy with the subtitle tracks
// people picked (applySubtitlePicks), whose offered fixes are settled against
// what holds now (diagnose.OfferFixes) and whose summary is counted again. The
// stored report keeps what the rules found, so a fix switched on later, an
// analysis that answers later, or a pick made later, is read from it then.
func (s *Server) settled(rep Report) Report {
	res := make([]diagnose.Result, len(rep.Results))
	for i, x := range rep.Results {
		x.Findings = slices.Clone(x.Findings) // nil stays nil, empty stays empty
		res[i] = x
	}
	s.applySubtitlePicks(res)
	diagnose.OfferFixes(res, s.gates())
	rep.Results, rep.Summary = res, diagnose.Summarize(res)
	return rep
}

// offeredReports is the report store as every part of the server reads it:
// each report settled (Server.settled), so the report screen, the command
// line, agents, plans, analysis and fix requests all see the same offer, and
// none offers or waits for a fix this server will not run.
type offeredReports struct {
	ReportStore
	s *Server
}

func (o offeredReports) Report(id string) (*Report, error) {
	rep, err := o.ReportStore.Report(id)
	if err != nil || rep == nil {
		return rep, err
	}
	got := o.s.settled(*rep)
	return &got, nil
}

// heldBack is why a file named in a request has no fix to analyse or run
// although a finding of a gated kind stops direct play: that fix is off on
// this server (fixqueue.RefuseRemedyOff and the reason the fix queue gives —
// its switch or its tool), or the finding is report only for another reason
// it gives (code, its explanation: a recorded refusal, a report made before
// this version, another problem). A library not approved for added tracks
// gives fixqueue.RefuseLibraryNotApproved. "" when the file has no such
// finding.
func (s *Server) heldBack(x diagnose.Result, code string) (string, string) {
	offers := s.offers()
	for _, f := range x.Findings {
		if f.Remedy != diagnose.RemedyReportOnly {
			continue
		}
		if f.Code == diagnose.FindingAudioCodec && f.Explain == diagnose.ExplainAudioNotApproved {
			return fixqueue.RefuseLibraryNotApproved, f.Explain
		}
		for _, o := range offers {
			if f.Code != o.gate.Code {
				continue
			}
			if f.Explain == o.gate.ExplainOff {
				if why := s.remedyOff(o.remedy); why != "" {
					return fixqueue.RefuseRemedyOff, why
				}
				return code, f.Explain
			}
			if o.anyReportOnly {
				return code, f.Explain
			}
		}
	}
	return "", ""
}
