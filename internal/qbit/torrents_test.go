package qbit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// torrentFake is a qBittorrent with the torrents under testdata. It needs a
// login (or the key "key-1"), answers torrents/info and torrents/files like
// Web API v2, and records every request so a test can prove the client only
// reads.
type torrentFake struct {
	t        *testing.T
	torrents []map[string]any
	expire   bool // answer the next authenticated read with 403 once

	mu   sync.Mutex
	reqs []string // "METHOD /path?query"
	sid  string
}

func newTorrentFake(t *testing.T) *torrentFake {
	b, err := os.ReadFile("testdata/torrents_info.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &torrentFake{t: t}
	if err := json.Unmarshal(b, &f.torrents); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *torrentFake) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func (f *torrentFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.reqs = append(f.reqs, r.Method+" "+r.URL.RequestURI())
	f.mu.Unlock()
	if r.URL.Path == "/api/v2/auth/login" {
		r.ParseForm()
		if r.PostForm.Get("username") != "admin" || r.PostForm.Get("password") != "pw" {
			io.WriteString(w, "Fails.")
			return
		}
		f.mu.Lock()
		f.sid += "x"
		sid := f.sid
		f.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: sid, Path: "/"})
		io.WriteString(w, "Ok.")
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(405)
		return
	}
	c, _ := r.Cookie("SID")
	f.mu.Lock()
	authed := (c != nil && c.Value == f.sid && f.sid != "") || r.Header.Get("Authorization") == "Bearer key-1"
	if authed && f.expire {
		f.expire = false
		f.sid += "-expired"
		authed = false
	}
	f.mu.Unlock()
	if !authed {
		w.WriteHeader(403)
		io.WriteString(w, "Forbidden")
		return
	}
	switch r.URL.Path {
	case "/api/v2/torrents/info":
		var want map[string]bool
		if hs := r.URL.Query().Get("hashes"); hs != "" {
			want = map[string]bool{}
			for _, h := range strings.Split(hs, "|") {
				want[strings.ToLower(h)] = true
			}
		}
		out := []map[string]any{}
		for _, t := range f.torrents {
			if want == nil || want[t["hash"].(string)] {
				out = append(out, t)
			}
		}
		json.NewEncoder(w).Encode(out)
	case "/api/v2/torrents/files":
		b, err := os.ReadFile("testdata/files_" + r.URL.Query().Get("hash") + ".json")
		if err != nil {
			w.WriteHeader(404)
			io.WriteString(w, "Torrent hash was not found")
			return
		}
		w.Write(b)
	default:
		w.WriteHeader(404)
	}
}

func TestTorrentsByHash(t *testing.T) {
	f := newTorrentFake(t)
	srv := httptest.NewServer(f)
	defer srv.Close()
	ctx := context.Background()
	c := New(Config{URL: srv.URL, Username: "admin", Password: "pw"}, nil)

	// An *arr download id is the hash in upper case.
	ts, err := c.Torrents(ctx, "1111111111111111111111111111111111111111", strings.ToUpper("2222222222222222222222222222222222222222"),
		"9999999999999999999999999999999999999999", "SABnzbd_nzo_abc123")
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 2 || ts[0].Name != "Example.Film.2019.2160p.UHD.BluRay.mkv" || ts[1].State != "uploading" ||
		ts[0].Size != 5000000000 || ts[0].Progress != 1 || ts[0].ContentPath == "" || ts[0].SavePath == "" {
		t.Fatalf("torrents: %+v", ts)
	}
	if ts[0].Seeding() != Seeding || ts[1].Seeding() != Seeding {
		t.Fatalf("seeding: %s %s", ts[0].Seeding(), ts[1].Seeding())
	}

	// A missing torrent is absent, not an error.
	if _, ok, err := c.Torrent(ctx, "9999999999999999999999999999999999999999"); ok || err != nil {
		t.Fatalf("missing torrent: ok %v err %v", ok, err)
	}
	if tr, ok, err := c.Torrent(ctx, "3333333333333333333333333333333333333333"); !ok || err != nil || tr.Seeding() != NotSeeding {
		t.Fatalf("stopped torrent: %+v %v %v", tr, ok, err)
	}

	// No usable hash: no request at all — never the whole list.
	before := len(f.requests())
	if ts, err := c.Torrents(ctx, "", "not-a-hash", "SABnzbd_nzo_abc123"); ts != nil || err != nil {
		t.Fatalf("no hash: %v %v", ts, err)
	}
	if n := len(f.requests()); n != before {
		t.Fatalf("a call without a hash reached qBittorrent: %v", f.requests()[before:])
	}

	// Files, and a missing torrent's files.
	fs, err := c.Files(ctx, "2222222222222222222222222222222222222222")
	if err != nil || len(fs) != 3 || fs[0].Size != 3000000000 || !strings.HasSuffix(fs[0].Name, "S01E01.2160p.WEB-DL.mkv") {
		t.Fatalf("files: %+v %v", fs, err)
	}
	if _, err := c.Files(ctx, "9999999999999999999999999999999999999999"); !errors.Is(err, ErrNoSuchTorrent) {
		t.Fatalf("files of a missing torrent: %v", err)
	}

	assertReadOnly(t, f.requests())
}

