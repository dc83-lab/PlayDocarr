package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/grouping"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/server"
)

// remedyOfKind is the remedy the server queues for a finding whose analysis
// is of this kind and refused nothing (internal/server remedyOf).
var remedyOfKind = map[string]string{
	diagnose.AnalysisRemux:    fixqueue.RemedyRemuxToMKV,
	diagnose.AnalysisAudio:    fixqueue.RemedyAddEAC3Track,
	diagnose.AnalysisSubtitle: fixqueue.RemedySRTSidecar,
}

// Each stage 3 fix in History is on a film whose Living room TV result, in a
// report made with the fix switches run.sh starts playdocarr with, carries that very
// remedy, resting on the finished analysis of its kind that refused nothing
// and was read before the fix was asked for. The report is the one the fixes
// were asked from: made from the listing before them (library), since once
// the media server lists the SRT the report says the film has it
// (TestStage3CopiesAreListed).
func TestStage3FilmsMatchTheReport(t *testing.T) {
	fixer, db := runShFixer(t, t.TempDir())
	defer db.Close()
	body := postReportFrom(t, db, library, func(c *server.Config) { c.Fixes, c.Prefs = fixer, db })
	var rep struct {
		Results []diagnose.Result `json:"results"`
	}
	if err := json.Unmarshal(body, &rep); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"demo-fix-11", "demo-fix-12", "demo-fix-13"} {
		rec, ok, err := db.Fix(id)
		if err != nil || !ok {
			t.Fatalf("%s: %v, %v", id, ok, err)
		}
		var x *diagnose.Result
		for i := range rep.Results {
			if rep.Results[i].File.SourceID == rec.SourceID {
				x = &rep.Results[i]
			}
		}
		if x == nil {
			t.Errorf("%s (%s): not in the report", id, rec.Title)
			continue
		}
		kind := diagnose.AnalysisKind(*x)
		if rec.Remedy == fixqueue.RemedyAddEAC3Track {
			// Known gap (plan Task 3 note): the TV's bundled profile plays
			// TrueHD and does not know DTS, so no film of this TV gets the
			// added track. When it does, this film must carry it too.
			if kind != "" {
				t.Errorf("%s (%s): the report now has a %s finding; check the added track against it", id, rec.Title, kind)
			}
			continue
		}
		if got := remedyOfKind[kind]; got != rec.Remedy {
			t.Errorf("%s (%s): the report offers %q (analysis kind %q), the fix ran %s", id, rec.Title, got, kind, rec.Remedy)
			continue
		}
		a, ok, err := db.Analysis(rec.SourceID)
		switch {
		case err != nil || !ok:
			t.Errorf("%s (%s): no analysis: %v", id, rec.Title, err)
		case a.State != analysis.StateDone || analysis.KindOf(a) != kind:
			t.Errorf("%s (%s): analysis %s of kind %s, want done of kind %s", id, rec.Title, a.State, analysis.KindOf(a), kind)
		case a.ServerPath != x.File.Path || a.Size != x.File.Size || a.ModTime.IsZero():
			t.Errorf("%s (%s): analysis of %s, %d bytes; the report has %s, %d bytes", id, rec.Title, a.ServerPath, a.Size, x.File.Path, x.File.Size)
		case a.RemuxRefusal != "" || a.AudioRefusal != "" || a.SubtitleRefusal != "":
			t.Errorf("%s (%s): the analysis refused the fix", id, rec.Title)
		case !a.FinishedAt.Before(rec.QueuedAt):
			t.Errorf("%s (%s): analysed %v, after the fix was asked for %v", id, rec.Title, a.FinishedAt, rec.QueuedAt)
		case kind == diagnose.AnalysisSubtitle && (!diagnose.SameTrack(a.SubtitleTrack, diagnose.FixTrack(*x)) ||
			!diagnose.SameTrack(rec.SubtitleTrack, diagnose.FixTrack(*x))):
			t.Errorf("%s (%s): track %+v analysed, %+v fixed; the report names %+v", id, rec.Title,
				a.SubtitleTrack, rec.SubtitleTrack, diagnose.FixTrack(*x))
		}
	}
}

