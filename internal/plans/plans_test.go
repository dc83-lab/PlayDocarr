package plans

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// fakeFixes is the fix worker as plans see it: records in memory, queued by
// the same "one active fix per file" rule, a source size per path.
type fakeFixes struct {
	mu            sync.Mutex
	recs          []fixqueue.Record
	ids           int
	tonight       int64
	lastUndoAgent bool
	presetNo      map[string]bool // server path → its library preset does not write copies
	audioNo       bool            // the library is not approved for added audio tracks
	sources       map[string]source
	now           func() time.Time
	undoErr       error
	recordsErr    error // Records fails: the fix queue cannot be read
	// beforeCancel runs once at the next CancelQueuedFixes (the worker
	// starting a fix just then); cancelErr fails it.
	beforeCancel func()
	cancelErr    error
	// enqueueErr fails EnqueueBatch for the batches it names; confirmErr
	// fails ConfirmBy (a crash between two writes, as the test sees it).
	enqueueErr func(batch string) error
	confirmErr error
	// complaintErr fails AddComplaint.
	complaintErr error
}

type source struct {
	size int64
	mod  time.Time
}

func (f *fakeFixes) find(id string) int {
	for i := range f.recs {
		if f.recs[i].ID == id {
			return i
		}
	}
	return -1
}

func (f *fakeFixes) EnqueueBatch(planID, batch string, outside bool, targets []fixqueue.Target) (fixqueue.EnqueueResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	res := fixqueue.EnqueueResult{Refused: []fixqueue.Refused{}, FixIDs: map[string]string{}, Skipped: map[string]string{}}
	if f.enqueueErr != nil {
		if err := f.enqueueErr(batch); err != nil {
			return res, err
		}
	}
	for _, r := range f.recs {
		if r.Batch == batch && r.Canary && r.CanaryStatus() == fixqueue.CanaryFailed {
			return res, fixqueue.ErrBatchEnded
		}
	}
	for _, t := range targets {
		skip := ""
		for _, r := range f.recs {
			if r.SourceID != t.SourceID {
				continue
			}
			switch r.State {
			case fixqueue.StateQueued, fixqueue.StateRunning:
				skip = fixqueue.AlreadyQueuedCode
			case fixqueue.StateDone:
				skip = fixqueue.AlreadyFixedCode
			}
		}
		if skip != "" {
			res.Skipped[t.SourceID] = skip
			continue
		}
		if fixqueue.Lossy(t.Remedy) && t.Approval == nil {
			res.Refused = append(res.Refused, fixqueue.Refused{SourceID: t.SourceID, Code: fixqueue.RefuseNotApproved, Reason: "no approval"})
			continue
		}
		if f.audioNo && fixqueue.Additive(t.Remedy) {
			res.Refused = append(res.Refused, fixqueue.Refused{SourceID: t.SourceID, Code: fixqueue.RefuseLibraryNotApproved,
				Reason: "approve it in Settings → Libraries"})
			continue
		}
		f.ids++
		id := fmt.Sprintf("fix%d", f.ids)
		f.recs = append(f.recs, fixqueue.Record{ID: id, Batch: batch, PlanID: planID, SourceID: t.SourceID,
			Title: t.Title, ServerPath: t.ServerPath, Remedy: t.Remedy, State: fixqueue.StateQueued,
			AnalysedSize: t.AnalysedSize, AnalysedModTime: t.AnalysedModTime, Approval: t.Approval,
			OutsideWindow: outside, ExpiresAt: t.ExpiresAt, QueuedAt: f.now(), NoCanary: t.NoCanary,
			LapseUntilStart: t.LapseUntilStart, SubtitleTrack: t.SubtitleTrack})
		res.FixIDs[t.SourceID] = id
		res.Queued++
	}
	return res, nil
}

func (f *fakeFixes) AllowOutsideWindow(batch string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for i := range f.recs {
		if f.recs[i].Batch == batch && f.recs[i].State == fixqueue.StateQueued {
			f.recs[i].OutsideWindow = true
			n++
		}
	}
	return n, nil
}

func (f *fakeFixes) Records() ([]fixqueue.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recordsErr != nil {
		return nil, f.recordsErr
	}
	return append([]fixqueue.Record(nil), f.recs...), nil
}

func (f *fakeFixes) Status() fixqueue.Status {
	return fixqueue.Status{On: true, TonightBytes: f.tonight}
}

func (f *fakeFixes) CancelBatchFor(batch, why string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for i := range f.recs {
		if f.recs[i].Batch == batch && f.recs[i].State == fixqueue.StateQueued {
			f.recs[i].State, f.recs[i].Reason = fixqueue.StateCancelled, why
			n++
		}
	}
	return n, nil
}

func (f *fakeFixes) CancelPlanFor(planID, why string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for i := range f.recs {
		if f.recs[i].PlanID == planID && f.recs[i].State == fixqueue.StateQueued {
			f.recs[i].State, f.recs[i].Reason = fixqueue.StateCancelled, why
			n++
		}
	}
	return n, nil
}

func (f *fakeFixes) CancelFixesFor(ids []string, why string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, id := range ids {
		if i := f.find(id); i >= 0 && f.recs[i].State == fixqueue.StateQueued {
			f.recs[i].State, f.recs[i].Reason = fixqueue.StateCancelled, why
			n++
		} else if i >= 0 && f.recs[i].State == fixqueue.StateRunning {
			f.recs[i].CancelRequested = why // as the worker: it finishes, but is not queued again
		}
	}
	return n, nil
}

