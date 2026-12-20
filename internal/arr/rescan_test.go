package arr

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/libpath"
)

// rescanArr is a Radarr or Sonarr that runs a rescan command: the command
// stays "started" for `polls` reads, then ends with `end`; after it the item
// names `files` (the *arr's own paths).
type rescanArr struct {
	kind  string
	polls int
	end   string
	files []ItemFile
	// noPath leaves the episode files' full path out (relativePath only).
	noPath bool

	mu     sync.Mutex
	posted []map[string]any
	reads  int
}

func (f *rescanArr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("X-Api-Key") != "k" {
		w.WriteHeader(401)
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v3/command":
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.posted = append(f.posted, body)
		io.WriteString(w, `{"id":5,"name":"x","status":"queued"}`)
	case r.URL.Path == "/api/v3/command/5":
		st := f.end
		if f.reads < f.polls {
			st = "started"
		}
		f.reads++
		io.WriteString(w, `{"id":5,"name":"x","status":"`+st+`"}`)
	case r.URL.Path == "/api/v3/movie/7" && f.kind == KindRadarr:
		if len(f.files) == 0 {
			io.WriteString(w, `{"id":7,"title":"Example Film","path":"/movies/Example Film (2020)","hasFile":false}`)
			return
		}
		b, _ := json.Marshal(map[string]any{"id": 7, "path": "/movies/Example Film (2020)", "hasFile": true,
			"movieFile": map[string]any{"id": f.files[0].ID, "path": f.files[0].Path}})
		w.Write(b)
	case r.URL.Path == "/api/v3/episodefile" && f.kind == KindSonarr && r.URL.Query().Get("seriesId") == "3":
		var out []map[string]any
		for _, x := range f.files {
			m := map[string]any{"id": x.ID, "seriesId": 3, "path": x.Path}
			if f.noPath {
				m = map[string]any{"id": x.ID, "seriesId": 3, "relativePath": strings.TrimPrefix(x.Path, "/tv/Example Show/")}
			}
			out = append(out, m)
		}
		b, _ := json.Marshal(out)
		w.Write(b)
	case r.URL.Path == "/api/v3/series/3" && f.kind == KindSonarr:
		io.WriteString(w, `{"id":3,"title":"Example Show","path":"/tv/Example Show"}`)
	default:
		w.WriteHeader(404)
	}
}

const (
	filmArr  = "/movies/Example Film (2020)/Example Film (2020).mkv"
	filmHere = "/srv/media/movies/Example Film (2020)/Example Film (2020).mkv"
	filmCopy = "/srv/media/movies/Example Film (2020)/Example Film (2020) - DV P8.mkv"
	epArr    = "/tv/Example Show/Season 01/Example Show S01E01.mkv"
	epHere   = "/srv/media/tv/Example Show/Season 01/Example Show S01E01.mkv"
	epCopy   = "/srv/media/tv/Example Show/Season 01/Example Show S01E01 - DV P8.mkv"
)

func rescanInstance(t *testing.T, f *rescanArr) Instance {
	t.Helper()
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	pm, err := libpath.ParsePathMap("/movies=/srv/media/movies;/tv=/srv/media/tv")
	if err != nil {
		t.Fatal(err)
	}
	return Instance{ID: "a1", Kind: f.kind, Name: Name(f.kind), Client: New(s.URL, "k", nil), PathMap: pm}
}

var fast = RescanWait{Max: 2 * time.Second, Every: time.Millisecond}

func TestRescanSendsOneCommandWaitsAndFindsTheOriginal(t *testing.T) {
	f := &rescanArr{kind: KindRadarr, polls: 2, end: "completed", files: []ItemFile{{ID: 70, Path: filmArr}}}
	in := rescanInstance(t, f)
	got := RescanAndCheck(context.Background(), in, Entry{Instance: "a1", Kind: KindRadarr, ItemID: 7, FileID: 70}, filmHere, filmCopy, nil, fast)
	if got.State != RescanOK || got.Code != "" || got.Managed != filmHere || got.CommandID != 5 {
		t.Fatalf("%+v", got)
	}
	if len(f.posted) != 1 || f.posted[0]["name"] != "RescanMovie" || f.posted[0]["movieId"] != float64(7) {
		t.Fatalf("posted %v", f.posted)
	}
	if f.reads != 3 {
		t.Fatalf("command read %d times, want 3", f.reads)
	}
}

