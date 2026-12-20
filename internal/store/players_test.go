package store

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/players"
)

func TestAnotherAppVersionMarksTheBoundReportStale(t *testing.T) {
	t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	pid := players.ID("box", "App")
	for _, c := range []struct {
		name    string
		origin  string
		player  string
		version string
		seen    time.Time
		stale   bool
	}{
		{"newer version", players.OriginClientReport, pid, "2", t1.Add(time.Hour), true},
		{"same version", players.OriginClientReport, pid, "1", t1.Add(time.Hour), false},
		{"seen before the report", players.OriginClientReport, pid, "2", t1.Add(-time.Hour), false},
		{"another player", players.OriginClientReport, "other", "2", t1.Add(time.Hour), false},
		{"a session profile", players.OriginSession, pid, "2", t1.Add(time.Hour), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := open(t, filepath.Join(t.TempDir(), "dpd.db"))
			defer s.Close()
			cp, _ := players.NewClientProfile("box", "tv", "App", "1", json.RawMessage(`{"a":1}`), t1)
			cp.Origin, cp.PlayerID, cp.Captured = c.origin, c.player, t1
			if err := s.SaveClientProfile(cp); err != nil {
				t.Fatal(err)
			}
			if err := s.MarkProfilesStale(pid, c.version, c.seen); err != nil {
				t.Fatal(err)
			}
			ps, err := s.ClientProfiles(false)
			if err != nil || len(ps) != 1 || (ps[0].StaleReason != "") != c.stale {
				t.Fatalf("%v %+v", err, ps)
			}
			if !c.stale {
				return
			}
			if ps[0].StaleReason != players.StaleVersion("2") {
				t.Fatal(ps[0].StaleReason)
			}
			// The same report bound again describes the player again.
			cp.Captured = c.seen.Add(time.Hour)
			s.SaveClientProfile(cp)
			if ps, _ = s.ClientProfiles(false); ps[0].StaleReason != "" {
				t.Fatal(ps[0].StaleReason)
			}
		})
	}
}

func TestOnboardingRecordsSurviveAReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cp, _ := players.NewClientProfile("box", "tv", "App", "1", json.RawMessage(`{"a":1}`), t1)
	if err := s.SaveClientProfile(cp); err != nil {
		t.Fatal(err)
	}
	cp.LastSeen = t1.Add(time.Hour) // the same profile again only moves last_seen
	if err := s.SaveClientProfile(cp); err != nil {
		t.Fatal(err)
	}
	changed, _ := players.NewClientProfile("box", "tv", "App", "1", json.RawMessage(`{"a":2}`), t1.Add(2*time.Hour))
	s.SaveClientProfile(changed)
	c := players.Confirmation{ID: players.ID("box", "App"), DeviceID: "box", Client: "App", State: players.StateMine, OpensIn: players.OpensInApp, UpdatedAt: t1}
	s.SaveConfirmation(c)
	c.OpensIn = players.OpensOtherApp
	s.SaveConfirmation(c)
	s.SaveSymptom(players.Symptom{ID: "x1", ItemID: "i", Kind: "stutter", CreatedAt: t1})
	s.SaveSymptom(players.Symptom{ID: "x2", ItemID: "i", Kind: "no_sound", CreatedAt: t1.Add(time.Minute)})
	s.Close()

	s = open(t, path)
	defer s.Close()
	ps, err := s.ClientProfiles(false)
	if err != nil || len(ps) != 2 {
		t.Fatalf("%v %+v", err, ps)
	}
	if ps[0].Hash != changed.Hash || ps[1].LastSeen != t1.Add(time.Hour) || ps[0].Profile != nil {
		t.Fatalf("%+v", ps)
	}
	withBody, _ := s.ClientProfiles(true)
	if string(withBody[1].Profile) != `{"a":1}` {
		t.Fatalf("%s", withBody[1].Profile)
	}
	cs, _ := s.Confirmations()
	if len(cs) != 1 || cs[0].OpensIn != players.OpensOtherApp {
		t.Fatalf("%+v", cs)
	}
	xs, _ := s.Symptoms()
	if len(xs) != 2 || xs[0].ID != "x2" {
		t.Fatalf("%+v", xs)
	}
}
