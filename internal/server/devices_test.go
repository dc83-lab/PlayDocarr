package server

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

func TestDeviceSeedsAreConfirmedPlayersWithAKnownProfile(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	ps := []players.Player{
		{ID: "a", Device: "TV", Client: "App", State: players.StateMine, ProfileID: "p", LastSeen: t0},
		{ID: "b", Device: "TV", Client: "Other", State: players.StateMine, ProfileID: "", LastSeen: t0},
		{ID: "c", Device: "Guest", Client: "App", State: players.StateNotMine, ProfileID: "p", LastSeen: t0},
		{ID: "d", Device: "Old", Client: "App", State: players.StateMine, ProfileID: "removed", LastSeen: t0},
		{ID: "e", Device: "Unasked", Client: "App", State: players.StateUnasked, ProfileID: "p", LastSeen: t0},
	}
	got := deviceSeeds(ps, []diagnose.Profile{{ID: "p"}})
	if len(got) != 1 || got[0].PlayerID != "a" || got[0].Device != "TV" || got[0].Client != "App" ||
		got[0].ProfileID != "p" || !got[0].LastSeen.Equal(t0) {
		t.Fatalf("%+v", got)
	}
}

// The start-up step reads the players as the Devices screen sees them and
// makes the confirmed ones devices, once.
func TestSeedDevicesAtStartUp(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for _, o := range []diagnose.Observation{
		{DeviceID: "box", Device: "Living room", Client: "TV App", ClientVersion: "1", ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: t0},
		{DeviceID: "phone", Device: "Pixel", Client: "Mobile", ClientVersion: "2", ItemID: "i", SourceID: "s", Method: "Transcode", LastSeen: t0.Add(time.Hour)},
		{DeviceID: "guest", Device: "Guest TV", Client: "TV App", ClientVersion: "1", ItemID: "i", SourceID: "s", Method: "Transcode", LastSeen: t0.Add(2 * time.Hour)},
	} {
		if err := db.SaveObservation(o); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []players.Confirmation{
		{ID: players.ID("box", "TV App"), DeviceID: "box", Client: "TV App", State: players.StateMine, ProfileID: "tv"},
		{ID: players.ID("phone", "Mobile"), DeviceID: "phone", Client: "Mobile", State: players.StateMine, ProfileID: "mobile"},
		{ID: players.ID("guest", "TV App"), DeviceID: "guest", Client: "TV App", State: players.StateNotMine, ProfileID: "tv"},
	} {
		if err := db.SaveConfirmation(c); err != nil {
			t.Fatal(err)
		}
	}
	catalogue := []diagnose.Profile{{ID: "tv", Name: "TV"}, {ID: "mobile", Name: "Mobile"}}
	s := New(Config{Profiles: catalogue, Observed: db, Players: db, Devices: db, Now: func() time.Time { return t0 }})
	n, err := s.SeedDevices()
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	all, err := db.Devices()
	if err != nil || len(all) != 2 {
		t.Fatalf("%+v %v", all, err)
	}
	var got []string
	for _, d := range all {
		got = append(got, d.Name+"|"+d.ProfileID+"|"+strings.Join(d.PlayerIDs, ",")+"|"+map[bool]string{true: "default"}[d.IsDefault])
	}
	want := "Pixel — Mobile|mobile|" + players.ID("phone", "Mobile") + "|default\n" +
		"Living room — TV App|tv|" + players.ID("box", "TV App") + "|"
	if strings.Join(got, "\n") != want {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), want)
	}
	// The players themselves are unchanged.
	if conf, _ := db.Confirmations(); len(conf) != 3 {
		t.Fatalf("%+v", conf)
	}
	if n, err := s.SeedDevices(); err != nil || n != 0 {
		t.Fatalf("second start: %d %v", n, err)
	}
	// Without a device store there is nothing to do.
	if n, err := New(Config{}).SeedDevices(); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
}

