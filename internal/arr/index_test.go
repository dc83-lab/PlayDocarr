package arr

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/libpath"
)

// fakeArr serves the recorded-shape answers under testdata as a Radarr or a
// Sonarr would, and records what it was asked.
type fakeArr struct {
	t    *testing.T
	kind string
	key  string
	mu   sync.Mutex
	asks []string // method + path + query, in order
	// fail makes a path answer this HTTP status instead.
	fail map[string]int
	// posted is the last command body.
	posted map[string]any
}

func (f *fakeArr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.asks = append(f.asks, r.Method+" "+r.URL.RequestURI())
	f.mu.Unlock()
	if r.Header.Get("X-Api-Key") != f.key {
		w.WriteHeader(401)
		return
	}
	if code := f.fail[r.URL.Path]; code != 0 {
		w.WriteHeader(code)
		return
	}
	q := r.URL.Query()
	file := ""
	switch {
	case r.URL.Path == "/api/v3/system/status":
		io.WriteString(w, `{"appName":"`+Name(f.kind)+`","version":"1.0"}`)
		return
	case r.URL.Path == "/api/v3/movie" && f.kind == KindRadarr:
		file = "radarr_movie.json"
	case r.URL.Path == "/api/v3/series" && f.kind == KindSonarr:
		file = "sonarr_series.json"
	case r.URL.Path == "/api/v3/episodefile" && f.kind == KindSonarr:
		file = "sonarr_episodefile_" + q.Get("seriesId") + ".json"
	case r.URL.Path == "/api/v3/history" && f.kind == KindRadarr:
		file = "radarr_history_" + q.Get("movieIds") + ".json"
	case r.URL.Path == "/api/v3/history" && f.kind == KindSonarr:
		file = "sonarr_history_" + q.Get("seriesIds") + "_page" + q.Get("page") + ".json"
	case r.URL.Path == "/api/v3/command" && r.Method == http.MethodPost:
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.posted = body
		f.mu.Unlock()
		io.WriteString(w, `{"id":77,"name":"`+body["name"].(string)+`","status":"queued"}`)
		return
	case r.URL.Path == "/api/v3/command/77":
		io.WriteString(w, `{"id":77,"name":"RescanMovie","status":"completed"}`)
		return
	}
	b, err := os.ReadFile("testdata/" + file)
	if file == "" || err != nil {
		w.WriteHeader(404)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

func (f *fakeArr) asked(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, a := range f.asks {
		if strings.HasPrefix(a, prefix) {
			out = append(out, a)
		}
	}
	return out
}

func newFake(t *testing.T, kind string) (*fakeArr, *httptest.Server) {
	f := &fakeArr{t: t, kind: kind, key: "k-" + kind, fail: map[string]int{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func instance(t *testing.T, id, kind, url, key, pathMap string) Instance {
	pm, err := libpath.ParsePathMap(pathMap)
	if err != nil {
		t.Fatal(err)
	}
	return Instance{ID: id, Kind: kind, Name: Name(kind), Client: New(url, key, nil), PathMap: pm}
}

const (
	filmA     = "/srv/media/movies/Example Film (2020)/Example Film (2020) Remux-2160p.mkv"
	filmB     = "/srv/media/movies/Other Film (2019)/Other Film (2019).mkv"
	filmManul = "/srv/media/movies/Manual Film (2001)/Manual Film (2001).mkv"
	ep1       = "/srv/media/tv/Sample Series/Season 01/Sample Series - S01E01.mkv"
	ep2       = "/srv/media/tv/Sample Series/Season 01/Sample Series - S01E02.mkv"
	other1    = "/srv/media/tv/Another Show/Season 01/Another Show - S01E01.mkv"
)

func buildBoth(t *testing.T) (*Index, *fakeArr, *fakeArr) {
	rf, rs := newFake(t, KindRadarr)
	sf, ss := newFake(t, KindSonarr)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	ix, fails := Build(context.Background(), []Instance{
		instance(t, "r1", KindRadarr, rs.URL, rf.key, "/movies=/srv/media/movies"),
		instance(t, "s1", KindSonarr, ss.URL, sf.key, "/tv=/srv/media/tv"),
	}, now)
	if len(fails) != 0 {
		t.Fatalf("failures: %+v", fails)
	}
	if !ix.Built.Equal(now) {
		t.Fatalf("built %v", ix.Built)
	}
	return ix, rf, sf
}

func TestIndexMapsManagedFiles(t *testing.T) {
	ix, _, sf := buildBoth(t)
	if ix.Len() != 6 {
		t.Fatalf("len %d, want 6 (three films with a file, three episodes)", ix.Len())
	}
	cases := []struct {
		local string
		want  Entry
	}{
		{filmA, Entry{Instance: "r1", Kind: KindRadarr, ItemID: 1, FileID: 101, Size: 50000000000,
			ArrPath: "/movies/Example Film (2020)/Example Film (2020) Remux-2160p.mkv"}},
		// no path in the answer: the film's folder + the relative path
		{filmB, Entry{Instance: "r1", Kind: KindRadarr, ItemID: 2, FileID: 102, Size: 8000000000,
			ArrPath: "/movies/Other Film (2019)/Other Film (2019).mkv"}},
		{ep2, Entry{Instance: "s1", Kind: KindSonarr, ItemID: 10, FileID: 202, Size: 2100000000,
			ArrPath: "/tv/Sample Series/Season 01/Sample Series - S01E02.mkv"}},
		{other1, Entry{Instance: "s1", Kind: KindSonarr, ItemID: 11, FileID: 301, Size: 1500000000,
			ArrPath: "/tv/Another Show/Season 01/Another Show - S01E01.mkv"}},
	}
	for _, c := range cases {
		got, ok := ix.Lookup(c.local)
		if !ok || got != c.want {
			t.Errorf("%s: %+v %v, want %+v", c.local, got, ok, c.want)
		}
	}
	// Lookups clean the path; a file no *arr manages is absent.
	if _, ok := ix.Lookup("/srv/media/movies/./Example Film (2020)//Example Film (2020) Remux-2160p.mkv"); !ok {
		t.Error("uncleaned path not found")
	}
	for _, p := range []string{"/srv/media/movies/Wanted Film (2024)/x.mkv", "/srv/media/home videos/a.mkv", ""} {
		if _, ok := ix.Lookup(p); ok {
			t.Errorf("%q found", p)
		}
	}
	if n := len(sf.asked("GET /api/v3/episodefile")); n != 2 {
		t.Errorf("episode file reads %d, want one per series", n)
	}
	var nilIx *Index
	if _, ok := nilIx.Lookup(filmA); ok || nilIx.Len() != 0 {
		t.Error("nil index knows something")
	}
}

// A library root reached through a symlink: the index keys are the resolved
// paths, the form libpath.Resolve gives a fix record, and a lookup by either
// form finds the file.
func TestIndexFollowsASymlinkedRoot(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "disk", "movies", "Example Film (2020)")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Example Film (2020) Remux-2160p.mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "disk"), filepath.Join(base, "lib")); err != nil {
		t.Fatal(err)
	}
	rf, rs := newFake(t, KindRadarr)
	ix, fails := Build(context.Background(), []Instance{
		instance(t, "r1", KindRadarr, rs.URL, rf.key, "/movies="+filepath.Join(base, "lib", "movies")),
	}, time.Now())
	if len(fails) != 0 {
		t.Fatalf("failures: %+v", fails)
	}
	viaLink := filepath.Join(base, "lib", "movies", "Example Film (2020)", "Example Film (2020) Remux-2160p.mkv")
	resolved, err := libpath.Resolve(viaLink, []string{filepath.Join(base, "lib")})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{resolved, viaLink} {
		if e, ok := ix.Lookup(p); !ok || e.ItemID != 1 {
			t.Errorf("%s: %+v %v", p, e, ok)
		}
	}
	// A file that is not there (yet) is still found by its folder's form.
	if _, ok := ix.Lookup(filepath.Join(filepath.Dir(resolved), "Example Film (2020) Remux-2160p.mkv")); !ok {
		t.Error("resolved folder form not found")
	}
}

func TestBuildKeepsTheInstancesThatAnswered(t *testing.T) {
	rf, rs := newFake(t, KindRadarr)
	sf, ss := newFake(t, KindSonarr)
	sf.fail["/api/v3/episodefile"] = 500
	closed := httptest.NewServer(http.NotFoundHandler())
	gone := closed.URL
	closed.Close()
	ix, fails := Build(context.Background(), []Instance{
		instance(t, "r1", KindRadarr, rs.URL, rf.key, "/movies=/srv/media/movies"),
		instance(t, "s1", KindSonarr, ss.URL, sf.key, "/tv=/srv/media/tv"),
		instance(t, "r2", KindRadarr, gone, "k", ""),
		instance(t, "r3", KindRadarr, rs.URL, "wrong", ""),
	}, time.Now())
	if ix.Len() != 3 {
		t.Fatalf("len %d: the Radarr that answered keeps its films", ix.Len())
	}
	got := map[string]string{}
	for _, f := range fails {
		got[f.Instance] = f.Code
	}
	want := map[string]string{"s1": FailNotThisKind, "r2": FailUnreachable, "r3": FailKeyRefused}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("failures %v, want %v", got, want)
	}
	if _, ok := ix.Lookup(ep1); ok {
		t.Error("a half-read Sonarr left entries")
	}
	if m := fails[1].Message(); m != "Radarr could not be read: unreachable" {
		t.Errorf("message %q", m)
	}
	named := ReadFailure{Kind: KindSonarr, Name: "Sonarr 4K", Code: FailKeyRefused}
	if m := named.Message(); m != "Sonarr (Sonarr 4K) could not be read: key_refused" {
		t.Errorf("named message %q", m)
	}
}

func TestImportDownloadIDs(t *testing.T) {
	ix, rf, sf := buildBoth(t)
	ctx := context.Background()
	cases := []struct {
		name, local string
		want        []string
	}{
		// an upgrade to another name: only the newer import is this file's
		{"movie upgrade", filmA, []string{"ABCDEF0123456789ABCDEF0123456789ABCDEF01"}},
		// an upgrade that kept the name: newest first
		{"movie same-name upgrade", filmB, []string{"2222222222222222222222222222222222222222", "3333333333333333333333333333333333333333"}},
		{"movie with no import record", filmManul, nil},
		{"episode on the first page", ep1, []string{"5555555555555555555555555555555555555555"}},
		// on the second page; a newer record of another series at the same
		// path (an *arr that ignored the filter) does not count
		{"episode on the second page", ep2, []string{"6666666666666666666666666666666666666666"}},
		{"not managed", "/srv/media/home videos/a.mkv", nil},
	}
	for _, c := range cases {
		got, err := ix.ImportDownloadIDs(ctx, c.local)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v %v, want %v", c.name, got, err, c.want)
		}
	}
	if a := rf.asked("GET /api/v3/history"); len(a) != 3 || !strings.Contains(a[0], "movieIds=1") ||
		!strings.Contains(a[0], "sortDirection=descending") || !strings.Contains(a[0], "page=1") {
		t.Errorf("radarr history asks %v", a)
	}
	hist := sf.asked("GET /api/v3/history")
	if len(hist) != 4 || !strings.Contains(hist[1], "page=2") || !strings.Contains(hist[1], "seriesIds=10") {
		t.Errorf("sonarr history asks %v: two items, two pages each", hist)
	}
	// Only reads, besides nothing: no command was posted.
	if p := append(rf.asked("POST"), sf.asked("POST")...); len(p) != 0 {
		t.Errorf("posted %v", p)
	}
}

