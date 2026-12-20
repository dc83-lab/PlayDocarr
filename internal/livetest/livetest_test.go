package livetest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/mediaserver"
)

type toyStream struct {
	Codec    string `json:"Codec"`
	Language string `json:"Language"`
}

type toyItem struct {
	ID      string      `json:"Id"`
	Name    string      `json:"Name"`
	Path    string      `json:"Path"`
	Size    int64       `json:"Size"`
	Rate    *int        `json:"Rate"`
	Streams []toyStream `json:"Streams"`
}

type toyPage struct {
	Items []toyItem `json:"Items"`
	Total int       `json:"Total"`
}

type toyInfo struct {
	Version string `json:"Version"`
}

var toyEndpoints = []Endpoint{
	{Name: "info", Match: Exact("/info"), Shape: toyInfo{}, Rules: map[string]Kind{"Version": Keep}},
	{Name: "items", Match: Exact("/items"), Shape: toyPage{}, Counts: map[string]string{"Total": "Items"},
		Optional: []string{"Items[].Streams[].Language"},
		Rules: map[string]Kind{"Items[].Id": ID, "Items[].Name": Name, "Items[].Path": Path, "Items[].Size": Size,
			"Items[].Streams[].Codec": Keep, "Items[].Streams[].Language": Keep}},
}

func toySuite(items string) (Suite, *httptest.Server) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/info":
			w.Write([]byte(`{"Version":"3.2.1","Address":"http://private.example:8096"}`))
		case "/items":
			w.Write([]byte(items))
		default:
			w.WriteHeader(404)
		}
	}))
	s := Suite{Kind: "toy", Endpoints: toyEndpoints, Exercise: func(t *testing.T, s *Session) mediaserver.Info {
		c := &http.Client{}
		s.Watch(c)
		var info toyInfo
		get(t, c, s.URL+"/info", &info)
		if s.Has("items") {
			var p toyPage
			get(t, c, s.URL+"/items", &p)
		}
		return mediaserver.Info{Kind: "toy", Version: info.Version}
	}}
	return s, srv
}

func get(t *testing.T, c *http.Client, u string, out any) {
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	// A decode error is what the shape check explains; the toy client
	// ignores it, as these tests read the check's words.
	_ = json.NewDecoder(resp.Body).Decode(out)
}

// problems runs the shape check alone and returns what it reports.
func problems(t *testing.T, s Suite, base string) []string {
	sess := s.session(t, base, "secret-key", nil)
	s.Exercise(t, sess)
	return sess.tap.collect()
}

func TestShapeCheckNamesTheEndpointAndTheField(t *testing.T) {
	cases := []struct{ name, items, want string }{
		{"retyped", `{"Total":1,"Items":[{"Id":"a","Name":"n","Path":"/p","Size":"big","Streams":[{"Codec":"hevc"}]}]}`,
			"items (GET /items): field Items[].Size is a string, the adapter reads an integer"},
		{"renamed", `{"Total":1,"Items":[{"ID2":"a","Name":"n","Path":"/p","Size":1,"Streams":[{"Codec":"hevc"}]}]}`,
			"items (GET /items): field Items[].Id is missing from every answer"},
		{"a fraction where an integer is read", `{"Total":1.5,"Items":[]}`,
			"items (GET /items): field Total is a number, the adapter reads an integer"},
		{"a list became an object", `{"Total":1,"Items":{"Id":"a"}}`,
			"items (GET /items): field Items is an object, the adapter reads a list"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, srv := toySuite(c.items)
			defer srv.Close()
			got := problems(t, s, srv.URL)
			if !strings.Contains(strings.Join(got, "\n"), c.want) {
				t.Fatalf("want %q in %q", c.want, got)
			}
		})
	}
}

func TestShapeCheckAcceptsWhatTheAdapterReads(t *testing.T) {
	// Language is optional, Rate a pointer, Id missing from one entry only:
	// none is a problem. Case differs from the tag: encoding/json accepts it.
	s, srv := toySuite(`{"Total":2,"Items":[{"Id":"a","Name":"n","Path":"/p","Size":1,"Streams":[{"Codec":"hevc"}]},
	 {"name":"m","Path":"/q","Size":2,"Streams":[]}]}`)
	defer srv.Close()
	if got := problems(t, s, srv.URL); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}

func TestAnUndeclaredEndpointIsAProblem(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	defer srv.Close()
	s := Suite{Kind: "toy", Endpoints: toyEndpoints, Exercise: func(t *testing.T, s *Session) mediaserver.Info {
		c := &http.Client{}
		s.Watch(c)
		var x map[string]any
		get(t, c, s.URL+"/elsewhere", &x)
		return mediaserver.Info{}
	}}
	got := problems(t, s, srv.URL)
	if len(got) != 1 || !strings.Contains(got[0], "GET /elsewhere") {
		t.Fatalf("%q", got)
	}
}

func TestEveryTextFieldNeedsARule(t *testing.T) {
	_, err := compile(Endpoint{Name: "info", Match: Exact("/info"), Shape: toyInfo{}})
	if err == nil || !strings.Contains(err.Error(), "Version has no redaction rule") {
		t.Fatalf("%v", err)
	}
	_, err = compile(Endpoint{Name: "info", Match: Exact("/info"), Shape: toyInfo{}, Rules: map[string]Kind{"Version": Keep, "Nope": ID}})
	if err == nil || !strings.Contains(err.Error(), "Nope") {
		t.Fatalf("%v", err)
	}
}

