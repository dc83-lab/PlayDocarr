package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// Settings → Cleanup lists one undone copy eligible now and one waiting out
// the retention days with its date, read by the real fix worker from the
// seeded journal, fix records and placement settings; nothing purges on its
// own.
func TestSeedFillsTheCleanupList(t *testing.T) {
	dir := t.TempDir()
	if err := seed(dir); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	roots := []string{filepath.Join(localMedia, "movies"), filepath.Join(localMedia, "shows")}
	settings := func(root string) (placement.Settings, error) {
		v, err := db.Setting(placementKey(root))
		if err != nil || v == "" {
			return placement.Defaults(), err
		}
		var ps placement.Settings
		return ps, json.Unmarshal([]byte(v), &ps)
	}
	for _, r := range roots {
		if ps, err := settings(r); err != nil || ps.AutoPurge {
			t.Fatalf("%s: the purge must need a person's click: auto purge %v, %v", r, ps.AutoPurge, err)
		}
	}
	w := fixqueue.New(fixqueue.Config{Store: db, Journal: db, Roots: roots, Disabled: true, Placement: settings,
		Probe: func(string) (fsops.Capabilities, error) { return fsops.Capabilities{LinkNoReplace: true}, nil }})
	items, err := w.PurgePlan()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	byState := map[purge.State][]purge.Candidate{}
	for _, c := range items {
		byState[c.State] = append(byState[c.State], c)
	}
	if len(items) != 2 || len(byState[purge.Eligible]) != 1 || len(byState[purge.Waiting]) != 1 {
		t.Fatalf("the cleanup list: %+v", items)
	}
	el, wt := byState[purge.Eligible][0], byState[purge.Waiting][0]
	if el.FixID != "demo-fix-03" || el.EligibleAt.After(now) || wt.FixID != "demo-fix-01" || !wt.EligibleAt.After(now) {
		t.Errorf("eligible %s from %v, waiting %s until %v", el.FixID, el.EligibleAt, wt.FixID, wt.EligibleAt)
	}
	for _, c := range items {
		st, err := os.Stat(c.Name)
		if c.Kind != swap.PurgeUndoneCopy || err != nil || st.Size() != c.Size || c.Size == 0 {
			t.Errorf("%s: kind %s, stand-in %v, %v (size %d)", c.FixID, c.Kind, st, err, c.Size)
		}
	}
	// History shows when each undone copy goes.
	dates, err := w.PurgeDates()
	if err != nil || dates["demo-fix-03"].IsZero() || dates["demo-fix-01"].IsZero() {
		t.Errorf("purge dates: %v, %v", dates, err)
	}
}
