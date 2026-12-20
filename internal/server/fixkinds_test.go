package server

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// A device's player settings are its profile's: the zero value for an
// unknown device or a profile that names none.
func TestDevicePlayerSettings(t *testing.T) {
	const env = "env-owner-secret"
	rig := newAccessRig(t, env)
	db := rig.tokens
	named := prof
	named.ID = "named"
	named.PlayerSettings = &diagnose.PlayerSettings{RefreshRateSwitching: "Menu → Video → Match rate"}
	api := New(Config{Library: fakeLib{}, Profiles: []diagnose.Profile{prof, named}, Token: env, Tokens: db,
		Version: "test", Devices: db, Players: db, Observed: db, Audit: db})
	hs := httptest.NewServer(api.Handler())
	t.Cleanup(hs.Close)
	ids := map[string]string{}
	for _, p := range []string{"p", "named"} {
		status, dev := call(t, "POST", hs.URL+"/api/v1/devices", env, "", `{"name":"TV `+p+`","profile_id":"`+p+`"}`)
		if status != 201 {
			t.Fatalf("device: %d %v", status, dev)
		}
		ids[p] = dev["id"].(string)
	}
	if got := api.PlayerSettings(ids["named"]); got != *named.PlayerSettings {
		t.Fatalf("named: %+v", got)
	}
	if got := api.PlayerSettings(ids["p"]); got != (diagnose.PlayerSettings{}) {
		t.Fatalf("none named: %+v", got)
	}
	if got := api.PlayerSettings("no-such-device"); got != (diagnose.PlayerSettings{}) {
		t.Fatalf("unknown device: %+v", got)
	}
}

