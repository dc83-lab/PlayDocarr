package main

import (
	"context"
	"fmt"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/plans"
	"github.com/dc83-lab/playdocarr/internal/players"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// deviceName is the device the person named in the demo: the TV, bound to
// its Jellyfin app, and the current (default) device.
const deviceName = "Living room TV"

// The plans of the demo, made by the real plans service, so that their items,
// held films and decisions are exactly what a working install would store:
//
//   - a test-first plan the owner chose on the report page: one test film of
//     the Dolby Vision kind, its copy made last night and listed by the media
//     server, waiting for "did it play right?" on the TV; the kind's other
//     film held for that answer;
//   - a plan an agent proposed this morning for a lossy film: it waits for
//     the owner's own yes on the loss.
//
// The device also remembers one kind as confirmed (HDR10+ to HDR10), which
// Devices shows and a plan would queue with no test.

// seedDevice names the TV as the current device, bound to its app.
func seedDevice(db *store.Store, at time.Time) (store.Device, error) {
	return db.CreateDevice(store.Device{Name: deviceName, ProfileID: profileID,
		PlayerIDs: []string{players.ID(tvDeviceID, tvClient)}, IsDefault: true}, at)
}

// seedKindMemory: the TV's app played an HDR10+ to HDR10 copy directly.
func seedKindMemory(db *store.Store, dev store.Device, at time.Time) error {
	r := fix.RecipeHDR10PlusToHDR10
	_, err := db.UpsertFixKind(store.FixKind{DeviceID: dev.ID, Client: tvClient, Recipe: string(r),
		Revision: fix.RecipeRevision(r), State: plans.KindConfirmed, How: plans.HowSeenDirect, UpdatedAt: at})
	return err
}

// demoFixes is the fix worker as the seed's plans service needs it: what a
// plan queues is stored as the worker would store it, and nothing runs. The
// methods a proposal never calls are left to the nil interface (a call would
// panic, which the seed tests would show).
type demoFixes struct {
	plans.Fixer
	db    *store.Store
	clock func() time.Time
	n     int
}

func (f *demoFixes) EnqueueBatch(planID, batch string, outside bool, targets []fixqueue.Target) (fixqueue.EnqueueResult, error) {
	res := fixqueue.EnqueueResult{Refused: []fixqueue.Refused{}, FixIDs: map[string]string{}, Skipped: map[string]string{}}
	for _, t := range targets {
		if fixqueue.Lossy(t.Remedy) && t.Approval == nil {
			res.Refused = append(res.Refused, fixqueue.Refused{SourceID: t.SourceID, Code: fixqueue.RefuseNotApproved, Reason: "no approval"})
			continue
		}
		f.n++
		rec := fixqueue.Record{ID: fmt.Sprintf("demo-plan-fix-%02d", f.n), Batch: batch, PlanID: planID, SourceID: t.SourceID,
			ItemID: t.ItemID, Title: t.Title, Kind: t.Kind, ServerPath: t.ServerPath, LocalPath: localPath(t.ServerPath),
			Remedy: t.Remedy, Size: t.AnalysedSize, State: fixqueue.StateQueued, QueuedAt: f.clock(),
			AnalysedSize: t.AnalysedSize, AnalysedModTime: t.AnalysedModTime, Approval: t.Approval, OutsideWindow: outside,
			ExpiresAt: t.ExpiresAt, NoCanary: t.NoCanary, LapseUntilStart: t.LapseUntilStart, DeviceID: t.DeviceID}
		if err := f.db.SaveFix(rec); err != nil {
			return res, err
		}
		res.FixIDs[t.SourceID] = rec.ID
		res.Queued++
	}
	return res, nil
}

func (f *demoFixes) AllowOutsideWindow(string) (int, error) { return 0, nil }
func (f *demoFixes) Records() ([]fixqueue.Record, error)    { return f.db.Fixes() }
func (f *demoFixes) Status() fixqueue.Status                { return fixqueue.Status{On: true} }
func (f *demoFixes) PlacementAllows(string, string) (string, string, error) {
	return "", "", nil
}

func (f *demoFixes) SourceState(serverPath string) (int64, time.Time, error) {
	for _, it := range library {
		if it.MediaSources[0].Path == serverPath {
			return it.MediaSources[0].Size, fileMod(it), nil
		}
	}
	return 0, time.Time{}, fmt.Errorf("demo: no file %s", serverPath)
}

// candidate is a film a plan may take: an analysed P7 film of the library.
func candidate(title string) plans.Candidate {
	it := byTitle(title)
	ms := it.MediaSources[0]
	remedy, loss := fixqueue.RemedyP7MELToP81, ""
	if it.dvLayer == "FEL" {
		remedy = fixqueue.RemedyP7FELToP81
		_, loss = summary(it).P7ToP81Loss()
	}
	return plans.Candidate{Target: fixqueue.Target{SourceID: ms.ID, ItemID: it.ID, Title: it.Name, Kind: diagnose.KindMovie,
		ServerPath: ms.Path, Remedy: remedy, AnalysedSize: ms.Size, AnalysedModTime: fileMod(it)}, Loss: loss}
}

// seedPlans makes the two plans through the plans service; lastNight is the
// start of the fix window the test ran in.
func seedPlans(db *store.Store, dev store.Device, ws work.Settings, now, lastNight time.Time) error {
	at := lastNight.Add(-5 * time.Hour) // the evening before: the owner chose on the report page
	clock := func() time.Time { return at }
	fixes := &demoFixes{db: db, clock: clock}
	ids := 0
	svc := plans.New(plans.Config{Store: db, Fixes: fixes, Now: clock, ScanGated: true,
		NewID: func() string { ids++; return fmt.Sprintf("demo-plan-%d", ids) },
		Work:  func() (work.Settings, error) { return ws, nil },
		Build: func(_ context.Context, q plans.BuildRequest) (plans.Built, error) {
			b := plans.Built{DeviceID: dev.ID, DeviceName: dev.Name, Refused: []fixqueue.Refused{}}
			for _, id := range q.SourceIDs {
				for _, it := range library {
					if it.ID == id {
						b.Candidates = append(b.Candidates, candidate(it.Name))
					}
				}
			}
			return b, nil
		},
		BoundClients: func(string) ([]string, error) { return []string{tvClient}, nil },
	})
	ctx := context.Background()
	owner := plans.Actor{TokenName: "owner", Role: plans.RoleOwner, Client: "web"}
	p, _, err := svc.Propose(ctx, plans.ProposeRequest{BuildRequest: plans.BuildRequest{Device: dev.ID,
		SourceIDs: []string{byTitle("The Lighthouse Keeper").ID, byTitle("The Quiet Orchard").ID}},
		Mode: plans.ModeTestFirst, When: plans.WhenTonight, TestWhen: plans.WhenTonight, By: owner})
	if err != nil {
		return fmt.Errorf("the test-first plan: %w", err)
	}
	var test *plans.Item
	for i := range p.Items {
		if p.Items[i].Test {
			test = &p.Items[i]
		}
	}
	if test == nil || test.FixID == "" {
		return fmt.Errorf("the test-first plan queued no test: %+v", p.Items)
	}
	// Last night the test copy was made and verified; the media server's
	// scan listed it an hour later, which opens the question.
	rec, ok, err := db.Fix(test.FixID)
	if err != nil || !ok {
		return fmt.Errorf("the test's fix %s: %v", test.FixID, err)
	}
	it := byTitle(test.Title)
	rec.State, rec.Canary, rec.CanaryState, rec.Attempts = fixqueue.StateDone, true, fixqueue.CanaryWaiting, 1
	rec.StartedAt = lastNight.Add(70 * time.Minute)
	rec.LastStart = rec.StartedAt
	rec.Seconds = 36 * 60
	rec.FinishedAt = rec.StartedAt.Add(36 * time.Minute)
	rec.Result = &fix.Result{Sibling: sibling(it), Report: passedChecks(summary(it).Frames)}
	if err := db.SaveFix(rec); err != nil {
		return err
	}
	at = rec.FinishedAt
	svc.FixFinished(rec)
	at = rec.FinishedAt.Add(time.Hour)
	svc.CopyListed(rec, plans.ListedCopy{Device: dev.Name, Version: placement.DefaultLabel, At: at})

	// Two hours ago an agent proposed the lossy film; it is the test of its
	// own plan, and its loss waits for the owner's yes.
	at = now.Add(-2 * time.Hour)
	agent := plans.Actor{TokenName: "assistant", Role: plans.RoleAgent, Client: plans.ClientMCP}
	if _, _, err := svc.Propose(ctx, plans.ProposeRequest{BuildRequest: plans.BuildRequest{Device: dev.ID,
		SourceIDs: []string{byTitle("Northern Static").ID}}, When: plans.WhenTonight, By: agent}); err != nil {
		return fmt.Errorf("the agent's plan: %w", err)
	}
	// Store the plans as the server would show them now: the test's item
	// follows its finished fix.
	at = now
	_, err = svc.Get(p.ID)
	return err
}