func (f *fakeFixes) CancelQueuedFixes(ids []string, why string) (int, error) {
	if hook := f.beforeCancel; hook != nil {
		f.beforeCancel = nil
		hook()
	}
	if f.cancelErr != nil {
		return 0, f.cancelErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, id := range ids {
		if i := f.find(id); i >= 0 && f.recs[i].State == fixqueue.StateQueued {
			f.recs[i].State, f.recs[i].Reason = fixqueue.StateCancelled, why
			n++
		}
	}
	return n, nil
}

func (f *fakeFixes) ConfirmBy(id, by string) (fixqueue.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.find(id)
	if i < 0 {
		return fixqueue.Record{}, fixqueue.ErrNotFound
	}
	if !f.recs[i].AwaitsCanaryAnswer() {
		return f.recs[i], fixqueue.ErrNotCanary
	}
	if f.confirmErr != nil {
		return f.recs[i], f.confirmErr
	}
	f.recs[i].CanaryState, f.recs[i].CanaryBy = fixqueue.CanaryPassed, by
	return f.recs[i], nil
}

func (f *fakeFixes) Reject(id string) (fixqueue.Record, int, error) {
	f.mu.Lock()
	i := f.find(id)
	if i < 0 {
		f.mu.Unlock()
		return fixqueue.Record{}, 0, fixqueue.ErrNotFound
	}
	if !f.recs[i].AwaitsCanaryAnswer() {
		f.mu.Unlock()
		return f.recs[i], 0, fixqueue.ErrNotCanary
	}
	f.recs[i].CanaryState = fixqueue.CanaryFailed
	rec := f.recs[i]
	f.mu.Unlock()
	n, err := f.CancelBatchFor(rec.Batch, "canary failed")
	return rec, n, err
}

func (f *fakeFixes) AddComplaint(id string, c fixqueue.Complaint) (fixqueue.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.complaintErr != nil {
		return fixqueue.Record{}, f.complaintErr
	}
	i := f.find(id)
	if i < 0 {
		return fixqueue.Record{}, fixqueue.ErrNotFound
	}
	c.ID = fmt.Sprintf("%s-c%d", id, len(f.recs[i].Complaints)+1)
	f.recs[i].Complaints = append(slices.Clone(f.recs[i].Complaints), c)
	return f.recs[i], nil
}

func (f *fakeFixes) UndoAs(id string, agent bool) (fixqueue.Record, swap.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.undoErr != nil {
		return fixqueue.Record{}, swap.Record{}, f.undoErr
	}
	i := f.find(id)
	if i < 0 {
		return fixqueue.Record{}, swap.Record{}, fixqueue.ErrNotFound
	}
	if f.recs[i].State != fixqueue.StateDone {
		return f.recs[i], swap.Record{}, fixqueue.ErrNotUndoable
	}
	f.lastUndoAgent = agent
	f.recs[i].State = fixqueue.StateUndone
	return f.recs[i], swap.Record{JobID: id + "-undo"}, nil
}

func (f *fakeFixes) Requeue(id string) (fixqueue.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.find(id)
	if i < 0 {
		return fixqueue.Record{}, fixqueue.ErrNotFound
	}
	if f.recs[i].State != fixqueue.StateFailed {
		return f.recs[i], fixqueue.ErrNotRetryable
	}
	f.recs[i].State, f.recs[i].Error = fixqueue.StateQueued, ""
	return f.recs[i], nil
}

func (f *fakeFixes) PlacementAllows(serverPath, remedy string) (string, string, error) {
	if f.audioNo && fixqueue.Additive(remedy) {
		return fixqueue.RefuseLibraryNotApproved, "approve it in Settings → Libraries", nil
	}
	if f.presetNo[serverPath] {
		return fixqueue.RefuseReportOnly, "report only", nil
	}
	return "", "", nil
}

func (f *fakeFixes) SourceState(serverPath string) (int64, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sources[serverPath]
	if !ok {
		return 0, time.Time{}, errors.New("no such file")
	}
	return s.size, s.mod, nil
}

// set moves one fix on as the worker would.
func (f *fakeFixes) set(id string, change func(*fixqueue.Record)) fixqueue.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.find(id)
	change(&f.recs[i])
	return f.recs[i]
}

type rig struct {
	t     *testing.T
	db    *store.Store
	fixes *fakeFixes
	svc   *Service
	now   time.Time
	ws    work.Settings
	cands map[string]Candidate // by source id
	// deviceName is the name build gives dev1 ("" = none).
	deviceName string
	mu         sync.Mutex
}

var mod0 = time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

func newRig(t *testing.T) *rig {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "dpd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := &rig{t: t, db: db, now: time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC), cands: map[string]Candidate{}}
	r.ws = work.Defaults()
	granted := r.now.Add(-time.Hour)
	r.ws.LosslessConsent = work.Consent{Granted: true, At: &granted}
	if err := r.ws.Validate(); err != nil {
		t.Fatal(err)
	}
	r.fixes = &fakeFixes{presetNo: map[string]bool{}, sources: map[string]source{}, now: r.clock}
	ids := 0
	// The rule most of these tests were written for: one canary per plan
	// (kinds_test and testfirst_test set their own mode).
	r.svc = New(Config{Store: db, Fixes: r.fixes, Now: r.clock, DefaultMode: ModeWholePlan,
		NewID: func() string { ids++; return fmt.Sprintf("plan%d", ids) },
		Work:  func() (work.Settings, error) { return r.ws, nil },
		Build: r.build})
	return r
}

func (r *rig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *rig) advanceClock(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(d)
}

// file adds a file the report offers a fix for; lossy files lose the FEL.
func (r *rig) file(id string, size int64, lossy bool) {
	remedy, loss := fixqueue.RemedyP7MELToP81, ""
	if lossy {
		remedy, loss = fixqueue.RemedyP7FELToP81, "the full enhancement layer is dropped"
	}
	path := "/media/" + id + ".mkv"
	r.cands[id] = Candidate{Target: fixqueue.Target{SourceID: id, Title: "Film " + id, ServerPath: path, Remedy: remedy,
		AnalysedSize: size, AnalysedModTime: mod0}, Loss: loss}
	r.fixes.mu.Lock()
	r.fixes.sources[path] = source{size, mod0}
	r.fixes.mu.Unlock()
}

func (r *rig) build(_ context.Context, q BuildRequest) (Built, error) {
	if q.Device != "dev1" && q.Device != "Living room TV" {
		return Built{}, ErrUnknownDevice
	}
	b := Built{DeviceID: "dev1", DeviceName: r.deviceName, ReportID: "rep1", Refused: []fixqueue.Refused{}}
	ids := q.SourceIDs
	if len(ids) == 0 {
		for id := range r.cands {
			ids = append(ids, id)
		}
		sort.Strings(ids)
	}
	for _, id := range ids {
		c, ok := r.cands[id]
		if !ok {
			b.Refused = append(b.Refused, fixqueue.Refused{SourceID: id, Code: "not_in_report", Reason: "not a file of the latest report"})
			continue
		}
		b.Candidates = append(b.Candidates, c)
	}
	return b, nil
}

var (
	agent = Actor{TokenName: "assistant", Role: RoleAgent, Client: "mcp"}
	owner = Actor{TokenName: "owner", Role: RoleOwner, Client: "web"}
)