// newDeviceRig is the access rig with a store that keeps devices, players,
// reports and the audit, a second catalogue profile "q", and one discovered
// player per name in seen (device id = name, app "App").
func newDeviceRig(t *testing.T, seen ...string) *accessRig {
	t.Helper()
	rig := newAccessRig(t, "env-owner-secret")
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for i, dev := range seen {
		o := diagnose.Observation{DeviceID: dev, Device: dev + " box", Client: "App", ClientVersion: "1",
			ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: t0.Add(time.Duration(i) * time.Minute)}
		if err := rig.tokens.SaveObservation(o); err != nil {
			t.Fatal(err)
		}
	}
	return rig.serve(t, "env-owner-secret", func(c *Config) {
		c.Profiles = append(c.Profiles, diagnose.Profile{ID: "q", Name: "Q", Tier: 4, Source: "test",
			Containers: []string{"mkv"}, VideoCodecs: []string{"hevc"}, AudioCodecs: []string{"ac3"}})
		c.Devices, c.Players, c.Observed, c.Audit = rig.tokens, rig.tokens, rig.tokens, rig.tokens
		c.Reports = SQLReports{rig.tokens}
	})
}

// Every role reads devices; only an owner writes them.
func TestDeviceRoutesByRole(t *testing.T) {
	const env = "env-owner-secret"
	rig := newDeviceRig(t)
	status, m := call(t, "POST", rig.url+"/api/v1/devices", env, "", `{"name":"Living-room TV","profile_id":"p"}`)
	if status != 201 {
		t.Fatalf("create: %d %v", status, m)
	}
	id := m["id"].(string)
	for _, who := range []string{"viewer", "bot"} {
		bearer := rig.secrets[who]
		refusal := "role_forbidden"
		if who == "bot" {
			// An agent reads devices through list_devices, nothing else.
			refusal = "agent_namespace_only"
			if status, m := call(t, "GET", rig.url+"/api/v1/agent/devices", bearer, "", ""); status != 200 || len(m["devices"].([]any)) != 1 {
				t.Errorf("bot lists: %d %v", status, m)
			}
		} else {
			if status, m := call(t, "GET", rig.url+"/api/v1/devices", bearer, "", ""); status != 200 || len(m["devices"].([]any)) != 1 {
				t.Errorf("%s lists: %d %v", who, status, m)
			}
			if status, m := call(t, "GET", rig.url+"/api/v1/devices/"+id, bearer, "", ""); status != 200 || m["name"] != "Living-room TV" {
				t.Errorf("%s reads one: %d %v", who, status, m)
			}
		}
		for _, req := range [][3]string{{"POST", "/api/v1/devices", `{"name":"x","profile_id":"p"}`},
			{"PUT", "/api/v1/devices/" + id, `{"name":"y"}`}, {"DELETE", "/api/v1/devices/" + id, ""}} {
			if status, m := call(t, req[0], rig.url+req[1], bearer, "", req[2]); status != 403 || m["error"] != refusal {
				t.Errorf("%s %s %s: %d %v", who, req[0], req[1], status, m)
			}
		}
	}
	admin := rig.secrets["admin"]
	if status, m := call(t, "PUT", rig.url+"/api/v1/devices/"+id, admin, "", `{"name":"Bedroom TV"}`); status != 200 || m["name"] != "Bedroom TV" {
		t.Fatalf("named owner renames: %d %v", status, m)
	}
	if status, m := call(t, "DELETE", rig.url+"/api/v1/devices/"+id, admin, "", ""); status != 200 || len(m["devices"].([]any)) != 0 {
		t.Fatalf("named owner deletes: %d %v", status, m)
	}
}

