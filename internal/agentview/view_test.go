package agentview

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// Markers: every path-like or free-text field of the source objects carries
// one; none may appear in a projection.
const (
	pathMark  = "PATHMARK"
	textMark  = "TEXTMARK"
	rawTitle  = "Raw ‮Title​ with tag\U000E0041 and a very long tail " // its raw form must not appear
	cleanHead = "Raw Title with tag and a very long tail"
)

func longTitle() string { return rawTitle + strings.Repeat("x", 200) }

func noMarks(t *testing.T, what string, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, m := range []string{pathMark, textMark, "/srv/", "‮", "​", "\\u202e", "\\u200b"} {
		if strings.Contains(s, m) {
			t.Errorf("%s leaks %q: %s", what, m, s)
		}
	}
	if strings.Contains(s, longTitle()) {
		t.Errorf("%s carries the raw title", what)
	}
	return s
}

func checkTitle(t *testing.T, what, got string) {
	t.Helper()
	if !strings.HasPrefix(got, cleanHead) || len([]rune(got)) != MaxUntrusted {
		t.Errorf("%s untrusted_title = %q", what, got)
	}
}

func sampleResult() diagnose.Result {
	return diagnose.Result{
		File: diagnose.File{ItemID: "item1", SourceID: "src1", Title: longTitle(), Kind: "movie",
			Path: "/srv/" + pathMark + "/film.mkv", Container: "mkv", Size: 42,
			Video: &diagnose.Video{Codec: "hevc", Range: "DOVIWithHDR10", Width: 3840, Height: 2160, BitDepth: 10, DVProfile: 7, DVEnhancementLayer: true, DVCompatID: 6},
			Audio: []diagnose.Audio{
				{Index: 1, Codec: "truehd", Channels: 8, Language: "eng", Default: true},
				{Index: 2, Codec: "ac3", Channels: 2, Language: "Commentary " + textMark},
			}},
		Verdict: diagnose.NoDirectPlay,
		Findings: []diagnose.Finding{
			{Code: "dv_profile_7", Reason: "reason " + textMark, Remedy: diagnose.RemedyNeedsCheck, Action: "dv_p7_to_p81", Explain: "explain " + textMark},
			{Code: "truehd_audio", Reason: textMark, Remedy: diagnose.RemedyAdditive, Explain: textMark},
			{Code: "other_finding", Reason: textMark, Remedy: diagnose.RemedyAdditive},
		},
		Provenance: diagnose.Provenance{Tier: 2, ProfileID: "lg-webos", Source: "observed playback on " + textMark, Verified: true},
		Evidence: &diagnose.Evidence{Ground: diagnose.GroundObserved, Checked: "2026-12-01",
			Reasons: []string{"HDR type not supported", "The server says " + textMark}, HDR: diagnose.HDRSDR},
	}
}

