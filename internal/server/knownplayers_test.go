package server

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// fakeDeviceList is a media server that keeps a device list (Jellyfin, Emby).
type fakeDeviceList struct {
	fakeLib
	devices []mediaserver.KnownDevice
	err     error
	calls   *int
}

func (f fakeDeviceList) KnownDevices(context.Context) ([]mediaserver.KnownDevice, error) {
	if f.calls != nil {
		*f.calls++
	}
	return f.devices, f.err
}

func TestKnownPlayersNewestFirstWithoutSeenOnes(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC)
	ds := []mediaserver.KnownDevice{
		{DeviceID: "old", Name: "Old box", App: "Other", LastActivity: t0.Add(-48 * time.Hour)},
		{DeviceID: "never", Name: "No date", App: "Other"},
		{DeviceID: "tv", Name: "Living room", App: "TV App", AppVersion: "2", LastUser: "viewer", LastActivity: t0},
		{DeviceID: "seen", Name: "Seen", App: "TV App", LastActivity: t0.Add(time.Hour)},
		{DeviceID: "tv", Name: "Living room", App: "TV App", LastActivity: t0}, // a repeat
	}
	p := prof
	p.MatchClients = []string{"TV App"}
	got := knownPlayers(ds, map[string]bool{players.ID("seen", "TV App"): true}, []diagnose.Profile{p})
	if len(got) != 3 || got[0].DeviceID != "tv" || got[1].DeviceID != "old" || got[2].DeviceID != "never" {
		t.Fatalf("%+v", got)
	}
	tv := got[0]
	if tv.ID != players.ID("tv", "TV App") || tv.Device != "Living room" || tv.Client != "TV App" || tv.ClientVersion != "2" ||
		tv.LastUser != "viewer" || !tv.LastActivity.Equal(t0) || tv.SuggestedProfile != "p" {
		t.Fatalf("%+v", tv)
	}
	if got[2].LastActivity != nil || got[1].SuggestedProfile != "" {
		t.Fatalf("%+v", got[1:])
	}
	// The suggestion comes only from what the caller offers (the profiles for the connected kind).
	if k := knownPlayers(ds[2:3], nil, nil); k[0].SuggestedProfile != "" {
		t.Fatalf("%+v", k)
	}
}

