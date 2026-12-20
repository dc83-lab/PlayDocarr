package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/qbit"
	"github.com/dc83-lab/playdocarr/internal/seeding"
	"github.com/dc83-lab/playdocarr/internal/server"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// seedAgainstFake seeds dir with its connectors pointing at a running fake.
func seedAgainstFake(t *testing.T, logf func(string, ...any)) (*store.Store, *httptest.Server) {
	t.Helper()
	fake := httptest.NewServer(fakeHandler(logf))
	t.Cleanup(fake.Close)
	prev := fakeAddr
	fakeAddr = strings.TrimPrefix(fake.URL, "http://")
	t.Cleanup(func() { fakeAddr = prev })
	dir := t.TempDir()
	if err := seed(dir); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, fake
}

// Settings → Connections: the seeded Radarr, Sonarr and qBittorrent pass the
// test run.sh asks for (the page's "Test again"), so each shows an ok check
// with the version it reported; no secret is ever answered.
func TestTheConnectorsAreConnected(t *testing.T) {
	var unknown []string
	db, _ := seedAgainstFake(t, func(f string, a ...any) { unknown = append(unknown, f) })
	h := server.New(server.Config{Prefs: db}).Handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("PUT", "http://127.0.0.1:8787/api/v1/settings/connections", strings.NewReader(`{"retest":true}`)))
	if w.Code != 200 {
		t.Fatalf("retest: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:8787/api/v1/settings/connections", nil))
	type check struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}
	var got struct {
		Arr []struct {
			Kind      string `json:"kind"`
			APIKeySet bool   `json:"api_key_set"`
			LastCheck *check `json:"last_check"`
		} `json:"arr"`
		QBittorrent *struct {
			HoldWhileSeeding bool   `json:"hold_while_seeding"`
			LastCheck        *check `json:"last_check"`
		} `json:"qbittorrent"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("connections: %d %s", w.Code, w.Body)
	}
	for _, key := range []string{radarrKey, sonarrKey, qbitKey} {
		if strings.Contains(w.Body.String(), key) {
			t.Errorf("the connections view carries a key: %s", w.Body)
		}
	}
	want := map[string]string{arr.KindRadarr: radarrVersion, arr.KindSonarr: sonarrVersion}
	for _, a := range got.Arr {
		if !a.APIKeySet || a.LastCheck == nil || !a.LastCheck.OK || a.LastCheck.Version != want[a.Kind] {
			t.Errorf("%s: %+v", a.Kind, a)
		}
		delete(want, a.Kind)
	}
	q := got.QBittorrent
	if len(want) != 0 || q == nil || !q.HoldWhileSeeding || q.LastCheck == nil || !q.LastCheck.OK || q.LastCheck.Version != qbitVersion {
		t.Fatalf("connections: missing %v, qBittorrent %+v: %s", want, q, w.Body)
	}
	if len(unknown) != 0 {
		t.Fatalf("fake logged: %v", unknown)
	}
}

// The fake answers what the library read and the seeding question ask:
// Radarr manages every film and Sonarr every episode at the paths the
// media server reports, Ember and Ash's import still seeds, Copper Skies'
// torrent was stopped.
func TestTheConnectorsKnowTheLibrary(t *testing.T) {
	var unknown []string
	seedAgainstFake(t, func(f string, a ...any) { unknown = append(unknown, f) })
	ctx := context.Background()
	conns := demoConnections()
	var insts []arr.Instance
	for _, a := range conns.Arr {
		pm, err := a.ArrPathMap()
		if err != nil {
			t.Fatal(err)
		}
		insts = append(insts, arr.Instance{ID: a.ID, Kind: a.Kind, Name: a.Name, Client: arr.New(a.URL, a.APIKey, nil), PathMap: pm})
	}
	ix, fails := arr.Build(ctx, insts, time.Now())
	if len(fails) != 0 || ix.Len() != len(library) {
		t.Fatalf("index: %d entries of %d, failures %+v", ix.Len(), len(library), fails)
	}
	for _, it := range library {
		e, ok := ix.Lookup(localPath(it.Path))
		wantKind := arr.KindRadarr
		if it.Type == "Episode" {
			wantKind = arr.KindSonarr
		}
		if !ok || e.Kind != wantKind || e.Size != it.MediaSources[0].Size {
			t.Errorf("%s: %+v, %v", it.Name, e, ok)
		}
	}
	c := seeding.Checker{Imports: ix, Torrents: qbit.New(conns.QBittorrent.QBitConfig(), nil),
		OnQBit: func(err error) {
			if err != nil {
				t.Errorf("qBittorrent: %v", err)
			}
		}}
	for title, want := range map[string]string{seedingFilm: seeding.Seeding, stoppedFilm: seeding.NotSeeding} {
		it := byTitle(title)
		ans := c.Check(ctx, seeding.File{Path: localPath(it.Path), Size: it.MediaSources[0].Size, Links: 1})
		if ans.State != want || ans.Source != seeding.SourceQBittorrent || ans.Torrent != torrentName(it) || len(ans.Notes) != 0 {
			t.Errorf("%s: %+v, want %s", title, ans, want)
		}
	}
	if len(unknown) != 0 {
		t.Fatalf("fake logged: %v", unknown)
	}
}

// One film's copy shows Radarr's confirmation: the added-track fix, whose
// rescan Radarr answered by still managing the original beside the copy.
func TestOneCopyShowsTheArrConfirmation(t *testing.T) {
	db, _ := seedAgainstFake(t, t.Logf)
	fx, err := db.Fixes()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range fx {
		a := f.ArrRescan
		if a == nil {
			continue
		}
		n++
		if f.Remedy != fixqueue.RemedyAddEAC3Track || a.State != arr.RescanOK || a.Warning() || a.Connection != radarrID ||
			a.Managed != f.LocalPath || a.ItemID != radarrMovie(f.Title).ID || a.Note == "" || a.AskedAt.Before(f.FinishedAt) {
			t.Errorf("%s: %+v", f.Title, a)
		}
	}
	if n != 1 {
		t.Fatalf("%d fixes carry a rescan, want 1", n)
	}
}

// A rescan after a fix or an undo reaches each fake *arr and comes back
// completed, so a demo undo never turns a connector red.
func TestTheFakeArrAnswersARescan(t *testing.T) {
	var unknown []string
	seedAgainstFake(t, func(f string, a ...any) { unknown = append(unknown, f) })
	for _, a := range demoConnections().Arr {
		c := arr.New(a.URL, a.APIKey, nil)
		cmd, err := c.Rescan(context.Background(), a.Kind, 1)
		if err != nil || !cmd.Done() || cmd.Status != "completed" {
			t.Fatalf("%s rescan: %+v %v", a.Kind, cmd, err)
		}
		if st, err := c.CommandStatus(context.Background(), cmd.ID); err != nil || st.Status != "completed" {
			t.Fatalf("%s command status: %+v %v", a.Kind, st, err)
		}
	}
	if len(unknown) != 0 {
		t.Fatalf("the fake logged %v", unknown)
	}
}
