package server

import (
	"fmt"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// A dry run stores nothing and queues nothing, and its items carry the
// alternative the server chose for each file (diagnose.Choose over the
// report row): keep, for a profile 7 conversion. A plan made for real carries
// the same, and the agent's view of it the alternative's class as a code.
func TestPlanItemsCarryTheServersAlternative(t *testing.T) {
	pr := newPlanRig(t)
	body := fmt.Sprintf(`{"device":%q,"source_ids":["s-mel","s-fel"],"mode":"untested","dry_run":true}`, pr.devID)
	st, dry := call(t, "POST", pr.url+"/api/v1/plans", "", "web", body)
	if st != 200 || dry["dry_run"] != true || dry["id"] != "" {
		t.Fatalf("dry run: %d %v", st, dry)
	}
	items := itemsBy(t, dry)
	if len(items) != 2 {
		t.Fatalf("dry run items: %v", dry)
	}
	for id, it := range items {
		alt, _ := it["alternative"].(map[string]any)
		if alt["class"] != diagnose.RouteKeep || alt["words"] != diagnose.WordsKeep {
			t.Fatalf("%s: alternative %v", id, it["alternative"])
		}
	}
	if _, m := do(t, "GET", pr.url+"/api/v1/plans", "", ""); len(m["plans"].([]any)) != 0 {
		t.Fatalf("a dry run stored a plan: %v", m)
	}
	if _, m := do(t, "GET", pr.url+"/api/v1/fixes", "", ""); len(m["fixes"].([]any)) != 0 {
		t.Fatalf("a dry run queued fixes: %v", m)
	}

	st, plan := call(t, "POST", pr.url+"/api/v1/plans", "", "web",
		fmt.Sprintf(`{"device":%q,"source_ids":["s-mel"],"mode":"untested"}`, pr.devID))
	if st != 201 {
		t.Fatalf("plan: %d %v", st, plan)
	}
	if alt, _ := itemsBy(t, plan)["s-mel"]["alternative"].(map[string]any); alt["class"] != diagnose.RouteKeep {
		t.Fatalf("stored plan item: %v", plan)
	}
	id, _ := plan["id"].(string)
	st, ag := call(t, "GET", pr.url+"/api/v1/agent/plans/"+id, pr.bot, "mcp", "")
	if st != 200 {
		t.Fatalf("agent plan: %d %v", st, ag)
	}
	p, _ := ag["plan"].(map[string]any)
	if p == nil {
		p = ag
	}
	if it := itemsBy(t, p)["s-mel"]; it["alternative_class"] != diagnose.RouteKeep || it["alternative"] != nil {
		t.Fatalf("agent plan item: %v", it)
	}
}
