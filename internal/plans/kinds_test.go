package plans

import (
	"errors"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// kindRig is a rig whose devices bind the apps in bound (device id → apps).
func kindRig(t *testing.T, bound map[string][]string) *rig {
	r := newRig(t)
	r.svc.cfg.Audit = r.db
	r.svc.cfg.BoundClients = func(id string) ([]string, error) {
		cs, ok := bound[id]
		if !ok {
			return nil, store.ErrNotFound
		}
		return cs, nil
	}
	return r
}

func (r *rig) remember(device, client string, rec fix.Recipe, rev int, state string) store.FixKind {
	r.t.Helper()
	k, err := r.db.UpsertFixKind(store.FixKind{DeviceID: device, Client: client, Recipe: string(rec), Revision: rev,
		State: state, UpdatedAt: r.clock()})
	if err != nil {
		r.t.Fatal(err)
	}
	return k
}

func (r *rig) status(device string, rec fix.Recipe) KindStatus {
	r.t.Helper()
	st, err := r.svc.KindStatus(device, rec)
	if err != nil {
		r.t.Fatal(err)
	}
	return st
}

// A kind is confirmed only by a record of an app bound to the device now, at
// the recipe's current revision; a bound app's does_not_work wins over any
// confirmation; a not_tested record is shown but confirms nothing.
func TestKindStatus(t *testing.T) {
	p7, h10 := fix.RecipeP7ToP81, fix.RecipeHDR10PlusToHDR10
	r := kindRig(t, map[string][]string{"tv": {"App", "Other app"}, "box": {}})

	// Nothing remembered: not tested, no record, the plain-words name.
	st := r.status("tv", p7)
	if st.State != KindNotTested || st.Record != nil || st.Revision != 1 || st.Name != fix.KindName(p7) {
		t.Fatalf("empty: %+v", st)
	}

	// An app that is not bound does not count.
	r.remember("tv", "Unbound app", p7, 1, KindConfirmed)
	if st := r.status("tv", p7); st.State != KindNotTested {
		t.Fatalf("unbound app: %+v", st)
	}
	// A stale revision does not count.
	r.remember("tv", "App", p7, 2, KindConfirmed) // a revision this build does not run
	if st := r.status("tv", p7); st.State != KindNotTested {
		t.Fatalf("other revision: %+v", st)
	}
	// Another device's confirmation does not count.
	r.remember("box", "App", p7, 1, KindConfirmed)
	if st := r.status("tv", p7); st.State != KindNotTested {
		t.Fatalf("other device: %+v", st)
	}
	// A not_tested record is shown, but the kind is still not tested.
	nt := r.remember("tv", "Other app", p7, 1, KindNotTested)
	if st := r.status("tv", p7); st.State != KindNotTested || st.Record == nil || st.Record.ID != nt.ID {
		t.Fatalf("not tested: %+v", st)
	}

	// A bound app's confirmation at the current revision confirms.
	conf := r.remember("tv", "App", p7, 1, KindConfirmed)
	if st := r.status("tv", p7); st.State != KindConfirmed || st.Record == nil || st.Record.ID != conf.ID {
		t.Fatalf("confirmed: %+v", st)
	}
	// Only for its own recipe.
	if st := r.status("tv", h10); st.State != KindNotTested {
		t.Fatalf("other recipe: %+v", st)
	}

	// does_not_work of another bound app wins.
	dnw := r.remember("tv", "Other app", p7, 1, KindDoesNotWork)
	if st := r.status("tv", p7); st.State != KindDoesNotWork || st.Record.ID != dnw.ID {
		t.Fatalf("does not work: %+v", st)
	}
	// ...but not once that app is unbound, nor at an old revision.
	r.svc.cfg.BoundClients = func(string) ([]string, error) { return []string{"App"}, nil }
	if st := r.status("tv", p7); st.State != KindConfirmed {
		t.Fatalf("unbound does_not_work: %+v", st)
	}

	// An unknown device is ErrUnknownDevice.
	r.svc.cfg.BoundClients = func(string) ([]string, error) { return nil, store.ErrNotFound }
	if _, err := r.svc.KindStatus("nope", p7); !errors.Is(err, ErrUnknownDevice) {
		t.Fatal(err)
	}
}

// A record at an older revision than the recipe's current one does not count.
func TestKindStatusStaleRevision(t *testing.T) {
	recs := []store.FixKind{{ID: "k", DeviceID: "tv", Client: "App", Recipe: string(fix.RecipeP7ToP81), Revision: 1,
		State: KindConfirmed}}
	bound := map[string]bool{"App": true}
	if st := kindStatus("tv", fix.RecipeP7ToP81, recs, bound); st.State != KindConfirmed {
		t.Fatalf("current: %+v", st)
	}
	recs[0].Revision = 0
	if st := kindStatus("tv", fix.RecipeP7ToP81, recs, bound); st.State != KindNotTested || st.Record != nil {
		t.Fatalf("stale: %+v", st)
	}
	// A recipe this build does not know is never confirmed.
	recs[0].Recipe, recs[0].Revision = "gone", 0
	if st := kindStatus("tv", "gone", recs, bound); st.State != KindNotTested || st.Revision != 0 {
		t.Fatalf("unknown recipe: %+v", st)
	}
}

// SetKind writes one record per bound app at the current revision with an
// audit row each; ClearKind forgets one record of its own device, with an
// audit row, and the kind is not tested again.
func TestSetAndClearKind(t *testing.T) {
	p7 := fix.RecipeP7ToP81
	r := kindRig(t, map[string][]string{"tv": {"B app", "A app"}, "empty": {}})

	got, err := r.svc.SetKind(owner, KindChange{DeviceID: "tv", Recipe: p7, State: KindConfirmed, How: HowSeenDirect,
		TestFixID: "fix1", TestTitle: "A film", Note: "two check-ins"})
	if err != nil || len(got) != 2 || got[0].Client != "A app" || got[1].Client != "B app" {
		t.Fatalf("set: %+v %v", got, err)
	}
	for _, k := range got {
		if k.Revision != 1 || k.State != KindConfirmed || k.How != HowSeenDirect || k.TestTitle != "A film" ||
			!k.UpdatedAt.Equal(r.now) {
			t.Fatalf("record: %+v", k)
		}
	}
	if st := r.status("tv", p7); st.State != KindConfirmed {
		t.Fatalf("%+v", st)
	}
	rows, err := r.db.AuditRows(10, 0)
	if err != nil || len(rows) != 2 || rows[0].Code != "fix_kind_confirmed" || rows[0].Role != RoleOwner ||
		!strings.HasPrefix(rows[0].Target, "tv/dv_p7_to_p81@1/") || rows[0].Method != "SERVER" {
		t.Fatalf("audit: %+v %v", rows, err)
	}

	// One app named: only its record changes.
	if got, err := r.svc.SetKind(server, KindChange{DeviceID: "tv", Clients: []string{"A app"}, Recipe: p7,
		State: KindNotTested, How: HowProblem}); err != nil || len(got) != 1 || got[0].State != KindNotTested {
		t.Fatalf("one app: %+v %v", got, err)
	}
	if st := r.status("tv", p7); st.State != KindConfirmed || st.Record.Client != "B app" {
		t.Fatalf("B still confirms: %+v", st)
	}

	// Refusals.
	for name, c := range map[string]KindChange{
		"recipe": {DeviceID: "tv", Recipe: "gone", State: KindConfirmed},
		"state":  {DeviceID: "tv", Recipe: p7, State: "maybe"},
		"device": {Recipe: p7, State: KindConfirmed},
	} {
		if _, err := r.svc.SetKind(owner, c); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := r.svc.SetKind(owner, KindChange{DeviceID: "empty", Recipe: p7, State: KindConfirmed}); !errors.Is(err, ErrNoBoundClient) {
		t.Fatal(err)
	}
	if _, err := r.svc.SetKind(owner, KindChange{DeviceID: "nope", Recipe: p7, State: KindConfirmed}); !errors.Is(err, ErrUnknownDevice) {
		t.Fatal(err)
	}

	// Clear: only a record of the device named.
	dk, err := r.svc.DeviceKinds("tv")
	if err != nil || len(dk.Records) != 2 || len(dk.Kinds) != len(fix.Recipes()) {
		t.Fatalf("%+v %v", dk, err)
	}
	for _, k := range dk.Records {
		if !k.Bound || !k.Current || k.Name != fix.KindName(p7) {
			t.Fatalf("view: %+v", k)
		}
	}
	var b store.FixKind
	for _, k := range dk.Records {
		if k.Client == "B app" {
			b = k.FixKind
		}
	}
	if _, err := r.svc.ClearKind(owner, "empty", b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other device: %v", err)
	}
	gone, err := r.svc.ClearKind(owner, "tv", b.ID)
	if err != nil || gone.ID != b.ID {
		t.Fatalf("clear: %+v %v", gone, err)
	}
	if _, err := r.svc.ClearKind(owner, "tv", b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("twice: %v", err)
	}
	if st := r.status("tv", p7); st.State != KindNotTested {
		t.Fatalf("after clear: %+v", st)
	}
	rows, _ = r.db.AuditRows(1, 0)
	if len(rows) != 1 || rows[0].Code != "fix_kind_cleared" {
		t.Fatalf("clear audit: %+v", rows)
	}
}