// Every role reads what a device remembers about kinds of fix; only an owner
// clears a record, which the audit journal records. A kind counts only for
// an app bound to the device.
func TestDeviceFixKindRoutes(t *testing.T) {
	const env = "env-owner-secret"
	rig := newAccessRig(t, env)
	db := rig.tokens
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for _, dev := range []string{"box", "phone"} {
		if err := db.SaveObservation(diagnose.Observation{DeviceID: dev, Device: dev + " box", Client: dev + " app",
			ClientVersion: "1", ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: t0}); err != nil {
			t.Fatal(err)
		}
	}
	var api *Server
	svc := plans.New(plans.Config{Store: db, Audit: db, Logf: t.Logf,
		BoundClients: func(id string) ([]string, error) { return api.BoundClients(id) }})
	lib := fakeLib{[]diagnose.File{{Title: "ok", Container: "mkv", Video: &diagnose.Video{Codec: "hevc"},
		Audio: []diagnose.Audio{{Codec: "ac3"}}}}}
	api = New(Config{Library: lib, Profiles: []diagnose.Profile{prof}, Token: env, Tokens: db, Version: "test",
		Devices: db, Players: db, Observed: db, Audit: db, Plans: svc})
	hs := httptest.NewServer(api.Handler())
	t.Cleanup(hs.Close)
	url := hs.URL

	status, dev := call(t, "POST", url+"/api/v1/devices", env, "",
		`{"name":"TV","profile_id":"p","player_ids":["`+players.ID("box", "box app")+`"]}`)
	if status != 201 {
		t.Fatalf("device: %d %v", status, dev)
	}
	id := dev["id"].(string)
	if cs, err := api.BoundClients(id); err != nil || len(cs) != 1 || cs[0] != "box app" {
		t.Fatalf("bound: %v %v", cs, err)
	}

	p7 := string(fix.RecipeP7ToP81)
	bound, err := db.UpsertFixKind(store.FixKind{DeviceID: id, Client: "box app", Recipe: p7, Revision: 1,
		State: plans.KindConfirmed, How: plans.HowSeenDirect, TestTitle: "A film", UpdatedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertFixKind(store.FixKind{DeviceID: id, Client: "phone app", Recipe: p7, Revision: 1,
		State: plans.KindDoesNotWork, UpdatedAt: t0}); err != nil {
		t.Fatal(err)
	}

	// An agent reaches none of it.
	for _, method := range []string{"GET", "DELETE"} {
		path := url + "/api/v1/devices/" + id + "/fix-kinds"
		if method == "DELETE" {
			path += "/" + bound.ID
		}
		if status, m := call(t, method, path, rig.secrets["bot"], "", ""); status != 403 || m["error"] != "agent_namespace_only" {
			t.Fatalf("an agent %s the fix kinds: %d %v", method, status, m)
		}
	}
	for _, who := range []string{"viewer"} {
		status, m := call(t, "GET", url+"/api/v1/devices/"+id+"/fix-kinds", rig.secrets[who], "", "")
		if status != 200 || m["device_id"] != id {
			t.Fatalf("%s reads: %d %v", who, status, m)
		}
		kinds := m["kinds"].([]any)
		if len(kinds) != len(fix.Recipes()) {
			t.Fatalf("kinds: %v", kinds)
		}
		// The unbound app's does_not_work does not count; the bound app confirms.
		k0 := kinds[0].(map[string]any)
		if k0["recipe"] != p7 || k0["state"] != plans.KindConfirmed || k0["name"] != fix.KindName(fix.RecipeP7ToP81) {
			t.Fatalf("p7 status: %v", k0)
		}
		if k1 := kinds[1].(map[string]any); k1["state"] != plans.KindNotTested {
			t.Fatalf("hdr10+ status: %v", k1)
		}
		recs := m["records"].([]any)
		if len(recs) != 2 {
			t.Fatalf("records: %v", recs)
		}
		for _, x := range recs {
			r := x.(map[string]any)
			if want := r["client"] == "box app"; r["bound"] != want || r["current"] != true {
				t.Fatalf("record: %v", r)
			}
		}
		if status, m := call(t, "DELETE", url+"/api/v1/devices/"+id+"/fix-kinds/"+bound.ID, rig.secrets[who], "", ""); status != 403 ||
			m["error"] != "role_forbidden" {
			t.Fatalf("%s clears: %d %v", who, status, m)
		}
	}

	// Unknown device and record.
	if status, _ := call(t, "GET", url+"/api/v1/devices/0123456789abcdef/fix-kinds", env, "", ""); status != 404 {
		t.Fatalf("unknown device: %d", status)
	}
	if status, m := call(t, "DELETE", url+"/api/v1/devices/"+id+"/fix-kinds/nope", env, "", ""); status != 404 || m["error"] != "not_found" {
		t.Fatalf("unknown record: %d %v", status, m)
	}

	// The owner clears: the kind is not tested again, the answer names the record.
	status, m := call(t, "DELETE", url+"/api/v1/devices/"+id+"/fix-kinds/"+bound.ID, rig.secrets["admin"], "", "")
	if status != 200 {
		t.Fatalf("clear: %d %v", status, m)
	}
	if c := m["cleared"].(map[string]any); c["id"] != bound.ID || c["test_title"] != "A film" {
		t.Fatalf("cleared: %v", c)
	}
	if k0 := m["kinds"].([]any)[0].(map[string]any); k0["state"] != plans.KindNotTested {
		t.Fatalf("after clear: %v", k0)
	}
	if recs := m["records"].([]any); len(recs) != 1 {
		t.Fatalf("records after clear: %v", recs)
	}
	rows, err := db.AuditRows(20, 0)
	if err != nil {
		t.Fatal(err)
	}
	var cleared, routed bool
	for _, r := range rows {
		cleared = cleared || (r.Code == "fix_kind_cleared" && r.TokenName == "admin" && r.Role == store.RoleOwner)
		routed = routed || (r.Route == "DELETE /api/v1/devices/{id}/fix-kinds/{kindID}" && r.Outcome == store.AuditOK)
	}
	if !cleared || !routed {
		t.Fatalf("audit: %+v", rows)
	}
}
