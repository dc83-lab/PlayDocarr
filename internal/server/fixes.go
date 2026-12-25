package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/dovi"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// Fixer is the fix worker as the API needs it (*fixqueue.Worker in
// production). Like analysis, the API names files of a report by source id;
// the worker's path rules decide where a file lives.
type Fixer interface {
	Status() fixqueue.Status
	Enqueue([]fixqueue.Target) (fixqueue.EnqueueResult, error)
	Records() ([]fixqueue.Record, error)
	Confirm(id string) (fixqueue.Record, error)
	// Reject fails a canary nobody answered for: only its own batch's
	// queued fixes are cancelled; it returns the canary and how many.
	Reject(id string) (fixqueue.Record, int, error)
	Stop() (int, error)
	// Wake makes the queue look again now: a consent it waited for was given.
	Wake()
	CopyName(serverPath, kind string) (string, error) // the name a fix would give the copy now
	// LossyOriginalNote says when the original is deleted if a lossy fix of
	// the file runs now on a library that replaces originals; "" when the
	// original stays.
	LossyOriginalNote(serverPath string) (string, error)
	// Undo takes the copy of one finished fix out of the
	// library; it returns the fix as stored after it and the undo's journal
	// record.
	Undo(id string) (fixqueue.Record, swap.Record, error)
	// UndoAs is Undo by an agent (agent true), held to one undo per plan and
	// one per 24 hours (fixqueue.ErrAgentUndoLimit), or by the owner.
	UndoAs(id string, agent bool) (fixqueue.Record, swap.Record, error)
	// PurgePlan is the retention purge's dry run; Purge is a person's run.
	PurgePlan() ([]purge.Candidate, error)
	Purge(ctx context.Context, planHash string) (fixqueue.PurgeRun, error)
	// PurgeDates is when each undone fix's copy becomes eligible, by fix id.
	PurgeDates() (map[string]time.Time, error)
	// KeptTotals is what the fixes keep on disk now: published copies,
	// undone copies under hidden names and held originals, each counted with
	// its bytes.
	KeptTotals() (fixqueue.KeptTotals, error)
	// KeptOriginals lists the fixes whose copy sits next to its original,
	// each with whether its original may be deleted now; DeleteOriginals
	// deletes the originals of the films a person confirmed (fix id →
	// confirm token). Both only behind an open replace gate.
	KeptOriginals() ([]fixqueue.KeptOriginal, error)
	DeleteOriginals(ctx context.Context, want map[string]string, by string) (fixqueue.DeleteOriginalsRun, error)
	// HeldCopies lists the copies that took their original's place while the
	// original is held; RecordCopySeen keeps one's own direct play on its fix,
	// once, and says whether it did. It confirms nothing.
	HeldCopies() ([]fixqueue.HeldCopy, error)
	// ReplacedCopy is one of them, whether or not its original is still held.
	ReplacedCopy(rec fixqueue.Record) (fixqueue.HeldCopy, bool, error)
	RecordCopySeen(id string, sg fixqueue.CopySighting) (bool, error)
	// DismissComplaint closes one open complaint about a published copy as
	// dismissed by a person; it confirms and deletes nothing.
	DismissComplaint(id, complaintID, by, note string) (fixqueue.Record, error)
	// SourceState is the size and modification time of a library file now.
	SourceState(serverPath string) (int64, time.Time, error)
}

var _ Fixer = (*fixqueue.Worker)(nil)

// Refusals of a named file before it reaches the fix worker.
const (
	RefuseNotLossless        = "not_lossless"
	RefuseLossyNeedsApproval = "lossy_needs_approval" // name it again with approve_lossy
	RefuseNeedsEvidence      = "needs_evidence"       // forecasts on: only the general rules say the file needs it, or nothing current confirms it; on or off: current evidence names a cause the remux leaves
	RefuseReportOutdated     = "report_outdated"      // the report's file size is not the size file analysis read
	RefusePlayerSetting      = "player_setting"       // a streaming limit stops the file and no fix is offered beside it
	explainPlayerSetting     = "the file's bitrate is over a streaming limit and nothing else was found in it; the file needs no fix — raise the app's " +
		"maximum bitrate (or set it to maximum or auto), or, for connections from outside the home, the server's internet streaming limit " +
		"(for the user or the whole server), and play it again"
	explainCapWait = "the media server stopped at a streaming limit and checked nothing else, so nothing confirms a fix yet — raise the limit, " +
		"play the film again, and ask for the fix from a new report"
	fixRequestShape = "body must be JSON with either report_id or source_ids (a path is never accepted)"
	// agentLossyOff starts the reason an agent's approval of loss is refused.
	agentLossyOff = "an agent token may approve loss only while a person allows it (Settings → Agents & access: " +
		"agent_may_approve_lossy); a person approves this file in the web page. "
)

// lossyReason says what a lossy fix of an analysed file gives up.
func lossyReason(a analysis.Record) string {
	if a.Reason != "" {
		return a.Reason
	}
	return "the enhancement layer is full (FEL): it carries picture data that profile 8.1 cannot keep"
}