func (r *rig) propose(ids ...string) Plan {
	r.t.Helper()
	p, created, err := r.svc.Propose(context.Background(), ProposeRequest{
		BuildRequest: BuildRequest{Device: "dev1", SourceIDs: ids}, By: agent})
	if err != nil || !created {
		r.t.Fatalf("propose %v: %v %v", ids, created, err)
	}
	return p
}

func (r *rig) open(kind, planID, fixID string) []Decision {
	r.t.Helper()
	ds, err := r.svc.Decisions(DecisionFilter{State: store.DecisionOpen, Kind: kind, PlanID: planID, FixID: fixID})
	if err != nil {
		r.t.Fatal(err)
	}
	return ds
}

func (r *rig) all(kind, planID, fixID string) []Decision {
	r.t.Helper()
	ds, err := r.svc.Decisions(DecisionFilter{Kind: kind, PlanID: planID, FixID: fixID})
	if err != nil {
		r.t.Fatal(err)
	}
	return ds
}

func item(p Plan, src string) Item {
	for _, it := range p.Items {
		if it.SourceID == src {
			return it
		}
	}
	return Item{}
}

func TestLosslessIsAutoApprovedOnlyWithConsentPresetAndCap(t *testing.T) {
	cases := []struct {
		name string
		set  func(r *rig)
		auto bool
	}{
		{"all allow", func(*rig) {}, true},
		{"no consent", func(r *rig) { r.ws.LosslessConsent.Granted = false }, false},
		{"report-only preset", func(r *rig) { r.fixes.presetNo["/media/b.mkv"] = true }, false},
		{"over tonight's cap", func(r *rig) { r.ws.NightlyLimitBytes = 25 }, false},
		{"cap counts what ran tonight", func(r *rig) { r.ws.NightlyLimitBytes = 40; r.fixes.tonight = 25 }, false},
		{"cap fits", func(r *rig) { r.ws.NightlyLimitBytes = 40; r.fixes.tonight = 10 }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.file("a", 10, false)
			r.file("b", 20, false)
			c.set(r)
			p := r.propose("a", "b")
			plan := r.open(KindPlan, p.ID, "")
			if c.auto {
				if p.State != StateApproved || item(p, "a").State != "queued" || item(p, "a").ApprovedBy != RoleServer ||
					item(p, "b").FixID == "" || len(plan) != 0 || p.ApprovedAt.IsZero() || p.Waiting != nil {
					t.Fatalf("not auto-approved: %+v decisions %v", p, plan)
				}
				recs, _ := r.fixes.Records()
				if len(recs) != 2 || recs[0].Batch != p.ID || recs[0].PlanID != p.ID ||
					!recs[0].ExpiresAt.Equal(p.ApprovedAt.Add(ExpireAfter)) {
					t.Fatalf("queued as: %+v", recs)
				}
				return
			}
			if p.State != StateProposed || item(p, "a").State != ItemPending || len(plan) != 1 ||
				p.Waiting == nil || p.Waiting.Reason != WaitDecision {
				t.Fatalf("auto-approved although %s: %+v decisions %v", c.name, p, plan)
			}
			if recs, _ := r.fixes.Records(); len(recs) != 0 {
				t.Fatalf("queued without an approval: %+v", recs)
			}
		})
	}
}

func TestLossyIsNeverAutoApproved(t *testing.T) {
	r := newRig(t)
	r.ws.AgentMayApproveLossy = true // even with the agent switch on, the server itself never approves loss
	r.file("a", 10, false)
	r.file("f", 30, true)
	p := r.propose("a", "f")
	if it := item(p, "f"); it.State != ItemPending || it.ActionClass != ClassLossy || it.Loss == "" || it.Approval != nil {
		t.Fatalf("lossy item: %+v", it)
	}
	if item(p, "a").State != "queued" || p.State != StateApproved {
		t.Fatalf("lossless part: %+v", p)
	}
	if len(r.open(KindLossy, p.ID, "")) != 1 || len(r.open(KindPlan, p.ID, "")) != 0 {
		t.Fatalf("decisions: lossy %v plan %v", r.open(KindLossy, p.ID, ""), r.open(KindPlan, p.ID, ""))
	}
	if p.Waiting == nil || p.Waiting.Reason != WaitDecision {
		t.Fatalf("waiting: %+v", p.Waiting)
	}
}

func TestApproveLossyByAnAgentNeedsTheSwitchAndTheCurrentHash(t *testing.T) {
	r := newRig(t)
	r.file("f", 30, true)
	p := r.propose("f")
	if _, err := r.svc.ApproveLossy(p.ID, p.PlanHash, agent, ""); !errors.Is(err, ErrAgentSwitchOff) {
		t.Fatalf("switch off: %v", err)
	}
	r.ws.AgentMayApproveLossy = true
	_, err := r.svc.ApproveLossy(p.ID, "stale-hash", agent, "")
	var ce *ChangedError
	if !errors.Is(err, ErrPlanChanged) || !errors.As(err, &ce) || ce.Plan.PlanHash != p.PlanHash || len(ce.Stale) != 0 {
		t.Fatalf("wrong hash: %v", err)
	}
	if recs, _ := r.fixes.Records(); len(recs) != 0 {
		t.Fatalf("queued after refusals: %+v", recs)
	}
	got, err := r.svc.ApproveLossy(p.ID, p.PlanHash, agent, "the device cannot show the FEL anyway")
	if err != nil {
		t.Fatal(err)
	}
	it := item(got, "f")
	if it.State != "queued" || it.ApprovedBy != RoleAgent || it.Approval == nil || it.Approval.Loss == "" ||
		it.Approval.Client != "mcp" || it.Approval.Note == "" {
		t.Fatalf("approved item: %+v", it)
	}
	recs, _ := r.fixes.Records()
	if len(recs) != 1 || recs[0].Approval == nil {
		t.Fatalf("queued: %+v", recs)
	}
	ds := r.all(KindLossy, p.ID, "")
	if len(ds) != 1 || ds[0].State != store.DecisionResolved || ds[0].Resolution != ResolutionApprove ||
		ds[0].ResolvedBy == nil || ds[0].ResolvedBy.Role != RoleAgent {
		t.Fatalf("lossy decision: %+v", ds)
	}
}

