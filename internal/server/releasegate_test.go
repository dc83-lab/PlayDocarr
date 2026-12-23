package server

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// The three switches a release opens replacing with agree: replacing without
// the purge would fill the disk, and the purge without its unlink would list
// what it never removes.
func TestTheReplaceSwitchesAreOnTogether(t *testing.T) {
	if !placement.ReplaceGateOpen || !replaceEnabled() || !purge.HeldOriginalPurgeOn() || !swap.HeldOriginalUnlinkOn() {
		t.Fatalf("gate %v, enabled %v, purge %v, unlink %v: all on, or all off with this test", placement.ReplaceGateOpen,
			replaceEnabled(), purge.HeldOriginalPurgeOn(), swap.HeldOriginalUnlinkOn())
	}
}

// With the gate shut, the way back a release has, the API refuses replace by
// every route it has. No environment variable or shipped code moves it; the
// originals choice "replace" is refused; a stored replace preset is shown as
// not allowed; a plan or fix request cannot ask for replace itself; the
// originals routes stay shut. That such a library makes no fix is the queue's:
// fixqueue.TestAShutGateRefusesReplaceByEveryRoute.
func TestAShutGateRefusesReplaceEveryRoute(t *testing.T) {
	shutGate(t)
	noHookOutsideTests(t)

	pr := newPlanRigWith(t, planRigSetup{analyse: true})
	id := LibraryID(pr.root)
	// The originals choice.
	if st, m := call(t, "PUT", pr.url+"/api/v1/settings/originals/"+id, "", "", `{"choice":"replace","keep_original_days":3}`); st != 409 || m["error"] != "replace_gate_closed" {
		t.Fatalf("originals choice replace: %d %v", st, m)
	}
	// A stored replace preset (an older install, or the advanced placement
	// settings) is kept, but shown as not allowed, and acts on nothing.
	if st, m := call(t, "PUT", pr.url+"/api/v1/settings/placement/"+id, "", "", `{"preset":"wait_for_one_link","shared_path":false}`); st != 200 {
		t.Fatalf("store a replace preset: %d %v", st, m)
	}
	_, m := call(t, "GET", pr.url+"/api/v1/settings/placement", "", "", "")
	lib := m["libraries"].([]any)[0].(map[string]any)
	if m["replace_enabled"] != false || allowance(t, lib, "wait_for_one_link")["allowed"] != false ||
		allowance(t, lib, "replace_keep_seeding")["allowed"] != false {
		t.Fatalf("placement view: %v", m)
	}
	// No request can ask for replace itself: the fields do not exist.
	for _, c := range [][2]string{
		{"/api/v1/fixes", `{"source_ids":["s-mel"],"replace":true}`},
		{"/api/v1/fixes", `{"source_ids":["s-mel"],"preset":"replace_keep_seeding"}`},
		{"/api/v1/plans", fmt.Sprintf(`{"device":%q,"source_ids":["s-mel"],"replace":true}`, pr.devID)},
		{"/api/v1/plans", fmt.Sprintf(`{"device":%q,"source_ids":["s-mel"],"preset":"wait_for_one_link"}`, pr.devID)},
	} {
		if st, m := call(t, "POST", pr.url+c[0], "", "web", c[1]); st != 400 || m["error"] != "bad_request" {
			t.Fatalf("%s %s: %d %v", c[0], c[1], st, m)
		}
	}
	// The originals routes stay shut.
	for _, c := range [][3]string{
		{"GET", "/api/v1/originals", ""},
		{"POST", "/api/v1/originals", `{"list_token":"x"}`},
		{"POST", "/api/v1/fixes/a/delete-original", `{"confirm_token":"t"}`},
	} {
		if st, m := call(t, c[0], pr.url+c[1], "", "", c[2]); st != 409 || m["error"] != "replace_gate_closed" {
			t.Fatalf("%s %s: %d %v", c[0], c[1], st, m)
		}
	}
}

// noHookOutsideTests reads every non-test Go file of the module:
// no environment variable names replace or the gate, and only tests set the
// gate's test hooks.
func noHookOutsideTests(t *testing.T) {
	t.Helper()
	envName := regexp.MustCompile(`"PLAYDOCARR_[A-Z0-9_]*(REPLACE|GATE)[A-Z0-9_]*"`)
	hookSet := regexp.MustCompile(`\b(gateShutForTests|replaceGateShutForTests)\s*=[^=]`)
	root := filepath.Join("..", "..")
	n := 0
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		n++
		src := string(b)
		if s := envName.FindString(src); s != "" {
			t.Errorf("%s reads an environment variable about replace: %s", p, s)
		}
		if s := hookSet.FindString(src); s != "" {
			t.Errorf("%s sets a test hook of the replace gate: %s", p, s)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 50 {
		t.Fatalf("read only %d Go files: the walk missed the module", n)
	}
}
