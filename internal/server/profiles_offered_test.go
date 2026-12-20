package server

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/emby"
	"github.com/dc83-lab/playdocarr/internal/jellyfin"
	"github.com/dc83-lab/playdocarr/internal/mediaserver"
	"github.com/dc83-lab/playdocarr/internal/plex"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// GET /profiles keeps the whole catalogue (a device may stay bound to a
// profile of another kind) and offers only the profiles whose app talks to
// the connected kind, plus those that name no server.
func TestProfilesOfferedForTheConnectedKind(t *testing.T) {
	cat := []diagnose.Profile{prof, prof, prof, prof}
	for i, k := range []string{"jellyfin", "emby", "plex", ""} {
		cat[i].ID, cat[i].Server = "p-"+k, k
	}
	reg := mediaserver.Registry{jellyfin.Adapter, emby.Adapter, plex.Adapter}
	for _, kind := range []string{"jellyfin", "emby", "plex"} {
		media := &Media{}
		media.Set(fakeLib{}, kind, "http://media:8096", "k", "saved")
		s := httptest.NewServer(New(Config{Profiles: cat, Media: media, Adapters: reg}).Handler())
		resp, m := do(t, "GET", s.URL+"/api/v1/profiles", "", "")
		s.Close()
		offered := strings.Join(toStrings(m["offered"]), ",")
		if resp.StatusCode != 200 || len(m["profiles"].([]any)) != 4 || m["media_server_kind"] != kind || offered != "p-"+kind+",p-" {
			t.Fatalf("%s: %d offered=%q %v", kind, resp.StatusCode, offered, m)
		}
	}
}

// A player's suggested profile comes only from what is offered: an Emby
// profile matching "AndroidTv" is not suggested while Jellyfin is connected.
func TestSuggestedProfileFollowsTheConnectedKind(t *testing.T) {
	for _, c := range []struct{ kind, want string }{{"emby", "p-emby"}, {"jellyfin", ""}} {
		db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Watch(ctx, fakeSessions{Playing: []diagnose.Observation{{DeviceID: "box", Device: "Living room", Client: "AndroidTv",
			ClientVersion: "2.5", ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: time.Now()}}}, db, time.Hour, t.Logf, nil)
		p := prof
		p.ID, p.Server, p.MatchClients = "p-emby", "emby", []string{"AndroidTv"}
		media := &Media{}
		media.Set(fakeLib{}, c.kind, "http://media:8096", "k", "saved")
		s := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{prof, p}, Media: media, Observed: db, Players: db,
			Adapters: mediaserver.Registry{jellyfin.Adapter, emby.Adapter}}).Handler())
		_, m := do(t, "GET", s.URL+"/api/v1/players", "", "")
		s.Close()
		db.Close()
		ps, _ := m["players"].([]any)
		if len(ps) != 1 {
			t.Fatalf("%s: %v", c.kind, m)
		}
		if got, _ := ps[0].(map[string]any)["suggested_profile"].(string); got != c.want {
			t.Errorf("%s: suggested %q, want %q", c.kind, got, c.want)
		}
	}
}

// The page chooses from the offered profiles everywhere a profile is picked,
// and keeps one already chosen visible.
func TestUIPicksProfilesFromTheOfferedOnes(t *testing.T) {
	s := srv("")
	defer s.Close()
	js := get(t, s.URL, "/app.js")
	mustContain(t, "app.js", js,
		"S.offered = p.value.offered || null;",
		"const offeredProfiles = keep => S.profiles.filter(p => !S.offered || S.offered.includes(p.id) || (keep && p.id === keep));",
		"const profileOptions = sel => offeredProfiles(sel).map(",
		"<select id=\"wprof\">${profileOptions(newProfile(confirmedProfile()))}</select>",
		"if (pid && [...prof.options].some(o => o.value === pid)) prof.value = pid;",
		"${offeredProfiles(p.profile_id).map(q =>",
		"for (const p of offeredProfiles(chosen ? cur : '')) {")
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// GET /profiles serves the tested-setups table over the whole catalogue —
// every profile, verified or not, whatever kind is connected — sorted by
// server, device and app, with "any" for a profile that names no server.
func TestProfilesServeSetups(t *testing.T) {
	a, b, c := prof, prof, prof
	a.ID, a.Server, a.Device, a.Client, a.ClientVersion = "p-plex", "plex", "Box", "Plex app", "1.0"
	b.ID, b.Server, b.Device, b.Client, b.Verified, b.CheckedOn = "p-jf", "jellyfin", "Box", "Jellyfin app", true, "2026-12-01"
	c.ID, c.Device, c.Client = "p-any", "Box", "Any app"
	media := &Media{}
	media.Set(fakeLib{}, "jellyfin", "http://media:8096", "k", "saved")
	s := httptest.NewServer(New(Config{Profiles: []diagnose.Profile{a, b, c}, Media: media,
		Adapters: mediaserver.Registry{jellyfin.Adapter, plex.Adapter}}).Handler())
	defer s.Close()
	resp, m := do(t, "GET", s.URL+"/api/v1/profiles", "", "")
	rows, _ := m["setups"].([]any)
	if resp.StatusCode != 200 || len(rows) != 3 {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	var got []string
	for _, r := range rows {
		x := r.(map[string]any)
		got = append(got, x["profile_id"].(string)+":"+x["server"].(string))
	}
	if strings.Join(got, ",") != "p-any:any,p-jf:jellyfin,p-plex:plex" {
		t.Errorf("order: %v", got)
	}
	jf, pl := rows[1].(map[string]any), rows[2].(map[string]any)
	if jf["verified"] != true || jf["checked_on"] != "2026-12-01" || jf["app"] != "Jellyfin app" || jf["device"] != "Box" || jf["source"] != "test" {
		t.Errorf("jellyfin row: %v", jf)
	}
	if pl["verified"] != false || pl["app_version"] != "1.0" {
		t.Errorf("plex row: %v", pl)
	}
	if _, ok := rows[0].(map[string]any)["app_version"]; ok {
		t.Errorf("empty app_version is omitted: %v", rows[0])
	}
}