func TestRowAndFile(t *testing.T) {
	r := sampleResult()
	row := Row(r, AnalysisState("", NeedsAnalysis(r)))
	noMarks(t, "row", row)
	checkTitle(t, "row", row.UntrustedTitle)
	if row.FileID != "src1" || row.Verdict != "will_not_direct_play" || row.Analysis != AnalysisNeeded ||
		strings.Join(row.Findings, ",") != "dv_profile_7,truehd_audio,other_finding" ||
		strings.Join(row.Remedies, ",") != "needs_analysis,additive" {
		t.Errorf("row = %+v", row)
	}

	f := FileOf(r, AnalysisState("queued", true))
	noMarks(t, "file", f)
	checkTitle(t, "file", f.UntrustedTitle)
	if f.Analysis != AnalysisQueued || f.Video.Range != "doviwithhdr10" || f.Video.DVProfile != 7 || f.ProfileID != "lg-webos" {
		t.Errorf("file = %+v", f)
	}
	if len(f.Audio) != 2 || f.Audio[0].Language != "eng" || f.Audio[1].Language != "" {
		t.Errorf("audio = %+v", f.Audio)
	}
	if f.Evidence == nil || strings.Join(f.Evidence.Reasons, ",") != "video_range_type_not_supported,other" ||
		f.Evidence.Checked != "2026-12-01" || f.Evidence.HDR != diagnose.HDRSDR {
		t.Errorf("evidence = %+v", f.Evidence)
	}
	if f.Findings[0].Action != "dv_p7_to_p81" {
		t.Errorf("findings = %+v", f.Findings)
	}
	// The server's choice, as codes: the same as diagnose.Choose, never its words.
	if c := diagnose.Choose(r); f.Recommended != (Route{Class: c.Recommended.Class, Action: c.Recommended.Action}) ||
		f.Recommended != (Route{Class: diagnose.RouteNeedsAnalysis, Action: "dv_p7_to_p81"}) ||
		f.Alternative == nil || *f.Alternative != (Route{Class: diagnose.RouteKeep}) {
		t.Errorf("recommended %+v, alternative %+v", f.Recommended, f.Alternative)
	}
	if s := noMarks(t, "file", f); strings.Contains(s, "words") || strings.Contains(s, diagnose.WordsKeep) {
		t.Errorf("an agent gets no route words: %s", s)
	}

	empty := FileOf(diagnose.Result{File: diagnose.File{SourceID: "s"}, Verdict: diagnose.DirectPlay}, AnalysisNotNeeded)
	s := noMarks(t, "empty file", empty)
	if !strings.Contains(s, `"audio":[]`) || !strings.Contains(s, `"findings":[]`) {
		t.Errorf("empty lists must be arrays: %s", s)
	}
	if !strings.Contains(s, `"recommended":{"class":"none"}`) || strings.Contains(s, `"alternative"`) {
		t.Errorf("a file that plays directly: nothing to do, no alternative: %s", s)
	}
}

// An agent sees which subtitle tracks the owner may pick from and which one is
// picked, as codes: never a track's title or the words made from it.
func TestFindingCarriesSubtitleTracksAsCodes(t *testing.T) {
	r := sampleResult()
	r.Findings = []diagnose.Finding{{Code: diagnose.FindingSubtitleBurnIn, Remedy: diagnose.RemedyLossy, Action: diagnose.ActionMakeSRTSidecar,
		SubtitleTrack: &diagnose.SubtitleTrack{Index: 3, Language: "eng"},
		SubtitleChoices: []diagnose.SubtitleChoice{{Index: 2, Codec: "ass", Language: textMark + " a b", Title: textMark, Label: textMark},
			{Index: 3, Codec: "ass", Language: "eng", Forced: true, Title: textMark, Label: textMark}}}}
	f := FileOf(r, AnalysisNotNeeded)
	noMarks(t, "subtitle finding", f)
	fd := f.Findings[0]
	if fd.SubtitleTrack == nil || *fd.SubtitleTrack != (SubtitleTrack{Index: 3, Language: "eng"}) || len(fd.SubtitleChoices) != 2 ||
		fd.SubtitleChoices[0] != (SubtitleTrack{Index: 2, Codec: "ass"}) ||
		fd.SubtitleChoices[1] != (SubtitleTrack{Index: 3, Codec: "ass", Language: "eng", Forced: true}) {
		t.Errorf("finding = %+v", fd)
	}
}

func TestAnalysisState(t *testing.T) {
	for _, c := range []struct {
		state  string
		needed bool
		want   string
	}{
		{"", false, AnalysisNotNeeded}, {"", true, AnalysisNeeded}, {"queued", true, AnalysisQueued},
		{"running", false, AnalysisRunning}, {"done", true, AnalysisDone}, {"failed", true, AnalysisFailed},
		{"refused", true, AnalysisFailed}, {"something new", true, Other},
	} {
		if got := AnalysisState(c.state, c.needed); got != c.want {
			t.Errorf("AnalysisState(%q, %v) = %q, want %q", c.state, c.needed, got, c.want)
		}
	}
}