func TestRecordingRedactsCutsAndReplays(t *testing.T) {
	var items []string
	for i := 0; i < 25; i++ {
		items = append(items, `{"Id":"0123456789abcdef0123456789abcdef","Name":"Private Film","Path":"/srv/private/Private Film (2001).mkv",
		  "Size":123456789,"Overview":"a private overview","Streams":[{"Codec":"hevc","Language":"eng","Title":"private"}]}`)
	}
	s, srv := toySuite(`{"Total":25,"Items":[` + strings.Join(items, ",") + `]}`)
	defer srv.Close()
	dir := s.RoundTrip(t, srv.URL, "secret-key", []string{"Private Film", "/srv/private", "private", "0123456789abcdef", "123456789"})
	b, err := os.ReadFile(filepath.Join(dir, "items.json"))
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Items []map[string]any
		Total int
	}
	if err := json.Unmarshal(b, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != maxList || page.Total != maxList {
		t.Fatalf("kept %d items, total %d", len(page.Items), page.Total)
	}
	first := page.Items[0]
	if first["Id"] != page.Items[1]["Id"] || !hex32.MatchString(first["Id"].(string)) {
		t.Fatalf("an id is not replaced by one stable fake of the same form: %v %v", first["Id"], page.Items[1]["Id"])
	}
	if p, _ := first["Path"].(string); !strings.HasPrefix(p, "/media/library/file-") || !strings.HasSuffix(p, ".mkv") {
		t.Fatalf("path %v", first["Path"])
	}
	if n, _ := first["Name"].(string); !strings.HasPrefix(n, "Name ") || first["Name"] != page.Items[1]["Name"] {
		t.Fatalf("name %v", first["Name"])
	}
	if _, ok := first["Overview"]; ok {
		t.Fatalf("a field the adapter does not read was kept: %s", b)
	}
	info, _ := os.ReadFile(filepath.Join(dir, "info.json"))
	if strings.Contains(string(info), "Address") || !strings.Contains(string(info), "3.2.1") {
		t.Fatalf("%s", info)
	}
}

func TestRecordRefusesWhenASecretSurvives(t *testing.T) {
	ep, err := compile(toyEndpoints[0])
	if err != nil {
		t.Fatal(err)
	}
	tp := &tap{eps: []*endpoint{ep}, first: map[string][]byte{"info": []byte(`{"Version":"3.2.1-secret-key"}`)}}
	dir := filepath.Join(t.TempDir(), "out")
	if err := tp.record(dir, []string{"secret-key"}); err == nil {
		t.Fatal("recorded a secret")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("wrote something: %v", err)
	}
}

func TestFakeTimeKeepsTheLayout(t *testing.T) {
	for in, want := range map[string]string{
		"2024-05-06T07:08:09.1234567Z":  "2026-01-01T00:00:00.0000000Z",
		"2024-05-06T07:08:09+02:00":     "2026-01-01T00:00:00+00:00",
		"2024-05-06T07:08:09.123456789": "2026-01-01T00:00:00.000000000",
		"yesterday":                     "2026-01-01T00:00:00Z",
	} {
		if got := fakeTime(in); got != want {
			t.Errorf("%s → %s, want %s", in, got, want)
		}
	}
}

func TestPatternAndDir(t *testing.T) {
	m := Pattern("/library/metadata/{}")
	for p, want := range map[string]bool{"/library/metadata/12": true, "/library/metadata": false, "/library/metadata/1/children": false} {
		if got := m(&url.URL{Path: p}); got != want {
			t.Errorf("%s: %v", p, got)
		}
	}
	if d := Dir("plex", "1.43.6.9-abc"); d != filepath.Join("testdata", "live", "plex-1.43") {
		t.Fatal(d)
	}
	if d := Dir("emby", ""); d != filepath.Join("testdata", "live", "emby-unknown") {
		t.Fatal(d)
	}
}

func TestLiveSkipsWithoutAServer(t *testing.T) {
	t.Setenv("PLAYDOCARR_LIVE_TOY_URL", "")
	s, srv := toySuite(`{}`)
	srv.Close()
	ran := false
	t.Run("live", func(t *testing.T) {
		s.Exercise = func(*testing.T, *Session) mediaserver.Info { ran = true; return mediaserver.Info{} }
		s.Live(t)
	})
	if ran {
		t.Fatal("the live test ran without a server named")
	}
}

// A device profile keeps what the player plays and drops what names it.
func TestProfileDropsNamesAndIdentification(t *testing.T) {
	in := map[string]any{"Name": "Private TV", "Id": "abc", "Identification": map[string]any{"FriendlyName": "Private TV", "SerialNumber": "123"},
		"DirectPlayProfiles": []any{map[string]any{"Container": "mkv"}}, "MaxStreamingBitrate": json.Number("120000000")}
	out, ok := apply(Profile, in, &fakes{}).(map[string]any)
	if !ok || len(out) != 2 || out["DirectPlayProfiles"] == nil || out["MaxStreamingBitrate"] == nil {
		t.Fatalf("kept %v", out)
	}
	if apply(Profile, "a string", &fakes{}) != nil {
		t.Fatal("a profile that is not an object was kept")
	}
}

// A server behind a path prefix (Emby's /emby) answers the declared
// endpoints under it.
func TestAPathPrefixIsCutBeforeMatching(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"Version":"1"}`)) }))
	defer srv.Close()
	s := Suite{Kind: "toy", Endpoints: toyEndpoints, Exercise: func(t *testing.T, s *Session) mediaserver.Info {
		c := &http.Client{}
		s.Watch(c)
		var x map[string]any
		get(t, c, s.URL+"/info", &x)
		return mediaserver.Info{}
	}}
	if got := problems(t, s, srv.URL+"/emby"); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}