func TestImportDownloadIDsHistoryErrorIsAnError(t *testing.T) {
	ix, rf, _ := buildBoth(t)
	rf.fail["/api/v3/history"] = 503
	ids, err := ix.ImportDownloadIDs(context.Background(), filmA)
	if err == nil || ids != nil || Failure(err) != FailNotThisKind {
		t.Fatalf("%v %v", ids, err)
	}
}

func TestHistoryPagesStopAtTheTotal(t *testing.T) {
	var pages int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		// an *arr that ignores every filter and has a long history
		io.WriteString(w, `{"page":1,"pageSize":250,"totalRecords":100000,"records":[{"id":1,"movieId":9,"eventType":"grabbed"}]}`)
	}))
	defer srv.Close()
	recs, err := New(srv.URL, "k", nil).History(context.Background(), HistoryQuery{MovieID: 1})
	if err != nil || len(recs) != 0 || pages != historyMaxPages {
		t.Fatalf("%v %v pages %d", recs, err, pages)
	}
}

func TestHistoryDataToleratesOtherTypes(t *testing.T) {
	var r HistoryRecord
	err := json.Unmarshal([]byte(`{"eventType":"downloadFolderImported","data":{"importedPath":"/a","size":12,"x":null,"ok":true}}`), &r)
	if err != nil || r.Data["importedPath"] != "/a" || r.Data["size"] != "12" || r.Data["ok"] != "true" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, ok := r.Data["x"]; ok {
		t.Error("null kept")
	}
}

