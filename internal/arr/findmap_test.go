package arr

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/libpath"
)

// films puts n films below dir and returns them as an *arr with the root
// folder arrRoot lists them. Each has its own size.
func films(t *testing.T, dir, arrRoot string, n, from int) []managed {
	t.Helper()
	sep := "/"
	if filepath.IsAbs(arrRoot) == false {
		sep = `\`
	}
	var out []managed
	for i := from; i < from+n; i++ {
		name := fmt.Sprintf("Film %d (2020)", i)
		if dir != "" {
			if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name, "film.mkv"), make([]byte, 100+i), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		item := arrRoot + sep + name
		out = append(out, managed{item, item + sep + "film.mkv", Entry{FileID: i + 1, Size: int64(100 + i)}})
	}
	return out
}

func TestFindPaths(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := func(p ...string) string { return filepath.Join(append([]string{base}, p...)...) }
	given := func(s string) libpath.PathMap {
		m, err := libpath.ParsePathMap(s)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	var none libpath.PathMap
	for _, c := range []struct {
		name  string
		files []managed
		given libpath.PathMap
		roots []string
		state string
		local string // of the first file, "" = not looked at
		why   string // of the first folder
	}{
		{"the root is the *arr's folder", films(t, at("a", "movies"), "/data/movies", 5, 0), none, []string{at("a", "movies")}, PathsFound, at("a", "movies"), ""},
		{"the root is above it", films(t, at("b", "movies"), "/data/movies", 5, 0), none, []string{at("b")}, PathsFound, at("b", "movies"), ""},
		{"another folder name below the root", films(t, at("c", "kino"), "/data/movies", 5, 0), none, []string{at("c")}, PathsFound, at("c", "kino"), ""},
		{"a Windows *arr", films(t, at("d", "movies"), `D:\Media\Movies`, 5, 0), none, []string{at("d", "movies")}, PathsFound, at("d", "movies"), ""},
		{"the same paths need one file", films(t, at("e", "movies"), at("e", "movies"), 1, 0), none, []string{at("e", "movies")}, PathsSame, at("e", "movies"), ""},
		{"two files are not enough", films(t, at("f", "movies"), "/data/movies", 2, 0), none, []string{at("f", "movies")}, PathsUnknown, "", FolderFewFiles},
		{"files of another size do not count", resized(films(t, at("g", "movies"), "/data/movies", 5, 0)), none, []string{at("g", "movies")}, PathsUnknown, "", FolderNotHere},
		{"nothing of it is here", films(t, "", "/data/movies", 5, 0), none, []string{base}, PathsUnknown, "", FolderNotHere},
		{"a given map that works stays", films(t, at("h", "movies"), "/data/movies", 5, 0), given("/data/movies=" + at("h", "movies")), []string{at("h", "movies")}, PathsGiven, at("h", "movies"), ""},
		{"a given map that finds nothing gives way", films(t, at("i", "movies"), "/data/movies", 5, 0), given("/data/movies=/old/movies"), []string{at("i", "movies")}, PathsFound, at("i", "movies"), ""},
		{"a given map stays when nothing better is known", films(t, "", "/data/movies", 5, 0), given("/data/movies=/old/movies"), []string{base}, PathsUnknown, "/old/movies", FolderNotHere},
		{"without library folders nothing is looked for", films(t, "", "/data/movies", 5, 0), none, nil, PathsSame, "/data/movies", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, p := findPaths(c.files, c.given, c.roots)
			if p.State != c.state {
				t.Fatalf("state %s, want %s: %+v", p.State, c.state, p.Folders)
			}
			if c.why != "" && (len(p.Folders) != 1 || p.Folders[0].Why != c.why || p.Folders[0].Local != "") {
				t.Errorf("folders %+v, want %s", p.Folders, c.why)
			}
			if c.local != "" {
				if got, want := m.Map(c.files[0].file), filepath.Join(c.local, "Film 0 (2020)", "film.mkv"); got != want {
					t.Errorf("mapped to %q, want %q", got, want)
				}
			}
		})
	}
}

func resized(l []managed) []managed {
	for i := range l {
		l[i].entry.Size += 5000
	}
	return l
}

// Two copies of a library fit equally well: the service does not choose.
func TestFindPathsDoesNotChooseBetweenTwoPlaces(t *testing.T) {
	base := t.TempDir()
	files := films(t, filepath.Join(base, "one"), "/data/movies", 5, 0)
	films(t, filepath.Join(base, "two"), "/data/movies", 5, 0)
	m, p := findPaths(files, libpath.PathMap{}, []string{filepath.Join(base, "one"), filepath.Join(base, "two")})
	if p.State != PathsUnknown || p.Folders[0].Why != FolderUnclear || len(m.Entries()) != 0 {
		t.Fatalf("%+v %+v", p, m.Entries())
	}
}

// One folder is at the same path, the one above it is not: the first keeps its path.
func TestFindPathsKeepsAFolderBelowAMappedOne(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	same, above := filepath.Join(base, "media", "kids"), filepath.Join(base, "films")
	files := append(films(t, same, same, 4, 0), films(t, above, filepath.Join(base, "media"), 4, 10)...)
	m, p := findPaths(files, libpath.PathMap{}, []string{same, above})
	if p.State != PathsFound || m.Map(files[0].file) != files[0].file || m.Map(files[4].file) != filepath.Join(above, "Film 10 (2020)", "film.mkv") {
		t.Fatalf("%+v: %q, %q", p, m.Map(files[0].file), m.Map(files[4].file))
	}
}