// A device shows its profile's name and its bound players; the default moves
// on a change and on deleting the default.
func TestDeviceLifecycleThroughTheAPI(t *testing.T) {
	const env = "env-owner-secret"
	rig := newDeviceRig(t, "box", "phone")
	box, phone := players.ID("box", "App"), players.ID("phone", "App")
	status, a := call(t, "POST", rig.url+"/api/v1/devices", env, "", `{"name":"TV","profile_id":"p","player_ids":["`+box+`"]}`)
	if status != 201 || a["is_default"] != true || a["profile_name"] != "P" {
		t.Fatalf("first device: %d %v", status, a)
	}
	pl := a["players"].([]any)
	if len(pl) != 1 {
		t.Fatalf("bound players: %v", pl)
	}
	if p := pl[0].(map[string]any); p["id"] != box || p["device"] != "box box" || p["client"] != "App" || p["last_seen"] == nil {
		t.Fatalf("bound player: %v", p)
	}
	status, b := call(t, "POST", rig.url+"/api/v1/devices", env, "", `{"name":"Phone","profile_id":"q","player_ids":["`+phone+`"],"default":true}`)
	if status != 201 || b["is_default"] != true {
		t.Fatalf("second device: %d %v", status, b)
	}
	aID, bID := a["id"].(string), b["id"].(string)
	if _, m := call(t, "GET", rig.url+"/api/v1/devices/"+aID, env, "", ""); m["is_default"] != false {
		t.Fatalf("the first is still the default: %v", m)
	}
	// default false changes nothing; true moves it back.
	if _, m := call(t, "PUT", rig.url+"/api/v1/devices/"+bID, env, "", `{"default":false}`); m["is_default"] != true {
		t.Fatalf("default false: %v", m)
	}
	if _, m := call(t, "PUT", rig.url+"/api/v1/devices/"+aID, env, "", `{"default":true,"profile_id":"q","player_ids":[]}`); m["is_default"] != true ||
		m["profile_id"] != "q" || len(m["player_ids"].([]any)) != 0 {
		t.Fatalf("change: %v", m)
	}
	// The unbound player may now go to the other device.
	if status, m := call(t, "PUT", rig.url+"/api/v1/devices/"+bID, env, "", `{"player_ids":["`+phone+`","`+box+`"]}`); status != 200 || len(m["player_ids"].([]any)) != 2 {
		t.Fatalf("bind both: %d %v", status, m)
	}
	// Deleting the default makes the oldest remaining one the default.
	status, m := call(t, "DELETE", rig.url+"/api/v1/devices/"+aID, env, "", "")
	left, _ := m["devices"].([]any)
	if status != 200 || len(left) != 1 || left[0].(map[string]any)["id"] != bID || left[0].(map[string]any)["is_default"] != true {
		t.Fatalf("delete the default: %d %v", status, m)
	}
	// Device writes are in the audit, a change or deletion with the device id as target.
	n := 0
	for _, row := range auditRows(t, rig) {
		if !strings.Contains(row.Route, "/devices") {
			continue
		}
		n++
		if row.Route != "POST /api/v1/devices" && !store.ValidDeviceID(row.Target) {
			t.Errorf("target: %+v", row)
		}
	}
	if n != 6 {
		t.Fatalf("%d device writes in the audit, want 6", n)
	}
}

func TestDeviceErrorCodes(t *testing.T) {
	const env = "env-owner-secret"
	rig := newDeviceRig(t, "box")
	box := players.ID("box", "App")
	status, m := call(t, "POST", rig.url+"/api/v1/devices", env, "", `{"name":"TV","profile_id":"p","player_ids":["`+box+`"]}`)
	if status != 201 {
		t.Fatalf("%d %v", status, m)
	}
	id := m["id"].(string)
	for _, c := range []struct {
		method, path, body string
		status             int
		code               string
	}{
		{"POST", "/api/v1/devices", `not json`, 400, "bad_request"},
		{"POST", "/api/v1/devices", `{"profile_id":"p"}`, 400, "bad_device_name"},
		{"POST", "/api/v1/devices", `{"name":"","profile_id":"p"}`, 400, "bad_device_name"},
		{"POST", "/api/v1/devices", `{"name":" TV","profile_id":"p"}`, 400, "bad_device_name"},
		{"POST", "/api/v1/devices", `{"name":"a<b>","profile_id":"p"}`, 400, "bad_device_name"},
		{"POST", "/api/v1/devices", `{"name":"` + strings.Repeat("a", 61) + `","profile_id":"p"}`, 400, "bad_device_name"},
		{"POST", "/api/v1/devices", `{"name":"tv","profile_id":"p"}`, 409, "device_name_taken"},
		{"POST", "/api/v1/devices", `{"name":"Other"}`, 400, "unknown_profile"},
		{"POST", "/api/v1/devices", `{"name":"Other","profile_id":"nope"}`, 400, "unknown_profile"},
		{"POST", "/api/v1/devices", `{"name":"Other","profile_id":"p","player_ids":["never-seen"]}`, 400, "unknown_player"},
		{"POST", "/api/v1/devices", `{"name":"Other","profile_id":"p","player_ids":[""]}`, 400, "unknown_player"},
		{"POST", "/api/v1/devices", `{"name":"Other","profile_id":"p","player_ids":["` + box + `"]}`, 409, "player_bound_elsewhere"},
		{"PUT", "/api/v1/devices/" + id, `{"name":"a/b"}`, 400, "bad_device_name"},
		{"PUT", "/api/v1/devices/" + id, `{"profile_id":""}`, 400, "unknown_profile"},
		{"PUT", "/api/v1/devices/" + id, `{"player_ids":["never-seen"]}`, 400, "unknown_player"},
		{"PUT", "/api/v1/devices/" + id, `[]`, 400, "bad_request"},
		{"GET", "/api/v1/devices/0123456789abcdef", "", 404, "not_found"},
		{"GET", "/api/v1/devices/not-an-id", "", 404, "not_found"},
		{"PUT", "/api/v1/devices/0123456789abcdef", `{"name":"x"}`, 404, "not_found"},
		{"DELETE", "/api/v1/devices/0123456789abcdef", "", 404, "not_found"},
	} {
		if status, m := call(t, c.method, rig.url+c.path, env, "", c.body); status != c.status || m["error"] != c.code {
			t.Errorf("%s %s %s: %d %v, want %d %s", c.method, c.path, c.body, status, m, c.status, c.code)
		}
	}
	// A refused change changed nothing.
	if _, m := call(t, "GET", rig.url+"/api/v1/devices/"+id, env, "", ""); m["name"] != "TV" || len(m["player_ids"].([]any)) != 1 {
		t.Fatalf("after refusals: %v", m)
	}
	// Its own name in another case is not a clash with itself.
	if status, m := call(t, "PUT", rig.url+"/api/v1/devices/"+id, env, "", `{"name":"tv"}`); status != 200 || m["name"] != "tv" {
		t.Fatalf("own name: %d %v", status, m)
	}
}

