package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/players"
)

const (
	frontFiles    = 40
	frontOriginal = "/media/Film 30/Film 30.mkv"
	frontCopy     = "/media/Film 30/Film 30 - copy.mkv"
)

// frontReport stores a newer report of frontFiles films f00..f39 by path,
// and, when withCopy, the copy c30 of f30 listed last, as a scan lists it.
func (r *forecastRig) frontReport(id string, withCopy bool) {
	r.t.Helper()
	r.now = r.now.Add(time.Minute)
	rep := Report{ID: id, CreatedAt: r.now}
	for i := range frontFiles {
		rep.Results = append(rep.Results, diagnose.Result{File: diagnose.File{ItemID: fmt.Sprintf("f%02d", i),
			SourceID: fmt.Sprintf("s-f%02d", i), Path: fmt.Sprintf("/media/Film %02d/Film %02d.mkv", i, i), Title: "Sample Film (2020)"}})
	}
	if withCopy {
		rep.Results = append(rep.Results, diagnose.Result{File: diagnose.File{ItemID: "c30", SourceID: "s-c30",
			Path: frontCopy, Title: "Sample Film (2020)"}})
	}
	if err := r.cfg.Reports.SaveReport(rep); err != nil {
		r.t.Fatal(err)
	}
}

// frontFix is the record of f30's keep-both fix in this state.
func (r *forecastRig) frontFix(state fixqueue.State) fixqueue.Record {
	return fixqueue.Record{ID: "fix-30", SourceID: "s-f30", ItemID: "f30", ServerPath: frontOriginal,
		LocalPath: "/library/Film 30/Film 30.mkv", Remedy: fixqueue.RemedyRemuxToMKV, State: state, FinishedAt: r.now,
		Result: &fix.Result{Sibling: "/library/Film 30/Film 30 - copy.mkv"}}
}

// secondPlayer makes a second forecast-ready player, another box with the
// same app, and returns its id.
func (r *forecastRig) secondPlayer() string {
	r.t.Helper()
	pid := players.ID("box2", capClient)
	if err := r.db.SaveObservation(diagnose.Observation{DeviceID: "box2", Device: "Example 2", Client: capClient, ClientVersion: capVersion,
		ItemID: "i", SourceID: "s", Method: "DirectPlay", LastSeen: r.now}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.db.SaveConfirmation(players.Confirmation{ID: pid, DeviceID: "box2", Client: capClient,
		State: players.StateMine, OpensIn: players.OpensInApp, UpdatedAt: r.now}); err != nil {
		r.t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"Name":"b2","MaxStreamingBitrate":%d,"DirectPlayProfiles":[{"Type":"Video","Container":"mkv"}]}`, forecastBitrate)
	cp, ok := players.NewClientProfile("box2", "Example 2", capClient, capVersion, json.RawMessage(raw), r.now)
	if !ok {
		r.t.Fatal("no profile")
	}
	cp.Origin, cp.PlayerID, cp.Captured = players.OriginClientReport, pid, r.now
	r.save(cp)
	return pid
}

// next takes one step after the least gap and returns the item asked about.
func (r *forecastRig) next() string {
	r.t.Helper()
	r.later()
	before := r.jf.asked()
	if _, err := r.api.ForecastStep(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	return strings.TrimPrefix(strings.TrimPrefix(r.jf.asked(), before), ",")
}

func (r *forecastRig) asks(n int) string {
	r.t.Helper()
	var got []string
	for range n {
		got = append(got, r.next())
	}
	return strings.Join(got, ",")
}

// A finished fix's copy, listed last in a large library, and its original are
// asked about first on every ready player, before the rest in the report's
// order; nothing is asked twice.
func TestForecastAsksAFinishedCopyAndItsOriginalFirst(t *testing.T) {
	r := newForecastRig(t)
	second := r.secondPlayer()
	r.frontReport("r-front", true)
	r.fixes.recs = []fixqueue.Record{r.frontFix(fixqueue.StateDone)}

	if got := r.asks(4); got != "c30,f30,c30,f30" {
		t.Fatalf("first asks %q", got)
	}
	by := map[string]map[string]bool{}
	for _, f := range r.stored() {
		if by[f.PlayerID] == nil {
			by[f.PlayerID] = map[string]bool{}
		}
		by[f.PlayerID][f.ItemID] = true
	}
	for _, pid := range []string{r.pid, second} {
		if !by[pid]["c30"] || !by[pid]["f30"] || len(by[pid]) != 2 {
			t.Fatalf("player %s: %v", pid, by[pid])
		}
	}
	if got := r.next(); got != "f00" {
		t.Fatalf("then %q, want f00", got)
	}
	// The rest of the library, each file once per player.
	for r.next() != "" {
	}
	r.waits("nothing_to_ask")
	count := map[string]int{}
	for _, id := range strings.Split(r.jf.asked(), ",") {
		count[id]++
	}
	if len(count) != frontFiles+1 {
		t.Fatalf("%d items asked about", len(count))
	}
	for id, n := range count {
		if n != 2 {
			t.Fatalf("%s asked %d times", id, n)
		}
	}
}

// An undone fix has no copy to check: its copy waits its turn.
func TestForecastGivesAnUndoneCopyNoPriority(t *testing.T) {
	r := newForecastRig(t)
	r.frontReport("r-front", true)
	r.fixes.recs = []fixqueue.Record{r.frontFix(fixqueue.StateUndone)}
	if got := r.asks(2); got != "f00,f01" {
		t.Fatalf("first asks %q", got)
	}
}

// A copy that becomes one to check after the queue was built moves to the
// front: on the next step when a newer scan lists it, within
// forecastFrontEvery when its fix finishes (the fix records are not read on
// every step). What was asked already is not asked again.
func TestForecastMovesACopyListedMidPassToTheFront(t *testing.T) {
	for name, tc := range map[string]struct {
		withCopy bool
		state    fixqueue.State
		change   func(r *forecastRig)
	}{
		"fix finishes": {true, fixqueue.StateRunning, func(r *forecastRig) {
			r.fixes.recs = []fixqueue.Record{r.frontFix(fixqueue.StateDone)}
			if got := r.next(); got != "f02" {
				r.t.Fatalf("before the front is read again %q", got)
			}
			r.now = r.now.Add(forecastFrontEvery)
		}},
		"copy listed": {false, fixqueue.StateDone, func(r *forecastRig) { r.frontReport("r-scanned", true) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newForecastRig(t)
			r.frontReport("r-front", tc.withCopy)
			r.fixes.recs = []fixqueue.Record{r.frontFix(tc.state)}
			if got := r.asks(2); got != "f00,f01" {
				t.Fatalf("first asks %q", got)
			}
			tc.change(r)
			want := "c30,f30,f02"
			if name == "fix finishes" {
				want = "c30,f30,f03"
			}
			if got := r.asks(3); got != want {
				t.Fatalf("after the change %q", got)
			}
		})
	}
}