// clientName is how the calling client names itself (header X-DPD-Client:
// web, cli, mcp); anything else reads as "api". It only labels an approval.
func clientName(r *http.Request) string {
	switch c := r.Header.Get("X-DPD-Client"); c {
	case "web", "cli", "mcp":
		return c
	}
	return "api"
}

func (s *Server) fixStatus() fixqueue.Status {
	if s.cfg.Fixes == nil {
		return fixqueue.Status{Off: []fixqueue.OffReason{{Code: OffNotConfigured, Reason: "this server runs without fixes"}}}
	}
	return s.cfg.Fixes.Status()
}

// writesEnabled: the fix worker runs and may write a copy next to an
// original, or in its place in a library whose owner chose replace.
func (s *Server) writesEnabled() bool { return s.cfg.Fixes != nil && s.fixStatus().On }

// fixable says which remedy file analysis allows for the file and returns
// that analysis: the fix worker refuses the file if it no longer matches it.
// The analysis must be of the kind the file's finding asks for, so a profile 7
// analysis never stands in for an HDR10+ one or the other way round. A full
// enhancement layer gives the lossy remedy, which the caller queues only with
// a person's approval of that file (spec §3.3, decision D8).
func (s *Server) fixable(x diagnose.Result) (a analysis.Record, remedy string, why string) {
	a, ok := s.analysedFor(x)
	remedy, why = remedyOf(x, a, ok)
	return a, remedy, why
}

// fixableIn is fixable for a row of report rep, with the report checked
// against the analysis first. An analysis that is not done for this file
// keeps its own refusal ("analyse it first"): the size check needs an
// analysis that still matches the file on disk. code is "" when the file is
// fixable, else RefuseReportOutdated or RefuseNotLossless.
func (s *Server) fixableIn(rep *Report, x diagnose.Result) (a analysis.Record, remedy, code, why string) {
	a, ok := s.analysedFor(x)
	if ok {
		if why := reportOutdated(rep.CreatedAt, x.File, a); why != "" {
			return a, "", RefuseReportOutdated, why
		}
	}
	if remedy, why = remedyOf(x, a, ok); remedy == "" {
		return a, "", RefuseNotLossless, why
	}
	return a, remedy, "", ""
}

// remedyOf is fixable's answer for the analysis a (ok: analysedFor found one).
func remedyOf(x diagnose.Result, a analysis.Record, ok bool) (remedy string, why string) {
	kind := diagnose.AnalysisKind(x)
	switch {
	case !ok:
		return "", "file analysis has not read this file yet; analyse it first"
	case a.Size <= 0 || a.ModTime.IsZero():
	case kind == diagnose.AnalysisHDR10Plus:
		if a.HDR10Plus > 0 {
			return fixqueue.RemedyHDR10PlusToHDR10, ""
		}
		return "", "file analysis found no HDR10+ dynamic metadata in this file's video stream; there is nothing to remove"
	case kind == diagnose.AnalysisRemux:
		if a.RemuxRefusal == "" {
			return fixqueue.RemedyRemuxToMKV, ""
		}
		return "", "file analysis found this file cannot be remuxed provably: " + a.RemuxRefusal
	case kind == diagnose.AnalysisAudio:
		if a.AudioRefusal == "" {
			return fixqueue.RemedyAddEAC3Track, ""
		}
		return "", "file analysis found that a compatible audio track cannot be added to this file provably: " + a.AudioRefusal
	case kind == diagnose.AnalysisSubtitle:
		if a.SubtitleRefusal == "" {
			return fixqueue.RemedySRTSidecar, ""
		}
		return "", "file analysis found that an SRT subtitle file cannot be made from this file provably: " + a.SubtitleRefusal
	case a.Loss == dovi.LossNone:
		return fixqueue.RemedyP7MELToP81, ""
	case a.Loss == dovi.LossPicture:
		return fixqueue.RemedyP7FELToP81, ""
	}
	return "", "file analysis could not tell whether converting this file is lossless"
}

// analysedFor is the finished file analysis a fix of the result may rest on:
// of the kind its finding asks for (an SRT sidecar's, about the same track),
// of the same media-server path. ok is
// false when there is none (not read yet, read under another path, failed).
func (s *Server) analysedFor(x diagnose.Result) (a analysis.Record, ok bool) {
	f, kind := x.File, diagnose.AnalysisKind(x)
	if s.cfg.Analysis == nil || f.SourceID == "" || kind == "" {
		return a, false
	}
	got, found, err := s.cfg.Analysis.Result(f.SourceID)
	return got, err == nil && found && got.ServerPath == f.Path && got.State == analysis.StateDone &&
		analysis.KindOf(got) == kind && (kind != diagnose.AnalysisSubtitle || diagnose.SameTrack(got.SubtitleTrack, diagnose.FixTrack(x)))
}