func TestTorrentsReloginOnceOn403(t *testing.T) {
	f := newTorrentFake(t)
	srv := httptest.NewServer(f)
	defer srv.Close()
	ctx := context.Background()
	c := New(Config{URL: srv.URL, Username: "admin", Password: "pw"}, nil)
	if _, err := c.AllTorrents(ctx); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.expire = true
	f.mu.Unlock()
	ts, err := c.AllTorrents(ctx)
	if err != nil || len(ts) != 4 {
		t.Fatalf("after the session ran out: %d %v", len(ts), err)
	}
	logins := 0
	for _, r := range f.requests() {
		if strings.HasPrefix(r, "POST /api/v2/auth/login") {
			logins++
		}
	}
	if logins != 2 {
		t.Fatalf("logins: %d, want 2 (%v)", logins, f.requests())
	}
}

func TestReloginOnlyOnce(t *testing.T) {
	var logins, reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			logins.Add(1)
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s", Path: "/"})
			io.WriteString(w, "Ok.")
			return
		}
		reads.Add(1)
		w.WriteHeader(403) // a proxy that refuses every read
	}))
	defer srv.Close()
	_, err := New(Config{URL: srv.URL, Username: "admin", Password: "pw"}, nil).AllTorrents(context.Background())
	if Failure(err) != FailKeyRefused || logins.Load() != 2 || reads.Load() != 2 {
		t.Fatalf("err %v (%s), logins %d, reads %d; want key_refused after one re-login", err, Failure(err), logins.Load(), reads.Load())
	}
}

func TestTorrentsCredentials(t *testing.T) {
	f := newTorrentFake(t)
	srv := httptest.NewServer(f)
	defer srv.Close()
	ctx := context.Background()

	if ts, err := New(Config{URL: srv.URL, Auth: AuthAPIKey, APIKey: "key-1"}, nil).AllTorrents(ctx); err != nil || len(ts) != 4 {
		t.Fatalf("key: %d %v", len(ts), err)
	}
	for _, r := range f.requests() {
		if strings.Contains(r, "auth/login") {
			t.Fatalf("a key logged in: %v", f.requests())
		}
	}
	if _, err := New(Config{URL: srv.URL, Auth: AuthAPIKey, APIKey: "nope"}, nil).AllTorrents(ctx); Failure(err) != FailKeyRefused {
		t.Fatalf("wrong key: %v", err)
	}
	if _, err := New(Config{URL: srv.URL, Username: "admin", Password: "wrong"}, nil).Torrents(ctx, "1111111111111111111111111111111111111111"); Failure(err) != FailKeyRefused {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := New(Config{URL: srv.URL, Username: "admin", Password: "wrong"}, nil).Files(ctx, "1111111111111111111111111111111111111111"); Failure(err) != FailKeyRefused {
		t.Fatalf("wrong password, files: %v", err)
	}
}

func TestTorrentsNotJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<!doctype html><title>Router</title>")
	}))
	defer srv.Close()
	_, err := New(Config{URL: srv.URL, Auth: AuthNone}, nil).AllTorrents(context.Background())
	if Failure(err) != FailNotThisKind {
		t.Fatalf("html: %v → %s", err, Failure(err))
	}
}

