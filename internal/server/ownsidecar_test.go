package server

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// A new report of two films, each with an untagged default ASS track and an
// untagged SRT beside it: the one whose SRT this service published says to
// pick it, the other still offers the sidecar, since nobody knows what
// language that SRT is in.
func TestAReportKnowsThisServicesOwnUntaggedSRT(t *testing.T) {
	ff := &fakeFixer{}
	untagged := func(id, name string) diagnose.File {
		return assFile(id, name, diagnose.Subtitle{Index: 2, Codec: "ass", Default: true},
			diagnose.Subtitle{Codec: "subrip", External: true, Path: "/srv/media/" + name + "/" + name + ".und.srt"})
	}
	mine := untagged("s-own", "Own Film (2024)")
	rig := newRigWithFixWorker(t, "", ff.run,
		func(fc *fixqueue.Config, db *store.Store) {
			fc.SRTOn = true
			if err := db.SaveFix(fixqueue.Record{ID: "made", Batch: "b", SourceID: "s-own", ServerPath: mine.Path,
				Remedy: fixqueue.RemedySRTSidecar, State: fixqueue.StateDone,
				Result: &fix.Result{Sibling: "/local/Own Film (2024)/Own Film (2024).und.srt"}}); err != nil {
				t.Fatal(err)
			}
		},
		func(cfg *Config) {
			cfg.Library = fakeLib{[]diagnose.File{mine, untagged("s-other", "Other Film (2024)")}}
			cfg.Profiles = []diagnose.Profile{srtProf}
		})
	_, rep := do(t, "POST", rig.url+"/api/v1/reports", "", `{"profile_id":"p"}`)
	if f := finding(t, rep, "s-own", diagnose.FindingSubtitleBurnIn); f["remedy"] != diagnose.RemedyAdvice ||
		!strings.Contains(f["explain"].(string), "This service already made") {
		t.Fatalf("its own SRT: %v", f)
	}
	if f := finding(t, rep, "s-other", diagnose.FindingSubtitleBurnIn); f["remedy"] != diagnose.RemedyLossy ||
		f["action"] != diagnose.ActionMakeSRTSidecar {
		t.Fatalf("an unknown SRT: %v", f)
	}
	// The report keeps that the server gave each SRT a path, never the path.
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), `"path_given":true`); n != 2 || strings.Contains(string(b), ".und.srt") {
		t.Fatalf("%d tracks with a path given, or a path kept: %s", n, b)
	}
}

// A listing shows a finished sidecar only by its own file: by the path the
// server gives, else (no path) by one more SRT file of its language and forced
// flag than the newest report from before the publish had. With no such report
// left, the report's own mark decides.
func TestListsSidecar(t *testing.T) {
	const film = "/srv/media/Film/Film.mkv"
	const dir = "/srv/media/Film/"
	done := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	rec := func(name string) fixqueue.Record {
		return fixqueue.Record{ID: "f1", ServerPath: film, Remedy: fixqueue.RemedySRTSidecar, State: fixqueue.StateDone,
			FinishedAt: done, Result: &fix.Result{Sibling: "/local/Film/" + name}}
	}
	eng, forced := rec("Film.eng.srt"), rec("Film.eng.forced.srt")
	srt := func(path, lang string, forced, own bool) diagnose.Subtitle {
		return diagnose.Subtitle{Codec: "srt", External: true, Path: path, Language: lang, Forced: forced, Own: own}
	}
	plain := srt("", "eng", false, false)
	fre := rec("Film.fre.srt")
	// given is how a stored report keeps a track the server gave a path for.
	given := func(lang string, own bool) diagnose.Subtitle {
		t := srt("", lang, false, own)
		t.PathGiven = true
		return t
	}
	type subs = []diagnose.Subtitle
	none := subs{}
	for _, c := range []struct {
		name   string
		rec    fixqueue.Record
		before subs // the film's subtitles in a report from before the publish; nil = no such report
		at     time.Duration
		now    subs
		want   bool
	}{
		{"its path", eng, none, time.Hour, subs{srt(dir+"Film.spa.srt", "spa", false, false), srt(dir+"Film.eng.srt", "eng", false, false)}, true},
		{"its path, another language name", eng, none, time.Hour, subs{srt(dir+"Film.eng.srt", "en", false, false)}, true},
		{"another path, same language", eng, none, time.Hour, subs{srt(dir+"Film.en.srt", "eng", false, false)}, false},
		{"its path, read before the publish", eng, none, -time.Hour, subs{srt(dir+"Film.eng.srt", "eng", false, false)}, false},
		{"no path, new", eng, none, time.Hour, subs{plain}, true},
		{"no path, another language", eng, none, time.Hour, subs{srt("", "spa", false, false)}, false},
		{"no path, another forced flag", eng, none, time.Hour, subs{srt("", "eng", true, false)}, false},
		{"no path, forced", forced, none, time.Hour, subs{srt("", "eng", true, false)}, true},
		{"no path, there already", eng, subs{plain}, time.Hour, subs{plain}, false},
		{"no path, there already, marked as ours", eng, subs{plain}, time.Hour, subs{srt("", "eng", false, true)}, false},
		{"no path, one more than before", eng, subs{plain}, time.Hour, subs{plain, plain}, true},
		{"no path, an undone sidecar of ours before", eng, subs{srt("", "eng", false, true)}, time.Hour, subs{plain}, true},
		{"no path, no report before, not marked", eng, nil, time.Hour, subs{plain}, false},
		{"no path, no report before, marked", eng, nil, time.Hour, subs{srt("", "eng", false, true)}, true},
		{"no path, the language's other code", fre, none, time.Hour, subs{srt("", "fra", false, false)}, true},
		{"no path, there already under the other code", fre, subs{srt("", "fre", false, false)}, time.Hour, subs{srt("", "fra", false, false)}, false},
		{"a path not kept, another SRT of the language", eng, none, time.Hour, subs{given("eng", false)}, false},
		{"a path not kept, marked as ours", eng, subs{given("eng", false)}, time.Hour, subs{given("eng", false), given("eng", true)}, true},
		{"a path not kept, ours under another language name", eng, none, time.Hour, subs{given("en", true)}, true},
		{"a track inside the film", eng, none, time.Hour, subs{{Codec: "subrip", Language: "eng"}}, false},
	} {
		s := New(Config{})
		report := func(id string, at time.Time, f diagnose.File) {
			if err := s.cfg.Reports.SaveReport(Report{ID: id, CreatedAt: at, Results: []diagnose.Result{{File: f}}}); err != nil {
				t.Fatal(err)
			}
		}
		if c.before != nil {
			report("before", done.Add(-2*time.Hour), diagnose.File{SourceID: "s", Path: film, Subtitles: c.before})
			// A newer one that misses the film does not hide what it had.
			report("other", done.Add(-time.Hour), diagnose.File{SourceID: "o", Path: "/srv/media/Other.mkv"})
		}
		report("now", done.Add(c.at), diagnose.File{SourceID: "s", Path: film, Subtitles: c.now})
		files, err := s.listedSources()
		if err != nil {
			t.Fatal(err)
		}
		for range 2 { // read, then remembered
			if got := s.listsSidecar(files, c.rec); got != c.want {
				t.Errorf("%s: %v, want %v", c.name, got, c.want)
			}
		}
	}
}

