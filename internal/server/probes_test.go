package server

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// fakeFS answers probes with fixed capabilities per root and counts them.
type fakeFS struct {
	mu    sync.Mutex
	caps  map[string]fsops.Capabilities
	err   map[string]error
	calls map[string]int
}

func (f *fakeFS) probe(dir string) (fsops.Capabilities, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[dir]++
	return f.caps[dir], f.err[dir]
}

func (f *fakeFS) count(dir string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[dir]
}

var (
	fullCaps = fsops.Capabilities{Exchange: true, ExchangeDpd: true, MoveNoReplace: true, LinkNoReplace: true, FSType: "ext4"}
	linkOnly = fsops.Capabilities{LinkNoReplace: true, FSType: "fuse", ExchangeError: "refused", MoveError: "refused"}
	nothing  = fsops.Capabilities{ExchangeError: "refused", MoveError: "refused", LinkError: "refused"}
)

func newProbeServer(t *testing.T, db *store.Store, f *fakeFS, roots ...string) (*Server, *httptest.Server) {
	t.Helper()
	cfg := Config{Profiles: []diagnose.Profile{prof}, LibraryRoots: roots, ProbeFS: f.probe,
		Now: func() time.Time { return time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC) }}
	if db != nil {
		cfg.Prefs = db
	}
	s := New(cfg)
	h := httptest.NewServer(s.Handler())
	t.Cleanup(h.Close)
	return s, h
}

// allowance finds one preset's entry in a library view.
func allowance(t *testing.T, lib map[string]any, preset string) map[string]any {
	t.Helper()
	for _, a := range lib["allowed_presets"].([]any) {
		if m := a.(map[string]any); m["preset"] == preset {
			return m
		}
	}
	t.Fatalf("no %s in %v", preset, lib["allowed_presets"])
	return nil
}

func TestPlacementShowsTheProbeAndThePresetsItAllows(t *testing.T) {
	shutGate(t)
	f := &fakeFS{caps: map[string]fsops.Capabilities{"/lib/a": fullCaps, "/lib/b": linkOnly, "/lib/c": nothing},
		err: map[string]error{"/lib/d": errors.New("probe: cannot create scratch directory: read-only file system")}, calls: map[string]int{}}
	s, h := newProbeServer(t, nil, f, "/lib/a", "/lib/b", "/lib/c", "/lib/d")

	// Before any probe: nothing is guessed.
	_, m := do(t, "GET", h.URL+"/api/v1/settings/placement", "", "")
	libs := m["libraries"].([]any)
	a := libs[0].(map[string]any)
	if a["probe"] != nil || allowance(t, a, "side_by_side")["allowed"] != false || allowance(t, a, "side_by_side")["filesystem_supports"] != nil ||
		allowance(t, a, "report_only")["allowed"] != true || m["replace_enabled"] != false || len(m["replace_layouts"].([]any)) != 2 {
		t.Fatalf("unprobed: %v", m)
	}
	if f.count("/lib/a") != 0 {
		t.Fatal("reading the settings must not probe")
	}

	var logged []string
	s.ProbeRoots(func(format string, args ...any) {
		if l := fmt.Sprintf(format, args...); !strings.Contains(l, "leftovers") { // the fake roots do not exist
			logged = append(logged, l)
		}
	})
	_, m = do(t, "GET", h.URL+"/api/v1/settings/placement", "", "")
	libs = m["libraries"].([]any)
	want := []struct {
		sideBySide, fsSeed bool
		reason             string
	}{{true, true, ""}, {true, false, ""}, {false, false, "refused both"}, {false, false, "could not run"}}
	for i, w := range want {
		lib := libs[i].(map[string]any)
		p := sub(lib, "probe")
		if p["probed_at"] != "2026-01-05T12:00:00Z" {
			t.Errorf("%d: probe %v", i, p)
		}
		sbs := allowance(t, lib, "side_by_side")
		if sbs["allowed"] != w.sideBySide || !strings.Contains(fmt.Sprint(sbs["reason"]), w.reason) {
			t.Errorf("%d: side by side %v", i, sbs)
		}
		for _, pr := range []string{"replace_keep_seeding", "wait_for_one_link"} {
			r := allowance(t, lib, pr)
			if r["allowed"] != false || r["reason"] != "replace gate not passed" || r["filesystem_supports"] != w.fsSeed {
				t.Errorf("%d: %s %v", i, pr, r)
			}
		}
	}
	if c := sub(libs[1].(map[string]any), "probe")["capabilities"].(map[string]any); c["fs_type"] != "fuse" || c["link_no_replace"] != true {
		t.Fatalf("capabilities: %v", c)
	}
	if sub(libs[3].(map[string]any), "probe")["error"] == nil {
		t.Fatal("a probe that could not run must say why")
	}
	if len(logged) != 4 || !strings.Contains(logged[0], "replace-possible") || !strings.Contains(logged[3], "report only") {
		t.Fatalf("log: %q", logged)
	}
}