func TestRescanAndCommandStatus(t *testing.T) {
	ctx := context.Background()
	rf, rs := newFake(t, KindRadarr)
	cmd, err := New(rs.URL, rf.key, nil).Rescan(ctx, KindRadarr, 1)
	if err != nil || cmd.ID != 77 || cmd.Done() {
		t.Fatalf("%+v %v", cmd, err)
	}
	if rf.posted["name"] != "RescanMovie" || rf.posted["movieId"] != float64(1) {
		t.Fatalf("posted %v", rf.posted)
	}
	st, err := New(rs.URL, rf.key, nil).CommandStatus(ctx, 77)
	if err != nil || !st.Done() || st.Status != "completed" {
		t.Fatalf("%+v %v", st, err)
	}
	sf, ss := newFake(t, KindSonarr)
	if _, err := New(ss.URL, sf.key, nil).Rescan(ctx, KindSonarr, 10); err != nil {
		t.Fatal(err)
	}
	if sf.posted["name"] != "RescanSeries" || sf.posted["seriesId"] != float64(10) {
		t.Fatalf("posted %v", sf.posted)
	}
	if _, err := New(ss.URL, sf.key, nil).Rescan(ctx, "lidarr", 1); err == nil {
		t.Fatal("unknown kind rescanned")
	}
}

