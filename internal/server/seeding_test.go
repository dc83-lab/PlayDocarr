package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// After a restart no library read has been made: the question reads the *arr's
// list itself, so a stopped torrent whose download still lies there (two links)
// releases its film. An *arr that is down is not asked for every film.
func TestSeedingOfReadsTheArrListAfterARestart(t *testing.T) {
	const hash = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	var lists atomic.Int32
	var down atomic.Bool
	down.Store(true)
	radarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/movie":
			lists.Add(1)
			if down.Load() {
				w.WriteHeader(503)
				return
			}
			io.WriteString(w, `[{"id":7,"title":"Example Film","path":"/movies/Example Film (2020)","hasFile":true,
				"movieFile":{"id":70,"path":"/movies/Example Film (2020)/Example Film (2020).mkv","size":100}}]`)
		case "/api/v3/history":
			io.WriteString(w, `{"page":1,"pageSize":1000,"totalRecords":1,"records":[{"id":1,"movieId":7,
				"eventType":"downloadFolderImported","date":"2026-01-01T00:00:00Z","downloadId":"`+hash+`",
				"data":{"importedPath":"/movies/Example Film (2020)/Example Film (2020).mkv"}}]}`)
		case "/api/v3/history/movie":
			io.WriteString(w, `[{"id":1,"movieId":7,"eventType":"downloadFolderImported","date":"2026-01-01T00:00:00Z",
				"downloadId":"`+hash+`","data":{"importedPath":"/movies/Example Film (2020)/Example Film (2020).mkv"}}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer radarr.Close()
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/torrents/info" {
			json.NewEncoder(w).Encode([]qbit.Torrent{{Hash: strings.ToLower(hash), Name: "Pack", State: "stoppedUP", Size: 100}})
			return
		}
		io.WriteString(w, "[]")
	}))
	defer qb.Close()

	var clock atomic.Int64
	clock.Store(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC).Unix())
	srv := rescanServer(t, radarr.URL, false)
	srv.cfg.Now = func() time.Time { return time.Unix(clock.Load(), 0) }
	conns, err := srv.Connections()
	if err != nil {
		t.Fatal(err)
	}
	conns.QBittorrent = &QBitConnection{URL: qb.URL, Auth: qbit.AuthNone, HoldWhileSeeding: true}
	srv.saveDoc(SettingConnections, conns)
	f := seeding.File{Path: rescanFilm, Size: 100, Links: 2}

	for range 3 {
		if got := srv.SeedingOf(context.Background(), f); got.State != seeding.Seeding || got.Source != seeding.SourceLinks {
			t.Fatalf("Radarr down: %+v", got)
		}
	}
	first := lists.Load()
	if first == 0 || first > 3 { // one read, with whatever retries the client makes
		t.Fatalf("a Radarr that is down was read %d times for three questions", first)
	}

	down.Store(false)
	clock.Add(int64(arrRetryAfter / time.Second))
	for range 2 {
		got := srv.SeedingOf(context.Background(), f)
		if got.State != seeding.NotSeeding || got.Source != seeding.SourceQBittorrent {
			t.Fatalf("a stopped torrent with its download still there: %+v", got)
		}
	}
	if n := lists.Load() - first; n != 1 {
		t.Fatalf("the list was read %d times once Radarr answered", n)
	}
}