func TestStrongestPolicyNamesTheMemberDiskRoute(t *testing.T) {
	shutGate(t)
	via, no := linkOnly, linkOnly
	via.Member = &fsops.MemberProbe{Qualified: true}
	no.Member = &fsops.MemberProbe{Reason: "a disk is not mounted"}
	full := fullCaps
	full.Member = via.Member
	for want, c := range map[string]fsops.Capabilities{"replace-via-member-disk": via, "keep-both": no, "replace-possible": full} {
		p := RootProbe{Capabilities: c}
		if got := p.strongestPolicy(); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
		// Naming the route allows nothing: every replace preset stays shut.
		for _, a := range allowedPresets(&p, placement.Defaults()) {
			if strings.HasPrefix(string(a.Preset), "replace") && a.Allowed {
				t.Errorf("%s allowed on %s", a.Preset, want)
			}
		}
	}
}

func TestTheFixEngineGetsThisRunsProbeOrAFreshOne(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := &fakeFS{caps: map[string]fsops.Capabilities{"/lib/a": linkOnly}, calls: map[string]int{}}
	s, _ := newProbeServer(t, db, f, "/lib/a/")
	c, err := s.RootCapabilities("/lib/a")
	if err != nil || !c.KeepBothAllowed() || c.Dir != "/lib/a" || f.count("/lib/a") != 1 {
		t.Fatalf("first ask must probe: %+v %v %d", c, err, f.count("/lib/a"))
	}
	if c, _ = s.RootCapabilities("/lib/a/"); f.count("/lib/a") != 1 || !c.KeepBothAllowed() {
		t.Fatal("second ask must reuse this run's probe")
	}
	if _, err := s.RootCapabilities("/elsewhere"); err == nil {
		t.Fatal("only a configured root may be probed")
	}

	// A new run sees the stored probe in the API but never decides by it.
	f.caps["/lib/a"] = nothing
	s2, h2 := newProbeServer(t, db, f, "/lib/a")
	_, m := do(t, "GET", h2.URL+"/api/v1/filesystem-probes", "", "")
	p := m["probes"].([]any)[0].(map[string]any)
	if sub(p, "probe")["capabilities"].(map[string]any)["link_no_replace"] != true || p["strongest_policy"] != "keep-both" {
		t.Fatalf("stored probe: %v", m)
	}
	if c, _ := s2.RootCapabilities("/lib/a"); c.KeepBothAllowed() || f.count("/lib/a") != 2 {
		t.Fatalf("a new run must probe again: %+v", c)
	}
	_, m = do(t, "GET", h2.URL+"/api/v1/filesystem-probes", "", "")
	if p := m["probes"].([]any)[0].(map[string]any); p["strongest_policy"] != "report-only" || allowance(t, p, "side_by_side")["allowed"] != false {
		t.Fatalf("after the fresh probe: %v", p)
	}
}

func TestTheProbeEndpointProbesAndStoresARealRoot(t *testing.T) {
	root := t.TempDir()
	s := New(Config{Profiles: []diagnose.Profile{prof}, LibraryRoots: []string{root}})
	h := httptest.NewServer(s.Handler())
	defer h.Close()
	resp, m := do(t, "POST", h.URL+"/api/v1/filesystem-probes", "", `{"dir":"`+root+`/"}`)
	if resp.StatusCode != 200 || m["id"] != LibraryID(root) || m["probe"] == nil || m["capabilities"] == nil || m["strongest_policy"] == nil {
		t.Fatalf("%d %v", resp.StatusCode, m)
	}
	// The free space the report's choice weighs copies against, read now.
	if free, ok := m["free_bytes"].(float64); !ok || free <= 0 {
		t.Fatalf("free_bytes: %v", m["free_bytes"])
	}
	if _, lm := do(t, "GET", h.URL+"/api/v1/filesystem-probes", "", ""); lm["probes"].([]any)[0].(map[string]any)["free_bytes"] == nil {
		t.Fatalf("the list has no free_bytes: %v", lm)
	}
	// link(2) works on every test filesystem, so keep-both is allowed.
	// Replacing follows what the trial exchange found on this filesystem.
	rep := allowance(t, m, "replace_keep_seeding")
	if allowance(t, m, "side_by_side")["allowed"] != true || rep["allowed"] != rep["filesystem_supports"] {
		t.Fatalf("%v", m["allowed_presets"])
	}
	if left, _ := os.ReadDir(root); len(left) != 0 {
		t.Fatalf("probe left %d entries", len(left))
	}
	_, m = do(t, "GET", h.URL+"/api/v1/settings/placement", "", "")
	if lib := m["libraries"].([]any)[0].(map[string]any); lib["probe"] == nil {
		t.Fatalf("not stored: %v", lib)
	}
}