func TestDeviceRoutesWithoutAStore(t *testing.T) {
	s := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}, Version: "t"}).Handler())
	defer s.Close()
	if status, m := call(t, "GET", s.URL+"/api/v1/devices", "", "", ""); status != 200 || len(m["devices"].([]any)) != 0 || m["recording"] != false {
		t.Fatalf("list: %d %v", status, m)
	}
	if status, m := call(t, "POST", s.URL+"/api/v1/devices", "", "", `{"name":"TV","profile_id":"p"}`); status != 503 || m["error"] != "devices_unavailable" {
		t.Fatalf("create: %d %v", status, m)
	}
	if status, m := call(t, "GET", s.URL+"/api/v1/devices/0123456789abcdef", "", "", ""); status != 404 || m["error"] != "not_found" {
		t.Fatalf("one: %d %v", status, m)
	}
	if status, m := call(t, "POST", s.URL+"/api/v1/reports", "", "", `{"device_id":"0123456789abcdef"}`); status != 404 || m["error"] != "unknown_device" {
		t.Fatalf("report by device: %d %v", status, m)
	}
	if status, m := call(t, "POST", s.URL+"/api/v1/reports", "", "", `{}`); status != 404 || m["error"] != "unknown_profile" {
		t.Fatalf("report for no device: %d %v", status, m)
	}
}

