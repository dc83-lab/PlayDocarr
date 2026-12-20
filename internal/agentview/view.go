package agentview

import (
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// A file's analysis as an agent sees it.
const (
	AnalysisNotNeeded = "not_needed" // the file's remedy does not depend on file analysis
	AnalysisNeeded    = "needed"     // it does, and none is queued yet; propose_plan queues it
	AnalysisQueued    = "queued"
	AnalysisRunning   = "running"
	AnalysisDone      = "done"
	AnalysisFailed    = "failed" // the analysis ended without a result, or the file may not be read here
)

// AnalysisState maps the analysis queue's state of a file ("" when it has
// none) to the agent's word. needed says whether the file's remedy depends on
// file analysis; it matters only while nothing is queued.
func AnalysisState(state string, needed bool) string {
	switch state {
	case "":
		if needed {
			return AnalysisNeeded
		}
		return AnalysisNotNeeded
	case "queued":
		return AnalysisQueued
	case "running":
		return AnalysisRunning
	case "done":
		return AnalysisDone
	case "failed", "refused":
		return AnalysisFailed
	}
	return Other
}

// NeedsAnalysis says whether a result's fix depends on file analysis: the
// same rule propose_plan and the fix gate use (diagnose.NeedsAnalysis), so a
// file the agent sees as not_needed is never queued for analysis.
func NeedsAnalysis(r diagnose.Result) bool { return diagnose.NeedsAnalysis(r) }

// FileRow is one file of a diagnose page. FileID is the media server's
// source id of the file, the id every other operation takes.
type FileRow struct {
	FileID         string   `json:"file_id"`
	UntrustedTitle string   `json:"untrusted_title"`
	Verdict        string   `json:"verdict"`
	Findings       []string `json:"findings"`
	Remedies       []string `json:"remedies"`
	Analysis       string   `json:"analysis"`
}

// Row projects one report result. analysis is the file's analysis state as
// AnalysisState gives it.
func Row(r diagnose.Result, analysis string) FileRow {
	row := FileRow{FileID: r.File.SourceID, UntrustedTitle: Untrusted(r.File.Title), Verdict: Code(string(r.Verdict)),
		Findings: []string{}, Remedies: []string{}, Analysis: analysis}
	seen := map[string]bool{}
	for _, f := range r.Findings {
		row.Findings = append(row.Findings, Code(f.Code))
		if rem := Code(f.Remedy); rem != "" && !seen[rem] {
			seen[rem] = true
			row.Remedies = append(row.Remedies, rem)
		}
	}
	return row
}

// File is one file's findings and evidence for get_file.
type File struct {
	FileID         string    `json:"file_id"`
	ItemID         string    `json:"item_id,omitempty"`
	UntrustedTitle string    `json:"untrusted_title"`
	Kind           string    `json:"kind,omitempty"`
	Container      string    `json:"container,omitempty"`
	Size           int64     `json:"size"`
	Video          *Video    `json:"video,omitempty"`
	Audio          []Audio   `json:"audio"`
	Verdict        string    `json:"verdict"`
	Findings       []Finding `json:"findings"`
	Evidence       *Evidence `json:"evidence,omitempty"`
	ProfileID      string    `json:"profile_id,omitempty"`
	ProfileTier    int       `json:"profile_tier,omitempty"`
	Verified       bool      `json:"profile_verified"`
	Analysis       string    `json:"analysis"`
	// Recommended and Alternative are the server's choice for the file
	// (diagnose.Choose) as codes; the route's words stay with people's screens.
	Recommended Route  `json:"recommended"`
	Alternative *Route `json:"alternative,omitempty"`
}

// Route is one way of dealing with a file, as codes: its class and the
// action it rests on.
type Route struct {
	Class  string `json:"class"`
	Action string `json:"action,omitempty"`
}

func routeOf(r diagnose.Route) Route { return Route{Class: Code(r.Class), Action: Code(r.Action)} }

// Video is the file's video track in codes and numbers.
type Video struct {
	Codec              string `json:"codec,omitempty"`
	Range              string `json:"range,omitempty"`
	Width              int    `json:"width,omitempty"`
	Height             int    `json:"height,omitempty"`
	BitDepth           int    `json:"bit_depth,omitempty"`
	DVProfile          int    `json:"dv_profile,omitempty"`
	DVEnhancementLayer bool   `json:"dv_enhancement_layer,omitempty"`
	DVCompatID         int    `json:"dv_compat_id,omitempty"`
}

// Audio is one audio track in codes and numbers; a track's own title or any
// other tag is never shown.
type Audio struct {
	Index    int    `json:"index"`
	Codec    string `json:"codec,omitempty"`
	Profile  string `json:"profile,omitempty"`
	Channels int    `json:"channels,omitempty"`
	Language string `json:"language,omitempty"`
	Default  bool   `json:"default,omitempty"`
}

// Finding is one reason the file does not direct-play and its remedy, as
// codes. The report's sentences stay with the people's screens.
type Finding struct {
	Code   string `json:"code"`
	Remedy string `json:"remedy"`
	Action string `json:"action,omitempty"`
	// SubtitleTrack is the track the finding is about, when a playback or the
	// owner's pick named it; SubtitleChoices are the tracks the owner may pick
	// from (an agent only reads them).
	SubtitleTrack   *SubtitleTrack  `json:"subtitle_track,omitempty"`
	SubtitleChoices []SubtitleTrack `json:"subtitle_choices,omitempty"`
}

// SubtitleTrack is one subtitle track in codes and numbers; its title, the
// file author's text, is never shown.
type SubtitleTrack struct {
	Index    int    `json:"index"`
	Codec    string `json:"codec,omitempty"`
	Language string `json:"language,omitempty"`
	Forced   bool   `json:"forced,omitempty"`
}

// findingOf projects one finding.
func findingOf(fd diagnose.Finding) Finding {
	out := Finding{Code: Code(fd.Code), Remedy: Code(fd.Remedy), Action: Code(fd.Action)}
	if t := fd.SubtitleTrack; t != nil {
		out.SubtitleTrack = &SubtitleTrack{Index: t.Index, Language: Language(t.Language)}
	}
	for _, c := range fd.SubtitleChoices {
		out.SubtitleChoices = append(out.SubtitleChoices, SubtitleTrack{Index: c.Index, Codec: Code(c.Codec),
			Language: Language(c.Language), Forced: c.Forced})
	}
	return out
}

// Evidence says what a verdict rests on, as codes and dates.
type Evidence struct {
	Ground        string   `json:"ground"`
	ProfileOrigin string   `json:"profile_origin,omitempty"`
	ProfileDate   string   `json:"profile_date,omitempty"`
	Checked       string   `json:"checked,omitempty"`
	Reasons       []string `json:"reasons,omitempty"`
	HDR           string   `json:"hdr,omitempty"`
}

// FileOf projects one report result for get_file.
func FileOf(r diagnose.Result, analysis string) File {
	f := File{FileID: r.File.SourceID, ItemID: r.File.ItemID, UntrustedTitle: Untrusted(r.File.Title),
		Kind: Code(r.File.Kind), Container: Code(r.File.Container), Size: r.File.Size, Audio: []Audio{},
		Verdict: Code(string(r.Verdict)), Findings: []Finding{}, ProfileID: Code(r.Provenance.ProfileID),
		ProfileTier: r.Provenance.Tier, Verified: r.Provenance.Verified, Analysis: analysis}
	if v := r.File.Video; v != nil {
		f.Video = &Video{Codec: Code(v.Codec), Range: Code(v.Range), Width: v.Width, Height: v.Height,
			BitDepth: v.BitDepth, DVProfile: v.DVProfile, DVEnhancementLayer: v.DVEnhancementLayer, DVCompatID: v.DVCompatID}
	}
	for _, a := range r.File.Audio {
		f.Audio = append(f.Audio, Audio{Index: a.Index, Codec: Code(a.Codec), Profile: Code(a.Profile),
			Channels: a.Channels, Language: Language(a.Language), Default: a.Default})
	}
	for _, fd := range r.Findings {
		f.Findings = append(f.Findings, findingOf(fd))
	}
	if e := r.Evidence; e != nil {
		f.Evidence = &Evidence{Ground: Code(e.Ground), ProfileOrigin: Code(e.ProfileOrigin), ProfileDate: Date(e.ProfileDate),
			Checked: Date(e.Checked), Reasons: ReasonCodes(e.Reasons), HDR: Code(e.HDR)}
	}
	c := diagnose.Choose(r)
	f.Recommended = routeOf(c.Recommended)
	if c.Alternative != nil {
		alt := routeOf(*c.Alternative)
		f.Alternative = &alt
	}
	return f
}

// Date passes a calendar date (YYYY-MM-DD, or the start of an RFC 3339
// time) and drops anything else.
func Date(s string) string {
	if len(s) >= 10 {
		if _, err := time.Parse(time.DateOnly, s[:10]); err == nil {
			return s[:10]
		}
	}
	return ""
}

// Device is one named device. Its name is the one a person typed; the
// players bound to it carry the media server's names, so those are
// untrusted.
type Device struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	ProfileID       string   `json:"profile_id"`
	ProfileName     string   `json:"profile_name,omitempty"`
	ProfileVerified bool     `json:"profile_verified"`
	IsDefault       bool     `json:"is_default"`
	Players         []Player `json:"players"`
}