func TestAChangedSourceMakesItsItemStale(t *testing.T) {
	r := newRig(t)
	r.ws.LosslessConsent.Granted = false // the owner approves
	r.file("a", 10, false)
	r.file("b", 20, false)
	p := r.propose("a", "b")
	r.fixes.sources["/media/b.mkv"] = source{21, mod0} // replaced after analysis

	_, err := r.svc.Approve(p.ID, p.PlanHash, false, owner, "")
	var ce *ChangedError
	if !errors.As(err, &ce) || len(ce.Stale) != 1 || ce.Stale[0].SourceID != "b" || ce.Plan.PlanHash == p.PlanHash {
		t.Fatalf("approve over a changed file: %v", err)
	}
	if st := item(ce.Plan, "a").State; st != ItemPending {
		t.Fatalf("nothing is approved when a file changed: a is %s", st)
	}
	if recs, _ := r.fixes.Records(); len(recs) != 0 {
		t.Fatalf("queued: %+v", recs)
	}
	got, err := r.svc.Approve(p.ID, ce.Plan.PlanHash, false, owner, "")
	if err != nil {
		t.Fatal(err)
	}
	if item(got, "a").State != "queued" || item(got, "b").State != ItemStale {
		t.Fatalf("after a fresh read: %+v", got.Items)
	}

	// At the fix's turn: the worker refuses a file that changed; the item is stale.
	r.fixes.set(item(got, "a").FixID, func(x *fixqueue.Record) {
		x.State, x.Reason = fixqueue.StateRefused, "fix: the file changed since file analysis read it; analyse it again"
	})
	got, err = r.svc.Get(p.ID)
	if err != nil || item(got, "a").State != ItemStale || got.State != StateDone {
		t.Fatalf("stale at the fix's turn: %+v %v", got, err)
	}
}

func TestTheSameIdempotencyKeyNamesTheSamePlan(t *testing.T) {
	r := newRig(t)
	r.file("a", 10, false)
	req := ProposeRequest{BuildRequest: BuildRequest{Device: "Living room TV", SourceIDs: []string{"a"}},
		IdempotencyKey: "night-1", By: agent}
	one, created, err := r.svc.Propose(context.Background(), req)
	if err != nil || !created {
		t.Fatal(created, err)
	}
	req.SourceIDs = []string{"a", "b"} // whatever else the retry says
	two, created, err := r.svc.Propose(context.Background(), req)
	if err != nil || created || two.ID != one.ID || len(two.Items) != 1 {
		t.Fatalf("retry: %+v %v %v", two, created, err)
	}
	if recs, _ := r.fixes.Records(); len(recs) != 1 {
		t.Fatalf("a retry queued again: %d", len(recs))
	}
	if _, _, err := r.svc.Propose(context.Background(), ProposeRequest{
		BuildRequest: BuildRequest{Device: "nobody", SourceIDs: []string{"a"}}, By: agent}); !errors.Is(err, ErrUnknownDevice) {
		t.Fatalf("unknown device: %v", err)
	}
	if _, _, err := r.svc.Propose(context.Background(), ProposeRequest{
		BuildRequest: BuildRequest{Device: "dev1", SourceIDs: []string{"a"}}, When: "someday", By: agent}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("bad when: %v", err)
	}
}

func TestAnApprovalExpiresAfterSevenDays(t *testing.T) {
	r := newRig(t)
	r.file("a", 10, false)
	r.file("b", 20, false)
	r.file("f", 30, true)
	p := r.propose("a", "b", "f")
	fa := item(p, "a").FixID
	r.fixes.set(fa, func(x *fixqueue.Record) { x.State = fixqueue.StateRunning })
	r.advanceClock(ExpireAfter - time.Minute)
	if got, _ := r.svc.Get(p.ID); got.State != StateRunning {
		t.Fatalf("expired early: %s", got.State)
	}
	r.advanceClock(time.Minute)
	got, err := r.svc.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateExpired || item(got, "a").State != "running" || item(got, "b").State != "cancelled" ||
		item(got, "b").Reason != fixqueue.ExpiredReason || item(got, "f").State != ItemExpired {
		t.Fatalf("expired plan: %+v", got)
	}
	if ds := r.all(KindLossy, p.ID, ""); len(ds) != 1 || ds[0].State != store.DecisionResolved || ds[0].Resolution != ResolutionClosed {
		t.Fatalf("its lossy decision: %+v", ds)
	}
	if _, err := r.svc.Approve(p.ID, got.PlanHash, false, owner, ""); !errors.Is(err, ErrPlanNotOpen) {
		t.Fatalf("approve after expiry: %v", err)
	}
	// The running fix finishes; the plan stays expired and shows it.
	r.fixes.set(fa, func(x *fixqueue.Record) { x.State = fixqueue.StateDone })
	if got, _ := r.svc.Get(p.ID); got.State != StateExpired || item(got, "a").State != "done" {
		t.Fatalf("after the running fix: %+v", got)
	}
}

func TestADeadlineExpiresAPlanSooner(t *testing.T) {
	r := newRig(t)
	r.ws.LosslessConsent.Granted = false
	r.file("a", 10, false)
	p, _, err := r.svc.Propose(context.Background(), ProposeRequest{BuildRequest: BuildRequest{Device: "dev1",
		SourceIDs: []string{"a"}}, Deadline: r.clock().Add(time.Hour), By: agent})
	if err != nil || p.State != StateProposed || !p.ExpiresAt.Equal(p.Deadline) {
		t.Fatalf("%+v %v", p, err)
	}
	r.advanceClock(time.Hour)
	if got, _ := r.svc.Get(p.ID); got.State != StateExpired || item(got, "a").State != ItemExpired {
		t.Fatalf("after the deadline: %+v", got)
	}
}