func TestRescanFindsTheCopyTakenOrTheFileLost(t *testing.T) {
	e := Entry{Instance: "a1", Kind: KindRadarr, ItemID: 7, FileID: 70}
	took := &rescanArr{kind: KindRadarr, end: "completed", files: []ItemFile{{ID: 71, Path: "/movies/Example Film (2020)/Example Film (2020) - DV P8.mkv"}}}
	got := RescanAndCheck(context.Background(), rescanInstance(t, took), e, filmHere, filmCopy, nil, fast)
	if got.State != RescanMismatch || got.Code != MismatchTookCopy || got.Managed != filmCopy {
		t.Fatalf("took the copy: %+v", got)
	}
	lost := &rescanArr{kind: KindRadarr, end: "completed"}
	got = RescanAndCheck(context.Background(), rescanInstance(t, lost), e, filmHere, filmCopy, nil, fast)
	if got.State != RescanMismatch || got.Code != MismatchLostFile || got.Managed != "" {
		t.Fatalf("lost: %+v", got)
	}
	other := &rescanArr{kind: KindRadarr, end: "completed", files: []ItemFile{{ID: 72, Path: "/movies/Example Film (2020)/Other.mkv"}}}
	got = RescanAndCheck(context.Background(), rescanInstance(t, other), e, filmHere, "", nil, fast)
	if got.State != RescanMismatch || got.Code != MismatchOtherFile || got.Managed != "/srv/media/movies/Example Film (2020)/Other.mkv" {
		t.Fatalf("other: %+v", got)
	}
}

func TestRescanOfASeriesLooksForTheEpisode(t *testing.T) {
	e := Entry{Instance: "a1", Kind: KindSonarr, ItemID: 3, FileID: 30}
	others := ItemFile{ID: 31, Path: "/tv/Example Show/Season 01/Example Show S01E02.mkv"}
	ok := &rescanArr{kind: KindSonarr, end: "completed", noPath: true, files: []ItemFile{others, {ID: 30, Path: epArr}}}
	got := RescanAndCheck(context.Background(), rescanInstance(t, ok), e, epHere, "", nil, fast)
	if got.State != RescanOK || got.Managed != epHere {
		t.Fatalf("%+v", got)
	}
	if ok.posted[0]["name"] != "RescanSeries" || ok.posted[0]["seriesId"] != float64(3) {
		t.Fatalf("posted %v", ok.posted)
	}
	took := &rescanArr{kind: KindSonarr, end: "completed", files: []ItemFile{others, {ID: 32, Path: "/tv/Example Show/Season 01/Example Show S01E01 - DV P8.mkv"}}}
	if got := RescanAndCheck(context.Background(), rescanInstance(t, took), e, epHere, epCopy, nil, fast); got.Code != MismatchTookCopy || got.Managed != epCopy {
		t.Fatalf("took: %+v", got)
	}
	// Another episode's file is not this one's: the episode has lost its file.
	lost := &rescanArr{kind: KindSonarr, end: "completed", files: []ItemFile{others}}
	if got := RescanAndCheck(context.Background(), rescanInstance(t, lost), e, epHere, epCopy, nil, fast); got.Code != MismatchLostFile {
		t.Fatalf("lost: %+v", got)
	}
}

func TestRescanFailuresAreCodes(t *testing.T) {
	e := Entry{Instance: "a1", Kind: KindRadarr, ItemID: 7, FileID: 70}
	slow := &rescanArr{kind: KindRadarr, polls: 1 << 30, end: "completed"}
	got := RescanAndCheck(context.Background(), rescanInstance(t, slow), e, filmHere, "", nil, RescanWait{Max: 20 * time.Millisecond, Every: time.Millisecond})
	if got.State != RescanFailed || got.Code != FailTimeout || got.CommandID != 5 || len(slow.posted) != 1 {
		t.Fatalf("timeout: %+v, posted %d", got, len(slow.posted))
	}
	failed := &rescanArr{kind: KindRadarr, end: "failed"}
	if got := RescanAndCheck(context.Background(), rescanInstance(t, failed), e, filmHere, "", nil, fast); got.State != RescanFailed || got.Code != FailCommand {
		t.Fatalf("failed: %+v", got)
	}
	s := httptest.NewServer(http.NotFoundHandler())
	url := s.URL
	s.Close()
	down := Instance{ID: "a1", Kind: KindRadarr, Client: New(url, "k", nil)}
	if got := RescanAndCheck(context.Background(), down, e, filmHere, "", nil, fast); got.State != RescanFailed || got.Code != FailUnreachable || got.CommandID != 0 {
		t.Fatalf("down: %+v", got)
	}
	in := rescanInstance(t, &rescanArr{kind: KindRadarr, end: "completed"})
	in.Client.key = "wrong"
	if got := RescanAndCheck(context.Background(), in, e, filmHere, "", nil, fast); got.Code != FailKeyRefused {
		t.Fatalf("key: %+v", got)
	}
}