// Player is a media server's player bound to a device.
type Player struct {
	ID              string     `json:"id"`
	UntrustedPlayer string     `json:"untrusted_player"`
	LastSeen        *time.Time `json:"last_seen,omitempty"`
}

// DeviceOf projects a device; profileName and verified come from the
// profile catalogue (empty and false when the catalogue lacks the profile).
func DeviceOf(d store.Device, profileName string, verified bool, bound []Player) Device {
	if bound == nil {
		bound = []Player{}
	}
	return Device{ID: d.ID, Name: d.Name, ProfileID: Code(d.ProfileID), ProfileName: profileName,
		ProfileVerified: verified, IsDefault: d.IsDefault, Players: bound}
}

// PlayerOf projects one player from the media server's device and client
// names.
func PlayerOf(id, device, client string, lastSeen *time.Time) Player {
	name := device
	if client != "" {
		if name != "" {
			name += " · "
		}
		name += client
	}
	return Player{ID: id, UntrustedPlayer: Untrusted(name), LastSeen: lastSeen}
}

// Plan is a plan as an agent sees it.
type Plan struct {
	ID        string        `json:"id"`
	DeviceID  string        `json:"device_id"`
	ReportID  string        `json:"report_id,omitempty"`
	State     string        `json:"state"`
	When      string        `json:"when"`
	Mode      string        `json:"mode,omitempty"`
	PlanHash  string        `json:"plan_hash"`
	CreatedBy Actor         `json:"created_by"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
	ExpiresAt time.Time     `json:"expires_at,omitzero"`
	RunNow    string        `json:"run_now,omitempty"`
	Waiting   string        `json:"waiting,omitempty"`
	Items     []PlanItem    `json:"items"`
	Refused   []RefusedFile `json:"refused"`
}

// Actor is who made a plan: the role and the token's name, which the owner
// gave it.
type Actor struct {
	Role      string `json:"role"`
	TokenName string `json:"token_name,omitempty"`
}

// PlanItem is one file of a plan. Lossy items carry action_class "lossy";
// what they give up is shown to the person who approves them, not here.
type PlanItem struct {
	FileID         string    `json:"file_id"`
	UntrustedTitle string    `json:"untrusted_title"`
	Remedy         string    `json:"remedy"`
	ActionClass    string    `json:"action_class"`
	Size           int64     `json:"size"`
	ItemHash       string    `json:"item_hash"`
	State          string    `json:"state"`
	FixID          string    `json:"fix_id,omitempty"`
	Recipe         string    `json:"recipe,omitempty"`
	Test           bool      `json:"test,omitempty"`
	CanaryState    string    `json:"canary_state,omitempty"`
	ApprovedBy     string    `json:"approved_by,omitempty"`
	ApprovedAt     time.Time `json:"approved_at,omitzero"`
	// AlternativeClass is the class of the route a person may take instead
	// of this fix (plans.Item.Alternative) as a code; its words stay with
	// people's screens.
	AlternativeClass string `json:"alternative_class,omitempty"`
}

// RefusedFile is a file named for a plan that cannot be fixed, with the
// refusal's code.
type RefusedFile struct {
	FileID         string `json:"file_id"`
	UntrustedTitle string `json:"untrusted_title,omitempty"`
	Code           string `json:"code"`
}

// PlanOf projects a plan.
func PlanOf(p plans.Plan) Plan {
	out := Plan{ID: p.ID, DeviceID: p.DeviceID, ReportID: p.ReportID, State: Code(p.State), When: Code(p.When),
		Mode: Code(p.Mode), PlanHash: p.PlanHash, CreatedBy: Actor{Role: Code(p.CreatedBy.Role), TokenName: p.CreatedBy.TokenName},
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, ExpiresAt: p.ExpiresAt, RunNow: Code(p.RunNow),
		Items: []PlanItem{}, Refused: RefusedOf(p.Refused)}
	if p.Waiting != nil {
		out.Waiting = Code(p.Waiting.Reason)
	}
	for _, it := range p.Items {
		out.Items = append(out.Items, PlanItem{FileID: it.SourceID, UntrustedTitle: Untrusted(it.Title),
			Remedy: Code(it.Remedy), ActionClass: Code(it.ActionClass), Size: it.Size, ItemHash: it.ItemHash,
			State: Code(it.State), FixID: it.FixID, Recipe: Code(it.Recipe), Test: it.Test,
			CanaryState: Code(it.CanaryState), ApprovedBy: Code(it.ApprovedBy), ApprovedAt: it.ApprovedAt})
		if it.Alternative != nil {
			out.Items[len(out.Items)-1].AlternativeClass = Code(it.Alternative.Class)
		}
	}
	return out
}

// RefusedOf projects refused files; their sentences are dropped, the codes
// kept.
func RefusedOf(list []fixqueue.Refused) []RefusedFile {
	out := []RefusedFile{}
	for _, r := range list {
		out = append(out, RefusedFile{FileID: r.SourceID, UntrustedTitle: Untrusted(r.Title), Code: Code(r.Code)})
	}
	return out
}

// Fix is one fix in the activity list.
type Fix struct {
	ID           string    `json:"id"`
	PlanID       string    `json:"plan_id,omitempty"`
	FileID       string    `json:"file_id"`
	Remedy       string    `json:"remedy"`
	State        string    `json:"state"`
	ChecksPassed bool      `json:"checks_passed"`
	Checks       []Check   `json:"checks,omitempty"`
	CanaryState  string    `json:"canary_state,omitempty"`
	QueuedAt     time.Time `json:"queued_at,omitzero"`
	FinishedAt   time.Time `json:"finished_at,omitzero"`
	PurgeAt      time.Time `json:"purge_at,omitzero"`
}

// Check is one verification check of a copy: its stable name and whether it
// passed. A check's detail line names tracks and files, so it stays out.
type Check struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
}

// FixOf projects a fix record; purgeAt is when the retention purge may remove
// its copy (zero when none is planned).
func FixOf(r fixqueue.Record, purgeAt time.Time) Fix {
	f := Fix{ID: r.ID, PlanID: r.PlanID, FileID: r.SourceID, Remedy: Code(r.Remedy), State: Code(string(r.State)),
		CanaryState: Code(r.CanaryState), QueuedAt: r.QueuedAt, FinishedAt: r.FinishedAt, PurgeAt: purgeAt}
	if r.Result != nil {
		f.ChecksPassed = r.Result.Report.OK()
		for _, c := range r.Result.Report.Checks {
			f.Checks = append(f.Checks, Check{Name: Code(c.Name), OK: c.OK})
		}
	}
	return f
}

// JournalEntry is one placement journal entry: what kind of library change,
// where it stands, and when. Its names and identities stay out.
type JournalEntry struct {
	ID        string    `json:"id"`
	Code      string    `json:"code"`
	State     string    `json:"state"`
	Undoes    string    `json:"undoes,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// JournalOf projects one journal record. A record without an operation is a
// replace, as the journal reads it.
func JournalOf(r swap.Record) JournalEntry {
	op := string(r.Op)
	if op == "" {
		op = "replace"
	}
	return JournalEntry{ID: r.JobID, Code: Code(op), State: Code(string(r.State)), Undoes: r.Undoes, UpdatedAt: r.UpdatedAt}
}

// Symptom is a filed "problem with a film" report. The person's note stays
// with the people's screens.
type Symptom struct {
	ID             string    `json:"id"`
	FileID         string    `json:"file_id,omitempty"`
	UntrustedTitle string    `json:"untrusted_title,omitempty"`
	PlayerID       string    `json:"player_id,omitempty"`
	Kind           string    `json:"kind"`
	CreatedAt      time.Time `json:"created_at"`
}

// SymptomOf projects a symptom.
func SymptomOf(s players.Symptom) Symptom {
	return Symptom{ID: s.ID, FileID: s.SourceID, UntrustedTitle: Untrusted(s.Title), PlayerID: s.PlayerID,
		Kind: Code(s.Kind), CreatedAt: s.CreatedAt}
}
