package server

import (
	"fmt"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// hdrPlusFile is a plain HDR10+ Matroska film whose name says it carries
// HDR10+ messages (the fake reader counts them).
func hdrPlusFile(id, name string) diagnose.File {
	return diagnose.File{ItemID: "i" + id, SourceID: id, Title: name, Kind: diagnose.KindMovie,
		Path: "/srv/media/" + name + "/" + name + ".mkv", Container: "mkv",
		Video: &diagnose.Video{Codec: "hevc", Range: "HDR10Plus"}, Audio: []diagnose.Audio{{Codec: "ac3"}}}
}

// hdrPlanRig is a plan rig whose device refuses HDR10+ and plays HDR10, with
// one HDR10+ film "s-plus" beside the profile 7 ones; on and tool set the
// HDR10+ fix's switch and whether hdr10plus_tool was found. analyse reads the
// report's files first (only the profile 7 ones while the fix is off).
func hdrPlanRig(t *testing.T, on, tool, analyse bool) *planRig {
	t.Helper()
	pr := newPlanRigWith(t, planRigSetup{analyse: analyse,
		fixChange: func(fc *fixqueue.Config) { fc.HDR10PlusOn, fc.HDR10PlusToolReady = on, tool },
		change: func(cfg *Config, _ *store.Store) {
			lib := cfg.Library.(fakeLib)
			cfg.Library = fakeLib{append(append([]diagnose.File(nil), lib.files...), hdrPlusFile("s-plus", "Plus Film (2024)"))}
			cfg.Profiles = []diagnose.Profile{hdr10PlusProf}
		}})
	writeFilm(t, pr.root, "Plus Film (2024)", ".mkv")
	return pr
}

// While the HDR10+ fix cannot run here — switched off, or hdr10plus_tool
// missing — nothing offers it, to people or agents: the report row is report
// only and says so, the choice is keep, no analysis is asked for or awaited,
// no plan holds it, and a named analysis or fix is refused remedy_off with
// the reason the fix queue gives. Switched on, the same stored report offers
// it as before.
func TestHDR10PlusOffOffersNothing(t *testing.T) {
	var stored Report
	for name, c := range map[string]struct {
		on, tool bool
		reason   string // in the refusal
	}{
		"switched off": {false, false, fixqueue.EnvHDR10PlusFix},
		"tool missing": {true, false, "hdr10plus_tool"},
	} {
		pr := hdrPlanRig(t, c.on, c.tool, true)
		_, rep := do(t, "GET", pr.url+"/api/v1/reports/"+pr.repID, "", "")
		if f := finding(t, rep, "s-plus", diagnose.FindingHDRRangeType); f["remedy"] != diagnose.RemedyReportOnly ||
			f["action"] != nil || f["explain"] != diagnose.ExplainHDR10PlusOff {
			t.Fatalf("%s: finding %v", name, f)
		}
		if c := choiceOf(t, rep, "s-plus"); c["recommended"].(map[string]any)["class"] != diagnose.RouteKeep || c["alternative"] != nil {
			t.Fatalf("%s: choice %v", name, c)
		}
		if len(pr.reader.Paths()) != 2 { // the two profile 7 files only
			t.Fatalf("%s: files read %v", name, pr.reader.Paths())
		}
		st, m, _ := agentCall(t, pr, "GET", "files/s-plus", "")
		if f, _ := m["file"].(map[string]any); st != 200 || f["analysis"] != "not_needed" ||
			f["recommended"].(map[string]any)["class"] != diagnose.RouteKeep {
			t.Fatalf("%s: get_file %d %v", name, st, m)
		}
		st, m, _ = agentCall(t, pr, "POST", "plans", `{"device":"`+pr.devID+`","file_ids":["s-plus"],"dry_run":true}`)
		if m["analysis_needed"] != nil || m["code"] == "propose_again_after_analysis" || strings.Contains(fmt.Sprint(m["plan"]), "hdr10plus") {
			t.Fatalf("%s: agent dry run %d %v", name, st, m)
		}
		st, dry := call(t, "POST", pr.url+"/api/v1/plans", "", "web",
			fmt.Sprintf(`{"device":%q,"report_id":%q,"mode":"untested","dry_run":true}`, pr.devID, pr.repID))
		if st != 200 || itemsBy(t, dry)["s-plus"] != nil {
			t.Fatalf("%s: report-wide dry run %d %v", name, st, dry)
		}
		for _, path := range []string{"/api/v1/analyses", "/api/v1/fixes"} {
			_, q := do(t, "POST", pr.url+path, "", `{"source_ids":["s-plus"]}`)
			if q["queued"] != float64(0) || refusalCodes(q) != fixqueue.RefuseRemedyOff ||
				!strings.Contains(q["refused"].([]any)[0].(map[string]any)["reason"].(string), c.reason) {
				t.Fatalf("%s: named %s %v", name, path, q)
			}
		}
		if len(pr.reader.Paths()) != 2 {
			t.Fatalf("%s: a file was read for the fix: %v", name, pr.reader.Paths())
		}
		raw, err := pr.api.cfg.Reports.(offeredReports).ReportStore.Report(pr.repID)
		if err != nil || raw == nil {
			t.Fatalf("%s: stored report %v %v", name, raw, err)
		}
		stored = *raw
	}

	// The stored report kept what the rules found: on a server where the fix
	// runs, it offers the fix and asks for the analysis again.
	pr := hdrPlanRig(t, true, true, false)
	if err := pr.api.cfg.Reports.SaveReport(stored); err != nil {
		t.Fatal(err)
	}
	_, rep := do(t, "GET", pr.url+"/api/v1/reports/"+stored.ID, "", "")
	if f := finding(t, rep, "s-plus", diagnose.FindingHDRRangeType); f["remedy"] != diagnose.RemedyLossless ||
		f["action"] != diagnose.ActionHDR10PlusToHDR10 || f["explain"] != diagnose.ExplainHDR10PlusToHDR10 {
		t.Fatalf("switched on: finding %v", f)
	}
	_, q := do(t, "POST", pr.url+"/api/v1/analyses", "", `{"report_id":"`+stored.ID+`","source_ids":["s-plus"]}`)
	if q["queued"] != float64(1) || refusalCodes(q) != "" {
		t.Fatalf("switched on: analysis %v", q)
	}
	waitDone(t, pr.url, 1)
	if p := pr.reader.Paths(); len(p) != 1 || !strings.Contains(p[0], "Plus Film") {
		t.Fatalf("switched on: read %v", p)
	}
}
