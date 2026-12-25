package seeding

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/libpath"
	"github.com/dc83-lab/playdocarr/internal/qbit"
)

const (
	hashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hashB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	hashC = "cccccccccccccccccccccccccccccccccccccccc"
)

const film = "/library/films/A (2026)/A.2026.mkv"

// fakeImports is the Radarr side: the files it manages and their import ids.
type fakeImports struct {
	ids map[string][]string // local path → download ids, newest first
	err error
}

func (f *fakeImports) Lookup(local string) (arr.Entry, bool) {
	if _, ok := f.ids[local]; ok || f.err != nil {
		return arr.Entry{Kind: arr.KindRadarr}, true
	}
	return arr.Entry{}, false
}

func (f *fakeImports) ImportDownloadIDs(_ context.Context, local string) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.ids[local], nil
}

// fakeTorrents is qBittorrent, counting its reads.
type fakeTorrents struct {
	mu      sync.Mutex
	list    []qbit.Torrent
	files   map[string][]qbit.File
	err     error
	reads   map[string]int // "info", "all", "files:<hash>"
	hashesq []string
}

func (f *fakeTorrents) count(k string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reads == nil {
		f.reads = map[string]int{}
	}
	f.reads[k]++
}

func (f *fakeTorrents) Torrents(_ context.Context, hashes ...string) ([]qbit.Torrent, error) {
	f.count("info")
	if f.err != nil {
		return nil, f.err
	}
	var out []qbit.Torrent
	for _, h := range hashes {
		f.hashesq = append(f.hashesq, h)
		for _, t := range f.list {
			if strings.EqualFold(t.Hash, h) {
				out = append(out, t)
			}
		}
	}
	return out, nil
}

func (f *fakeTorrents) AllTorrents(context.Context) ([]qbit.Torrent, error) {
	f.count("all")
	if f.err != nil {
		return nil, f.err
	}
	return f.list, nil
}

func (f *fakeTorrents) Files(_ context.Context, hash string) ([]qbit.File, error) {
	f.count("files:" + hash)
	if f.err != nil {
		return nil, f.err
	}
	fs, ok := f.files[hash]
	if !ok {
		return nil, qbit.ErrNoSuchTorrent
	}
	return fs, nil
}

func torrent(hash, name, state string, size int64) qbit.Torrent {
	return qbit.Torrent{Hash: hash, Name: name, State: state, Size: size, Progress: 1}
}

// Without qBittorrent the answer is the link rule alone, and *arr alone asks
// nothing.
func TestLinksAlone(t *testing.T) {
	imp := &fakeImports{ids: map[string][]string{film: {strings.ToUpper(hashA)}}}
	for _, c := range []Checker{{}, {Imports: imp}} {
		for links, want := range map[int]Answer{
			0: {State: NotKnown, Reason: "the link count is unknown"},
			1: {State: NotSeeding, Source: SourceLinks, Reason: "no other link to this file exists"},
			2: {State: Seeding, Source: SourceLinks, Reason: "another link to this file exists"},
		} {
			got := c.Check(context.Background(), File{Path: film, Size: 100, Links: links})
			if got.State != want.State || got.Source != want.Source || got.Reason != want.Reason || got.Notes != nil {
				t.Fatalf("links %d: %+v", links, got)
			}
		}
	}
}

