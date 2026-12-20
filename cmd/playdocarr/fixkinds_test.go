package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// playdocarr device kinds reads a device's memory of kinds of fix and clears one
// record; list_devices shows the statuses under fix_kinds.
func TestCLIDeviceKinds(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if err := db.SaveObservation(diagnose.Observation{DeviceID: "box", Device: "Box", Client: "App", ClientVersion: "1",
		ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: t0}); err != nil {
		t.Fatal(err)
	}
	var api *server.Server
	svc := plans.New(plans.Config{Store: db, Audit: db,
		BoundClients: func(id string) ([]string, error) { return api.BoundClients(id) }})
	api = server.New(server.Config{Profiles: []diagnose.Profile{{ID: "tv", Name: "Example TV"}},
		Observed: db, Players: db, Devices: db, Tokens: db, Audit: db, Plans: svc, Version: "t"})
	hs := httptest.NewServer(api.Handler())
	defer hs.Close()
	t.Setenv("PLAYDOCARR_SERVER", hs.URL)
	t.Setenv("PLAYDOCARR_API_TOKEN", "")

	var out bytes.Buffer
	if err := deviceCmd([]string{"add", "TV", "--profile", "tv", "--player", players.ID("box", "App")}, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := deviceCmd([]string{"kinds", "TV"}, &out); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), `"TV"`, fix.KindName(fix.RecipeP7ToP81)+" (dv_p7_to_p81 r1): not tested",
		"nothing remembered yet")

	ds, _ := db.Devices()
	rec, err := db.UpsertFixKind(store.FixKind{DeviceID: ds[0].ID, Client: "App", Recipe: string(fix.RecipeP7ToP81),
		Revision: 1, State: plans.KindConfirmed, How: plans.HowSeenDirect, TestTitle: "A film", UpdatedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertFixKind(store.FixKind{DeviceID: ds[0].ID, Client: "Old app", Recipe: string(fix.RecipeP7ToP81),
		Revision: 1, State: plans.KindDoesNotWork, UpdatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := deviceCmd([]string{"kind", "tv"}, &out); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "(dv_p7_to_p81 r1): confirmed — seen playing directly · test film \"A film\"",
		"on App", rec.ID+"  dv_p7_to_p81 r1  App  confirmed", "Old app  does not work",
		"[does not count: app not bound now]", "playdocarr device kinds clear "+ds[0].ID+" RECORD_ID")

	// Clear one: the kind is not tested again.
	out.Reset()
	if err := deviceCmd([]string{"kinds", "clear", "TV", rec.ID}, &out); err != nil {
		t.Fatal(err)
	}
	wantText(t, out.String(), "cleared: "+rec.ID+" dv_p7_to_p81 r1 on App (confirmed)", "(dv_p7_to_p81 r1): not tested")
	if err := deviceCmd([]string{"kinds", "clear", "TV", rec.ID}, &out); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("cleared twice: %v", err)
	}

	// --json passes the API answer through; usage errors.
	out.Reset()
	if err := deviceCmd([]string{"kinds", "TV", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var a struct {
		Records []map[string]any `json:"records"`
	}
	if err := json.Unmarshal(out.Bytes(), &a); err != nil || len(a.Records) != 1 {
		t.Fatalf("%v %s", err, out.String())
	}
	for _, args := range [][]string{{"kinds"}, {"kinds", "clear", "TV"}, {"kinds", "TV", "extra"}} {
		if err := deviceCmd(args, &out); err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Errorf("%v: %v", args, err)
		}
	}
}
