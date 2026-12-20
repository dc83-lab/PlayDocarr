package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/qbit"
	"github.com/dc83-lab/playdocarr/internal/seeding"
)

// SeedingOf asks nothing without a qBittorrent with "hold while seeding" on:
// the fix worker then decides by the link count, as without connectors.
func TestSeedingOfAsksNothingWithoutQBittorrent(t *testing.T) {
	_, srv := connAPI(t)
	f := seeding.File{Path: "/library/films/A/A.mkv", Size: 100}
	if got := srv.SeedingOf(context.Background(), f); got.State != "" {
		t.Fatalf("no connections: %+v", got)
	}
	srv.saveDoc(SettingConnections, Connections{QBittorrent: &QBitConnection{URL: "http://127.0.0.1:1", Auth: qbit.AuthNone}})
	if got := srv.SeedingOf(context.Background(), f); got.State != "" {
		t.Fatalf("hold while seeding off: %+v", got)
	}
}

// With qBittorrent connected: a same-named file in a seeding torrent holds,
// the qBittorrent client (its login) is kept between questions, and each read
// is the connection's last check.
func TestSeedingOfAsksQBittorrent(t *testing.T) {
	var logins atomic.Int32
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			logins.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s", Path: "/"})
			io.WriteString(w, "Ok.")
		case "/api/v2/torrents/info":
			json.NewEncoder(w).Encode([]qbit.Torrent{{Hash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "Pack", State: "uploading", Size: 500}})
		case "/api/v2/torrents/files":
			json.NewEncoder(w).Encode([]qbit.File{{Name: "Pack/A.mkv", Size: 100}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer qb.Close()
	_, srv := connAPI(t)
	srv.saveDoc(SettingConnections, Connections{QBittorrent: &QBitConnection{URL: qb.URL, Auth: qbit.AuthPassword,
		Username: "u", Password: "p", HoldWhileSeeding: true}})
	for range 2 {
		got := srv.SeedingOf(context.Background(), seeding.File{Path: "/library/films/A/A.mkv", Size: 100, Links: 1})
		if got.State != seeding.Seeding || got.Source != seeding.SourceQBittorrentHint || got.Torrent != "Pack" {
			t.Fatalf("%+v", got)
		}
	}
	if logins.Load() != 1 {
		t.Fatalf("logged in %d times", logins.Load())
	}
	if c := srv.connChecks.get(qbitCheckKey); c == nil || !c.OK {
		t.Fatalf("last check %+v", c)
	}

	qb.Close() // qBittorrent goes away: not known, the link count decides, the failure is told
	srv.seedState.hints.Reset()
	got := srv.SeedingOf(context.Background(), seeding.File{Path: "/library/films/A/A.mkv", Size: 100, Links: 1})
	if got.State != seeding.NotSeeding || got.Source != seeding.SourceLinks || len(got.Notes) != 1 ||
		got.Notes[0] != "qBittorrent could not be read: unreachable" {
		t.Fatalf("%+v", got)
	}
	if c := srv.connChecks.get(qbitCheckKey); c == nil || c.OK || c.Code != qbit.FailUnreachable {
		t.Fatalf("last check %+v", c)
	}
}