// Why a fix is refused when the report's file size is not the size file
// analysis read. An analysis that reaches the size check still matches the
// file on disk (Analyser.Result answers only while the file is the one it
// read; a file changed since gets "analyse it first" instead), so the
// report is the side that differs, and the remedy depends on its age.
const (
	// explainReportOutdated: the analysis is newer than the report: either
	// the file changed after the report (a new report reads it again) or the
	// media server's size is stale (the new report is then newer than the
	// analysis and gets explainServerBehind).
	explainReportOutdated = "this report gives the file another size than file analysis read after the report " +
		"was made; make a new report and ask for the fix from it (if the sizes still differ, let the media " +
		"server refresh this item first)"
	// explainServerBehind: the report is newer than the analysis, yet the
	// file on disk is still the one analysed, so the media server listed a
	// size the file no longer has. A new report alone, or analysing again,
	// gives the same answer until the media server reads the file again.
	explainServerBehind = "this report gives the file another size than the file on disk, which file analysis read " +
		"before the report was made: the media server has not read the file again since it changed. Let the " +
		"media server refresh this item (or scan the library), then make a new report and ask for the fix from it"
	// explainSizesDiffer: the order of the report and the analysis is not
	// known.
	explainSizesDiffer = "this report gives the file another size than file analysis read; make a new report and " +
		"ask for the fix from it, and if the sizes still differ, let the media server refresh this item first"
)

// reportOutdated says why the report row f, from a report made at made, is
// not about the file analysis a read, or "" when nothing shows it. The row
// and the analysis both know the file's size and the sizes differ, so the
// report's evidence (how the file played, what the media server answered)
// was about another file than the one a fix would copy. An unknown size on
// either side proves nothing. a must be an analysis analysedFor accepted.
func reportOutdated(made time.Time, f diagnose.File, a analysis.Record) string {
	if f.Size <= 0 || a.Size <= 0 || f.Size == a.Size {
		return ""
	}
	analysed := a.FinishedAt
	if analysed.IsZero() {
		analysed = a.StartedAt
	}
	switch {
	case made.IsZero() || analysed.IsZero():
		return explainSizesDiffer
	case analysed.After(made):
		return explainReportOutdated
	}
	return explainServerBehind
}

// explainNotCurrent is why a fix the report offered is refused now.
const explainNotCurrent = "Nothing current confirms this problem any more: neither Jellyfin's answer under the player's " +
	"current app version, device report and server version, nor a playback under the app version now in use. " +
	"Make a new report and ask for the fix from it."

// explainPlayedDirectly is why a fix the report offered is refused now with
// forecasts off: the file has played directly under the player's current app
// version. No date is compared with the report's: any such playback refuses.
const explainPlayedDirectly = "This file has played directly on this device under the app version now in use, " +
	"so nothing is changed."

// storeError marks a failure of the local database, as opposed to one of the
// media server, so the API can name the right one.
type storeError struct{ error }

func (e storeError) Unwrap() error { return e.error }

// fixEvidence is what is known at the moment a fix is asked for about the
// players a report's profile is about. With forecasts off it holds no
// forecasts: the remux's single-cause check (otherCause) and the check for a
// direct playback under a player's current app (playedDirectly) run all the
// same.
type fixEvidence struct {
	forecasts []diagnose.Forecast // under the players' current keys
	players   []players.Player
	obs       []diagnose.Observation
	// heard is the playback a report for this profile and device takes as
	// evidence (Server.observedFor), forecasts on or off.
	heard []diagnose.Observation
}

// currentEvidence reads the evidence a fix request is checked against. The
// tier a report saved may rest on an app version or a device report that has
// since changed. Only the players a report for device dev (nil = none) hears
// speak, by the playersHeard rule the report itself follows.
func (s *Server) currentEvidence(ctx context.Context, prof diagnose.Profile, dev *store.Device) (*fixEvidence, error) {
	reported, err := s.observedFor(prof, dev)
	if err != nil {
		return nil, storeError{err}
	}
	var fc []diagnose.Forecast
	if s.forecastsApply() {
		if fc, err = s.reportForecasts(ctx, prof, dev); err != nil {
			return nil, err
		}
	}
	ps, err := s.playerList()
	if err != nil {
		return nil, storeError{err}
	}
	obs, err := s.allObservations()
	if err != nil {
		return nil, storeError{err}
	}
	heard, err := s.playersHeard(dev)
	if err != nil {
		return nil, storeError{err}
	}
	ev := &fixEvidence{forecasts: fc, obs: obs, heard: reported}
	for _, p := range ps {
		if heard(p.ID) && playerIsAbout(p, prof) {
			ev.players = append(ev.players, p)
		}
	}
	return ev, nil
}

// supports: an answer under a current key, or a playback of the file under a
// player's current app version, says the file does not play directly, and
// neither says it plays directly. Only an answer has to name the cause the fix
// removes; the newest playback of each delivery method counts
// (diagnose.NewestPerMethod), and one naming only the streaming limit neither
// confirms nor contradicts the fix: it says nothing about the file. A direct and a non-direct playback under the
// same app version disagree, and two sources that disagree never lead to a
// change, so the fix is not supported then either. A fix that must be the
// only one needed (the remux) is not supported by anything while the evidence
// names a cause it leaves in place (otherCause).
func (e *fixEvidence) supports(code string, f diagnose.File) bool {
	if e == nil || e.otherCause(code, f) {
		return false
	}
	plays, ok := diagnose.ForecastsOn(code, f, e.forecasts)
	for _, o := range diagnose.NewestPerMethod(e.currentPlays(f)) {
		switch {
		case strings.EqualFold(o.Method, "DirectPlay"):
			plays = true
		case diagnose.BitrateOnly(o.Reasons):
			// Over the streaming limit the server checks nothing else: such
			// a playback neither confirms nor contradicts the fix.
		default:
			ok = true
		}
	}
	return ok && !plays
}