// The device step's list, end to end: the server's device list without the
// players already seen, a device bound to one before it ever played and named
// from the list, and the same player id once it plays.
func TestKnownPlayersBindLikeSeenOnes(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t0 := time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC)
	if err := db.SaveObservation(diagnose.Observation{DeviceID: "phone", Device: "Phone", Client: "Mobile", ItemID: "i", SourceID: "s",
		Method: "DirectPlay", LastSeen: t0}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	lib := fakeDeviceList{devices: []mediaserver.KnownDevice{
		{DeviceID: "phone", Name: "Phone", App: "Mobile", LastActivity: t0},
		{DeviceID: "box", Name: "Second box", App: "TV App", AppVersion: "0.18", LastUser: "viewer", LastActivity: t0.Add(-time.Hour)},
	}, calls: &calls}
	p := prof
	p.MatchClients = []string{"TV App"}
	api := New(Config{Library: lib, Profiles: []diagnose.Profile{p}, Observed: db, Players: db, Devices: db, Now: time.Now})
	s := httptest.NewServer(api.Handler())
	defer s.Close()
	u := s.URL + "/api/v1"

	// The device list says nothing stored: no device until one is bound.
	resp, m := do(t, "GET", u+"/players/known", "", "")
	ks, _ := m["players"].([]any)
	if resp.StatusCode != 200 || m["supported"] != true || m["media_server_kind"] != "jellyfin" || len(ks) != 1 {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	k := ks[0].(map[string]any)
	id := players.ID("box", "TV App")
	if k["id"] != id || k["device"] != "Second box" || k["client"] != "TV App" || k["client_version"] != "0.18" ||
		k["last_user"] != "viewer" || k["suggested_profile"] != "p" || k["last_activity"] == nil {
		t.Fatalf("%v", k)
	}
	if _, m := do(t, "GET", u+"/devices", "", ""); len(m["devices"].([]any)) != 0 {
		t.Fatalf("reading the list stored a device: %v", m)
	}

	// Binding it works like binding a seen player, and the device names it.
	resp, dev := do(t, "POST", u+"/devices", "", `{"name":"Second box","profile_id":"p","player_ids":["`+id+`"]}`)
	if resp.StatusCode != 201 {
		t.Fatalf("%d %v", resp.StatusCode, dev)
	}
	b := dev["players"].([]any)[0].(map[string]any)
	if b["id"] != id || b["device"] != "Second box" || b["client"] != "TV App" || b["known_to_server"] != true || b["last_seen"] != nil {
		t.Fatalf("%v", b)
	}
	// A bound one is still listed by the server; the page leaves it out as bound.
	// An id neither seen nor on the server's list is refused.
	if resp, m := do(t, "POST", u+"/devices", "", `{"name":"Ghost","profile_id":"p","player_ids":["0123456789abcdef"]}`); resp.StatusCode != 400 || m["error"] != "unknown_player" {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	// A seen player is bound without asking the media server.
	before := calls
	if resp, m := do(t, "POST", u+"/devices", "", `{"name":"Phone","profile_id":"p","player_ids":["`+players.ID("phone", "Mobile")+`"]}`); resp.StatusCode != 201 {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	if calls != before {
		t.Fatal("binding a seen player asked the media server")
	}

	// Once it plays it is the same player, now seen.
	if err := db.SaveObservation(diagnose.Observation{DeviceID: "box", Device: "Second box", Client: "TV App", ClientVersion: "0.18",
		ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	_, got := do(t, "GET", u+"/devices/"+dev["id"].(string), "", "")
	if b := got["players"].([]any)[0].(map[string]any); b["last_seen"] == nil || b["known_to_server"] != nil {
		t.Fatalf("%v", b)
	}
	if _, m := do(t, "GET", u+"/players/known", "", ""); len(m["players"].([]any)) != 0 {
		t.Fatalf("a player seen playing is still offered as only known: %v", m)
	}
}

func TestKnownPlayersWhereTheServerHasNoList(t *testing.T) {
	// Plex keeps no device list: supported false, no players, and the page keeps "No player seen yet".
	s := httptest.NewServer(New(Config{Library: fakeLib{}, Profiles: []diagnose.Profile{prof}}).Handler())
	defer s.Close()
	if resp, m := do(t, "GET", s.URL+"/api/v1/players/known", "", ""); resp.StatusCode != 200 || m["supported"] != false || len(m["players"].([]any)) != 0 {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	// A server that does not answer is said as such.
	bad := httptest.NewServer(New(Config{Library: fakeDeviceList{err: errors.New("jellyfin: HTTP 500")}, Profiles: []diagnose.Profile{prof}}).Handler())
	defer bad.Close()
	if resp, m := do(t, "GET", bad.URL+"/api/v1/players/known", "", ""); resp.StatusCode != 502 || m["error"] != "media_server_error" {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	// No media server at all.
	api := New(Config{Profiles: []diagnose.Profile{prof}})
	api.cfg.Media.Set(nil, "jellyfin", "", "", SourceNone)
	none := httptest.NewServer(api.Handler())
	defer none.Close()
	if resp, m := do(t, "GET", none.URL+"/api/v1/players/known", "", ""); resp.StatusCode != 503 || m["error"] != "no_media_server" {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
}

// A new connection forgets the list read for the one before.
func TestKnownDevicesForgottenOnANewConnection(t *testing.T) {
	m := &Media{}
	m.Set(fakeDeviceList{devices: []mediaserver.KnownDevice{{DeviceID: "a", App: "x"}}}, "jellyfin", "u", "k", SourceSaved)
	if _, err := m.KnownDevices(context.Background()); err != nil || len(m.LastKnownDevices()) != 1 {
		t.Fatalf("%v %v", err, m.LastKnownDevices())
	}
	m.Set(fakeLib{}, "plex", "u2", "k2", SourceSaved)
	if m.LastKnownDevices() != nil {
		t.Fatal("the old server's devices outlived the connection")
	}
	if _, err := m.KnownDevices(context.Background()); !errors.Is(err, ErrNoDeviceList) {
		t.Fatal(err)
	}
}
