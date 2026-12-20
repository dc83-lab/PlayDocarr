package server

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/placement"
)

// The release build refuses replace by every route the API has, with the gate
// as shipped (placement.ReplaceGateOpen false). No environment variable or
// shipped code opens it; the originals choice "replace" is refused; a library
// whose stored setting is a replace preset makes no fix, whether a fix, a
// test-first plan or an untested plan asks for it; a plan or fix request
// cannot ask for replace itself; the originals routes stay shut. The fix
// queue's own routes: fixqueue.TestReleaseBuildRefusesReplaceByEveryRoute.
func TestReleaseBuildRefusesReplaceEveryRoute(t *testing.T) {
	if placement.ReplaceGateOpen || replaceGateOpen || gateOpenForTests || replaceEnabled() {
		t.Fatal("the replace gate is open: replace stays disabled until the A/A′/B acceptance test passes in CI")
	}
	shippedCodeCannotOpenTheGate(t)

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
	// A fix asking for a file of that library is refused for its preset.
	st, m := call(t, "POST", pr.url+"/api/v1/fixes", "", "web", `{"source_ids":["s-mel"]}`)
	if refused, _ := m["refused"].([]any); st >= 300 || m["queued"] != 0.0 || len(refused) != 1 ||
		refused[0].(map[string]any)["code"] != "preset_disabled" {
		t.Fatalf("fix on a replace library: %d %v", st, m)
	}
	// A plan, test-first or untested, approved by the owner, queues nothing
	// there either.
	for _, mode := range []string{"test_first", "untested"} {
		body := fmt.Sprintf(`{"device":%q,"source_ids":["s-mel"],"mode":%q}`, pr.devID, mode)
		st, plan := call(t, "POST", pr.url+"/api/v1/plans", "", "web", body)
		if st != 201 || len(itemsBy(t, plan)) != 1 {
			t.Fatalf("%s plan: %d %v", mode, st, plan)
		}
		pid := plan["id"].(string)
		if plan["state"] == "proposed" {
			if st, m := call(t, "POST", pr.url+"/api/v1/plans/"+pid+"/approve", "", "web", `{"plan_hash":"`+plan["plan_hash"].(string)+`"}`); st >= 300 {
				t.Fatalf("approve %s plan: %d %v", mode, st, m)
			}
		}
		_, plan = call(t, "GET", pr.url+"/api/v1/plans/"+pid, "", "", "")
		it := itemsBy(t, plan)["s-mel"]
		if why, _ := it["reason"].(string); it["state"] != "refused" || !strings.Contains(why, "does not act in this version") ||
			it["fix_id"] != nil && it["fix_id"] != "" {
			t.Fatalf("%s plan on a replace library: %v", mode, plan)
		}
	}
	_, fx := call(t, "GET", pr.url+"/api/v1/fixes", "", "", "")
	if list, _ := fx["fixes"].([]any); len(list) != 0 {
		t.Fatalf("fixes queued behind the shut gate: %v", list)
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

// shippedCodeCannotOpenTheGate reads every non-test Go file of the module:
// no environment variable names replace or the gate, and only tests set the
// gate's test hooks.
func shippedCodeCannotOpenTheGate(t *testing.T) {
	t.Helper()
	envName := regexp.MustCompile(`"PLAYDOCARR_[A-Z0-9_]*(REPLACE|GATE)[A-Z0-9_]*"`)
	hookSet := regexp.MustCompile(`\b(gateOpenForTests|replaceGateForTests)\s*=[^=]`)
	gateSet := regexp.MustCompile(`ReplaceGateOpen\s*=\s*true`)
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
		if s := gateSet.FindString(src); s != "" {
			t.Errorf("%s opens the replace gate: %s", p, s)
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