// playedDirectly: a playback of f under the current app version of a player
// the report hears about its profile was direct. With forecasts off this is
// the one check of the report against playback seen after it. It is about the
// whole file; the one fix it does not stop is butForTrack's.
func (e *fixEvidence) playedDirectly(f diagnose.File) bool {
	if e == nil {
		return false
	}
	for _, o := range e.currentPlays(f) {
		if strings.EqualFold(o.Method, "DirectPlay") {
			return true
		}
	}
	return false
}

// butForTrack: f plays directly on the app versions now in use but for the
// subtitle track finding fd names, by the rule the report follows
// (diagnose.SubtitleExplained over the current playback): a conversion was set
// apart for that very track. Then no direct playback contradicts the sidecar,
// which is for that track alone. Neither does an answer that the file plays:
// the question names no subtitle track, and what was seen outranks it.
func (e *fixEvidence) butForTrack(fd diagnose.Finding, f diagnose.File) bool {
	if e == nil || fd.Code != diagnose.FindingSubtitleBurnIn || fd.SubtitleTrack == nil {
		return false
	}
	_, bySub := diagnose.SubtitleExplained(f, e.currentPlays(f))
	return slices.ContainsFunc(bySub, func(o diagnose.Observation) bool {
		return *o.SubtitleIndex == fd.SubtitleTrack.Index // SubtitleExplained sets apart only a named track
	})
}

// currentPlays is the playback of f under the current app version of a
// player the report hears about its profile: every subtitle selection and set
// of reasons, for the subtitle rule (butForTrack). The checks that weigh a
// conversion's reasons read the newest of each delivery method
// (diagnose.NewestPerMethod).
func (e *fixEvidence) currentPlays(f diagnose.File) []diagnose.Observation {
	var out []diagnose.Observation
	for _, p := range e.players {
		if p.ClientVersion == "" {
			continue
		}
		for _, o := range e.obs {
			if o.ItemID == f.ItemID && o.SourceID == f.SourceID && o.ClientVersion == p.ClientVersion &&
				players.ID(o.DeviceID, o.Client) == p.ID {
				out = append(out, o)
			}
		}
	}
	return out
}

// otherCause: an answer under a current key, the playback a report takes, or
// a playback under a player's current app version names a cause the fix of
// this finding leaves in place where it must be the only one needed
// (diagnose.OtherCause, the remux's single-cause rule).
func (e *fixEvidence) otherCause(code string, f diagnose.File) bool {
	if e == nil {
		return false
	}
	if diagnose.OtherCause(code, f, e.forecasts, e.heard) {
		return true
	}
	for _, o := range diagnose.NewestPerMethod(e.currentPlays(f)) {
		if diagnose.OtherCause(code, f, nil, []diagnose.Observation{o}) {
			return true
		}
	}
	return false
}

// explainOtherCause is why a remux the report offered is refused now.
const explainOtherCause = "The media server now names another reason this file does not play directly, in its answer " +
	"or when the file was played, so moving the streams into another container alone would not help. Make a new report to see it."

// explainAudioOtherCause is why an added track the report offered is
// refused now.
const explainAudioOtherCause = "The media server now names another reason this file does not play directly, in its answer " +
	"or when the file was played, so adding a compatible audio track alone would not help. Make a new report to see it."

// otherCauseWords is why the fix of a finding of code, which must be the only
// fix needed, is refused now.
func otherCauseWords(code string) string {
	if code == diagnose.FindingAudioCodec {
		return explainAudioOtherCause
	}
	return explainOtherCause
}

// lacksEvidence says why a file is not changed, "" when it may be; the rule
// is the same for every fix (profile 7, HDR10+, remux, added track). The
// remux and the added track, each of which must be the only fix needed, are
// refused while current evidence names another cause, forecasts on or off.
// With forecasts off, a file that has played directly under a player's
// current app version is not changed. With forecasts on, a file only the
// general rules find at fault is not changed; the report says so too, but a
// file analysed after the report was made still has the remedy "needs
// analysis" there. Nor is one whose evidence is no longer current: the app
// may have been upgraded since the report. The one exception, forecasts on or
// off, is a subtitle finding that names its track while the file plays
// directly but for that track (butForTrack): the subtitle format is the sole
// reason of the conversion, the track it names is ASS/SSA inside the film, and
// every direct playback under each player's current app version is known to have had another track,
// a separate file or no subtitles on. A direct playback whose subtitles are
// not known refuses the fix as before.
func (s *Server) lacksEvidence(x diagnose.Result, ev *fixEvidence) string {
	if x.Verdict != diagnose.NoDirectPlay {
		return ""
	}
	for _, f := range x.Findings {
		// A report-only finding (a container finding beside another blocker,
		// say) has no fix to check, nor has one that observed playback withdrew;
		// the finding that does comes later.
		if !diagnose.FixFinding(f, x.File) || f.Remedy == diagnose.RemedyReportOnly || f.Remedy == diagnose.RemedyNone {
			continue
		}
		switch {
		case f.Action != "" && ev.otherCause(f.Code, x.File):
			return otherCauseWords(f.Code)
		case !s.forecastsApply():
			if ev.playedDirectly(x.File) && !ev.butForTrack(f, x.File) {
				return explainPlayedDirectly
			}
		case diagnose.StaticOnly(x):
			return diagnose.ExplainStaticOnly
		case f.Action == "":
			// A current answer already turned it into advice: there is no fix
			// to ask for, and queueFixes refuses it as not_lossless.
		case !ev.supports(f.Code, x.File) && !ev.butForTrack(f, x.File):
			return explainNotCurrent
		}
		return ""
	}
	return ""
}

