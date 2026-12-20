package libpath

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParsePathMap(t *testing.T) {
	m, err := ParsePathMap(" /media=/mnt/a ; ; /media/movies=/mnt/b;")
	if err != nil {
		t.Fatal(err)
	}
	e := m.Entries()
	if len(e) != 2 || e[0].Server != "/media/movies" || e[1].Server != "/media" {
		t.Fatalf("entries not longest-first: %+v", e)
	}
	if m, err := ParsePathMap(""); err != nil || len(m.Entries()) != 0 {
		t.Fatalf("empty map: %+v %v", m, err)
	}
	if m, err := ParsePathMap("/a=b=/c"); err == nil {
		t.Fatalf("relative local prefix after first '=' accepted: %+v", m)
	}
	m, err = ParsePathMap("/srv=/mnt/x=y")
	if err != nil || m.Map("/srv/f") != "/mnt/x=y/f" {
		t.Fatalf("split must be at the first '=': %v %q", err, m.Map("/srv/f"))
	}
	for _, bad := range []string{"/media", "=/mnt", "/media=", "/media=relative/dir"} {
		if _, err := ParsePathMap(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestMap(t *testing.T) {
	m, err := ParsePathMap(`/media=/mnt/lib;/media/movies=/mnt/films;/data/=/srv/;D:\Video=/mnt/win;/=/mnt/root2`)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"/media/tv/a.mkv":        "/mnt/lib/tv/a.mkv",
		"/media/movies/b.mkv":    "/mnt/films/b.mkv", // longest prefix wins
		"/media/moviesX/c.mkv":   "/mnt/lib/moviesX/c.mkv",
		"/media":                 "/mnt/lib",
		"/media2/d.mkv":          "/mnt/root2/media2/d.mkv", // not /media: boundary, falls to "/"
		"/data/e.mkv":            "/srv/e.mkv",
		`D:\Video\Show\f.mkv`:    "/mnt/win/Show/f.mkv",
		`D:\Videos\g.mkv`:        `D:\Videos\g.mkv`,        // no prefix matches: unchanged
		"/media/../etc/passwd":   "/mnt/lib/../etc/passwd", // not cleaned
		"/media/a b/'q\"/-x.mkv": "/mnt/lib/a b/'q\"/-x.mkv",
	}
	for in, want := range cases {
		if got := m.Map(in); got != want {
			t.Errorf("Map(%q) = %q, want %q", in, got, want)
		}
	}
	var id PathMap
	if got := id.Map("/media/x.mkv"); got != "/media/x.mkv" {
		t.Errorf("identity map changed the path: %q", got)
	}
	m, _ = ParsePathMap("/media=/mnt/lib")
	if got := m.Map("/media2/x.mkv"); got != "/media2/x.mkv" {
		t.Errorf("/media matched /media2: %q", got)
	}
}

// tree builds:
//
//	root/        (a library root)
//	  film.mkv
//	  sub dir/-odd 'name".mkv
//	  folder/
//	  inner-link.mkv -> film.mkv
//	  escape.mkv     -> ../outside/secret.mkv
//	  escape-dir     -> ../outside
//	  dangling.mkv   -> missing.mkv
//	outside/secret.mkv
//	rootlink -> root   (a root given through a symlink)
func tree(t *testing.T) (base, root string) {
	t.Helper()
	base = t.TempDir()
	root = filepath.Join(base, "root")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "sub dir"), 0o755))
	must(os.MkdirAll(filepath.Join(root, "folder"), 0o755))
	must(os.MkdirAll(filepath.Join(base, "outside"), 0o755))
	must(os.WriteFile(filepath.Join(root, "film.mkv"), []byte("x"), 0o644))
	must(os.WriteFile(filepath.Join(root, "sub dir", `-odd 'name".mkv`), []byte("x"), 0o644))
	must(os.WriteFile(filepath.Join(base, "outside", "secret.mkv"), []byte("x"), 0o644))
	must(os.Symlink("film.mkv", filepath.Join(root, "inner-link.mkv")))
	must(os.Symlink("../outside/secret.mkv", filepath.Join(root, "escape.mkv")))
	must(os.Symlink("../outside", filepath.Join(root, "escape-dir")))
	must(os.Symlink("missing.mkv", filepath.Join(root, "dangling.mkv")))
	must(os.Symlink("root", filepath.Join(base, "rootlink")))
	return base, root
}

