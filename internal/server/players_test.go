package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
)

func TestDevicesScreenFlowFromViewingToAConfirmedPlayer(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p := prof
	p.MatchClients = []string{"TV App"}
	// One pass of the watcher: a transcode seen, and the app's own profile.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	Watch(ctx, fakeSessions{
		Playing: []diagnose.Observation{{DeviceID: "box", Device: "Living room", Client: "TV App", ClientVersion: "1",
			ItemID: "i", SourceID: "s", Method: "Transcode", Reasons: []string{"VideoRangeTypeNotSupported"}, LastSeen: time.Now()}},
		Profiles: []mediaserver.ReportedProfile{{DeviceID: "box", Device: "Living room", Client: "TV App", ClientVersion: "1",
			Profile: json.RawMessage(`{"Name":"tv"}`)}},
	}, db, time.Hour, t.Logf, nil)
	reg := mediaserver.Registry{{Kind: "jellyfin", Capabilities: mediaserver.Capabilities{Sessions: true, ClientProfiles: true}}}
	lib := fakeLib{[]diagnose.File{{ItemID: "i", SourceID: "s", Title: "Film A (2020)", Container: "mkv", Video: &diagnose.Video{Codec: "hevc"}}}}
	s := httptest.NewServer(New(Config{Library: lib, Profiles: []diagnose.Profile{p}, Observed: db, Players: db, Adapters: reg}).Handler())
	defer s.Close()

	_, m := do(t, "GET", s.URL+"/api/v1/players", "", "")
	ps := m["players"].([]any)
	if len(ps) != 1 || m["media_server_kind"] != "jellyfin" || m["capabilities"].(map[string]any)["client_profiles"] != true {
		t.Fatalf("%v", m)
	}
	pl := ps[0].(map[string]any)
	id := pl["id"].(string)
	if pl["profile_captured"] != true || pl["suggested_profile"] != "p" || pl["forecast_ready"] != false {
		t.Fatalf("%v", pl)
	}

	for _, bad := range []string{`{"state":"maybe"}`, `{"opens_in":"tv"}`, `{"profile_id":"nope"}`, `not json`} {
		if resp, _ := do(t, "PUT", s.URL+"/api/v1/players/"+id, "", bad); resp.StatusCode != 400 {
			t.Fatalf("%s = %d, want 400", bad, resp.StatusCode)
		}
	}
	if resp, _ := do(t, "PUT", s.URL+"/api/v1/players/unknown", "", `{"state":"mine"}`); resp.StatusCode != 404 {
		t.Fatalf("unknown player = %d", resp.StatusCode)
	}
	resp, got := do(t, "PUT", s.URL+"/api/v1/players/"+id, "", `{"state":"mine","opens_in":"in_app","profile_id":"p"}`)
	// The session's profile is not the app's own device report.
	if resp.StatusCode != 200 || got["forecast_ready"] != false || got["profile_id"] != "p" ||
		!strings.Contains(got["forecast_why"].(string), "Report playback capabilities to server") {
		t.Fatalf("%d %v", resp.StatusCode, got)
	}
	// A partial update keeps what was said before.
	_, got = do(t, "PUT", s.URL+"/api/v1/players/"+id, "", `{"opens_in":"other_app"}`)
	if got["state"] != "mine" || got["forecast_ready"] != false {
		t.Fatalf("%v", got)
	}

	_, pr := do(t, "GET", s.URL+"/api/v1/players/"+id+"/profiles", "", "")
	if list := pr["profiles"].([]any); len(list) != 1 || !strings.Contains(string(mustJSON(list[0])), `"Name":"tv"`) {
		t.Fatalf("%v", pr)
	}

	// "Problem with a film": the recent viewing is offered, the report is kept.
	// Before any report the server cannot name the film; after one it can.
	_, sy := do(t, "GET", s.URL+"/api/v1/symptoms", "", "")
	if rec := sy["recent"].([]any); len(rec) != 1 || rec[0].(map[string]any)["player_id"] != id || rec[0].(map[string]any)["title"] != "" {
		t.Fatalf("%v", sy)
	}
	if resp, _ := do(t, "POST", s.URL+"/api/v1/reports", "", `{"profile_id":"p"}`); resp.StatusCode != 201 && resp.StatusCode != 200 {
		t.Fatalf("report = %d", resp.StatusCode)
	}
	_, sy = do(t, "GET", s.URL+"/api/v1/symptoms", "", "")
	if rec := sy["recent"].([]any); rec[0].(map[string]any)["title"] != "Film A (2020)" {
		t.Fatalf("recent title: %v", sy)
	}
	if resp, _ := do(t, "POST", s.URL+"/api/v1/symptoms", "", `{"item_id":"i","kind":"loud"}`); resp.StatusCode != 400 {
		t.Fatalf("bad kind = %d", resp.StatusCode)
	}
	if resp, _ := do(t, "POST", s.URL+"/api/v1/symptoms", "", `{"item_id":"i","kind":"stutter","player_id":"ghost"}`); resp.StatusCode != 400 {
		t.Fatalf("unknown player = %d", resp.StatusCode)
	}
	resp, x := do(t, "POST", s.URL+"/api/v1/symptoms", "", `{"item_id":"i","source_id":"s","kind":"stutter","player_id":"`+id+`","note":" judder in fast pans "}`)
	if resp.StatusCode != 201 || x["note"] != "judder in fast pans" || x["id"] == "" {
		t.Fatalf("%d %v", resp.StatusCode, x)
	}
	// A report sent without a title is shown with the one the server knows.
	_, sy = do(t, "GET", s.URL+"/api/v1/symptoms", "", "")
	if xs := sy["symptoms"].([]any); len(xs) != 1 || xs[0].(map[string]any)["title"] != "Film A (2020)" {
		t.Fatalf("%v", sy)
	}
}