func TestWithFile(t *testing.T) {
	f := newTorrentFake(t)
	srv := httptest.NewServer(f)
	defer srv.Close()
	ctx := context.Background()
	c := New(Config{URL: srv.URL, Username: "admin", Password: "pw"}, nil)

	cases := []struct {
		name  string
		size  int64
		want  []string
		label string
	}{
		{"Example.Show.S01E02.2160p.WEB-DL.mkv", 3100000000, []string{"2222222222222222222222222222222222222222"}, "an episode inside a season pack"},
		{"Example.Film.2019.2160p.UHD.BluRay.mkv", 5000000000, []string{"1111111111111111111111111111111111111111"}, "a single-file torrent"},
		{"Example.Film.2019.2160p.UHD.BluRay.mkv", 4999999999, nil, "same name, other size"},
		{"Renamed.By.The.Arr.mkv", 5000000000, nil, "same size, other name"},
		{"Another.Film.2021.1080p.mkv", 2000000000, []string{"3333333333333333333333333333333333333333"}, "a stopped torrent is still found (the caller decides)"},
		{"", 5000000000, nil, "no name"},
	}
	for _, tc := range cases {
		ts, err := c.WithFile(ctx, tc.name, tc.size)
		if err != nil {
			t.Fatalf("%s: %v", tc.label, err)
		}
		var got []string
		for _, tr := range ts {
			got = append(got, tr.Hash)
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: got %v want %v", tc.label, got, tc.want)
		}
	}
	// Torrents smaller than the file are never opened: the 1000-byte one
	// (which has no files answer at all) must not be asked for.
	for _, r := range f.requests() {
		if strings.Contains(r, "4444444444444444444444444444444444444444") {
			t.Fatalf("opened a torrent smaller than the file: %s", r)
		}
	}
	assertReadOnly(t, f.requests())
}

func TestWithFileSkipsATorrentRemovedMeanwhile(t *testing.T) {
	f := newTorrentFake(t)
	f.torrents = append(f.torrents, map[string]any{"hash": "5555555555555555555555555555555555555555", "name": "gone", "state": "uploading", "size": 9e9})
	srv := httptest.NewServer(f)
	defer srv.Close()
	ts, err := New(Config{URL: srv.URL, Username: "admin", Password: "pw"}, nil).WithFile(context.Background(), "Another.Film.2021.1080p.mkv", 2000000000)
	if err != nil || len(ts) != 1 {
		t.Fatalf("%v %v", ts, err)
	}
}

// assertReadOnly: besides the login, every request was a GET.
func assertReadOnly(t *testing.T, reqs []string) {
	t.Helper()
	for _, r := range reqs {
		if !strings.HasPrefix(r, "GET ") && !strings.HasPrefix(r, "POST /api/v2/auth/login") {
			t.Errorf("a request that is not a read: %s", r)
		}
	}
}

func TestSeedingOf(t *testing.T) {
	want := map[string]string{
		// Seeding (Context of the connectors plan).
		"uploading": Seeding, "stalledUP": Seeding, "queuedUP": Seeding, "forcedUP": Seeding, "checkingUP": Seeding, "moving": Seeding,
		// Complete and stopped (qBittorrent 4 "paused", 5 "stopped").
		"pausedUP": NotSeeding, "stoppedUP": NotSeeding,
		// Download side: not complete — hold.
		"downloading": NotComplete, "stalledDL": NotComplete, "queuedDL": NotComplete, "forcedDL": NotComplete,
		"checkingDL": NotComplete, "pausedDL": NotComplete, "stoppedDL": NotComplete, "metaDL": NotComplete,
		"forcedMetaDL": NotComplete, "allocating": NotComplete,
		// Neither: never read as "not seeding".
		"error": NotKnown, "missingFiles": NotKnown, "checkingResumeData": NotKnown, "unknown": NotKnown, "": NotKnown, "UPLOADING": NotKnown,
	}
	for state, w := range want {
		if got := SeedingOf(state); got != w {
			t.Errorf("%q: %s, want %s", state, got, w)
		}
	}
}

func TestNormHash(t *testing.T) {
	v2 := strings.Repeat("ab", 32)
	for in, want := range map[string]string{
		"1111111111111111111111111111111111111111":   "1111111111111111111111111111111111111111",
		"ABCDEF0123ABCDEF0123ABCDEF0123ABCDEF0123":   "abcdef0123abcdef0123abcdef0123abcdef0123",
		" abcdef0123abcdef0123abcdef0123abcdef0123 ": "abcdef0123abcdef0123abcdef0123abcdef0123",
		v2:                      v2,
		"abc":                   "",
		"SABnzbd_nzo_abc123":    "",
		strings.Repeat("g", 40): "",
		"1111|2222":             "",
	} {
		if got := normHash(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
}