func realPath(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestResolveAccepts(t *testing.T) {
	base, root := tree(t)
	film := realPath(t, filepath.Join(root, "film.mkv"))
	odd := realPath(t, filepath.Join(root, "sub dir", `-odd 'name".mkv`))
	cases := []struct {
		path  string
		roots []string
		want  string
	}{
		{filepath.Join(root, "film.mkv"), []string{root}, film},
		{filepath.Join(root, "sub dir", `-odd 'name".mkv`), []string{root}, odd},
		{filepath.Join(root, "inner-link.mkv"), []string{root}, film}, // symlink staying inside
		{root + "/./film.mkv", []string{root}, film},
		{filepath.Join(base, "rootlink", "film.mkv"), []string{filepath.Join(base, "rootlink")}, film}, // root is a symlink
		{filepath.Join(root, "film.mkv"), []string{filepath.Join(base, "rootlink")}, film},             // path via the real dir
		{filepath.Join(root, "film.mkv"), []string{"", "relative", "/nonexistent-root", root + "/"}, film},
	}
	for _, c := range cases {
		got, err := Resolve(c.path, c.roots)
		if err != nil || got != c.want {
			t.Errorf("Resolve(%q, %q) = %q, %v; want %q", c.path, c.roots, got, err, c.want)
		}
	}
}

func TestResolveRefuses(t *testing.T) {
	base, root := tree(t)
	roots := []string{root}
	cases := []struct {
		name  string
		path  string
		roots []string
		code  string
	}{
		{"no roots", filepath.Join(root, "film.mkv"), nil, CodeNoRoots},
		{"only blank roots", filepath.Join(root, "film.mkv"), []string{"", ""}, CodeNoRoots},
		{"only relative roots", filepath.Join(root, "film.mkv"), []string{"root"}, CodeNoRoots},
		{"dot-dot escaping", filepath.Join(root, "..", "outside", "secret.mkv"), roots, CodeNotUnderRoot},
		{"dot-dot staying inside", root + "/folder/../film.mkv", roots, CodeNotUnderRoot},
		{"relative path", "root/film.mkv", roots, CodeNotUnderRoot},
		{"outside every root", filepath.Join(base, "outside", "secret.mkv"), roots, CodeNotUnderRoot},
		{"sibling with root as prefix", root + "2/film.mkv", roots, CodeNotUnderRoot},
		{"the root itself", root, roots, CodeNotUnderRoot},
		{"symlinked file leading out", filepath.Join(root, "escape.mkv"), roots, CodeNotUnderRoot},
		{"symlinked dir leading out", filepath.Join(root, "escape-dir", "secret.mkv"), roots, CodeNotUnderRoot},
		{"missing file", filepath.Join(root, "gone.mkv"), roots, CodeNotFound},
		{"dangling symlink", filepath.Join(root, "dangling.mkv"), roots, CodeNotFound},
		{"directory", filepath.Join(root, "folder"), roots, CodeNotRegular},
		{"root does not exist here", filepath.Join(base, "nowhere", "film.mkv"), []string{filepath.Join(base, "nowhere")}, CodeNotFound},
	}
	for _, c := range cases {
		got, err := Resolve(c.path, c.roots)
		r, ok := AsRefusal(err)
		if !ok || r.Code != c.code {
			t.Errorf("%s: Resolve(%q) = %q, %v; want refusal %s", c.name, c.path, got, err, c.code)
			continue
		}
		if got != "" || r.Reason == "" {
			t.Errorf("%s: refusal must return no path and a reason: %q %+v", c.name, got, r)
		}
	}
}

func TestReasonsTheAPIShows(t *testing.T) {
	_, root := tree(t)
	_, err := Resolve("/elsewhere/film.mkv", []string{root})
	if err == nil || err.Error() != "not under a configured library root" {
		t.Errorf("got %v", err)
	}
	_, err = Resolve(filepath.Join(root, "gone.mkv"), []string{root})
	if err == nil || err.Error() != "file not found here" {
		t.Errorf("got %v", err)
	}
}

func TestMapThenResolve(t *testing.T) {
	_, root := tree(t)
	m, err := ParsePathMap("/srv/media=" + root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Resolve(m.Map("/srv/media/film.mkv"), []string{root})
	if err != nil || got != realPath(t, filepath.Join(root, "film.mkv")) {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := Resolve(m.Map("/srv/media/../outside/secret.mkv"), []string{root}); err == nil {
		t.Fatal("'..' after mapping accepted")
	}
	if _, err := Resolve(m.Map("/srv/media2/film.mkv"), []string{root}); err == nil {
		t.Fatal("unmapped server path accepted")
	}
}

func TestCanonical(t *testing.T) {
	base, root := tree(t)
	real := realPath(t, root)
	for in, want := range map[string]string{
		filepath.Join(base, "rootlink", "film.mkv"):       filepath.Join(real, "film.mkv"),
		filepath.Join(base, "rootlink", "inner-link.mkv"): filepath.Join(real, "film.mkv"),
		filepath.Join(base, "rootlink", "gone.mkv"):       filepath.Join(real, "gone.mkv"),
		filepath.Join(base, "rootlink", ".", "film.mkv"):  filepath.Join(real, "film.mkv"),
		"/no/such/dir/./x.mkv":                            "/no/such/dir/x.mkv",
		"":                                                "",
	} {
		if got := Canonical(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