func TestWithoutAStoreTheDevicesScreenIsEmptyNotBroken(t *testing.T) {
	s := httptest.NewServer(New(Config{Library: fakeLib{}, Profiles: []diagnose.Profile{prof}}).Handler())
	defer s.Close()
	resp, m := do(t, "GET", s.URL+"/api/v1/players", "", "")
	if resp.StatusCode != 200 || len(m["players"].([]any)) != 0 || m["recording"] != false {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	if resp, _ := do(t, "POST", s.URL+"/api/v1/symptoms", "", `{"item_id":"i","kind":"stutter"}`); resp.StatusCode != 503 {
		t.Fatalf("symptom without a store = %d", resp.StatusCode)
	}
}

// Switching to another kind of server never sends the old server's key to it.
func TestChangingTheServerKindNeedsItsOwnKey(t *testing.T) {
	saved := memSettings{}
	var asked []string
	connect := func(_ context.Context, kind, u, key string) (Library, string, error) {
		asked = append(asked, kind+":"+key)
		if key == "" {
			return nil, "", errors.New("no key")
		}
		return fakeLib{}, kind, nil
	}
	reg := mediaserver.Registry{{Kind: "jellyfin"}, {Kind: "plex"}}
	s := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof}, Connect: connect, Settings: saved, Adapters: reg}).Handler())
	defer s.Close()
	if resp, _ := do(t, "PUT", s.URL+"/api/v1/settings/media-server", "", `{"url":"http://j:8096","api_key":"jkey"}`); resp.StatusCode != 200 {
		t.Fatalf("jellyfin = %d", resp.StatusCode)
	}
	if resp, _ := do(t, "PUT", s.URL+"/api/v1/settings/media-server", "", `{"kind":"emby","url":"http://e:8096","api_key":"k"}`); resp.StatusCode != 400 {
		t.Fatalf("a kind this build lacks = %d, want 400", resp.StatusCode)
	}
	if resp, _ := do(t, "PUT", s.URL+"/api/v1/settings/media-server", "", `{"kind":"plex","url":"http://p:32400","api_key":""}`); resp.StatusCode != 400 {
		t.Fatalf("plex without its own token = %d, want 400", resp.StatusCode)
	}
	resp, m := do(t, "PUT", s.URL+"/api/v1/settings/media-server", "", `{"kind":"Plex","url":"http://p:32400","api_key":"ptok"}`)
	if resp.StatusCode != 200 || m["media_server"].(map[string]any)["kind"] != "plex" || saved[SettingMediaKind] != "plex" {
		t.Fatalf("%d %v %v", resp.StatusCode, m, saved)
	}
	for _, a := range asked {
		if strings.HasPrefix(a, "plex:") && a != "plex:ptok" {
			t.Fatalf("plex was offered another key: %v", asked)
		}
	}
	if len(m["media_server_kinds"].([]any)) != 2 {
		t.Fatalf("%v", m["media_server_kinds"])
	}
}

var _ PlayersStore = (*store.Store)(nil)
var _ = players.ID

// Every route the server registers is described in the OpenAPI document,
// because the API is the contract the UI, CLI and agent tools are built on.
func TestEveryRouteIsInTheOpenAPIDocument(t *testing.T) {
	doc, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, routes := New(Config{}).routes()
	found := 0
	for _, rt := range routes {
		method, path, _ := strings.Cut(rt.Pattern, " ")
		path = strings.TrimPrefix(path, "/api/v1")
		if path == "/openapi.yaml" {
			continue
		}
		found++
		if !strings.Contains(string(doc), "\n  "+path+":\n") {
			t.Errorf("%s %s is not in openapi.yaml", method, path)
		}
	}
	if found < 10 {
		t.Fatalf("found only %d routes; routes() no longer lists them", found)
	}
}