func TestWhenNowOutsideTheWindowWaitsOnADecision(t *testing.T) {
	for _, allow := range []bool{true, false} {
		t.Run(fmt.Sprint("allow=", allow), func(t *testing.T) {
			r := newRig(t)
			r.now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) // the window is 01:00–07:00
			r.file("a", 10, false)
			p, _, err := r.svc.Propose(context.Background(), ProposeRequest{BuildRequest: BuildRequest{Device: "dev1",
				SourceIDs: []string{"a"}}, When: WhenNow, By: agent})
			if err != nil {
				t.Fatal(err)
			}
			ds := r.open(KindWhenNow, p.ID, "")
			if len(ds) != 1 || p.Waiting == nil || p.Waiting.Reason != fixqueue.WaitWhenNow {
				t.Fatalf("no when_now decision: %v %+v", ds, p.Waiting)
			}
			recs, _ := r.fixes.Records()
			if len(recs) != 1 || recs[0].OutsideWindow {
				t.Fatalf("before the answer the fix waits for the window: %+v", recs)
			}
			res := ResolutionReject
			if allow {
				res = ResolutionApprove
			}
			d, err := r.svc.Resolve(ds[0].ID, res, "", owner, "")
			if err != nil || d.State != store.DecisionResolved || d.Resolution != res {
				t.Fatalf("resolve: %+v %v", d, err)
			}
			recs, _ = r.fixes.Records()
			if recs[0].OutsideWindow != allow {
				t.Fatalf("outside window = %v after %s", recs[0].OutsideWindow, res)
			}
			got, _ := r.svc.Get(p.ID)
			if got.Waiting != nil || (allow && got.RunNow != runNowApproved) || (!allow && got.RunNow != runNowRejected) {
				t.Fatalf("plan after the answer: %+v", got)
			}
			if _, err := r.svc.Resolve(ds[0].ID, res, "", owner, ""); !errors.Is(err, ErrDecisionResolved) {
				t.Fatalf("resolved twice: %v", err)
			}
		})
	}
	// Inside the window a when-now plan asks nothing.
	r := newRig(t)
	r.file("a", 10, false)
	p, _, err := r.svc.Propose(context.Background(), ProposeRequest{BuildRequest: BuildRequest{Device: "dev1",
		SourceIDs: []string{"a"}}, When: WhenNow, By: agent})
	if err != nil || len(r.all(KindWhenNow, p.ID, "")) != 0 {
		t.Fatalf("a when_now decision inside the window: %v %+v", err, r.all(KindWhenNow, p.ID, ""))
	}
}

func TestCancelMidPlanLeavesTheRunningFixToFinish(t *testing.T) {
	r := newRig(t)
	r.file("a", 10, false)
	r.file("b", 20, false)
	r.file("f", 30, true)
	p := r.propose("a", "b", "f")
	fa := item(p, "a").FixID
	r.fixes.set(fa, func(x *fixqueue.Record) { x.State = fixqueue.StateRunning })
	got, err := r.svc.Cancel(p.ID, agent)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateCancelled || item(got, "a").State != "running" || item(got, "b").State != "cancelled" ||
		item(got, "f").State != "cancelled" {
		t.Fatalf("cancelled plan: %+v", got.Items)
	}
	if ds := r.open(KindLossy, p.ID, ""); len(ds) != 0 {
		t.Fatalf("an open decision about a cancelled plan: %+v", ds)
	}
	if _, err := r.svc.Cancel(p.ID, agent); !errors.Is(err, ErrPlanNotOpen) {
		t.Fatalf("cancelled twice: %v", err)
	}
	r.fixes.set(fa, func(x *fixqueue.Record) { x.State = fixqueue.StateDone })
	if got, _ := r.svc.Get(p.ID); item(got, "a").State != "done" || got.State != StateCancelled {
		t.Fatalf("after the running fix finished: %+v", got)
	}
}

func TestEveryDecisionKindOpensAndResolvesOnce(t *testing.T) {
	r := newRig(t)
	r.ws.LosslessConsent.Granted = false
	r.file("a", 10, false)
	r.file("b", 20, false)
	r.file("f", 30, true)

	// plan → lossless_only: the lossless items run; the lossy one keeps its own decision.
	p := r.propose("a", "b", "f")
	plan, lossy := r.open(KindPlan, p.ID, ""), r.open(KindLossy, p.ID, "")
	if len(plan) != 1 || len(lossy) != 1 {
		t.Fatalf("decisions: %v %v", plan, lossy)
	}
	r.svc.Get(p.ID) // a read opens nothing twice
	if len(r.all(KindPlan, p.ID, "")) != 1 || len(r.all(KindLossy, p.ID, "")) != 1 {
		t.Fatal("a decision opened twice")
	}
	if _, err := r.svc.Resolve(plan[0].ID, ResolutionContinue, "", owner, ""); !errors.Is(err, ErrBadResolution) {
		t.Fatalf("a resolution of another kind: %v", err)
	}
	if _, err := r.svc.Resolve(plan[0].ID, ResolutionApprove, "", agent, ""); !errors.Is(err, ErrOwnerOnly) {
		t.Fatalf("an agent resolving a plan: %v", err)
	}
	d, err := r.svc.Resolve(plan[0].ID, ResolutionLosslessOnly, p.PlanHash, owner, "")
	if err != nil || d.Resolution != ResolutionLosslessOnly || d.ResolvedBy.Role != RoleOwner {
		t.Fatalf("lossless_only: %+v %v", d, err)
	}
	got, _ := r.svc.Get(p.ID)
	if item(got, "a").State != "queued" || item(got, "b").State != "queued" || item(got, "f").State != ItemPending {
		t.Fatalf("after lossless_only: %+v", got.Items)
	}
	if _, err := r.svc.Resolve(plan[0].ID, ResolutionApprove, "", owner, ""); !errors.Is(err, ErrDecisionResolved) {
		t.Fatalf("resolved twice: %v", err)
	}

	// lossy → reject.
	if d, err := r.svc.Resolve(lossy[0].ID, ResolutionReject, "", owner, ""); err != nil || d.Resolution != ResolutionReject {
		t.Fatalf("lossy reject: %+v %v", d, err)
	}
	got, _ = r.svc.Get(p.ID)
	if item(got, "f").State != ItemRejected || len(r.open(KindLossy, p.ID, "")) != 0 {
		t.Fatalf("after lossy reject: %+v", got.Items)
	}

	// canary: the first copy is published; the worker's finish opens the decision.
	fa, fb := item(got, "a").FixID, item(got, "b").FixID
	canary := r.fixes.set(fa, func(x *fixqueue.Record) {
		x.State, x.Canary, x.CanaryState = fixqueue.StateDone, true, fixqueue.CanaryWaiting
	})
	r.svc.FixFinished(canary)
	r.svc.FixFinished(canary)
	cs := r.open(KindCanary, "", fa)
	if len(cs) != 1 || cs[0].PlanID != p.ID || len(r.all(KindCanary, "", fa)) != 1 {
		t.Fatalf("canary decisions: %+v", r.all(KindCanary, "", fa))
	}
	if d, err := r.svc.Resolve(cs[0].ID, ResolutionContinue, "", owner, ""); err != nil || d.Resolution != ResolutionPlayedRight {
		t.Fatalf("continue: %+v %v", d, err)
	}
	if recs, _ := r.fixes.Records(); recs[0].CanaryStatus() != fixqueue.CanaryPassed {
		t.Fatalf("continue did not confirm the canary: %+v", recs[0])
	}

	// error → retry: the failed fix is queued again in its batch.
	failed := r.fixes.set(fb, func(x *fixqueue.Record) { x.State, x.Error = fixqueue.StateFailed, "disk full" })
	r.svc.FixFinished(failed)
	es := r.open(KindError, p.ID, fb)
	if len(es) != 1 || es[0].PlacementBegun {
		t.Fatalf("error decisions: %+v", es)
	}
	if d, err := r.svc.Resolve(es[0].ID, ResolutionRetry, "", owner, ""); err != nil || d.Resolution != ResolutionRetry {
		t.Fatalf("retry: %+v %v", d, err)
	}
	if recs, _ := r.fixes.Records(); recs[1].State != fixqueue.StateQueued || recs[1].Batch != p.ID {
		t.Fatalf("retry did not queue it again: %+v", recs[1])
	}

	// regression from the scan's mark → undo; asked once per fix.
	r.svc.RegressionSeen(canary, "the copy transcodes")
	r.svc.RegressionSeen(canary, "the copy transcodes")
	gs := r.open(KindRegression, "", fa)
	if len(gs) != 1 || len(r.all(KindRegression, "", fa)) != 1 {
		t.Fatalf("regression decisions: %+v", r.all(KindRegression, "", fa))
	}
	if d, err := r.svc.Resolve(gs[0].ID, ResolutionUndo, "", owner, ""); err != nil || d.Resolution != ResolutionUndo {
		t.Fatalf("undo: %+v %v", d, err)
	}
	if recs, _ := r.fixes.Records(); recs[0].State != fixqueue.StateUndone {
		t.Fatalf("undo did not undo: %+v", recs[0])
	}
	r.svc.RegressionSeen(canary, "the copy transcodes")
	if len(r.all(KindRegression, "", fa)) != 1 {
		t.Fatal("a resolved regression was asked again")
	}

	// error → dismiss resolves only. The decision keeps that the fix failed once
	// its placement had begun, answered or not.
	failed = r.fixes.set(fb, func(x *fixqueue.Record) {
		x.State, x.Error, x.PlacementBegun = fixqueue.StateFailed, "again", true
	})
	r.svc.FixFinished(failed)
	es = r.open(KindError, p.ID, fb)
	if len(es) != 1 || !es[0].PlacementBegun {
		t.Fatalf("error decisions: %+v", es)
	}
	if d, err := r.svc.Resolve(es[0].ID, ResolutionDismiss, "", owner, ""); err != nil || d.Resolution != ResolutionDismiss || !d.PlacementBegun {
		t.Fatalf("dismiss: %+v %v", d, err)
	}
	if recs, _ := r.fixes.Records(); recs[1].State != fixqueue.StateFailed {
		t.Fatalf("dismiss changed the fix: %+v", recs[1])
	}
}