// History shows no "Not in the latest scan yet" next to a stage 3 fix the
// owner confirmed: the fake lists each copy as a second version of its film
// and the SRT as an external subtitle of its film, as a library scan after
// the fix does, so a report made now (as run.sh makes one) lists them. The
// copies read as one title with the original, which stays the default; the
// SRT is no title or version, so it has no tile; and the film's result says
// the service's own SRT is there to pick.
func TestStage3CopiesAreListed(t *testing.T) {
	fixer, db := runShFixer(t, t.TempDir())
	defer db.Close()
	jf := httptest.NewServer(fakeHandler(t.Logf))
	defer jf.Close()
	raw, err := os.ReadFile(filepath.Join("..", "..", "profiles", profileID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var prof diagnose.Profile
	if err := json.Unmarshal(raw, &prof); err != nil {
		t.Fatal(err)
	}
	h := server.New(server.Config{Library: jellyfin.New(jf.URL, "demo-api-key"), Profiles: []diagnose.Profile{prof},
		Observed: db, Players: db, Captures: db, Analysis: storedAnalyses{db: db}, Fixes: fixer, Prefs: db,
		Reports: server.SQLReports{DB: db}}).Handler()
	do := func(method, path, body string, code int, v any) {
		t.Helper()
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, httptest.NewRequest(method, "http://127.0.0.1:8787"+path, strings.NewReader(body)))
		if rw.Code != code || json.Unmarshal(rw.Body.Bytes(), v) != nil {
			t.Fatalf("%s %s: %d %s", method, path, rw.Code, rw.Body)
		}
	}
	var rep struct {
		Results []diagnose.Result `json:"results"`
	}
	do("POST", "/api/v1/reports", `{"profile_id":"`+profileID+`"}`, 201, &rep)
	var hist struct {
		Fixes []struct {
			ID             string `json:"id"`
			Tile           string `json:"tile"`
			DefaultVersion string `json:"default_version"`
		} `json:"fixes"`
	}
	do("GET", "/api/v1/fixes", "", 200, &hist)
	type shown struct{ tile, def string }
	tiles := map[string]shown{}
	for _, f := range hist.Fixes {
		tiles[f.ID] = shown{f.Tile, f.DefaultVersion}
	}
	resultOf := func(match func(diagnose.File) bool) *diagnose.Result {
		for i := range rep.Results {
			if match(rep.Results[i].File) {
				return &rep.Results[i]
			}
		}
		return nil
	}

	for _, id := range []string{"demo-fix-11", "demo-fix-12", "demo-fix-13"} {
		rec, ok, err := db.Fix(id)
		if err != nil || !ok || rec.Result == nil {
			t.Fatalf("%s: %v, %v", id, ok, err)
		}
		got, ok := tiles[id]
		if !ok {
			t.Errorf("%s: not in History", id)
			continue
		}
		if rec.Remedy == fixqueue.RemedySRTSidecar {
			if got != (shown{}) {
				t.Errorf("%s (%s): tile %+v; want none once the SRT is listed", id, rec.Title, got)
			}
			film := resultOf(func(f diagnose.File) bool { return f.SourceID == rec.SourceID })
			if film == nil {
				t.Fatalf("%s: the film is not in the report", id)
			}
			own := slices.ContainsFunc(film.File.Subtitles, func(s diagnose.Subtitle) bool {
				return s.External && s.Own && diagnose.IsSRT(s)
			})
			if !own {
				t.Errorf("%s (%s): the report lists no own SRT beside the film: %+v", id, rec.Title, film.File.Subtitles)
			}
			// The film's own tracks keep their numbers inside the film, so the
			// finding names the track the SRT was made from.
			picked := slices.ContainsFunc(film.Findings, func(f diagnose.Finding) bool {
				return f.Code == "subtitle_burn_in" && f.Remedy == "advice" && strings.HasPrefix(f.Explain, "This service already made an SRT") &&
					f.SubtitleTrack != nil && f.SubtitleTrack.Index == srtStream
			})
			if !picked {
				t.Errorf("%s (%s): the report does not point to the service's own SRT: %+v", id, rec.Title, film.Findings)
			}
			continue
		}
		if want := (shown{grouping.Together, grouping.Original}); got != want {
			t.Errorf("%s (%s): tile %+v, want %+v", id, rec.Title, got, want)
		}
		listedAs := rec.ServerPath[:strings.LastIndex(rec.ServerPath, "/")+1] + filepath.Base(rec.Result.Sibling)
		cp := resultOf(func(f diagnose.File) bool { return f.Path == listedAs })
		switch {
		case cp == nil:
			t.Errorf("%s (%s): the copy %s is not in the report", id, rec.Title, listedAs)
		case cp.File.ItemID != rec.ItemID || cp.File.SourceID == rec.SourceID || cp.File.SourceOrder != 1 || cp.File.Size != rec.CopyBytes:
			t.Errorf("%s (%s): the copy is listed as %+v", id, rec.Title, cp.File)
		case cp.Verdict != diagnose.DirectPlay:
			t.Errorf("%s (%s): the copy's verdict is %s", id, rec.Title, cp.Verdict)
		}
	}
}
