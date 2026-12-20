package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/dovi"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// A report row whose file size is not the size file analysis read is about
// another file than the one a fix would copy: a named file is refused as
// report_outdated, a report-wide request skips it, and a plan lists it as
// refused with the same reason. Equal sizes, or a size the report does not
// know, queue as before.
func TestFixRefusesAReportOfAnotherFile(t *testing.T) {
	for name, c := range map[string]struct {
		delta   int64 // report size minus the size on disk; -1 leaves the report's size unknown (0)
		refused bool
	}{
		"sizes differ":        {delta: 7, refused: true},
		"sizes equal":         {delta: 0},
		"report size unknown": {delta: -1},
	} {
		t.Run(name, func(t *testing.T) {
			pr := newPlanRigWith(t, planRigSetup{analyse: true, change: func(cfg *Config, _ *store.Store) {
				lib := cfg.Library.(fakeLib)
				files := append([]diagnose.File(nil), lib.files...)
				for i := range files {
					if files[i].SourceID != "s-mel" || c.delta < 0 {
						continue
					}
					st, err := os.Stat(filepath.Join(cfg.LibraryRoots[0], "mel film.mkv"))
					if err != nil {
						t.Fatal(err)
					}
					files[i].Size = st.Size() + c.delta
				}
				cfg.Library = fakeLib{files}
			}})

			// The plan first: a dry run stores nothing and queues nothing.
			body := fmt.Sprintf(`{"device":%q,"source_ids":["s-mel"],"mode":"untested","dry_run":true}`, pr.devID)
			st, plan := call(t, "POST", pr.url+"/api/v1/plans", "", "web", body)
			if st >= 300 {
				t.Fatalf("plan: %d %v", st, plan)
			}
			if got := refusalCodes(plan); c.refused != (got == RefuseReportOutdated) || (!c.refused && got != "") {
				t.Fatalf("plan refused %q: %v", got, plan)
			}
			if c.refused {
				if why := plan["refused"].([]any)[0].(map[string]any)["reason"]; why != explainReportOutdated {
					t.Fatalf("plan reason: %v", why)
				}
				if len(itemsBy(t, plan)) != 0 {
					t.Fatalf("plan holds the outdated file: %v", plan)
				}
			} else if len(itemsBy(t, plan)) != 1 {
				t.Fatalf("plan items: %v", plan)
			}

			// The whole report: the outdated file is skipped silently (s-fel
			// is lossy and never queued report-wide).
			_, m := do(t, "POST", pr.url+"/api/v1/fixes", "", `{"report_id":"`+pr.repID+`"}`)
			want := map[bool]float64{true: 0, false: 1}[c.refused]
			if m["queued"] != want || refusalCodes(m) != "" {
				t.Fatalf("report-wide: %v", m)
			}
			if !c.refused {
				return
			}

			// Named: refused with the code and the reason.
			_, m = do(t, "POST", pr.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
			if m["queued"] != float64(0) || refusalCodes(m) != RefuseReportOutdated {
				t.Fatalf("named: %v", m)
			}
			r := m["refused"].([]any)[0].(map[string]any)
			if r["reason"] != explainReportOutdated || r["source_id"] != "s-mel" {
				t.Fatalf("named refusal: %v", r)
			}
		})
	}
}

// The refusal sends the user to the action that clears it. An analysis that
// is not done for this file keeps "analyse it first" even when its size
// differs; otherwise the older side of the report and the analysis decides
// the advice.
func TestReportOutdatedNamesTheSideToRefresh(t *testing.T) {
	x := diagnose.Diagnose(diagnose.File{SourceID: "s", Path: "/srv/a.mkv", Size: 5, Container: "mkv",
		Video: &diagnose.Video{Codec: "hevc", DVProfile: 7}, Audio: []diagnose.Audio{{Codec: "ac3"}}}, prof)
	made := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	rec := func(path string, size int64, finished time.Time) analysis.Record {
		return analysis.Record{SourceID: "s", ServerPath: path, Size: size, ModTime: made.Add(-time.Hour),
			State: analysis.StateDone, Loss: dovi.LossNone, FinishedAt: finished}
	}
	for name, c := range map[string]struct {
		rec       analysis.Record
		made      time.Time
		code, why string
	}{
		"analysed under another path": {rec("/srv/old.mkv", 9, made.Add(time.Hour)), made, RefuseNotLossless,
			"file analysis has not read this file yet; analyse it first"},
		"analysis newer than the report": {rec("/srv/a.mkv", 9, made.Add(time.Hour)), made, RefuseReportOutdated, explainReportOutdated},
		"report newer than the analysis": {rec("/srv/a.mkv", 9, made.Add(-time.Hour)), made, RefuseReportOutdated, explainServerBehind},
		"order not known":                {rec("/srv/a.mkv", 9, time.Time{}), made, RefuseReportOutdated, explainSizesDiffer},
		"report time not known":          {rec("/srv/a.mkv", 9, made), time.Time{}, RefuseReportOutdated, explainSizesDiffer},
		"sizes equal":                    {rec("/srv/a.mkv", 5, made.Add(-time.Hour)), made, "", ""},
	} {
		s := &Server{cfg: Config{Analysis: oneResult{c.rec}}}
		_, remedy, code, why := s.fixableIn(&Report{CreatedAt: c.made}, x)
		if code != c.code || why != c.why || (code == "") != (remedy != "") {
			t.Errorf("%s: %q %q %q", name, remedy, code, why)
		}
	}
}

// Through the API: a report made after the analysis that still gives another
// size is the media server's stale view, and a file replaced in place after
// analysis is refused as "analyse it first" until it is analysed again, then
// queues: it is never refused for good.
func TestReportOutdatedClearsByTheNamedAction(t *testing.T) {
	var disk string
	pr := newPlanRigWith(t, planRigSetup{analyse: true, change: func(cfg *Config, _ *store.Store) {
		disk = filepath.Join(cfg.LibraryRoots[0], "mel film.mkv")
		st, err := os.Stat(disk)
		if err != nil {
			t.Fatal(err)
		}
		lib := cfg.Library.(fakeLib)
		files := append([]diagnose.File(nil), lib.files...)
		for i := range files {
			if files[i].SourceID == "s-mel" {
				files[i].Size = st.Size() + 7
			}
		}
		cfg.Library = fakeLib{files}
	}})
	named := func() (map[string]any, string, string) {
		t.Helper()
		_, m := do(t, "POST", pr.url+"/api/v1/fixes", "", `{"source_ids":["s-mel"]}`)
		if rs, _ := m["refused"].([]any); len(rs) > 0 {
			r := rs[0].(map[string]any)
			code, _ := r["code"].(string)
			why, _ := r["reason"].(string)
			return m, code, why
		}
		return m, "", ""
	}

	// The report predates the analysis: a new report is the remedy.
	if _, code, why := named(); code != RefuseReportOutdated || why != explainReportOutdated {
		t.Fatalf("old report: %q %q", code, why)
	}
	// A new report still gives the old size: the media server has to read
	// the file again; analysing again would change nothing.
	if _, rep := do(t, "POST", pr.url+"/api/v1/reports", "", `{"device_id":"`+pr.devID+`"}`); rep["id"] == nil {
		t.Fatalf("report: %v", rep)
	}
	if _, code, why := named(); code != RefuseReportOutdated || why != explainServerBehind {
		t.Fatalf("new report: %q %q", code, why)
	}

	// The file is replaced in place and now has the size the report gives:
	// the analysis no longer matches the file, so "analyse it first" wins.
	f, err := os.OpenFile(disk, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("seven.."); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, code, why := named(); code != RefuseNotLossless || !strings.Contains(why, "analyse it first") {
		t.Fatalf("replaced in place: %q %q", code, why)
	}
	if _, m := do(t, "POST", pr.url+"/api/v1/analyses", "", `{"source_ids":["s-mel"]}`); m["queued"] != float64(1) {
		t.Fatalf("analyse again: %v", m)
	}
	waitDone(t, pr.url, 2)
	if m, code, _ := named(); code != "" || m["queued"] != float64(1) {
		t.Fatalf("after analysing again: %v", m)
	}
}
