package store

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// The schema while stored subtitle tracks had the media server's numbers.
const schemaBeforeFilmTrackNumbers = 23

// Nothing acts on a subtitle track number stored before tracks were counted
// inside the film: a playback forgets it, an analysis about it goes, and a
// report, an open plan and a fix not done name no track any more. What was
// about no track stays as it was, and so does a finished fix: its SRT was read
// from the film's stream of that number.
func TestTrackNumbersOfTheMediaServerAreDropped(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeFilmTrackNumbers], "subtitle_choices_server_numbers") {
		t.Fatalf("migration %d is not the track number one", schemaBeforeFilmTrackNumbers+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	at, on := time.Unix(1700000000, 0).UTC(), 4
	track := &diagnose.SubtitleTrack{Index: 4, Language: "eng"}
	finding := diagnose.Finding{Code: diagnose.FindingSubtitleBurnIn, Remedy: diagnose.RemedyLossy, Action: diagnose.ActionMakeSRTSidecar}
	named, asked := finding, finding
	named.SubtitleTrack = track
	asked.SubtitleChoices = []diagnose.SubtitleChoice{{Index: 3, Codec: "ass"}, {Index: 4, Codec: "ass"}}
	body := func(v any) json.RawMessage {
		t.Helper()
		b, err := json.Marshal(v)
		must(err)
		return b
	}
	must(s.SaveObservation(diagnose.Observation{DeviceID: "tv", ItemID: "i", SourceID: "film", Method: "Transcode", LastSeen: at,
		Reasons: []string{"SubtitleCodecNotSupported"}, UserID: "u", SubtitleIndex: &on}))
	must(s.SaveAnalysis(analysis.Record{SourceID: "film", State: analysis.StateDone, Kind: diagnose.AnalysisSubtitle, SubtitleTrack: track}))
	must(s.SaveAnalysis(analysis.Record{SourceID: "plain", State: analysis.StateDone, Kind: diagnose.AnalysisSubtitle}))
	must(s.SaveReport(ReportRow{ID: "r", CreatedAt: at, Summary: json.RawMessage(`{}`), Body: body([]diagnose.Finding{named, asked, finding})}))
	for _, state := range []string{"proposed", "running", "done"} {
		_, _, err := s.CreatePlan(PlanRow{ID: state, State: state, CreatedAt: at, Body: body(map[string]any{"subtitle_track": track})})
		must(err)
	}
	for _, state := range []fixqueue.State{fixqueue.StateQueued, fixqueue.StateRefused, fixqueue.StateUndone, fixqueue.StateDone} {
		must(s.SaveFix(fixqueue.Record{ID: string(state), SourceID: "film", State: state, Remedy: fixqueue.RemedySRTSidecar, SubtitleTrack: track}))
	}
	must(s.SaveFix(fixqueue.Record{ID: "flags", SourceID: "film", State: fixqueue.StateQueued, Remedy: fixqueue.RemedySRTSidecar}))
	_, err := s.db.Exec(`PRAGMA user_version = ` + strconv.Itoa(schemaBeforeFilmTrackNumbers))
	must(err)
	s.Close()

	s = open(t, path)
	defer s.Close()
	obs, err := s.Observations()
	if err != nil || len(obs) != 1 || obs[0].SubtitleIndex != nil || obs[0].UserID != "u" || len(obs[0].Reasons) != 1 {
		t.Fatalf("playback: %v %+v", err, obs)
	}
	if _, ok, err := s.Analysis("film"); err != nil || ok {
		t.Fatalf("the analysis of a named track stayed: %v", err)
	}
	if _, ok, err := s.Analysis("plain"); err != nil || !ok {
		t.Fatalf("the analysis about no track: %v %v", ok, err)
	}

	row, err := s.Report("r")
	must(err)
	var fds []diagnose.Finding
	must(json.Unmarshal(row.Body, &fds))
	if len(fds) != 3 || fds[0].SubtitleTrack == nil || fds[0].SubtitleTrack.Index >= 0 || fds[0].SubtitleTrack.Language != "eng" ||
		fds[1].SubtitleChoices != nil || fds[2].SubtitleTrack != nil || fds[2].Action != diagnose.ActionMakeSRTSidecar {
		t.Fatalf("report: %s", row.Body)
	}
	for state, kept := range map[string]bool{"proposed": false, "running": false, "done": true} {
		p, err := s.Plan(state)
		must(err)
		var got struct {
			Track diagnose.SubtitleTrack `json:"subtitle_track"`
		}
		must(json.Unmarshal(p.Body, &got))
		if (got.Track.Index == 4) != kept || !kept && got.Track.Index >= 0 {
			t.Errorf("a %s plan: %s", state, p.Body)
		}
	}
	for id, kept := range map[string]bool{"queued": false, "refused": false, "undone": false, "done": true} {
		rec, ok, err := s.Fix(id)
		if err != nil || !ok || rec.SubtitleTrack == nil || (rec.SubtitleTrack.Index == 4) != kept || !kept && rec.SubtitleTrack.Index >= 0 {
			t.Errorf("a %s fix: %v %v %+v", id, ok, err, rec.SubtitleTrack)
		}
	}
	if rec, ok, err := s.Fix("flags"); err != nil || !ok || rec.SubtitleTrack != nil {
		t.Errorf("a fix about no track: %v %v %+v", ok, err, rec.SubtitleTrack)
	}
}
