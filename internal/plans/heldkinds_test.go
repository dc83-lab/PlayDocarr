package plans

import (
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// A held original goes only once every kind its fix applied is confirmed on
// the plan's device and its bound app; anything else says why not.
func TestKindsConfirmedForAHeldOriginal(t *testing.T) {
	r := kindRig(t, map[string][]string{"dev1": {"App"}, "dev2": {}})
	rev := fix.RecipeRevision(fix.RecipeP7ToP81)
	direct := fixqueue.Record{ID: "f1", Remedy: fixqueue.RemedyP7MELToP81, DeviceID: "dev1"}

	check := func(name string, rec fixqueue.Record, want bool, has string) {
		t.Helper()
		ok, why := r.svc.KindsConfirmed(rec)
		if ok != want || !strings.Contains(why, has) || (!ok && why == "") {
			t.Errorf("%s: got %v %q, want %v with %q", name, ok, why, want, has)
		}
	}

	check("not tested", direct, false, "not tested")
	r.remember("dev1", "Other", fix.RecipeP7ToP81, rev, KindConfirmed)
	check("confirmed on an app not bound", direct, false, "not tested")
	r.remember("dev1", "App", fix.RecipeP7ToP81, rev+1, KindConfirmed)
	check("confirmed at another revision", direct, false, "not tested")
	r.remember("dev1", "App", fix.RecipeP7ToP81, rev, KindConfirmed)
	check("confirmed", direct, true, "")
	check("another kind", fixqueue.Record{ID: "f2", Remedy: fixqueue.RemedyHDR10PlusToHDR10, DeviceID: "dev1"}, false, "not tested")
	check("no device", fixqueue.Record{ID: "f3", Remedy: fixqueue.RemedyP7MELToP81}, false, "names no device")
	check("no bound app", fixqueue.Record{ID: "f4", Remedy: fixqueue.RemedyP7MELToP81, DeviceID: "dev2"}, false, "no player app")
	check("unknown device", fixqueue.Record{ID: "f5", Remedy: fixqueue.RemedyP7MELToP81, DeviceID: "dev9"}, false, "could not be read")
	check("unknown kind", fixqueue.Record{ID: "f6", Remedy: "no_such_remedy", DeviceID: "dev1"}, false, "does not know")
	check("plan not found", fixqueue.Record{ID: "f7", Remedy: fixqueue.RemedyP7MELToP81, PlanID: "no-such-plan", DeviceID: "dev1"},
		false, "plan of this fix could not be read")

	r.remember("dev1", "App", fix.RecipeP7ToP81, rev, KindDoesNotWork)
	check("marked as not working", direct, false, "not working")
}

// A plan's fix is judged on the plan's device.
func TestKindsConfirmedReadsThePlansDevice(t *testing.T) {
	r := testRig(t)
	r.fileAs("a", 10, fixqueue.RemedyP7MELToP81)
	r.fileAs("b", 20, fixqueue.RemedyP7MELToP81)
	p := r.proposeAs("", agent, "a", "b")
	rec := fixqueue.Record{ID: "fa", Remedy: fixqueue.RemedyP7MELToP81, PlanID: p.ID}
	if ok, why := r.svc.KindsConfirmed(rec); ok || !strings.Contains(why, "not tested") {
		t.Fatalf("before: %v %q", ok, why)
	}
	r.remember(p.DeviceID, "App", fix.RecipeP7ToP81, fix.RecipeRevision(fix.RecipeP7ToP81), KindConfirmed)
	if ok, why := r.svc.KindsConfirmed(rec); !ok {
		t.Fatalf("after: %q", why)
	}
}

// "This copy was seen playing" is a test decision's stored direct sighting of
// the copy, open or answered; a passed answer with nothing seen, a sighting
// set aside as unbound, a converted play or an SRT sidecar's play is not.
func TestCopiesSeenDirectNeedsARecordedSighting(t *testing.T) {
	r := newRig(t)
	at := r.now
	open := func(fixID string, seen *Seen) {
		t.Helper()
		if err := r.svc.tryOpenDecision(KindCanary, "", fixID, "", decisionBody{Seen: seen}); err != nil {
			t.Fatal(err)
		}
	}
	open("seen", &Seen{Summary: SeenCopyDirect, Direct: &Sighting{PlayerID: "p", At: at}})
	open("answered", &Seen{Summary: SeenCopyDirect, Direct: &Sighting{PlayerID: "p", At: at}})
	r.svc.closeDecisions(KindCanary, "", "answered", ResolutionPlayedRight, Actor{}, "")
	open("nothing", nil)
	open("converted", &Seen{Converted: &Sighting{PlayerID: "p", At: at, How: "transcode"}})
	open("unbound", &Seen{Unbound: []Sighting{{PlayerID: "p", At: at}}})
	open("sidecar", &Seen{Sidecar: true, Direct: &Sighting{PlayerID: "p", At: at}})
	var recs []fixqueue.Record
	for _, id := range []string{"seen", "answered", "nothing", "converted", "unbound", "sidecar", "no decision"} {
		recs = append(recs, fixqueue.Record{ID: id, Canary: true, CanaryState: fixqueue.CanaryPassed, ConfirmedAt: at})
	}
	got, err := r.svc.CopiesSeenDirect(recs)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		want := rec.ID == "seen" || rec.ID == "answered"
		if got[rec.ID] != want {
			t.Errorf("%s: seen %v, want %v", rec.ID, got[rec.ID], want)
		}
	}
}

// The sighting a replaced copy's own fix record holds counts with no test
// decision at all, and never for an SRT sidecar.
func TestCopiesSeenDirectCountsTheFixRecordsOwnSighting(t *testing.T) {
	r := newRig(t)
	sg := &fixqueue.CopySighting{DeviceID: "dev1", PlayerID: "p", At: r.now}
	got, err := r.svc.CopiesSeenDirect([]fixqueue.Record{
		{ID: "own", Remedy: fixqueue.RemedyP7MELToP81, SeenDirect: sg},
		{ID: "none", Remedy: fixqueue.RemedyP7MELToP81},
		{ID: "srt", Remedy: fixqueue.RemedySRTSidecar, SeenDirect: sg},
	})
	if err != nil || !got["own"] || got["none"] || got["srt"] {
		t.Errorf("got %v, %v; want only own", got, err)
	}
}