func TestCanaryStopFailsOnlyItsPlanAndOffersUndo(t *testing.T) {
	r := newRig(t)
	r.file("a", 10, false)
	r.file("b", 20, false)
	r.file("c", 10, false)
	r.file("d", 20, false)
	one, two := r.propose("a", "b"), r.propose("c", "d")
	fa, fc := item(one, "a").FixID, item(two, "c").FixID
	for _, id := range []string{fa, fc} {
		r.svc.FixFinished(r.fixes.set(id, func(x *fixqueue.Record) {
			x.State, x.Canary, x.CanaryState = fixqueue.StateDone, true, fixqueue.CanaryWaiting
		}))
	}
	cs := r.open(KindCanary, "", fa)
	if _, err := r.svc.Resolve(cs[0].ID, ResolutionStop, "", owner, ""); err != nil {
		t.Fatal(err)
	}
	got, _ := r.svc.Get(one.ID)
	if item(got, "b").State != "cancelled" || item(got, "a").State != "done" || got.State != StateCancelled {
		t.Fatalf("the stopped plan: %+v", got)
	}
	if other, _ := r.svc.Get(two.ID); item(other, "d").State != "queued" {
		t.Fatalf("the other plan was touched: %+v", other.Items)
	}
	gs := r.open(KindRegression, one.ID, fa)
	if len(gs) != 1 {
		t.Fatalf("no regression decision after the stop: %+v", gs)
	}
	if len(r.open(KindCanary, "", fc)) != 1 {
		t.Fatal("the other canary's decision was closed")
	}
	// dismiss resolves the regression without an undo.
	if d, err := r.svc.Resolve(gs[0].ID, ResolutionDismiss, "", owner, ""); err != nil || d.Resolution != ResolutionDismiss {
		t.Fatalf("dismiss: %+v %v", d, err)
	}
	if recs, _ := r.fixes.Records(); recs[0].State != fixqueue.StateDone {
		t.Fatalf("dismiss undid the copy: %+v", recs[0])
	}
}

func TestPlanDecisionApproveAndReject(t *testing.T) {
	r := newRig(t)
	r.ws.LosslessConsent.Granted = false
	r.file("a", 10, false)
	r.file("f", 30, true)
	p := r.propose("a", "f")
	plan := r.open(KindPlan, p.ID, "")
	// Approving the whole plan approves its loss too, and answers both decisions.
	d, err := r.svc.Resolve(plan[0].ID, ResolutionApprove, "", owner, "fine")
	if err != nil || d.Resolution != ResolutionApprove {
		t.Fatalf("approve: %+v %v", d, err)
	}
	got, _ := r.svc.Get(p.ID)
	if it := item(got, "f"); it.State != "queued" || it.Approval == nil || it.ApprovedBy != RoleOwner {
		t.Fatalf("lossy item after a whole-plan approval: %+v", it)
	}
	if ds := r.all(KindLossy, p.ID, ""); len(ds) != 1 || ds[0].Resolution != ResolutionApprove {
		t.Fatalf("lossy decision: %+v", ds)
	}

	r2 := newRig(t)
	r2.ws.LosslessConsent.Granted = false
	r2.file("a", 10, false)
	p2 := r2.propose("a")
	d, err = r2.svc.Resolve(r2.open(KindPlan, p2.ID, "")[0].ID, ResolutionReject, "", owner, "")
	if err != nil || d.Resolution != ResolutionReject {
		t.Fatalf("reject: %+v %v", d, err)
	}
	got, _ = r2.svc.Get(p2.ID)
	if got.State != StateRejected || item(got, "a").State != ItemRejected {
		t.Fatalf("rejected plan: %+v", got)
	}
}