// fixCandidate is a file of a report a fix may be asked for, with the
// remedy, the file as analysis read it and its media-server facts in Target.
// Loss says what a lossy remedy gives up and Adds what an additive one adds;
// both are "" for a lossless one.
type fixCandidate struct {
	Target fixqueue.Target
	Loss   string
	Adds   string
	// Choice is the server's choice for the file with this fix taken
	// (diagnose.ChooseFix over its report row); a plan item carries its
	// alternative and what still stops direct play.
	Choice diagnose.Choice
}

// NeedsApproval: the candidate's remedy runs only with a person's approval
// of the file (a lossy one).
func (c fixCandidate) NeedsApproval() bool { return fixqueue.NeedsApproval(c.Target.Remedy) }

// addsWords is what the added track of the file of x will be, from the
// media server's view of its judged track.
func addsWords(x diagnose.Result) string {
	a, _ := diagnose.JudgedAudio(x.File)
	return fix.AddedTrackWords(a.Codec, a.Channels)
}

// srtLoss is what a person approves for the SRT sidecar of the file of x: what
// is lost, and the track it is made from when the finding names one (the
// playback had it on, or a person picked it).
func srtLoss(x diagnose.Result) string {
	if diagnose.FixTrack(x) != nil {
		if t, ok := diagnose.FixSubtitle(x); ok {
			return fix.SRTLoss + "; the SRT is made from the subtitle track " + diagnose.SubtitleWords(t)
		}
	}
	return fix.SRTLoss
}

// fixCandidates is what a fix request for files of rep may ask for, the one
// rule both the direct fix queue and plans follow. With no sourceIDs it is
// the report's fixable rows; a lossy one comes back only when reportLossy is
// set (a plan holds it pending; the direct queue never approves loss for a
// whole report). Named files that cannot be fixed come back refused, with the
// reason; report rows that cannot be fixed are skipped. The targets carry the
// grouping forecast. A storeError is the local database's; any other error is
// the media server's.
func (s *Server) fixCandidates(ctx context.Context, rep *Report, sourceIDs []string, reportLossy bool) ([]fixCandidate, []fixqueue.Refused, error) {
	refused := []fixqueue.Refused{}
	ready, err := s.copyTargets(rep.Profile)
	if err != nil {
		return nil, refused, storeError{err}
	}
	dev, err := s.reportDevice(rep)
	if err != nil {
		return nil, refused, storeError{err}
	}
	ev, err := s.currentEvidence(ctx, rep.Profile, dev)
	if err != nil {
		return nil, refused, err
	}
	var cands []fixCandidate
	consider := func(x diagnose.Result, named bool) {
		if x.File.SourceID == "" {
			refused = append(refused, fixqueue.Refused{Title: x.File.Title, Code: RefuseNoSourceID,
				Reason: "the media server gave this file no source id"})
			return
		}
		a, remedy, code, why := s.fixableIn(rep, x)
		if code != "" {
			if named {
				refused = append(refused, fixqueue.Refused{SourceID: x.File.SourceID, Title: x.File.Title,
					Code: code, Reason: why})
			}
			return
		}
		if fixqueue.NeedsApproval(remedy) && !named && !reportLossy {
			return
		}
		if why := copyFormatProblemFor(x.File, remedy, ready); why != "" {
			refused = append(refused, fixqueue.Refused{SourceID: x.File.SourceID, Title: x.File.Title,
				Code: RefuseCopyFormat, Reason: why})
			return
		}
		c := fixCandidate{Target: fixqueue.Target{SourceID: x.File.SourceID, ItemID: x.File.ItemID,
			Title: x.File.Title, Kind: x.File.Kind, ServerPath: x.File.Path, Remedy: remedy,
			AnalysedSize: a.Size, AnalysedModTime: a.ModTime}, Choice: diagnose.ChooseFix(x)}
		switch {
		case remedy == fixqueue.RemedySRTSidecar:
			c.Loss, c.Target.SubtitleTrack = srtLoss(x), diagnose.FixTrack(x)
		case fixqueue.Lossy(remedy):
			c.Loss = lossyReason(a)
		case fixqueue.Additive(remedy):
			c.Adds = addsWords(x)
		}
		cands = append(cands, c)
	}
	if len(sourceIDs) == 0 {
		for _, x := range rep.Results {
			if diagnose.NeedsAnalysis(x) && s.lacksEvidence(x, ev) == "" {
				consider(x, false)
			}
		}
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
			why := ""
			if ok {
				why = s.lacksEvidence(x, ev)
			}
			switch {
			case !ok:
				refused = append(refused, fixqueue.Refused{SourceID: id, Code: RefuseNotInReport,
					Reason: "not a file of the latest report"})
			case diagnose.HasBitrateCap(x) && !diagnose.NeedsAnalysis(x) && !diagnose.HasFix(x):
				why := explainPlayerSetting
				if !diagnose.OnlyBitrateCap(x) {
					why = explainCapWait
				}
				refused = append(refused, fixqueue.Refused{SourceID: id, Title: x.File.Title, Code: RefusePlayerSetting, Reason: why})
			case why != "":
				refused = append(refused, fixqueue.Refused{SourceID: id, Title: x.File.Title, Code: RefuseNeedsEvidence,
					Reason: why})
			case !diagnose.NeedsAnalysis(x):
				code, why := s.heldBack(x, RefuseNotLossless)
				if code == "" {
					code, why = RefuseNotLossless, "this file has no finding this version can fix (Dolby Vision profile 7, "+
						"while each fix is on: HDR10+ on a player that plays HDR10, a file type this device does not play when every stream is one it plays, "+
						"in a library approved for it, a Matroska file whose only problem is a DTS or TrueHD track, "+
						"or a styled ASS/SSA subtitle track the device shows only by burning it into the video)"
				}
				refused = append(refused, fixqueue.Refused{SourceID: id, Title: x.File.Title, Code: code, Reason: why})
			default:
				consider(x, true)
			}
		}
	}
	targets := make([]fixqueue.Target, len(cands))
	for i := range cands {
		targets[i] = cands[i].Target
	}
	s.attachForecasts(ctx, rep.Results, targets)
	for i := range cands {
		cands[i].Target = targets[i]
	}
	return cands, refused, nil
}