func TestStartUpRemovesOnlyCleanProbeLeftovers(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-time.Hour)
	mk := func(name string, files ...string) string {
		d := filepath.Join(root, name)
		os.MkdirAll(d, 0o700)
		for _, f := range files {
			os.WriteFile(filepath.Join(d, f), []byte("x"), 0o600)
		}
		os.Chtimes(d, old, old)
		return d
	}
	clean := mk(fsops.ProbePrefix+"crashed", "a", "b")
	foreign := mk(fsops.ProbePrefix+"other", "a", "notes.txt")
	s := New(Config{Profiles: []diagnose.Profile{prof}, LibraryRoots: []string{root}})
	var logged []string
	s.ProbeRoots(func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
	if _, err := os.Stat(clean); !os.IsNotExist(err) {
		t.Fatalf("clean leftover kept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(foreign, "notes.txt")); err != nil {
		t.Fatalf("a leftover holding another file must stay: %v", err)
	}
	if !strings.Contains(strings.Join(logged, "\n"), "left "+foreign+" in place") {
		t.Fatalf("log: %q", logged)
	}
	if _, ok, _ := s.StoredProbe(root); !ok {
		t.Fatal("start-up probe not kept")
	}
}

// Side by side cannot be saved on a root whose stored probe saw the filesystem
// refuse both no-overwrite ways to publish a copy; other roots are not judged.
func TestSideBySideIsRefusedWhereTheProbeRefusedBothWays(t *testing.T) {
	f := &fakeFS{caps: map[string]fsops.Capabilities{"/lib/ok": linkOnly, "/lib/no": nothing},
		err: map[string]error{"/lib/err": errors.New("probe: cannot create scratch directory: read-only file system")}, calls: map[string]int{}}
	s, h := newProbeServer(t, nil, f, "/lib/ok", "/lib/no", "/lib/err")
	put := func(root, body string) (int, map[string]any) {
		resp, m := do(t, "PUT", h.URL+"/api/v1/settings/placement/"+LibraryID(root), "", body)
		return resp.StatusCode, m
	}
	// Not probed yet: nothing is guessed, the fix worker probes before writing.
	if code, m := put("/lib/no", `{"preset":"side_by_side"}`); code != 200 {
		t.Fatalf("before the probe: %d %v", code, m)
	}
	s.ProbeRoots(nil)
	code, m := put("/lib/no", `{"preset":"side_by_side","floor_bytes":1}`)
	if code != 409 || m["error"] != "preset_not_allowed" || !strings.Contains(fmt.Sprint(m["message"]), "refused both") || fieldsOf(m)[0] != "preset" {
		t.Fatalf("refusing root: %d %v", code, m)
	}
	// Report only is always allowed there, and nothing of the refused body was kept.
	if code, m := put("/lib/no", `{"preset":"report_only"}`); code != 200 || sub(m, "settings")["floor_bytes"] == 1.0 {
		t.Fatalf("report only: %d %v", code, m)
	}
	for _, root := range []string{"/lib/ok", "/lib/err"} {
		if code, m := put(root, `{"preset":"side_by_side"}`); code != 200 {
			t.Errorf("%s: %d %v", root, code, m)
		}
	}
}

// Each library folder says where a fix's working space goes, by fix.Space's
// rule: whether scratch shares its filesystem, and, when it does not, the
// scratch disk's free space and the two shares. Unsaid when scratch is unknown.
func TestProbeSaysWhereScratchIs(t *testing.T) {
	root := t.TempDir()
	scratch := filepath.Join(t.TempDir(), "scratch")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	same, err := fix.SameFilesystem(scratch, root)
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{Profiles: []diagnose.Profile{prof}, LibraryRoots: []string{root}, ScratchDir: scratch})
	h := httptest.NewServer(s.Handler())
	defer h.Close()
	_, m := do(t, "POST", h.URL+"/api/v1/filesystem-probes", "", `{"dir":"`+root+`"}`)
	if m["scratch_same_filesystem"] != same {
		t.Fatalf("scratch_same_filesystem %v, want %v", m["scratch_same_filesystem"], same)
	}
	if _, sep := m["scratch_free_bytes"]; sep == same {
		t.Fatalf("scratch_free_bytes present %v with same filesystem %v", sep, same)
	}
	s2 := New(Config{Profiles: []diagnose.Profile{prof}, LibraryRoots: []string{root}})
	h2 := httptest.NewServer(s2.Handler())
	defer h2.Close()
	if _, m := do(t, "POST", h2.URL+"/api/v1/filesystem-probes", "", `{"dir":"`+root+`"}`); m["scratch_same_filesystem"] != nil {
		t.Fatalf("scratch unknown, still said: %v", m)
	}
}