func TestPlanHashCoversItemsDeviceAndWhen(t *testing.T) {
	it := Item{SourceID: "a", Remedy: fixqueue.RemedyP7MELToP81, AnalysedSize: 10, AnalysedModTime: mod0}
	h := ItemHash(it)
	for _, change := range []func(*Item){
		func(x *Item) { x.SourceID = "b" },
		func(x *Item) { x.AnalysedSize = 11 },
		func(x *Item) { x.AnalysedModTime = mod0.Add(time.Second) },
		func(x *Item) { x.Remedy = fixqueue.RemedyP7FELToP81 },
		func(x *Item) { x.SubtitleTrack = &diagnose.SubtitleTrack{Index: 3, Language: "eng"} },
	} {
		x := it
		change(&x)
		if ItemHash(x) == h {
			t.Fatalf("item hash ignores a change: %+v", x)
		}
	}
	// An approval covers the one track it was given for.
	second, third := it, it
	second.SubtitleTrack = &diagnose.SubtitleTrack{Index: 2, Language: "eng"}
	third.SubtitleTrack = &diagnose.SubtitleTrack{Index: 3, Language: "eng"}
	if ItemHash(second) == ItemHash(third) {
		t.Fatal("two tracks of one film have one item hash")
	}
	it.Title = "another title"
	if ItemHash(it) != h {
		t.Fatal("the title changed the item hash")
	}
	it.ItemHash = h
	p := Plan{DeviceID: "dev1", When: WhenTonight, Items: []Item{it}}
	base := PlanHash(p)
	q := p
	q.When = WhenNow
	r := p
	r.DeviceID = "dev2"
	if PlanHash(q) == base || PlanHash(r) == base {
		t.Fatal("plan hash ignores device or when")
	}
}

// Revmux round 01: a cancel of a plan with nothing waiting on a decision is
// saved (it used to be compared with itself and lost).
func TestACancelIsSavedWhenNothingElseChanges(t *testing.T) {
	r := newRig(t)
	r.file("a", 10, false)
	r.file("b", 20, false)
	p := r.propose("a", "b")
	if p.State != StateApproved {
		t.Fatalf("setup: %+v", p)
	}
	if _, err := r.svc.Cancel(p.ID, agent); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.svc.Get(p.ID); got.State != StateCancelled || item(got, "a").State != "cancelled" {
		t.Fatalf("the cancel was not saved: %+v", got)
	}
}

// Revmux round 01: the global Stop (fixes cancelled outside the plans
// service) leaves the plan cancelled, not done.
func TestAPlanWhoseRestWasStoppedIsCancelledNotDone(t *testing.T) {
	r := newRig(t)
	r.file("a", 10, false)
	r.file("b", 20, false)
	p := r.propose("a", "b")
	for _, src := range []string{"a", "b"} {
		r.fixes.set(item(p, src).FixID, func(x *fixqueue.Record) { x.State, x.Reason = fixqueue.StateCancelled, fixqueue.StoppedByPerson })
	}
	if got, _ := r.svc.Get(p.ID); got.State != StateCancelled {
		t.Fatalf("after the global Stop: %+v", got.State)
	}
}

// Revmux round 01: a canary stop ends its whole plan: a lossy item still
// waiting is cancelled and can no longer be approved into the stopped batch;
// the owner's own Stop opens no error decision.
func TestACanaryStopEndsThePlansWaitingItems(t *testing.T) {
	r := newRig(t)
	r.file("a", 10, false)
	r.file("f", 30, true)
	p := r.propose("a", "f")
	fa := item(p, "a").FixID
	r.svc.FixFinished(r.fixes.set(fa, func(x *fixqueue.Record) {
		x.State, x.Canary, x.CanaryState = fixqueue.StateDone, true, fixqueue.CanaryWaiting
	}))
	if _, _, err := r.svc.RejectCanary(fa, owner); err != nil {
		t.Fatal(err)
	}
	got, _ := r.svc.Get(p.ID)
	if got.State != StateCancelled || item(got, "f").State != "cancelled" {
		t.Fatalf("the stopped plan: %+v", got)
	}
	if ds := r.open(KindLossy, p.ID, ""); len(ds) != 0 {
		t.Fatalf("a lossy decision stays open on a stopped plan: %+v", ds)
	}
	if _, err := r.svc.Approve(p.ID, got.PlanHash, false, owner, ""); !errors.Is(err, ErrPlanNotOpen) {
		t.Fatalf("approved a stopped plan: %v", err)
	}
	if len(r.open(KindRegression, p.ID, fa)) != 1 {
		t.Fatal("the undo offer must stay open")
	}
	r.svc.FixFinished(fixqueue.Record{ID: "x", PlanID: p.ID, State: fixqueue.StateFailed, Error: fixqueue.StoppedByPerson})
	if ds := r.open(KindError, "", "x"); len(ds) != 0 {
		t.Fatalf("the owner's own Stop opened an error decision: %+v", ds)
	}
}

// Revmux round 01: listing by state sees a plan's state as it is now, not as
// last stored.
func TestListFiltersOnTheCurrentState(t *testing.T) {
	r := newRig(t)
	r.file("a", 10, false)
	p := r.propose("a")
	r.fixes.set(item(p, "a").FixID, func(x *fixqueue.Record) { x.State = fixqueue.StateDone })
	done, err := r.svc.List(StateDone, 10, 0)
	if err != nil || len(done) != 1 || done[0].ID != p.ID {
		t.Fatalf("done plans: %+v %v", done, err)
	}
	if approved, _ := r.svc.List(StateApproved, 10, 0); len(approved) != 0 {
		t.Fatalf("a finished plan listed as approved: %+v", approved)
	}
}