// A report is asked by profile (as before), by device or for the default
// device; one made for a device records it, and keeps the name it had.
func TestReportsByDevice(t *testing.T) {
	const env = "env-owner-secret"
	rig := newDeviceRig(t)
	post := func(body string) (int, map[string]any) {
		return call(t, "POST", rig.url+"/api/v1/reports", env, "", body)
	}
	// No device yet: neither field is the old error; by profile works as before.
	for _, body := range []string{`{}`, ``, `{"profile_id":""}`} {
		if status, m := post(body); status != 404 || m["error"] != "unknown_profile" {
			t.Fatalf("%q with no device: %d %v", body, status, m)
		}
	}
	status, old := post(`{"profile_id":"p"}`)
	if _, has := old["device_id"]; status != 201 || has {
		t.Fatalf("by profile: %d %v", status, old)
	}
	_, tv := call(t, "POST", rig.url+"/api/v1/devices", env, "", `{"name":"TV","profile_id":"q"}`)
	_, ph := call(t, "POST", rig.url+"/api/v1/devices", env, "", `{"name":"Phone","profile_id":"p"}`)
	tvID, phID := tv["id"].(string), ph["id"].(string)

	status, byDefault := post(`{}`)
	if status != 201 || byDefault["device_id"] != tvID || byDefault["device_name"] != "TV" || byDefault["profile"].(map[string]any)["id"] != "q" {
		t.Fatalf("default device: %d %v", status, byDefault)
	}
	if status, m := post(``); status != 201 || m["device_id"] != tvID {
		t.Fatalf("empty body: %d %v", status, m)
	}
	status, byDevice := post(`{"device_id":"` + phID + `"}`)
	if status != 201 || byDevice["device_id"] != phID || byDevice["device_name"] != "Phone" || byDevice["profile"].(map[string]any)["id"] != "p" {
		t.Fatalf("by device: %d %v", status, byDevice)
	}
	for _, c := range []struct {
		body   string
		status int
		code   string
	}{
		{`{"device_id":"0123456789abcdef"}`, 404, "unknown_device"},
		{`{"device_id":"Phone"}`, 404, "unknown_device"},
		{`{"device_id":"` + phID + `","profile_id":"p"}`, 400, "bad_request"},
		{`{"profile_id":"nope"}`, 404, "unknown_profile"},
		{`not json`, 400, "bad_request"},
	} {
		if status, m := post(c.body); status != c.status || m["error"] != c.code {
			t.Errorf("%s: %d %v, want %d %s", c.body, status, m, c.status, c.code)
		}
	}
	// A later rename or deletion does not rewrite the report.
	call(t, "PUT", rig.url+"/api/v1/devices/"+phID, env, "", `{"name":"Old phone"}`)
	call(t, "DELETE", rig.url+"/api/v1/devices/"+phID, env, "", "")
	if _, m := call(t, "GET", rig.url+"/api/v1/reports/"+byDevice["id"].(string), env, "", ""); m["device_name"] != "Phone" || m["device_id"] != phID {
		t.Fatalf("stored report: %v", m)
	}
	// The list shows the device on new reports and none on the old one.
	_, list := call(t, "GET", rig.url+"/api/v1/reports", rig.secrets["viewer"], "", "")
	rows := map[string]map[string]any{}
	for _, r := range list["reports"].([]any) {
		row := r.(map[string]any)
		rows[row["id"].(string)] = row
	}
	if len(rows) != 4 {
		t.Fatalf("%d reports listed: %v", len(rows), list)
	}
	if row := rows[old["id"].(string)]; row == nil || row["profile_id"] != "p" || row["device_id"] != nil || row["device_name"] != nil {
		t.Fatalf("old report: %v", row)
	}
	if row := rows[byDevice["id"].(string)]; row["device_id"] != phID || row["device_name"] != "Phone" || row["profile_id"] != "p" {
		t.Fatalf("device report: %v", row)
	}
	// An agent asks a report by device through diagnose; a read token may not.
	if status, m := call(t, "POST", rig.url+"/api/v1/agent/diagnose", rig.secrets["bot"], "", `{"device":"`+tvID+`","refresh":true}`); status != 200 || m["device_id"] != tvID || m["refreshed"] != true {
		t.Fatalf("agent: %d %v", status, m)
	}
	if status, m := call(t, "POST", rig.url+"/api/v1/reports", rig.secrets["viewer"], "", `{}`); status != 403 || m["error"] != "role_forbidden" {
		t.Fatalf("read: %d %v", status, m)
	}
}

// A device whose profile left the catalogue makes no report until it gets
// another one; it is still listed, without a profile name.
func TestReportForADeviceWhoseProfileIsGone(t *testing.T) {
	const env = "env-owner-secret"
	rig := newDeviceRig(t)
	d, err := rig.tokens.CreateDevice(store.Device{Name: "Old TV", ProfileID: "removed"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{}`, `{"device_id":"` + d.ID + `"}`} {
		status, m := call(t, "POST", rig.url+"/api/v1/reports", env, "", body)
		if msg, _ := m["message"].(string); status != 404 || m["error"] != "unknown_profile" || !strings.Contains(msg, "no longer in the catalogue") {
			t.Fatalf("%s: %d %v", body, status, m)
		}
	}
	if _, m := call(t, "GET", rig.url+"/api/v1/devices/"+d.ID, env, "", ""); m["profile_id"] != "removed" || m["profile_name"] != "" {
		t.Fatalf("%v", m)
	}
}

// The device error codes and fields are documented.
func TestOpenAPIDocumentsTheDeviceCodes(t *testing.T) {
	b, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"bad_device_name", "device_name_taken", "unknown_profile", "player_bound_elsewhere",
		"unknown_player", "unknown_device", "devices_unavailable", "device_id", "device_name", "#/components/schemas/Device"} {
		if !strings.Contains(string(b), code) {
			t.Errorf("openapi.yaml does not mention %s", code)
		}
	}
}