// queueFixes queues fixes for files of a report: every remedy that is on (the
// worker refuses any other and says why). The one-time lossless consent must
// be given (spec §3.3). A lossy fix is queued only for files named by source
// id with approve_lossy: a report-wide request never approves loss. An added
// audio track is queued like a lossless fix, in a library approved for it.
func (s *Server) queueFixes(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Fixes == nil {
		writeErr(w, 503, "fixes_unavailable", "this server runs without fixes")
		return
	}
	var req struct {
		ReportID     string   `json:"report_id"`
		SourceIDs    []string `json:"source_ids"`
		ApproveLossy bool     `json:"approve_lossy"`
		ApprovalNote string   `json:"approval_note"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || (req.ReportID != "") == (len(req.SourceIDs) > 0) {
		writeErr(w, 400, "bad_request", fixRequestShape)
		return
	}
	if req.ApproveLossy && req.ReportID != "" {
		writeErr(w, 400, "bad_request", "approve_lossy needs the files named by source_ids: a whole report is never approved for loss")
		return
	}
	if utf8.RuneCountInString(req.ApprovalNote) > 500 || (req.ApprovalNote != "" && !req.ApproveLossy) {
		writeErr(w, 400, "bad_request", "approval_note goes with approve_lossy and is at most 500 characters")
		return
	}
	if st := s.cfg.Fixes.Status(); !st.On {
		var why []string
		for _, o := range st.Off {
			why = append(why, o.Reason)
		}
		writeJSON(w, 409, map[string]any{"error": "fixes_off", "message": "fixes are off: " + strings.Join(why, "; "),
			"off_reasons": st.Off})
		return
	}
	ws, _, err := s.WorkSettings()
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	if !ws.LosslessConsent.Granted {
		writeErr(w, 409, "consent_required",
			"lossless fixes need the one-time consent first: Settings → Schedule & storage → allow lossless fixes")
		return
	}
	if err := s.FixGate(r.Context()); err != nil {
		writeErr(w, 409, RefuseServerVersionUntested, err.Error())
		return
	}
	rep, code, msg := s.reportFor(req.ReportID)
	if rep == nil {
		writeErr(w, code, "not_found", msg)
		return
	}

	cands, refused, err := s.fixCandidates(r.Context(), rep, req.SourceIDs, false)
	var se storeError
	switch {
	case errors.As(err, &se):
		writeErr(w, 500, "store_error", err.Error())
		return
	case err != nil:
		writeErr(w, 502, "media_server_error", err.Error())
		return
	}

	// An agent token approves loss only while a person allows it (work
	// settings); its client label plays no part in this.
	mayApprove := req.ApproveLossy && (!callerOf(r).is(roleAgent) || ws.AgentMayApproveLossy)
	agentLossyRefused := false // an agent asked to approve loss while the owner's switch is off
	var targets []fixqueue.Target
	approvedAt := s.now()
	for _, c := range cands {
		t := c.Target
		t.DeviceID = rep.DeviceID // "Something was wrong" on its copy knows the device
		if c.NeedsApproval() {
			if !mayApprove {
				why := c.Loss
				if req.ApproveLossy {
					why = agentLossyOff + why
					agentLossyRefused = true
				}
				refused = append(refused, fixqueue.Refused{SourceID: t.SourceID, Title: t.Title,
					Code: RefuseLossyNeedsApproval, Reason: why})
				continue
			}
			t.Approval = &fixqueue.Approval{At: approvedAt, Loss: c.Loss,
				Client: clientName(r), Note: req.ApprovalNote}
		}
		targets = append(targets, t)
	}
	res, err := s.cfg.Fixes.Enqueue(targets)
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	res.Refused = append(refused, res.Refused...)
	if agentLossyRefused {
		// The journal names the refused approval; the row reads refused only
		// when nothing at all was queued by this request.
		auditRefusal(w, RefuseLossyNeedsApproval, res.Queued == 0)
	}
	writeJSON(w, 200, struct {
		ReportID string `json:"report_id"`
		fixqueue.EnqueueResult
	}{rep.ID, res})
}

// listFixes is the fix list. It carries the kept totals because Home, which
// reads this list for its verdict block, shows the published copies' bytes
// beside the originals' line; GET /purge carries the same totals for the
// purge card.
func (s *Server) listFixes(w http.ResponseWriter, r *http.Request) {
	recs := []fixqueue.Record{}
	var totals fixqueue.KeptTotals
	if s.cfg.Fixes != nil {
		got, err := s.cfg.Fixes.Records()
		if err != nil {
			writeErr(w, 500, "store_error", err.Error())
			return
		}
		recs = append(recs, got...)
		if totals, err = s.cfg.Fixes.KeptTotals(); err != nil {
			writeErr(w, 500, "store_error", err.Error())
			return
		}
	}
	counts := map[string]int{}
	for _, st := range []fixqueue.State{fixqueue.StateQueued, fixqueue.StateRunning, fixqueue.StateDone, fixqueue.StateFailed,
		fixqueue.StateRefused, fixqueue.StateUndone, fixqueue.StateCancelled} {
		counts[string(st)] = 0
	}
	awaiting := 0
	for _, x := range recs {
		counts[string(x.State)]++
		if x.AwaitsCanaryAnswer() {
			awaiting++
		}
	}
	views, err := s.fixViews(recs)
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"worker": s.fixStatus(), "counts": counts, "awaiting_confirmation": awaiting,
		"totals": totals, "fixes": views})
}

// confirmFix records a person's "it played right" about a test copy (spec
// §2.9). A test of a kind passes only when the server saw the copy play
// directly on the plan's device: then the kind is remembered as confirmed, a
// release decision opens for its held films (they do not run by this answer)
// and the canary decision is resolved played_right; otherwise nothing is
// remembered and the answer is 409 not_confirmed. An SRT sidecar's test
// passes on the person's yes, whatever the server saw: it has no copy to be
// seen playing. A whole-plan or direct-queue canary passes on the answer, and
// the rest of its batch may run.
func (s *Server) confirmFix(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Fixes == nil {
		writeErr(w, 503, "fixes_unavailable", "this server runs without fixes")
		return
	}
	var rec fixqueue.Record
	var err error
	if s.cfg.Plans != nil {
		rec, err = s.cfg.Plans.ConfirmCanary(r.PathValue("id"), s.actor(r))
	} else {
		rec, err = s.cfg.Fixes.Confirm(r.PathValue("id"))
	}
	switch {
	case errors.Is(err, fixqueue.ErrNotFound):
		writeErr(w, 404, "not_found", "no such fix")
	case errors.Is(err, fixqueue.ErrNotCanary):
		writeErr(w, 409, "not_awaiting_confirmation", err.Error())
	case errors.Is(err, plans.ErrNotConfirmed):
		s.planError(w, err, "")
	case err != nil:
		writeErr(w, 500, "store_error", err.Error())
	default:
		writeJSON(w, 200, rec)
	}
}

// rejectFix records that a person saw a batch's first copy fail to play
// directly (the canary stop): only that canary fails and its own batch is
// cancelled. The copy stays in the library until undone. With plans kept, a
// test of a kind holds that kind on the plan's device (its unstarted films
// in every open plan of the device wait) and opens a wrong decision, whose id
// comes back as wrong_decision; any other canary's plan ends and a
// regression decision offers the undo (regression_decision).
func (s *Server) rejectFix(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Fixes == nil {
		writeErr(w, 503, "fixes_unavailable", "this server runs without fixes")
		return
	}
	id := r.PathValue("id")
	var rec fixqueue.Record
	var n int
	var err error
	if s.cfg.Plans != nil {
		rec, n, err = s.cfg.Plans.RejectCanary(id, s.actor(r))
	} else {
		rec, n, err = s.cfg.Fixes.Reject(id)
	}
	switch {
	case errors.Is(err, fixqueue.ErrNotFound):
		writeErr(w, 404, "not_found", "no such fix")
		return
	case errors.Is(err, fixqueue.ErrNotCanary):
		writeErr(w, 409, "not_awaiting_confirmation", err.Error())
		return
	case err != nil:
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	out := map[string]any{"fix": rec, "cancelled": n}
	if s.cfg.Plans != nil {
		for kind, key := range map[string]string{plans.KindRegression: "regression_decision", plans.KindWrong: "wrong_decision"} {
			if ds, err := s.cfg.Plans.Decisions(plans.DecisionFilter{State: store.DecisionOpen, Kind: kind,
				FixID: rec.ID, Limit: 1}); err == nil && len(ds) > 0 {
				out[key] = ds[0].ID
			}
		}
	}
	writeJSON(w, 200, out)
}

// undoFix takes the copy of one finished fix out of the
// library's view at once: the copy gets a hidden name (on a root without a
// no-replace rename, the link-only exception unlinks its visible name while a
// hidden second name keeps the data), an original it had replaced gets its
// name back, and the copy stays under a hidden name until the retention purge. It is a rename, not a conversion,
// so it does not wait for the work window or an idle server. One fix per
// call: there is no undo of a whole library.
func (s *Server) undoFix(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Fixes == nil {
		writeErr(w, 503, "fixes_unavailable", "this server runs without fixes")
		return
	}
	rec, u, err := s.undoAs(r, r.PathValue("id"))
	refusal := func(code int, name string) {
		body := map[string]any{"error": name, "message": err.Error()}
		if u.JobID != "" {
			body["message"], body["undo"] = undoMessage(u, err), u
		}
		writeJSON(w, code, body)
	}
	switch {
	case err == nil:
		writeJSON(w, 202, map[string]any{"undo": u, "fix": rec})
	case errors.Is(err, errAgentUndoOff):
		writeErr(w, 403, "agent_undo_off",
			"an agent token may undo a fix only while a person allows it (Settings → Agents & access: agent_may_undo)")
	case errors.Is(err, fixqueue.ErrNotFound):
		writeErr(w, 404, "not_found", "no such fix")
	case errors.Is(err, fixqueue.ErrAgentUndoLimit):
		writeErr(w, 403, "agent_undo_limit", err.Error()+"; a person undoes more in the web page or with playdocarr fix undo")
	case errors.Is(err, fixqueue.ErrNotUndoable):
		writeErr(w, 409, "not_undoable", err.Error())
	case errors.Is(err, fixqueue.ErrBusy):
		writeErr(w, 409, "busy", err.Error())
	case errors.Is(err, fixqueue.ErrUndoOff):
		writeErr(w, 409, "fixes_off", err.Error())
	case errors.Is(err, fixqueue.ErrStore):
		refusal(500, "store_error")
	case errors.Is(err, swap.ErrNoReplaceUnavailable), errors.Is(err, swap.ErrConflict):
		refusal(409, "refused")
	default:
		refusal(500, "undo_failed")
	}
}

// errAgentUndoOff: the caller is an agent and the owner's agent_may_undo
// switch is off.
var errAgentUndoOff = errors.New("an agent may undo a fix only while a person allows it")

// undoAs undoes one fix for the caller of r, the one rule both undo routes
// follow: an agent only while the owner's switch is on, held to its limit
// (as is anything that came through the MCP bridge); with plans kept the
// undo goes through them, so a regression decision about the fix is
// answered. The fix worker must be set.
func (s *Server) undoAs(r *http.Request, id string) (fixqueue.Record, swap.Record, error) {
	agent := callerOf(r).is(roleAgent)
	if agent {
		ws, _, err := s.WorkSettings()
		if err != nil {
			return fixqueue.Record{}, swap.Record{}, fmt.Errorf("%w: %v", fixqueue.ErrStore, err)
		}
		if !ws.AgentMayUndo {
			return fixqueue.Record{}, swap.Record{}, errAgentUndoOff
		}
	}
	if s.cfg.Plans != nil {
		return s.cfg.Plans.Undo(id, s.actor(r))
	}
	return s.cfg.Fixes.UndoAs(id, agent || clientName(r) == "mcp")
}

// undoMessage is what a person reads about an undo that did not finish: the
// journal's note says what was found and which file may be removed by hand.
func undoMessage(u swap.Record, err error) string {
	if u.Note != "" && (u.State == swap.StateRefused || u.State == swap.StateConflict) {
		return u.Note
	}
	return err.Error()
}

func (s *Server) clearFixQueue(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Fixes == nil {
		writeErr(w, 503, "fixes_unavailable", "this server runs without fixes")
		return
	}
	// First, so that a yes does not queue the next film meanwhile.
	if err := s.pauseAnswer(); err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	n, err := s.cfg.Fixes.Stop()
	if err != nil {
		writeErr(w, 500, "store_error", err.Error())
		return
	}
	// The Stop ends every open plan too: nothing of a stopped plan may be
	// approved or queued afterwards.
	if s.cfg.Plans != nil {
		if err := s.cfg.Plans.StopAll(s.actor(r)); err != nil {
			writeErr(w, 500, "store_error", err.Error())
			return
		}
	}
	s.wakeAnswer()
	writeJSON(w, 200, map[string]any{"dropped": n})
}

// healthFixes is the unauthenticated view: on or off and the reason codes.
func (s *Server) healthFixes() map[string]any {
	st := s.fixStatus()
	off := []string{}
	for _, o := range st.Off {
		off = append(off, o.Code)
	}
	// Codes only, like off: the sentences are behind the token (GET /fixes).
	remOff := []map[string]string{}
	for _, o := range st.RemediesOff {
		remOff = append(remOff, map[string]string{"remedy": o.Remedy, "code": o.Code})
	}
	return map[string]any{"on": st.On, "off": off, "remedies_off": remOff,
		// What this version may do to an original, so that the page never says
		// more or less than that.
		"replace_enabled": replaceEnabled(), "held_purge_enabled": purge.HeldOriginalPurgeOn()}
}