// Revmux round 02: the global Stop ends every open plan, a mixed plan
// included (its waiting lossy item can no longer be approved), and a plan
// whose only unfinished fix was stopped while running reads cancelled.
func TestTheGlobalStopEndsEveryOpenPlan(t *testing.T) {
	r := newRig(t)
	r.file("a", 10, false)
	r.file("f", 30, true)
	r.file("b", 20, false)
	mixed := r.propose("a", "f")
	running := r.propose("b")
	r.fixes.set(item(mixed, "a").FixID, func(x *fixqueue.Record) { x.State, x.Reason = fixqueue.StateCancelled, fixqueue.StoppedByPerson })
	r.fixes.set(item(running, "b").FixID, func(x *fixqueue.Record) { x.State, x.Error = fixqueue.StateFailed, fixqueue.StoppedByPerson })
	if err := r.svc.StopAll(owner); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{mixed.ID, running.ID} {
		if got, _ := r.svc.Get(id); got.State != StateCancelled {
			t.Fatalf("plan %s after Stop: %s %+v", id, got.State, got.Items)
		}
	}
	if ds := r.open(KindLossy, mixed.ID, ""); len(ds) != 0 {
		t.Fatalf("a lossy decision stays open after Stop: %+v", ds)
	}
	if _, err := r.svc.ApproveLossy(mixed.ID, "", owner, ""); !errors.Is(err, ErrPlanNotOpen) {
		t.Fatalf("approved into a stopped plan: %v", err)
	}
}

// Revmux round 02: the stdio bridge is held to the agent undo limit even
// when the server sees it as the owner (no token on loopback).
func TestTheBridgesUndoIsAgentLimitedWhateverItsToken(t *testing.T) {
	r := newRig(t)
	r.file("a", 10, false)
	p := r.propose("a")
	fa := item(p, "a").FixID
	r.fixes.set(fa, func(x *fixqueue.Record) { x.State = fixqueue.StateDone })
	if _, _, err := r.svc.Undo(fa, Actor{Role: RoleOwner, Client: "mcp"}); err != nil {
		t.Fatal(err)
	}
	if !r.fixes.lastUndoAgent {
		t.Fatal("an undo through the bridge was not held to the agent limit")
	}
}

// Revmux round 02: a plan ends in the state that says what happened — all
// its lossy items rejected and nothing run: rejected; its queued fixes found
// expired by the worker: expired — and an answer's note is kept when its
// action closes the decision.
func TestAPlanEndsInTheStateThatSaysWhatHappened(t *testing.T) {
	r := newRig(t)
	r.file("f", 30, true)
	p := r.propose("f")
	ls := r.open(KindLossy, p.ID, "")
	if _, err := r.svc.Resolve(ls[0].ID, ResolutionReject, "", owner, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.svc.Get(p.ID); got.State != StateRejected {
		t.Fatalf("all lossy rejected: %s", got.State)
	}

	r.file("a", 10, false)
	q := r.propose("a")
	r.fixes.set(item(q, "a").FixID, func(x *fixqueue.Record) { x.State, x.Reason = fixqueue.StateCancelled, fixqueue.ExpiredReason })
	if got, _ := r.svc.Get(q.ID); got.State != StateExpired {
		t.Fatalf("fixes expired by the worker: %s", got.State)
	}

	r.file("b", 10, false)
	c := r.propose("b")
	fb := item(c, "b").FixID
	r.svc.FixFinished(r.fixes.set(fb, func(x *fixqueue.Record) {
		x.State, x.Canary, x.CanaryState = fixqueue.StateDone, true, fixqueue.CanaryWaiting
	}))
	cs := r.open(KindCanary, "", fb)
	got, err := r.svc.Resolve(cs[0].ID, ResolutionContinue, "", owner, "played fine in the living room")
	if err != nil || got.ResolutionNote != "played fine in the living room" {
		t.Fatalf("the answer's note was lost: %+v %v", got, err)
	}
}

// A new plan leaves out what is already covered: a film another open plan
// holds (here waiting for the owner's lossy yes) and a film whose fix is
// queued or done. A report-wide plan just does not count them; one that
// names them is refused them with the reason. A cancelled plan frees its films.
func TestAPlanLeavesOutFilmsAlreadyCovered(t *testing.T) {
	r := newRig(t)
	r.file("s1", 1e9, true)
	r.file("s2", 1e9, false)
	r.file("s3", 1e9, false)
	first := r.propose("s1")
	r.fixes.mu.Lock()
	r.fixes.recs = append(r.fixes.recs, fixqueue.Record{ID: "fx-old", SourceID: "s2", State: fixqueue.StateDone})
	r.fixes.mu.Unlock()

	wide, _, err := r.svc.Propose(context.Background(), ProposeRequest{BuildRequest: BuildRequest{Device: "dev1", ReportID: "rep1"},
		By: agent, IdempotencyKey: "wide"})
	if err != nil || len(wide.Items) != 1 || wide.Items[0].SourceID != "s3" || len(wide.Refused) != 0 {
		t.Fatalf("report-wide: %v %+v", err, wide)
	}
	named := r.propose("s1", "s2")
	codes := map[string]string{}
	for _, x := range named.Refused {
		codes[x.SourceID] = x.Code
	}
	if len(named.Items) != 0 || codes["s1"] != RefuseInAnotherPlan || codes["s2"] != fixqueue.AlreadyFixedCode {
		t.Fatalf("named: %+v", named)
	}
	if _, err := r.svc.Cancel(first.ID, agent); err != nil {
		t.Fatal(err)
	}
	if again := r.propose("s1"); len(again.Items) != 1 {
		t.Fatalf("after the cancel: %+v", again)
	}
}

// A plan whose deadline lapsed frees its films for a new plan, even when
// nobody read the old plan after the deadline.
func TestALapsedPlanFreesItsFilms(t *testing.T) {
	r := newRig(t)
	r.file("s1", 1e9, true)
	if _, _, err := r.svc.Propose(context.Background(), ProposeRequest{BuildRequest: BuildRequest{Device: "dev1",
		SourceIDs: []string{"s1"}}, By: agent, Deadline: r.now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	r.advanceClock(2 * time.Hour)
	if p := r.propose("s1"); len(p.Items) != 1 {
		t.Fatalf("after the deadline: %+v", p)
	}
}

// A plan rolled back says so on its films, not that a person cancelled it.
func TestRollBackNamesItsReason(t *testing.T) {
	r := newRig(t)
	r.file("a", 10, false)
	p := r.propose("a")
	got, err := r.svc.RollBack(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if it := item(got, "a"); got.State != StateCancelled || it.State != "cancelled" || it.Reason != RolledBack {
		t.Fatalf("%s %+v", got.State, it)
	}
}
