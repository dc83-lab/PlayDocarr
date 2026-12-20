package server

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// Two boxes run the same app: a report for one device hears only the players
// bound to it, and a profile-only report leaves out a player bound elsewhere.
func TestReportHearsOnlyItsDevicesPlayers(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t0 := time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC)
	for _, o := range []diagnose.Observation{
		{DeviceID: "streamer", Client: "TV App", ClientVersion: "1", ItemID: "i", SourceID: "s", Method: "Transcode", LastSeen: t0},
		{DeviceID: "amlogic", Client: "TV App", ClientVersion: "1", ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: t0},
		{DeviceID: "stick", Client: "TV App", ClientVersion: "1", ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: t0},
		{DeviceID: "phone", Client: "Mobile", ClientVersion: "1", ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: t0},
		{DeviceID: "streamer", Client: "Other App", ClientVersion: "9", ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: t0},
		{DeviceID: "guest", Client: "TV App", ClientVersion: "1", ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: t0},
	} {
		if err := db.SaveObservation(o); err != nil {
			t.Fatal(err)
		}
	}
	prof := diagnose.Profile{ID: "tv", MatchClients: []string{"TV App"}}
	// The guest box runs the same app, but the owner accepted another profile for it.
	if err := db.SaveConfirmation(players.Confirmation{ID: players.ID("guest", "TV App"), DeviceID: "guest", Client: "TV App",
		State: players.StateMine, ProfileID: "other"}); err != nil {
		t.Fatal(err)
	}
	// The living-room box has two apps bound; the report for the TV App profile hears only that app.
	streamer, err := db.CreateDevice(store.Device{Name: "Living room", ProfileID: "tv",
		PlayerIDs: []string{players.ID("streamer", "TV App"), players.ID("streamer", "Other App")}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateDevice(store.Device{Name: "Study", ProfileID: "tv", PlayerIDs: []string{players.ID("amlogic", "TV App")}}, t0); err != nil {
		t.Fatal(err)
	}
	bare, err := db.CreateDevice(store.Device{Name: "Bedroom", ProfileID: "tv"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{Profiles: []diagnose.Profile{prof}, Observed: db, Devices: db, Players: db})
	heard := func(dev *store.Device) []string {
		obs, err := s.observedFor(prof, dev)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, o := range obs {
			ids = append(ids, o.DeviceID)
		}
		return ids
	}
	same := func(got []string, want ...string) bool {
		if len(got) != len(want) {
			return false
		}
		in := map[string]bool{}
		for _, g := range got {
			in[g] = true
		}
		for _, w := range want {
			if !in[w] {
				return false
			}
		}
		return true
	}
	if got := heard(&streamer); !same(got, "streamer") {
		t.Fatalf("device with a bound player heard %v", got)
	}
	if got := heard(&bare); !same(got, "stick") {
		t.Fatalf("device with no player heard %v, want only the unbound same-app player", got)
	}
	if got := heard(nil); !same(got, "stick") {
		t.Fatalf("profile-only report heard %v", got)
	}
	// A report for no device is a device's only while that device has no player bound.
	if !reportIsFor("", "tv", bare) || reportIsFor("", "tv", streamer) || !reportIsFor(streamer.ID, "tv", streamer) {
		t.Fatal("reportIsFor")
	}
	// Without a device or player store the app name alone decides, as before.
	if obs, err := New(Config{Profiles: []diagnose.Profile{prof}, Observed: db}).observedFor(prof, nil); err != nil || len(obs) != 4 {
		t.Fatalf("no device store: %d %v", len(obs), err)
	}
}
