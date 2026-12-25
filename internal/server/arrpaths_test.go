package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/arr"
	"github.com/dc83-lab/playdocarr/internal/libpath"
)

// A Radarr saved without a path map: the answer to the save already says where
// its folder is here, the index finds the film by its local path, and the
// stored document keeps what the owner typed, which is nothing.
func TestSavingRadarrFindsItsFolderByItself(t *testing.T) {
	root := filepath.Join(libpath.Canonical(t.TempDir()), "films")
	var list []string
	for i := 1; i <= 4; i++ {
		name := fmt.Sprintf("Example Film %d (2020)", i)
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "f.mkv"), make([]byte, 100+i), 0o644); err != nil {
			t.Fatal(err)
		}
		list = append(list, fmt.Sprintf(`{"id":%d,"path":"/data/movies/%s","hasFile":true,"movieFile":{"id":%d,"path":"/data/movies/%s/f.mkv","relativePath":"f.mkv","size":%d}}`, i, name, i+10, name, 100+i))
	}
	radarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/system/status":
			io.WriteString(w, `{"appName":"Radarr","version":"7.0"}`)
		case "/api/v3/movie":
			io.WriteString(w, "["+strings.Join(list, ",")+"]")
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(radarr.Close)
	ts, s := connAPI(t)
	s.cfg.LibraryRoots = []string{root}

	var got struct {
		Arr []struct {
			PathMap string     `json:"path_map"`
			Paths   *arr.Paths `json:"paths"`
		} `json:"arr"`
	}
	resp, body := do(t, "PUT", ts.URL+"/api/v1/settings/connections", "", `{"arr":[{"kind":"radarr","url":"`+radarr.URL+`","api_key":"k"}]}`)
	raw, _ := json.Marshal(body)
	if err := json.Unmarshal(raw, &got); resp.StatusCode != 200 || err != nil {
		t.Fatalf("status %d, %v: %s", resp.StatusCode, err, raw)
	}
	if len(got.Arr) != 1 || got.Arr[0].PathMap != "" || got.Arr[0].Paths == nil || got.Arr[0].Paths.State != arr.PathsFound {
		t.Fatalf("%+v", got)
	}
	if f := got.Arr[0].Paths.Folders; len(f) != 1 || f[0].Folder != "/data/movies" || f[0].Local != root || f[0].Matched != 4 {
		t.Fatalf("folders %+v", f)
	}
	if _, ok := s.ArrIndex().Lookup(filepath.Join(root, "Example Film 2 (2020)", "f.mkv")); !ok {
		t.Fatal("the index does not know the film by its path here")
	}
	c, _ := s.Connections()
	m, err := s.arrPathMap(c.Arr[0]) // what the webhook and the rescan use
	if err != nil || m.Map("/data/movies/x/y.mkv") != filepath.Join(root, "x", "y.mkv") {
		t.Fatalf("the map in force: %+v, %v", m.Entries(), err)
	}
}