// A finished sidecar is "not scanned" only until a listing shows its own SRT,
// the stored report or the media server's own listing read since; another SRT
// of the film does not count. Listed, it has no tile: it is no title.
func TestAListedSidecarIsScanned(t *testing.T) {
	const film = "/srv/media/Film/Film.mkv"
	done := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	rec := fixqueue.Record{ID: "f1", SourceID: "s", ItemID: "i", ServerPath: film, Remedy: fixqueue.RemedySRTSidecar,
		State: fixqueue.StateDone, FinishedAt: done, Result: &fix.Result{Sibling: "/local/Film/Film.eng.srt"}}
	spa := diagnose.Subtitle{Codec: "subrip", External: true, Language: "spa"}
	eng := diagnose.Subtitle{Codec: "subrip", External: true, Language: "eng"}
	s := New(Config{Fixes: doneFixes{recs: []fixqueue.Record{rec}}})
	tile := func() string {
		t.Helper()
		vs, err := s.fixViews([]fixqueue.Record{rec})
		if err != nil {
			t.Fatal(err)
		}
		if v := vs[0]; v.DefaultVersion != "" || v.TileNote != "" {
			t.Fatalf("a sidecar shown as a version: %+v", v)
		}
		return vs[0].Tile
	}
	report := func(id string, at time.Duration, subs ...diagnose.Subtitle) {
		t.Helper()
		if err := s.cfg.Reports.SaveReport(Report{ID: id, CreatedAt: done.Add(at), Results: []diagnose.Result{
			{File: diagnose.File{ItemID: "i", SourceID: "s", Path: film, Subtitles: subs}}}}); err != nil {
			t.Fatal(err)
		}
	}
	report("before", -time.Hour, spa)
	if got := tile(); got != TileNotScanned {
		t.Fatalf("before any scan: %q", got)
	}
	report("not-scanned", time.Hour, spa)
	if got := tile(); got != TileNotScanned {
		t.Fatalf("another SRT counted: %q", got)
	}
	// The media server's own listing, as the test watcher read it last.
	s.listing.live = reportListing(&Report{Results: []diagnose.Result{{File: diagnose.File{ItemID: "i", SourceID: "s",
		Path: film, Subtitles: []diagnose.Subtitle{spa, eng}}}}}, done.Add(2*time.Hour))
	if got := tile(); got != "" {
		t.Fatalf("listed by the server: %q", got)
	}
	s.listing.live = listed{}
	report("after", 3*time.Hour, spa, eng)
	if got := tile(); got != "" {
		t.Fatalf("listed by the report: %q", got)
	}
}