func TestDate(t *testing.T) {
	for in, want := range map[string]string{"2026-12-01": "2026-12-01", "2026-12-01T10:00:00Z": "2026-12-01",
		"": "", "yesterday": "", "2026-13-01": "", textMark + "2026": ""} {
		if got := Date(in); got != want {
			t.Errorf("Date(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDeviceAndPlayer(t *testing.T) {
	seen := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	p := PlayerOf("p1", "Living ‮room​ TV", "Jellyfin Web", &seen)
	if p.UntrustedPlayer != "Living room TV · Jellyfin Web" || p.ID != "p1" || p.LastSeen != &seen {
		t.Errorf("player = %+v", p)
	}
	if got := PlayerOf("p2", "", "Client", nil).UntrustedPlayer; got != "Client" {
		t.Errorf("client only = %q", got)
	}
	long := PlayerOf("p3", strings.Repeat("d", 300), "c", nil)
	if n := len([]rune(long.UntrustedPlayer)); n != MaxUntrusted {
		t.Errorf("player name is %d runes", n)
	}
	d := DeviceOf(store.Device{ID: "d1", Name: "Kids' TV", ProfileID: "lg-webos", PlayerIDs: []string{"p1"}, IsDefault: true},
		"LG webOS", true, nil)
	s := noMarks(t, "device", d)
	if d.Name != "Kids' TV" || !d.ProfileVerified || !d.IsDefault || !strings.Contains(s, `"players":[]`) {
		t.Errorf("device = %s", s)
	}
}

func TestPlanOf(t *testing.T) {
	now := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
	p := plans.Plan{ID: "plan1", DeviceID: "d1", ReportID: "r1", IdempotencyKey: "key-" + textMark,
		CreatedBy: plans.Actor{TokenName: "home-assistant", Role: plans.RoleAgent, Client: "mcp"},
		When:      plans.WhenTonight, Mode: "test_first", State: plans.StateProposed, PlanHash: "h1", CreatedAt: now, UpdatedAt: now,
		Waiting: &plans.Waiting{Reason: plans.WaitDecision, Detail: "detail " + textMark},
		Items: []plans.Item{{SourceID: "src1", ItemID: "item1", Title: longTitle(), Remedy: "dv_p7_to_p81",
			ActionClass: plans.ClassLossy, Size: 42, Loss: "loss " + textMark, ItemHash: "ih1", State: plans.ItemPending,
			Reason: "reason " + textMark, ServerPath: "/srv/" + pathMark + "/film.mkv", Recipe: "dv_p7_to_p81", Test: true,
			CanaryState: "waiting", ApprovedBy: plans.RoleOwner,
			Approval: &fixqueue.Approval{At: now, Loss: textMark, Note: textMark}}},
		Refused: []fixqueue.Refused{{SourceID: "src2", Title: "Other ‮film", Code: fixqueue.RefusePath,
			Reason: "path " + pathMark + " refused"}},
	}
	got := PlanOf(p)
	s := noMarks(t, "plan", got)
	checkTitle(t, "plan item", got.Items[0].UntrustedTitle)
	if strings.Contains(s, "key-") || strings.Contains(s, `"client"`) {
		t.Errorf("plan carries the idempotency key or the client label: %s", s)
	}
	it := got.Items[0]
	if it.FileID != "src1" || it.ActionClass != "lossy" || it.State != plans.ItemPending || it.ItemHash != "ih1" ||
		it.Recipe != "dv_p7_to_p81" || !it.Test || it.CanaryState != "waiting" {
		t.Errorf("item = %+v", it)
	}
	if got.Waiting != plans.WaitDecision || got.CreatedBy != (Actor{Role: "agent", TokenName: "home-assistant"}) {
		t.Errorf("plan = %+v", got)
	}
	if len(got.Refused) != 1 || got.Refused[0] != (RefusedFile{FileID: "src2", UntrustedTitle: "Other film", Code: fixqueue.RefusePath}) {
		t.Errorf("refused = %+v", got.Refused)
	}
	if s := noMarks(t, "empty plan", PlanOf(plans.Plan{ID: "p"})); !strings.Contains(s, `"items":[]`) || !strings.Contains(s, `"refused":[]`) {
		t.Errorf("empty lists must be arrays: %s", s)
	}
}

func TestFixOf(t *testing.T) {
	now := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
	purge := now.AddDate(0, 0, 30)
	r := fixqueue.Record{ID: "fix1", Batch: "plan1", SourceID: "src1", ItemID: "item1", Title: longTitle(),
		ServerPath: "/srv/" + pathMark + "/a.mkv", LocalPath: "/data/" + pathMark + "/a.mkv", Remedy: "dv_p7_to_p81",
		State: fixqueue.StateDone, CanaryState: fixqueue.CanaryPassed, PlanID: "plan1", CancelRequested: textMark,
		Reason: textMark, Error: "open /srv/" + pathMark + ": denied", QueuedAt: now, FinishedAt: now,
		Approval: &fixqueue.Approval{At: now, Loss: textMark, Note: textMark},
		Result: &fix.Result{Sibling: "/srv/" + pathMark + "/copy.mkv", MuxWarnings: textMark,
			LeftoverPartial: pathMark, KeptCopy: pathMark, HeldOriginal: pathMark, OriginalAt: pathMark,
			Report: verify.Report{Checks: []verify.Check{
				{Name: verify.CheckTracks, OK: true, Detail: "track " + textMark},
				{Name: verify.CheckTimeline, OK: true, Detail: pathMark},
			}}}}
	got := FixOf(r, purge)
	noMarks(t, "fix", got)
	if got.ID != "fix1" || got.FileID != "src1" || got.State != "done" || !got.ChecksPassed || len(got.Checks) != 2 ||
		got.Checks[0] != (Check{Name: verify.CheckTracks, OK: true}) || !got.PurgeAt.Equal(purge) || got.CanaryState != "passed" {
		t.Errorf("fix = %+v", got)
	}
	r.Result.Report.Checks[1].OK = false
	if FixOf(r, time.Time{}).ChecksPassed {
		t.Error("a failed check passed")
	}
	if f := FixOf(fixqueue.Record{ID: "f", State: fixqueue.StateQueued}, time.Time{}); f.ChecksPassed || f.Checks != nil {
		t.Errorf("a fix with no result = %+v", f)
	}
}

func TestJournalOf(t *testing.T) {
	now := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
	r := swap.Record{JobID: "job1", Undoes: "job0", Path: "/srv/" + pathMark + "/a.mkv", Converted: pathMark,
		Retention: pathMark, Quarantine: pathMark, Source: pathMark, Keep: pathMark, By: textMark,
		State: swap.StateDone, Note: "note " + pathMark, UpdatedAt: now}
	got := JournalOf(r)
	noMarks(t, "journal", got)
	if got != (JournalEntry{ID: "job1", Code: "replace", State: "done", Undoes: "job0", UpdatedAt: now}) {
		t.Errorf("journal = %+v", got)
	}
}

func TestSymptomOf(t *testing.T) {
	now := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
	s := players.Symptom{ID: "sym1", PlayerID: "p1", ItemID: "item1", SourceID: "src1", Title: longTitle(),
		Kind: "stutters", Note: "note " + textMark, CreatedAt: now}
	got := SymptomOf(s)
	noMarks(t, "symptom", got)
	checkTitle(t, "symptom", got.UntrustedTitle)
	if got.ID != "sym1" || got.FileID != "src1" || got.Kind != "stutters" || got.PlayerID != "p1" {
		t.Errorf("symptom = %+v", got)
	}
}