// Signal 1: the torrent the *arr imported this file from decides, whatever the
// link count; the newest import is the file there now.
func TestImportRecordDecides(t *testing.T) {
	cases := []struct {
		state  string
		links  int
		want   string
		reason string
	}{
		{"uploading", 1, Seeding, "qBittorrent: still seeding as A.2026"},
		{"stalledUP", 1, Seeding, "qBittorrent: still seeding as A.2026"},
		{"queuedUP", 1, Seeding, "still seeding"},
		{"forcedUP", 1, Seeding, "still seeding"},
		{"checkingUP", 1, Seeding, "still seeding"},
		{"moving", 1, Seeding, "still seeding"},
		{"downloading", 1, Seeding, "has not finished downloading"},
		{"stalledDL", 2, Seeding, "has not finished downloading"},
		{"pausedUP", 2, NotSeeding, "qBittorrent: A.2026 is stopped, no longer seeding"},
		{"stoppedUP", 2, NotSeeding, "is stopped"},
	}
	for _, c := range cases {
		t.Run(c.state, func(t *testing.T) {
			// Two imports at this path: the newer (A) is this file's, the older (B) an earlier file's.
			imp := &fakeImports{ids: map[string][]string{film: {strings.ToUpper(hashA), strings.ToUpper(hashB)}}}
			tor := &fakeTorrents{list: []qbit.Torrent{torrent(hashA, "A.2026", c.state, 100), torrent(hashB, "A.2026.old", "uploading", 90)}}
			got := Checker{Imports: imp, Torrents: tor}.Check(context.Background(), File{Path: film, Size: 100, Links: c.links})
			if got.State != c.want || got.Source != SourceQBittorrent || got.Torrent != "A.2026" || !strings.Contains(got.Reason, c.reason) {
				t.Fatalf("%+v", got)
			}
			if len(tor.hashesq) != 1 || !strings.EqualFold(tor.hashesq[0], hashA) || tor.reads["all"] != 0 {
				t.Fatalf("asked %v, reads %v", tor.hashesq, tor.reads)
			}
		})
	}
}

// A torrent qBittorrent no longer has is not seeding, even while another link
// exists.
func TestImportedTorrentGoneIsNotSeeding(t *testing.T) {
	imp := &fakeImports{ids: map[string][]string{film: {strings.ToUpper(hashA)}}}
	got := Checker{Imports: imp, Torrents: &fakeTorrents{}}.Check(context.Background(), File{Path: film, Size: 100, Links: 2})
	if got.State != NotSeeding || got.Source != SourceQBittorrent || !strings.Contains(got.Reason, "no longer there") {
		t.Fatalf("%+v", got)
	}
	if !got.Fact().Quiet(2) {
		t.Fatal("a definite not seeding is not a quiet scan")
	}
}

// Signal 2: no import record. A same-named, same-sized file in a seeding
// torrent holds; one in a stopped torrent releases nothing.
func TestSameNameHintOnlyHolds(t *testing.T) {
	files := map[string][]qbit.File{
		hashA: {{Name: "Pack/A.2026.mkv", Size: 100}, {Name: "Pack/B.mkv", Size: 50}},
		hashB: {{Name: "A.2026.mkv", Size: 99}}, // another size
		hashC: {{Name: "Other.mkv", Size: 500}},
	}
	for _, c := range []struct {
		name    string
		stateA  string
		imports Imports
		links   int
		want    string
		source  string
	}{
		{"seeding pack, file no *arr manages", "uploading", nil, 1, Seeding, SourceQBittorrentHint},
		{"seeding pack, manual import (no record)", "stalledUP", &fakeImports{ids: map[string][]string{film: nil}}, 1, Seeding, SourceQBittorrentHint},
		{"stopped pack never releases: links decide", "stoppedUP", nil, 2, Seeding, SourceLinks},
		{"stopped pack, one link", "pausedUP", nil, 1, NotSeeding, SourceLinks},
	} {
		t.Run(c.name, func(t *testing.T) {
			tor := &fakeTorrents{files: files, list: []qbit.Torrent{
				torrent(hashA, "Pack", c.stateA, 150), torrent(hashB, "A other", "uploading", 99), torrent(hashC, "Small", "uploading", 60),
			}}
			got := Checker{Imports: c.imports, Torrents: tor}.Check(context.Background(), File{Path: film, Size: 100, Links: c.links})
			if got.State != c.want || got.Source != c.source {
				t.Fatalf("%+v", got)
			}
			if c.source == SourceQBittorrentHint && (got.Torrent != "Pack" || got.Reason != "may still be seeding: qBittorrent has a file of the same name and size in Pack") {
				t.Fatalf("%+v", got)
			}
			if tor.reads["files:"+hashC] != 0 {
				t.Fatal("a torrent smaller than the file was opened")
			}
		})
	}
}

// A download id that is not a torrent hash (another download client) tells
// qBittorrent nothing: the hint and the links answer.
func TestNonTorrentDownloadID(t *testing.T) {
	imp := &fakeImports{ids: map[string][]string{film: {"SABnzbd_nzo_abc123"}}}
	tor := &fakeTorrents{}
	got := Checker{Imports: imp, Torrents: tor}.Check(context.Background(), File{Path: film, Size: 100, Links: 1})
	if got.State != NotSeeding || got.Source != SourceLinks || tor.reads["info"] != 0 {
		t.Fatalf("%+v %v", got, tor.reads)
	}
}