func TestJoinArr(t *testing.T) {
	cases := [][3]string{
		{"/movies/A", "a.mkv", "/movies/A/a.mkv"},
		{"/tv/S/", "Season 01/e.mkv", "/tv/S/Season 01/e.mkv"},
		{`D:\Movies\A`, "sub/a.mkv", `D:\Movies\A\sub\a.mkv`},
		{"", "a.mkv", ""},
		{"/movies/A", "", ""},
	}
	for _, c := range cases {
		if got := joinArr(c[0], c[1]); got != c[2] {
			t.Errorf("joinArr(%q,%q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

// A Sonarr's series are read a few at a time, never all at once, and the
// index holds every series' files.
func TestSonarrSeriesAreReadAFewAtATime(t *testing.T) {
	const n = 12
	var inFlight, most atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/series":
			var b strings.Builder
			b.WriteString("[")
			for i := 1; i <= n; i++ {
				if i > 1 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, `{"id":%d,"title":"Show %d","path":"/tv/Show %d"}`, i, i, i)
			}
			b.WriteString("]")
			io.WriteString(w, b.String())
		case "/api/v3/episodefile":
			now := inFlight.Add(1)
			for m := most.Load(); now > m && !most.CompareAndSwap(m, now); m = most.Load() {
			}
			time.Sleep(20 * time.Millisecond)
			inFlight.Add(-1)
			id := r.URL.Query().Get("seriesId")
			fmt.Fprintf(w, `[{"id":%s0,"seriesId":%s,"relativePath":"S01E01.mkv","size":1}]`, id, id)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	ix, fails := Build(context.Background(), []Instance{instance(t, "s1", KindSonarr, srv.URL, "", "/tv=/srv/media/tv")}, time.Now())
	if len(fails) != 0 || ix.Len() != n {
		t.Fatalf("fails %+v, len %d", fails, ix.Len())
	}
	if m := most.Load(); m > seriesReaders || m < 2 {
		t.Fatalf("at most %d reads at once, want 2..%d", m, seriesReaders)
	}
	if e, ok := ix.Lookup("/srv/media/tv/Show 7/S01E01.mkv"); !ok || e.ItemID != 7 || e.FileID != 70 {
		t.Fatalf("%+v %v", e, ok)
	}
}