// An external SRT is this service's own only when a published sidecar of that
// film is it: by the server's path of the track, else (no path given) when
// one external SRT alone has the sidecar's language and forced flag.
func TestMarkOwnSidecars(t *testing.T) {
	const film = "/srv/media/Untagged Film (2024)/Untagged Film (2024).mkv"
	const und = "/srv/media/Untagged Film (2024)/Untagged Film (2024).und.srt"
	rec := func(state fixqueue.State, remedy, name string) []fixqueue.Record {
		return []fixqueue.Record{{ServerPath: film, Remedy: remedy, State: state,
			Result: &fix.Result{Sibling: "/local/Untagged Film (2024)/" + name}}}
	}
	published := rec(fixqueue.StateDone, fixqueue.RemedySRTSidecar, "Untagged Film (2024).und.srt")
	forced := rec(fixqueue.StateDone, fixqueue.RemedySRTSidecar, "Untagged Film (2024).und.forced.srt")
	srt := func(path string, forced bool) diagnose.Subtitle {
		return diagnose.Subtitle{Codec: "subrip", External: true, Path: path, Forced: forced}
	}
	french := rec(fixqueue.StateDone, fixqueue.RemedySRTSidecar, "Untagged Film (2024).fre.srt")
	fra := diagnose.Subtitle{Codec: "srt", External: true, Language: "fra"}
	ass := diagnose.Subtitle{Index: 2, Codec: "ass", Default: true}
	inside := diagnose.Subtitle{Index: 3, Codec: "subrip"}
	for _, c := range []struct {
		name string
		recs []fixqueue.Record
		subs []diagnose.Subtitle
		own  []bool
	}{
		{"its path", published, []diagnose.Subtitle{ass, srt("/srv/media/Untagged Film (2024)/other.srt", false), srt(und, false)}, []bool{false, false, true}},
		{"another file", published, []diagnose.Subtitle{ass, srt("/srv/media/Untagged Film (2024)/other.srt", false)}, []bool{false, false}},
		{"no path, the only one", published, []diagnose.Subtitle{ass, inside, srt("", false)}, []bool{false, false, true}},
		{"no path, two alike", published, []diagnose.Subtitle{ass, srt("", false), srt("", false)}, []bool{false, false, false}},
		{"no path, another forced flag", forced, []diagnose.Subtitle{ass, srt("", false)}, []bool{false, false}},
		{"no path, forced", forced, []diagnose.Subtitle{ass, srt("", false), srt("", true)}, []bool{false, false, true}},
		{"no path, the language's other code", french, []diagnose.Subtitle{ass, srt("", false), fra}, []bool{false, false, true}},
		{"undone", rec(fixqueue.StateUndone, fixqueue.RemedySRTSidecar, "Untagged Film (2024).und.srt"), []diagnose.Subtitle{ass, srt(und, false)}, []bool{false, false}},
		{"a film's copy", rec(fixqueue.StateDone, fixqueue.RemedyRemuxToMKV, "Untagged Film (2024) - Remux.mkv"), []diagnose.Subtitle{ass, srt(und, false)}, []bool{false, false}},
		{"nothing made", nil, []diagnose.Subtitle{ass, srt(und, false)}, []bool{false, false}},
	} {
		files := []diagnose.File{{Path: film, Subtitles: c.subs}, {Path: "/srv/media/Other.mkv", Subtitles: c.subs}}
		markOwnSidecars(files, c.recs)
		var got []bool
		for _, s := range files[0].Subtitles {
			got = append(got, s.Own)
		}
		if !reflect.DeepEqual(got, c.own) {
			t.Errorf("%s: %v, want %v", c.name, got, c.own)
		}
		for _, s := range append(files[1].Subtitles, c.subs...) {
			if s.Own {
				t.Errorf("%s: another film's track, or the library's own list, was marked", c.name)
			}
		}
	}
	// The mark says which track the SRT was made from, by path and by name.
	for _, path := range []string{und, ""} {
		recs := rec(fixqueue.StateDone, fixqueue.RemedySRTSidecar, "Untagged Film (2024).und.srt")
		recs[0].SubtitleTrack = &diagnose.SubtitleTrack{Index: 2}
		files := []diagnose.File{{Path: film, Subtitles: []diagnose.Subtitle{ass, srt(path, false)}}}
		markOwnSidecars(files, recs)
		if s := files[0].Subtitles; !s[1].Own || !diagnose.SameTrack(s[1].OwnTrack, recs[0].SubtitleTrack) || s[0].OwnTrack != nil {
			t.Errorf("path %q: %+v", path, s)
		}
	}
	// The path tells files apart inside the server; a report never carries it.
	if b, _ := json.Marshal(srt(und, false)); strings.Contains(string(b), "Untagged") {
		t.Fatalf("a report would carry the subtitle's path: %s", b)
	}
}