// A connector error is "not known", never "not seeding": the next signal
// answers and the failure is named.
func TestConnectorErrorsFallThrough(t *testing.T) {
	down := &url.Error{Op: "Get", URL: "http://qbit.invalid", Err: errors.New("connection refused")}
	t.Run("history unreadable, hint holds", func(t *testing.T) {
		imp := &fakeImports{err: &url.Error{Op: "Get", URL: "http://radarr.invalid", Err: errors.New("refused")}}
		tor := &fakeTorrents{list: []qbit.Torrent{torrent(hashA, "Pack", "uploading", 100)},
			files: map[string][]qbit.File{hashA: {{Name: "A.2026.mkv", Size: 100}}}}
		got := Checker{Imports: imp, Torrents: tor}.Check(context.Background(), File{Path: film, Size: 100, Links: 1})
		if got.State != Seeding || got.Source != SourceQBittorrentHint || len(got.Notes) != 1 ||
			got.Notes[0] != "Radarr history could not be read: unreachable" {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("qBittorrent down at the import record", func(t *testing.T) {
		imp := &fakeImports{ids: map[string][]string{film: {hashA}}}
		tor := &fakeTorrents{err: down}
		var told []error
		c := Checker{Imports: imp, Torrents: tor, OnQBit: func(err error) { told = append(told, err) }}
		got := c.Check(context.Background(), File{Path: film, Size: 100, Links: 1})
		if got.State != NotKnown || got.Source != "" || len(got.Notes) != 1 ||
			got.Notes[0] != "qBittorrent could not be read: unreachable" {
			t.Fatalf("%+v", got)
		}
		if tor.reads["all"] != 0 || len(told) != 1 || told[0] == nil {
			t.Fatalf("asked again after failing: %v %v", tor.reads, told)
		}
		if got.Fact().Quiet(1) || WithLinks(got, 1).State != NotKnown || WithLinks(got, 2).State != Seeding {
			t.Fatal("one link says nothing while qBittorrent cannot be read")
		}
	})
	t.Run("qBittorrent down, two links hold", func(t *testing.T) {
		got := Checker{Torrents: &fakeTorrents{err: down}}.Check(context.Background(), File{Path: film, Size: 100, Links: 2})
		if got.State != Seeding || got.Source != SourceLinks || len(got.Notes) != 1 {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a state that says neither", func(t *testing.T) {
		imp := &fakeImports{ids: map[string][]string{film: {hashA}}}
		tor := &fakeTorrents{list: []qbit.Torrent{torrent(hashA, "A.2026", "missingFiles", 100)}}
		got := Checker{Imports: imp, Torrents: tor}.Check(context.Background(), File{Path: film, Size: 100, Links: 2})
		if got.State != Seeding || got.Source != SourceLinks || len(got.Notes) != 1 || !strings.Contains(got.Notes[0], `"missingFiles"`) {
			t.Fatalf("%+v", got)
		}
	})
}

// WithLinks completes an answer asked with the link count unknown.
func TestWithLinks(t *testing.T) {
	q := Answer{State: NotSeeding, Source: SourceQBittorrent, Reason: "r"}
	if got := WithLinks(q, 3); got.State != NotSeeding || got.Source != SourceQBittorrent {
		t.Fatalf("%+v", got)
	}
	unk := Answer{State: NotKnown, Notes: []string{"n"}}
	if got := WithLinks(unk, 3); got.State != Seeding || got.Source != SourceLinks || len(got.Notes) != 1 {
		t.Fatalf("%+v", got)
	}
	if got := WithLinks(Answer{}, 1); got.State != NotSeeding || got.Source != SourceLinks {
		t.Fatalf("%+v", got)
	}
}

// The hint cache reads the torrent list once a minute and each torrent's
// files once.
func TestHintCache(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	h := &HintCache{Now: func() time.Time { return now }}
	tor := &fakeTorrents{list: []qbit.Torrent{torrent(hashA, "Pack", "stoppedUP", 1000)},
		files: map[string][]qbit.File{hashA: {{Name: "A.mkv", Size: 100}, {Name: "B.mkv", Size: 200}}}}
	c := Checker{Torrents: tor, Hints: h}
	for _, f := range []File{{Path: "/l/A.mkv", Size: 100, Links: 1}, {Path: "/l/B.mkv", Size: 200, Links: 1}, {Path: "/l/C.mkv", Size: 300, Links: 1}} {
		c.Check(context.Background(), f)
	}
	if tor.reads["all"] != 1 || tor.reads["files:"+hashA] != 1 {
		t.Fatalf("reads %v", tor.reads)
	}
	now = now.Add(HintCacheTTL)
	c.Check(context.Background(), File{Path: "/l/A.mkv", Size: 100, Links: 1})
	if tor.reads["all"] != 2 || tor.reads["files:"+hashA] != 1 {
		t.Fatalf("after the TTL: %v", tor.reads)
	}
	h.Reset()
	c.Check(context.Background(), File{Path: "/l/A.mkv", Size: 100, Links: 1})
	if tor.reads["all"] != 3 || tor.reads["files:"+hashA] != 2 {
		t.Fatalf("after Reset: %v", tor.reads)
	}
}

// The real clients fit: an *arr index and a qBittorrent client over fakes.
func TestWithRealClients(t *testing.T) {
	radarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/movie":
			json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "title": "A", "path": "/movies/A (2026)", "hasFile": true,
				"movieFile": map[string]any{"id": 11, "path": "/movies/A (2026)/A.2026.mkv", "relativePath": "A.2026.mkv", "size": 100}}})
		case "/api/v3/history":
			json.NewEncoder(w).Encode(map[string]any{"page": 1, "pageSize": 100, "totalRecords": 1, "records": []map[string]any{
				{"eventType": "downloadFolderImported", "downloadId": strings.ToUpper(hashA), "movieId": 1,
					"date": "2026-11-01T00:00:00Z", "data": map[string]string{"importedPath": "/movies/A (2026)/A.2026.mkv"}}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer radarr.Close()
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			if r.URL.Query().Get("hashes") != hashA {
				http.Error(w, "unexpected", http.StatusBadRequest)
				return
			}
			json.NewEncoder(w).Encode([]qbit.Torrent{torrent(hashA, "A.2026.1080p", "stalledUP", 100)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer qb.Close()

	pm, err := libpath.ParsePathMap("/movies=/library/films")
	if err != nil {
		t.Fatal(err)
	}
	ix, fails := arr.Build(context.Background(), []arr.Instance{{ID: "r1", Kind: arr.KindRadarr, Name: "Radarr",
		Client: arr.New(radarr.URL, "k", nil), PathMap: pm}}, time.Now())
	if len(fails) != 0 || ix.Len() != 1 {
		t.Fatalf("%v %d", fails, ix.Len())
	}
	c := Checker{Imports: ix, Torrents: qbit.New(qbit.Config{URL: qb.URL, Auth: qbit.AuthNone}, nil)}
	got := c.Check(context.Background(), File{Path: film, Size: 100, Links: 1})
	if got.State != Seeding || got.Source != SourceQBittorrent || got.Reason != "qBittorrent: still seeding as A.2026.1080p" {
		t.Fatalf("%+v", got)
	}
}

// Decide is what a fix and the count beside the originals choice both follow.
func TestDecide(t *testing.T) {
	for _, c := range []struct {
		pre   Answer
		links int
		state string
		quiet bool
	}{
		{Answer{}, 1, NotSeeding, true}, // no connector: the links alone
		{Answer{}, 2, Seeding, false},
		{Answer{}, 0, NotKnown, false},
		{Answer{State: Seeding, Source: SourceQBittorrentHint}, 1, Seeding, false},
		{Answer{State: NotSeeding, Source: SourceQBittorrent}, 2, NotSeeding, true},
		{Answer{State: NotKnown}, 2, Seeding, false},
		{Answer{State: NotKnown}, 1, NotSeeding, true}, // nothing held it, and it has one name
	} {
		a, fact := Decide(c.pre, c.links)
		if a.State != c.state || fact.Quiet(c.links) != c.quiet {
			t.Errorf("%+v with %d links: %+v, quiet %v", c.pre, c.links, a, fact.Quiet(c.links))
		}
	}
}
