package store

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// The schema while a playback's key did not say which subtitles were on.
const schemaBeforeObservationSelection = 24

func playback(method string, sel diagnose.SubtitleSelection, track int, seen time.Time) diagnose.Observation {
	o := diagnose.Observation{DeviceID: "tv", Client: "App", ClientVersion: "1", ItemID: "i", SourceID: "film",
		Method: method, Selection: sel, LastSeen: seen}
	if track >= 0 {
		o.SubtitleIndex = &track
	}
	return o
}

// A direct playback with one subtitle track on does not overwrite a direct
// playback with another, nor one with subtitles off or a separate file; the
// same selection seen again only moves the date.
func TestPlaybacksAreKeptBySubtitleSelection(t *testing.T) {
	p := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, p)
	minute := func(n int) time.Time { return time.Unix(1700000000, 0).UTC().Add(time.Duration(n) * time.Minute) }
	for _, o := range []diagnose.Observation{
		playback("DirectPlay", diagnose.SelectionTrack, 3, minute(0)),
		playback("DirectPlay", diagnose.SelectionTrack, 4, minute(1)),
		playback("Transcode", diagnose.SelectionTrack, 3, minute(2)),
		playback("DirectPlay", diagnose.SelectionOff, -1, minute(3)),
		playback("DirectPlay", diagnose.SelectionFile, -1, minute(4)),
		playback("DirectPlay", diagnose.SelectionUnknown, -1, minute(5)),
		playback("DirectPlay", diagnose.SelectionTrack, 4, minute(6)), // seen again
	} {
		if err := s.SaveObservation(o); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	s = open(t, p)
	defer s.Close()
	got, err := s.Observations()
	if err != nil {
		t.Fatal(err)
	}
	want := []diagnose.Observation{ // newest first
		playback("DirectPlay", diagnose.SelectionTrack, 4, minute(6)),
		playback("DirectPlay", diagnose.SelectionUnknown, -1, minute(5)),
		playback("DirectPlay", diagnose.SelectionFile, -1, minute(4)),
		playback("DirectPlay", diagnose.SelectionOff, -1, minute(3)),
		playback("Transcode", diagnose.SelectionTrack, 3, minute(2)),
		playback("DirectPlay", diagnose.SelectionTrack, 3, minute(0)),
	}
	if len(got) != len(want) {
		t.Fatalf("%d rows, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.Method != w.Method || g.Selection != w.Selection || !g.LastSeen.Equal(w.LastSeen) ||
			(g.SubtitleIndex == nil) != (w.SubtitleIndex == nil) || g.SubtitleIndex != nil && *g.SubtitleIndex != *w.SubtitleIndex {
			t.Errorf("row %d: %+v, want %+v", i, g, w)
		}
	}
}

// A conversion for the subtitle track and another reason besides is not
// overwritten by a later one of the same track for the subtitle alone: the film
// stays a contradiction. The order the server lists the reasons in, or one
// listed twice, makes no new row.
func TestAConversionsReasonsArePartOfItsKey(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	defer s.Close()
	const subtitle, video = "SubtitleCodecNotSupported", "VideoCodecNotSupported"
	at := time.Unix(1700000000, 0).UTC()
	save := func(minute int, method string, track int, reasons ...string) {
		t.Helper()
		o := playback(method, diagnose.SelectionTrack, track, at.Add(time.Duration(minute)*time.Minute))
		o.Reasons = reasons
		if err := s.SaveObservation(o); err != nil {
			t.Fatal(err)
		}
	}
	save(0, "DirectPlay", 4)
	save(1, "Transcode", 3, subtitle, video)
	save(2, "Transcode", 3, video, subtitle, video)
	save(3, "Transcode", 3, subtitle)
	got, err := s.Observations()
	if err != nil || len(got) != 3 || len(got[0].Reasons) != 1 || !got[1].LastSeen.Equal(at.Add(2*time.Minute)) {
		t.Fatalf("%v %+v", err, got)
	}
	film := diagnose.File{ItemID: "i", SourceID: "film", Container: "mkv", Video: &diagnose.Video{Codec: "hevc"},
		Audio:     []diagnose.Audio{{Codec: "aac", Default: true}},
		Subtitles: []diagnose.Subtitle{{Index: 3, Codec: "ass", Language: "ukr"}, {Index: 4, Codec: "subrip", Language: "eng"}}}
	rs, _ := diagnose.Report([]diagnose.File{film}, diagnose.Profile{ID: "p", Containers: []string{"mkv"},
		VideoCodecs: []string{"hevc"}, AudioCodecs: []string{"aac"}}, got...)
	if rs[0].Verdict != diagnose.Unknown || rs[0].Findings[0].Code != "observed_conflict" {
		t.Fatalf("%s %+v", rs[0].Verdict, rs[0].Findings)
	}
}

// Playbacks stored before the selection was kept survive the rebuilt table,
// with the selection not known, and the next known one gets its own row. Their
// reasons are in the key as a new playback's are.
func TestEarlierPlaybacksHaveNoKnownSelection(t *testing.T) {
	if !strings.Contains(migrations[schemaBeforeObservationSelection], "observations_by_subtitle") {
		t.Fatalf("migration %d is not the subtitle selection one", schemaBeforeObservationSelection+1)
	}
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	// The table as the version before had it (migration 2).
	for _, q := range []string{
		`DROP TABLE observations`,
		migrations[1],
		`INSERT INTO observations(device_id, item_id, source_id, client, client_version, method, last_seen, seen, record) VALUES
			('tv', 'i', 'film', 'App', '1', 'DirectPlay', '2023-11-14T22:13:20Z', 7,
			 '{"device_id":"tv","client":"App","client_version":"1","item_id":"i","source_id":"film","method":"DirectPlay","last_seen":"2023-11-14T22:13:20Z","user_id":"u"}'),
			('tv', 'i', 'film', 'App', '1', 'Transcode', '2023-11-14T22:14:20Z', 2,
			 '{"device_id":"tv","client":"App","client_version":"1","item_id":"i","source_id":"film","method":"Transcode","last_seen":"2023-11-14T22:14:20Z","subtitle_index":3,"reasons":["VideoCodecNotSupported","AudioCodecNotSupported","VideoCodecNotSupported"]}')`,
		`PRAGMA user_version = ` + strconv.Itoa(schemaBeforeObservationSelection),
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()

	s = open(t, path)
	defer s.Close()
	if from, to := s.Schema(); from != schemaBeforeObservationSelection || to != len(migrations) {
		t.Fatalf("schema %d → %d", from, to)
	}
	got, err := s.Observations()
	if err != nil || len(got) != 2 || got[0].Method != "Transcode" || got[1].Method != "DirectPlay" || got[1].UserID != "u" ||
		got[0].SubtitleIndex == nil || *got[0].SubtitleIndex != 3 ||
		got[0].Selection != diagnose.SelectionUnknown || got[1].Selection != diagnose.SelectionUnknown {
		t.Fatalf("%v %+v", err, got)
	}
	var seen int
	if err := s.db.QueryRow(`SELECT seen FROM observations WHERE method = 'DirectPlay'`).Scan(&seen); err != nil || seen != 7 {
		t.Fatalf("times seen: %d %v", seen, err)
	}
	if err := s.SaveObservation(playback("DirectPlay", diagnose.SelectionTrack, 4, time.Unix(1800000000, 0))); err != nil {
		t.Fatal(err)
	}
	got, err = s.Observations()
	if err != nil || len(got) != 3 || got[0].Selection != diagnose.SelectionTrack || got[2].Selection != diagnose.SelectionUnknown {
		t.Fatalf("after a known one: %v %+v", err, got)
	}
	again := playback("Transcode", diagnose.SelectionUnknown, -1, time.Unix(1800000060, 0))
	again.Reasons = []string{"AudioCodecNotSupported", "VideoCodecNotSupported"}
	if err := s.SaveObservation(again); err != nil {
		t.Fatal(err)
	}
	if got, err = s.Observations(); err != nil || len(got) != 3 || got[0].Method != "Transcode" {
		t.Fatalf("the earlier conversion seen again: %v %+v", err, got)
	}
}

// A conversion polled before the server explained it (no reasons) never stands
// beside the same playback with its reasons: a later explained one replaces it,
// and an unexplained one after an explained one adds nothing.
func TestAnUnexplainedConversionGivesWayToItsReasons(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	three := 3
	conv := func(at time.Time, reasons ...string) diagnose.Observation {
		return diagnose.Observation{DeviceID: "d", Client: "App", ClientVersion: "1", ItemID: "i", SourceID: "s",
			Method: "Transcode", Selection: diagnose.SelectionTrack, SubtitleIndex: &three, Reasons: reasons, LastSeen: at}
	}
	for _, o := range []diagnose.Observation{conv(at), conv(at.Add(time.Minute), "SubtitleCodecNotSupported"), conv(at.Add(2 * time.Minute))} {
		if err := s.SaveObservation(o); err != nil {
			t.Fatal(err)
		}
	}
	obs, err := s.Observations()
	if err != nil {
		t.Fatal(err)
	}
	if len(obs) != 1 || len(obs[0].Reasons) != 1 {
		t.Fatalf("%+v", obs)
	}
}
