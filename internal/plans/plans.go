// Package plans keeps plans and the decisions they need (design
// product-surface-v1 §1, §2, §6).
//
// A plan is a saved batch of proposed fixes for one named device: an agent or
// a person proposes it, the server approves its lossless part by itself when
// the owner's standing rules allow it (lossless consent, a library preset that
// writes copies, tonight's nightly limit), and everything else waits on a
// decision only the owner resolves. Loss is never approved by the server: a
// lossy item waits for the owner, or for an agent's approve-lossy while the
// owner's switch allows it.
//
// A plan is test-first by default (design user-flow-v1): its items are
// sorted by kind of fix (the recipe), each kind in its own fix batch. A kind
// the device confirmed queues with no first-copy check; any other kind runs
// one test film as its batch's canary and holds the rest; a kind the owner
// said does not work there is refused. An untested plan queues every kind
// unchecked. A whole-plan plan (stored before modes, or the fallback) queues
// everything in one batch whose id is the plan's, with one canary.
//
// The plan's items are checked against their files: a file whose size or
// modification time differs from what file analysis read, at approval or at
// the fix's turn, makes the item stale, and a stale item is not fixed under
// that approval. A per-kind plan's approval lapses seven days after its own
// click (or at the deadline), only until its batch started; held films and
// open tests never lapse. A whole-plan plan's approvals lapse seven days
// after its first approval (or at its deadline, if sooner), and what is left
// then expires.
package plans

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/grouping"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/words"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// ExpireAfter is how long an approval holds.
const ExpireAfter = 7 * 24 * time.Hour

// Plan states.
const (
	StateProposed  = "proposed"  // nothing approved yet; waits for a decision
	StateApproved  = "approved"  // approved items are queued; none has started
	StateRunning   = "running"   // a fix of the plan started
	StateDone      = "done"      // every item reached an end
	StateCancelled = "cancelled" // an agent or the owner cancelled it
	StateRejected  = "rejected"  // the owner rejected it
	StateExpired   = "expired"   // its approval lapsed before it finished
)

// Item states before an item is queued; once queued, an item's state is its
// fix's own (fixqueue.State: queued, running, done, failed, refused, undone,
// cancelled).
const (
	ItemPending  = "pending"
	ItemApproved = "approved"
	ItemRejected = "rejected"
	ItemStale    = "stale"
	ItemExpired  = "expired"
	// ItemHeld: the item waits for the test of its kind (design
	// user-flow-v1). It is not approved, never lapses, and is released by its
	// own click once the test is answered.
	ItemHeld = "held"
)

// Plan modes (design user-flow-v1 §1–§4).
const (
	// ModeTestFirst (the default): each kind of fix the device has not
	// confirmed runs one test film in its own batch first; the kind's other
	// films are held. Kinds the device confirmed queue at once, unchecked.
	ModeTestFirst = "test_first"
	// ModeUntested: "fix everything without a test" — every kind queues at
	// once with no first-copy check, and nothing is remembered.
	ModeUntested = "untested"
	// ModeWholePlan: one batch for the whole plan whose first copy is its
	// canary — the rule before test-first, which stored plans without a mode
	// keep. The API does not offer it; it is the fallback the decision record
	// keeps (docs/decisions/2026-12-07-user-flow-test-per-kind.md).
	ModeWholePlan = "whole_plan"
)

// RefuseDoesNotWork: the owner said not to offer this kind of fix for the
// device (a does_not_work record).
const RefuseDoesNotWork = "kind_does_not_work"

// WaitTest: films of the plan wait for the test of their kind.
const WaitTest = "test"

// WaitLibrary: films that get an added audio track wait for their library to
// be approved for added tracks.
const WaitLibrary = "library_not_approved"

// Action classes.
const (
	ClassLossless = "lossless"
	ClassLossy    = "lossy"
	// ClassAdditive: the fix adds a newly encoded track and removes nothing
	// (the added audio track). Its library's approval covers every file in
	// it, so the item is approved as a lossless one is, never file by file
	// (fixqueue.NeedsApproval); without that approval it waits for it
	// (WaitLibrary).
	ClassAdditive = "additive"
)

// When a plan runs.
const (
	WhenTonight = "tonight" // inside the work window
	WhenNow     = "now"     // at once; outside the window only after a when_now decision
)

// Roles of the actor behind a write. RoleServer is the service itself (an
// automatic approval, a decision closed because its question went away).
const (
	RoleOwner  = "owner"
	RoleAgent  = "agent"
	RoleServer = "server"
)

// WaitDecision: the plan has items that wait for a decision.
const WaitDecision = "decision"

// Errors a caller tells apart.
var (
	ErrNotFound       = errors.New("plans: not found")
	ErrUnknownDevice  = errors.New("plans: no such device")
	ErrPlanChanged    = errors.New("plans: the plan changed since it was read")
	ErrPlanNotOpen    = errors.New("plans: the plan is not open")
	ErrBadResolution  = errors.New("plans: not a resolution of this decision")
	ErrAgentSwitchOff = errors.New("plans: an agent may approve loss only while a person allows it " +
		"(Settings → Agents & access: agent_may_approve_lossy)")
	ErrOwnerOnly        = errors.New("plans: only the owner resolves this decision")
	ErrBadRequest       = errors.New("plans: bad request")
	ErrDecisionResolved = store.ErrDecisionResolved
	// ErrAgentUndoLimit: an agent undoes at most one fix per plan and one per
	// 24 hours.
	ErrAgentUndoLimit = fixqueue.ErrAgentUndoLimit
)

// ChangedError is ErrPlanChanged with the plan as it is now and, when files
// changed, the items that became stale.
type ChangedError struct {
	Plan  Plan
	Stale []Item
}

func (e *ChangedError) Error() string {
	if len(e.Stale) > 0 {
		return fmt.Sprintf("%v: %s changed since file analysis read them", ErrPlanChanged, words.Count(len(e.Stale), "file", ""))
	}
	return fmt.Sprintf("%v: its plan_hash is now %s", ErrPlanChanged, e.Plan.PlanHash)
}

func (e *ChangedError) Unwrap() error { return ErrPlanChanged }

// Actor is who wrote: a token's name and role, and the client it named.
type Actor struct {
	TokenName string `json:"token_name,omitempty"`
	Role      string `json:"role"`
	Client    string `json:"client,omitempty"`
}

var server = Actor{Role: RoleServer}

// ClientMCP is the client label of the stdio MCP bridge (playdocarr mcp): an AI
// agent speaks through it, so it is held to the agent's limits whatever
// token it carries — a label may only tighten, never widen.
const ClientMCP = "mcp"

// Person: the actor is the owner in person — role owner, not through the
// MCP bridge. Every owner-only gate asks this, not the role alone.
func (a Actor) Person() bool { return a.Role == RoleOwner && a.Client != ClientMCP }

// who names the actor on a record: the token's name, else the role.
func (a Actor) who() string {
	if a.TokenName != "" {
		return a.TokenName
	}
	return a.Role
}

// Item is one file of a plan.
type Item struct {
	SourceID    string `json:"source_id"`
	ItemID      string `json:"item_id,omitempty"`
	Title       string `json:"title,omitempty"`
	Remedy      string `json:"remedy"`
	ActionClass string `json:"action_class"`
	Size        int64  `json:"size"`
	// Loss is what a lossy remedy gives up, as file analysis described it;
	// "" for a lossless one.
	Loss string `json:"loss,omitempty"`
	// Adds is what an additive remedy adds ("an E-AC-3 5.1 track at 640
	// kb/s made from the DTS track, set as the default; the original track
	// stays"); "" for any other. Like Loss it is not part of ItemHash.
	Adds string `json:"adds,omitempty"`
	// Alternative is the other route for the file's problem, as the server
	// chose it (diagnose.Choose) when the plan was made: what a person may do
	// instead of this fix. Also lists the findings that still stop direct
	// play after it. Neither is part of ItemHash: they describe the item, not
	// what its fix does.
	Alternative *diagnose.Route `json:"alternative,omitempty"`
	Also        []string        `json:"also,omitempty"`
	ItemHash    string          `json:"item_hash"`
	State       string          `json:"state"`
	FixID       string          `json:"fix_id,omitempty"`
	// Reason says why the item was refused, went stale, or was cancelled; on
	// a pending one, that its library is not approved for added audio tracks
	// (awaitsLibrary).
	Reason     string             `json:"reason,omitempty"`
	ApprovedAt time.Time          `json:"approved_at,omitzero"`
	ApprovedBy string             `json:"approved_by,omitempty"` // owner, agent or server
	Approval   *fixqueue.Approval `json:"approval,omitempty"`    // a lossy item's approval

	// What the fix needs: the file as the media server and file analysis
	// gave it when the plan was made.
	Kind            string    `json:"kind,omitempty"`
	ServerPath      string    `json:"server_path,omitempty"`
	AnalysedSize    int64     `json:"analysed_size"`
	AnalysedModTime time.Time `json:"analysed_mod_time"`
	// SubtitleTrack: the track an SRT sidecar is made from, when one is named
	// (fixqueue.Target.SubtitleTrack). Part of ItemHash.
	SubtitleTrack *diagnose.SubtitleTrack `json:"subtitle_track,omitempty"`
	Grouping      *grouping.Forecast      `json:"grouping_forecast,omitempty"`

	// The kind of fix (design user-flow-v1): the recipe the remedy runs. A
	// test-first or untested plan queues each kind in its own batch; Test
	// marks the film that tests its kind; NoCanary a batch queued without a
	// first-copy check. CanaryState is the test's check as its fix holds it
	// (waiting, passed, failed).
	Recipe      string `json:"recipe,omitempty"`
	Test        bool   `json:"test,omitempty"`
	Batch       string `json:"batch,omitempty"`
	NoCanary    bool   `json:"no_canary,omitempty"`
	CanaryState string `json:"canary_state,omitempty"`
}

// The kind fields above are empty on a whole-plan plan, except CanaryState,
// which any item whose fix is a canary carries.

func (it Item) lossy() bool { return it.ActionClass == ClassLossy }

// NeedsApproval is needsApproval for the clients of the plans (the Telegram
// buttons and loss list): a lossy item waits for a person's approval of its
// file.
func (it Item) NeedsApproval() bool { return it.needsApproval() }

// needsApproval: the item runs only with a person's approval of its file — a
// lossy one. Every approval rule asks this.
func (it Item) needsApproval() bool { return it.lossy() }

// awaitsLibrary: the item's added audio track waits for its library to be
// approved for added tracks (admitAdded); no approval of the plan or the
// file lets it run before that.
func (it Item) awaitsLibrary() bool {
	return it.State == ItemPending && it.ActionClass == ClassAdditive && it.Reason != ""
}

// batchOf is the fix batch the item queues in: its own, or the plan's id.
func (it Item) batchOf(planID string) string {
	if it.Batch == "" {
		return planID
	}
	return it.Batch
}

// KindBatch names the batch of one kind of fix of a plan.
func KindBatch(planID string, r fix.Recipe) string { return planID + "/" + string(r) }

// openTest: the item tests its kind and has not been answered yet — it has
// not run, runs, or its copy waits for a person's answer.
// endedWithoutCopy: the item's fix ended and left no copy to answer, so
// another film may take its place as the test.
func endedWithoutCopy(it Item) bool {
	switch it.State {
	case ItemRejected, ItemStale, ItemExpired, string(fixqueue.StateRefused), string(fixqueue.StateCancelled),
		string(fixqueue.StateFailed):
		return true
	}
	return false
}

func (it Item) openTest() bool {
	if !it.Test {
		return false
	}
	switch it.State {
	case ItemPending, ItemApproved, string(fixqueue.StateQueued), string(fixqueue.StateRunning):
		return true
	case string(fixqueue.StateDone):
		return it.CanaryState == fixqueue.CanaryWaiting
	}
	return false
}

// unstartedTest: the item tests its kind and has not started.
func (it Item) unstartedTest() bool {
	if !it.Test {
		return false
	}
	switch it.State {
	case ItemPending, ItemApproved, string(fixqueue.StateQueued):
		return true
	}
	return false
}

// waits: the item needs a decision before anything happens to it.
func (it Item) waits() bool { return it.State == ItemPending }

// Waiting says why a plan does not move.
type Waiting struct {
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

// Plan is a saved batch of proposed fixes for one device.
type Plan struct {
	ID             string `json:"id"`
	DeviceID       string `json:"device_id"`
	ReportID       string `json:"report_id,omitempty"`
	CreatedBy      Actor  `json:"created_by"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	When           string `json:"when"`
	// Mode is test_first, untested or whole_plan; TestWhen is when a
	// test-first plan's tests run (now or tonight).
	Mode     string    `json:"mode"`
	TestWhen string    `json:"test_when,omitempty"`
	Deadline time.Time `json:"deadline,omitzero"`
	State    string    `json:"state"`
	Items    []Item    `json:"items"`
	// Refused are the files named for the plan that cannot be fixed, and why.
	Refused   []fixqueue.Refused `json:"refused"`
	PlanHash  string             `json:"plan_hash"`
	CreatedAt time.Time          `json:"created_at"`
	UpdatedAt time.Time          `json:"updated_at"`
	// ApprovedAt is the plan's first approval; ExpiresAt when what is left of
	// it lapses (zero while nothing is approved and there is no deadline).
	ApprovedAt time.Time `json:"approved_at,omitzero"`
	ExpiresAt  time.Time `json:"expires_at,omitzero"`
	// RunNow is the answer to a when_now decision: "" (none asked or none
	// given), "approved" (it may run outside the work window) or "rejected"
	// (it runs in the window).
	RunNow string `json:"run_now,omitempty"`
	// NowBatches are the batches of released films the owner let run now,
	// when the server is idle (a release answered now_when_idle).
	NowBatches []string `json:"now_batches,omitempty"`
	Waiting    *Waiting `json:"waiting,omitempty"`
}

// Open: the plan may still be approved, changed or cancelled.
func (p Plan) Open() bool {
	switch p.State {
	case StateProposed, StateApproved, StateRunning:
		return true
	}
	return false
}

// perKind: the plan queues each kind of fix in its own batch (test_first or
// untested), and its approvals lapse per item.
func (p Plan) perKind() bool { return p.Mode == ModeTestFirst || p.Mode == ModeUntested }

// noLongerTest: the plan names fixID on an item that is not its kind's test
// (any more). A fix the plan does not name is not judged here.
func (p Plan) noLongerTest(fixID string) bool {
	for _, it := range p.Items {
		if it.FixID == fixID {
			return !it.Test
		}
	}
	return false
}

// testNow: the plan's tests may start outside the work window — the owner
// proposed it and chose "now" for them (an agent's "now" is a when_now
// decision instead).
func (p Plan) testNow() bool { return p.TestWhen == WhenNow && p.CreatedBy.Person() }

// startedBatches is the set of fix batches one of whose fixes has started.
func startedBatches(recs []fixqueue.Record) map[string]bool {
	out := map[string]bool{}
	for _, r := range recs {
		if r.State == fixqueue.StateRunning || !r.StartedAt.IsZero() || !r.LastStart.IsZero() {
			out[r.Batch] = true
		}
	}
	return out
}

// lapseOf is when an open item of a per-kind plan lapses (zero = never): a
// held item and a test never do; a pending item only at the plan's deadline
// (it has no approval to lapse), and a released one waiting for its lossy
// yes not even then; an approved or queued one seven days after
// its own approval click (or at the deadline, if sooner and the click came
// before it: a release clicked after the deadline is a fresh approval), and
// only until a fix of its batch has started — a started kind runs to its end.
func (p Plan) lapseOf(it Item, started map[string]bool) time.Time {
	switch {
	case it.Test || it.State == ItemHeld:
		return time.Time{}
	case it.State == ItemPending && p.releasedBatch(it.Batch):
		return time.Time{} // released, it waits for its own lossy yes: the owner acted already
	case it.State == ItemPending:
		return p.Deadline
	case it.State != ItemApproved && it.State != string(fixqueue.StateQueued):
		return time.Time{}
	case started[it.batchOf(p.ID)]:
		return time.Time{}
	}
	at := it.ApprovedAt.Add(ExpireAfter)
	if it.ApprovedAt.IsZero() {
		at = time.Time{}
	}
	if !p.Deadline.IsZero() && it.ApprovedAt.Before(p.Deadline) && (at.IsZero() || p.Deadline.Before(at)) {
		at = p.Deadline
	}
	return at
}

// itemOpen: the item has not reached an end.
func itemOpen(it Item) bool {
	switch it.State {
	case ItemPending, ItemApproved, ItemHeld, string(fixqueue.StateQueued), string(fixqueue.StateRunning):
		return true
	}
	return false
}

// expiryWith is when what is left of the plan lapses, zero = never. A
// whole-plan plan lapses as a whole (expiry). A per-kind plan follows its
// items: it never lapses while it holds films for a test, has an open test,
// or has an item that does not lapse; otherwise when its last open item
// lapses.
func (p Plan) expiryWith(recs []fixqueue.Record) time.Time {
	if !p.perKind() {
		return p.expiry()
	}
	started := startedBatches(recs)
	var last time.Time
	for _, it := range p.Items {
		if it.openTest() || it.State == ItemHeld {
			return time.Time{}
		}
		if !itemOpen(it) {
			continue
		}
		at := p.lapseOf(it, started)
		if at.IsZero() {
			return time.Time{}
		}
		if at.After(last) {
			last = at
		}
	}
	return last
}

// expiry is when a whole-plan plan's approval lapses: seven days after its
// first approval, or its deadline if sooner. Zero = never.
func (p Plan) expiry() time.Time {
	var at time.Time
	if !p.ApprovedAt.IsZero() {
		at = p.ApprovedAt.Add(ExpireAfter)
	}
	if !p.Deadline.IsZero() && (at.IsZero() || p.Deadline.Before(at)) {
		at = p.Deadline
	}
	return at
}

// ItemHash is the sha256 over the item's source id, the file as analysis
// read it, its remedy and the remedy's parameters (JSON, sorted keys).
func ItemHash(it Item) string {
	params := map[string]any{}
	if it.SubtitleTrack != nil {
		params["subtitle_track"] = it.SubtitleTrack
	}
	b, _ := json.Marshal(map[string]any{ // a map's keys marshal sorted
		"source_id":         it.SourceID,
		"analysed_size":     it.AnalysedSize,
		"analysed_mod_time": it.AnalysedModTime.UTC().Format(time.RFC3339Nano),
		"remedy":            it.Remedy,
		"params":            params,
	})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// PlanHash is the sha256 over the sorted hashes of the plan's items that are
// not stale, its device id and when. A stale item drops out of the hash: an
// approval sent with the hash read before it went stale is refused.
func PlanHash(p Plan) string {
	hs := []string{}
	for _, it := range p.Items {
		if it.State != ItemStale {
			hs = append(hs, it.ItemHash)
		}
	}
	sort.Strings(hs)
	b, _ := json.Marshal(map[string]any{"device_id": p.DeviceID, "when": p.When, "items": hs})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// BuildRequest names the files of a plan: a device by id or name, and either
// a report (all its fixable rows) or source ids (of the device's latest
// report).
type BuildRequest struct {
	Device    string
	ReportID  string
	SourceIDs []string
}

// Candidate is a file a fix may be asked for (the server's rule, shared with
// its direct fix queue): its target, for a lossy remedy what it loses, and
// the server's choice for the file with that fix taken (diagnose.ChooseFix
// over its report row): the fix, its alternative and what else still stops
// direct play.
type Candidate struct {
	Target fixqueue.Target
	Loss   string
	Adds   string // what an additive remedy adds
	Choice diagnose.Choice
}

// alternativeTo is the route a person may take instead of the fix a plan
// item runs: the choice's alternative, the next route for the same problem.
// None when the choice does not recommend a fix: a recommendation that is
// advice rests on another finding, another problem, never an alternative to
// this fix (it is under also).
func alternativeTo(c diagnose.Choice) *diagnose.Route {
	if !recommendsFix(c) || c.Alternative == nil {
		return nil
	}
	alt := *c.Alternative
	return &alt
}

// alsoAfter is what still stops direct play after the fix a plan item runs:
// the choice's also, only when the choice is about that fix (otherwise its
// also may name the very finding the fix removes).
func alsoAfter(c diagnose.Choice) []string {
	if !recommendsFix(c) || len(c.Also) == 0 {
		return nil
	}
	return append([]string{}, c.Also...)
}

// recommendsFix: the choice's recommended route is a fix.
func recommendsFix(c diagnose.Choice) bool {
	switch c.Recommended.Class {
	case diagnose.RouteLossless, diagnose.RouteNeedsAnalysis, diagnose.RouteLossy, diagnose.RouteAdditive:
		return true
	}
	return false
}

// Built is what the server found for a BuildRequest.
type Built struct {
	DeviceID string
	// DeviceName is the device as a person named it ("" = unknown); refusals
	// name it.
	DeviceName string
	ReportID   string
	Candidates []Candidate
	Refused    []fixqueue.Refused
}

// Store keeps plans and decisions (*store.Store in production).
type Store interface {
	CreatePlan(p store.PlanRow) (store.PlanRow, bool, error)
	Plan(id string) (store.PlanRow, error)
	PlanByKey(key string) (store.PlanRow, error)
	Plans(state string, limit, offset int) ([]store.PlanRow, error)
	UpdatePlan(id string, change func(store.PlanRow) (store.PlanRow, error)) (store.PlanRow, error)
	OpenDecision(d store.DecisionRow) (store.DecisionRow, bool, error)
	Decision(id string) (store.DecisionRow, error)
	Decisions(f store.DecisionFilter) ([]store.DecisionRow, error)
	DecisionCount(f store.DecisionFilter) (int, error)
	ResolveDecision(id string, at time.Time, resolve func(store.DecisionRow) (json.RawMessage, error)) (store.DecisionRow, error)
	UpdateOpenDecision(id string, change func(store.DecisionRow) (json.RawMessage, error)) (store.DecisionRow, error)
	FixKind(id string) (store.FixKind, error)
	FixKinds(deviceID string) ([]store.FixKind, error)
	UpsertFixKind(k store.FixKind) (store.FixKind, error)
	ClearFixKind(id string) (store.FixKind, error)
	// Devices: the devices kept, for the device a direct copy counts on.
	Devices() ([]store.Device, error)
}

var _ Store = (*store.Store)(nil)

// Fixer is the fix worker as plans need it (*fixqueue.Worker in production).
type Fixer interface {
	EnqueueBatch(planID, batch string, outsideWindow bool, targets []fixqueue.Target) (fixqueue.EnqueueResult, error)
	AllowOutsideWindow(batch string) (int, error)
	Records() ([]fixqueue.Record, error)
	Status() fixqueue.Status
	CancelPlanFor(planID, why string) (int, error)
	CancelFixesFor(ids []string, why string) (int, error)
	CancelQueuedFixes(ids []string, why string) (int, error)
	ConfirmBy(id, by string) (fixqueue.Record, error) // by: fixqueue.CanaryByOwner
	Reject(id string) (fixqueue.Record, int, error)
	AddComplaint(id string, c fixqueue.Complaint) (fixqueue.Record, error)
	UndoAs(id string, agent bool) (fixqueue.Record, swap.Record, error)
	Requeue(id string) (fixqueue.Record, error)
	PlacementAllows(serverPath, remedy string) (code, why string, err error)
	SourceState(serverPath string) (int64, time.Time, error)
}

var _ Fixer = (*fixqueue.Worker)(nil)

// Config wires a Service.
type Config struct {
	Store Store
	Fixes Fixer
	// Build finds a plan's files and checks them as the direct fix queue
	// does; it returns ErrUnknownDevice or ErrNotFound (no such report).
	Build func(ctx context.Context, req BuildRequest) (Built, error)
	Work  func() (work.Settings, error)
	Now   func() time.Time // nil = time.Now
	NewID func() string    // nil = 12 random hex digits
	Logf  func(format string, args ...any)
	// Audit keeps the server's own records in the audit journal (the shadow
	// tally of each test copy); nil = they are only logged.
	Audit AuditJournal
	// OnOpen is told about each decision once, as it opens — never about one
	// that was open already — with the title of the file a fix's decision is
	// about ("" for a plan's own). It may be called with the plan lock held,
	// so it must not block or call back into the Service; nil = nobody.
	OnOpen func(d Decision, fileTitle string)
	// BoundClients names the player apps bound to a device now (the client
	// name of each bound player the server knows); store.ErrNotFound for an
	// unknown device. What a device remembers about a kind of fix counts only
	// for these apps. Nil = no app is bound anywhere.
	BoundClients func(deviceID string) ([]string, error)
	// Hears says, by player id, whose playback counts for a test on the device
	// now: its bound players or, with none bound, the players of its profile's
	// app that are neither bound elsewhere nor marked not mine. Nil = the apps
	// of BoundClients count.
	Hears func(deviceID string) (func(playerID string) bool, error)
	// YesStands: a person's standing yes covers the device, so the films held
	// behind a test that passed are released with no second question; largest
	// is the biggest of them (one above the nightly limit would block the
	// queue unasked). Like the
	// hooks around it, it is called with the plan lock held and must not call
	// back into the Service. Nil = every release is asked.
	YesStands func(deviceID string, largest int64) bool
	// BindSeen binds a player to a device that has none bound, as a person says
	// a test seen on that player played right. Nil = nothing is bound.
	BindSeen func(deviceID, playerID string) error
	// PlayerSettings names where the player app of a device keeps its own
	// settings (its profile's player_settings): the zero value when the
	// profile names none or the device is unknown. A problem's advice names
	// them first. It may be called with the plan lock held, so it must not
	// call back into the Service. Nil = none known anywhere.
	PlayerSettings func(deviceID string) diagnose.PlayerSettings
	// DefaultMode is the mode of a proposal that names none: "" =
	// ModeTestFirst. ModeWholePlan is the fallback to one first-copy check per
	// plan that the decision record keeps (and older tests use).
	DefaultMode string
	// ScanGated: a test's question (its canary decision) opens only once the
	// server says the media server lists the copy (Service.CopyListed), not
	// when the copy is published. False opens it at publish (older tests).
	ScanGated bool
	// OnAsk is told when a waiting test asks the person again: AskPrompt once
	// its copy is first seen playing on the device, AskReminder once on the
	// reminder day. Same rules as OnOpen; nil = nobody.
	OnAsk func(d Decision, fileTitle, ask string)
	// OnResolve is told about each decision once it is resolved, by whoever
	// and by whichever route (a person's answer, an agent, the server closing
	// it): chat buttons that still ask it are revoked. Same rules as OnOpen;
	// nil = nobody.
	OnResolve func(d Decision)
	// ApproveGate, when it returns an error, refuses every approval
	// (Approve, ApproveLossy and the decisions that run them) before anything
	// changes, with that error: the server refuses fixes while the media
	// server's version is untested. It is called without the plan lock.
	// nil refuses nothing.
	ApproveGate func() error
	// ReplacesOriginals: this version may put a copy in its original's place
	// where the owner chose that for a library. False = the original always
	// stays next to the copy, and the questions say so.
	ReplacesOriginals bool
}

// AuditJournal is the audit journal as plans write to it (*store.Store).
type AuditJournal interface {
	AppendAudit(store.AuditRow) (store.AuditRow, error)
}

// Service runs plans and decisions. Every change of a plan is serialised by
// one lock; the fix worker is called with it held, and never calls back into
// a Service while it holds its own lock (FixFinished takes no lock).
type Service struct {
	cfg Config
	mu  sync.Mutex
	// notes holds the note of a decision being answered (by decision id),
	// so that the action, which closes the decision itself, keeps it.
	notesMu sync.Mutex
	notes   map[string]string
}

// New builds a Service.
func New(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.NewID == nil {
		cfg.NewID = randomID
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &Service{cfg: cfg}
}

func randomID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func toRow(p Plan) (store.PlanRow, error) {
	body, err := json.Marshal(p)
	if err != nil {
		return store.PlanRow{}, err
	}
	return store.PlanRow{ID: p.ID, DeviceID: p.DeviceID, State: p.State, IdempotencyKey: p.IdempotencyKey,
		PlanHash: p.PlanHash, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, Body: body}, nil
}

func fromRow(r store.PlanRow) (Plan, error) {
	var p Plan
	if err := json.Unmarshal(r.Body, &p); err != nil {
		return Plan{}, fmt.Errorf("plans: reading plan %s: %w", r.ID, err)
	}
	p.ID, p.DeviceID, p.State, p.IdempotencyKey, p.PlanHash = r.ID, r.DeviceID, r.State, r.IdempotencyKey, r.PlanHash
	p.CreatedAt, p.UpdatedAt = r.CreatedAt, r.UpdatedAt
	if p.Mode == "" {
		p.Mode = ModeWholePlan // stored before plans had modes
	}
	if p.Items == nil {
		p.Items = []Item{}
	}
	if p.Refused == nil {
		p.Refused = []fixqueue.Refused{}
	}
	return p, nil
}

func (s *Service) load(id string) (Plan, error) {
	row, err := s.cfg.Store.Plan(id)
	if errors.Is(err, store.ErrNotFound) {
		return Plan{}, ErrNotFound
	}
	if err != nil {
		return Plan{}, err
	}
	return fromRow(row)
}

func (s *Service) save(p Plan) (Plan, error) {
	p.UpdatedAt = s.cfg.Now()
	row, err := toRow(p)
	if err != nil {
		return p, err
	}
	got, err := s.cfg.Store.UpdatePlan(p.ID, func(store.PlanRow) (store.PlanRow, error) { return row, nil })
	if err != nil {
		return p, err
	}
	return fromRow(got)
}

// ProposeRequest is a proposal: which files for which device, when, and the
// proposer's idempotency key (the same key names the same plan).
type ProposeRequest struct {
	BuildRequest
	When string
	// Mode is test_first (the default) or untested; whole_plan is the
	// earlier rule, kept for Go callers only. TestWhen is when the tests of a
	// test-first plan run: now (the owner's default; outside the work window
	// only for the owner, an agent's "now" asks the owner) or tonight (an
	// agent's default is its When).
	Mode           string
	TestWhen       string
	Deadline       time.Time
	IdempotencyKey string
	By             Actor
	// DryRun builds the plan exactly as a proposal would — its items, the
	// test film per kind, what is refused and why, what would be approved by
	// the standing rules — and returns it without an id: nothing is stored,
	// no decision opens, nothing is queued or sent, and an idempotency key is
	// not looked up.
	DryRun bool
	// Tests, when set, makes the plan of a person's accepted consent card
	// (firsttests.go): exactly these films test their kinds and are approved by
	// the request itself. SourceIDs then go with ReportID.
	Tests []string
	// Commit, with Tests, runs once every test is queued: it records what the
	// card allows. When it fails nothing stays queued.
	Commit func() error
}

// Propose makes a plan, or returns the plan that already holds the request's
// idempotency key (created false). Its lossless items are approved at once
// when consent, presets and tonight's limit allow it; the rest waits on
// decisions. A test-first plan holds every film of a kind the device has not
// confirmed except one test film; a kind the owner said does not work on the
// device is refused.
func (s *Service) Propose(ctx context.Context, req ProposeRequest) (Plan, bool, error) {
	switch req.When {
	case "":
		req.When = WhenTonight
	case WhenTonight, WhenNow:
	default:
		return Plan{}, false, fmt.Errorf("%w: when must be %s or %s", ErrBadRequest, WhenTonight, WhenNow)
	}
	if req.Mode == "" {
		req.Mode = s.cfg.DefaultMode
	}
	switch req.Mode {
	case "":
		req.Mode = ModeTestFirst
	case ModeTestFirst, ModeUntested, ModeWholePlan:
	default:
		return Plan{}, false, fmt.Errorf("%w: mode must be %s or %s", ErrBadRequest, ModeTestFirst, ModeUntested)
	}
	switch req.TestWhen {
	case "":
		req.TestWhen = req.When
		if req.By.Person() {
			req.TestWhen = WhenNow
		}
	case WhenTonight, WhenNow:
	default:
		return Plan{}, false, fmt.Errorf("%w: test_when must be %s or %s", ErrBadRequest, WhenNow, WhenTonight)
	}
	if req.Mode != ModeTestFirst {
		req.TestWhen = ""
	}
	if utf8.RuneCountInString(req.IdempotencyKey) > 200 {
		return Plan{}, false, fmt.Errorf("%w: an idempotency key is at most 200 characters", ErrBadRequest)
	}
	if len(req.Tests) > 0 {
		if err := s.checkTestsRequest(req); err != nil {
			return Plan{}, false, err
		}
	} else if req.ReportID != "" && len(req.SourceIDs) > 0 {
		return Plan{}, false, fmt.Errorf("%w: name a report or source ids, not both", ErrBadRequest)
	}
	if req.ReportID == "" && len(req.SourceIDs) == 0 {
		return Plan{}, false, fmt.Errorf("%w: name a report or source ids", ErrBadRequest)
	}
	if req.IdempotencyKey != "" && !req.DryRun {
		if p, err := s.byKey(req.IdempotencyKey); err == nil {
			return p, false, nil
		} else if !errors.Is(err, ErrNotFound) {
			return Plan{}, false, err
		}
	}
	built, err := s.cfg.Build(ctx, req.BuildRequest)
	if err != nil {
		return Plan{}, false, err
	}
	now := s.cfg.Now()
	id := ""
	if !req.DryRun {
		id = s.cfg.NewID()
	}
	// What other plans hold and what the device remembers about each kind are
	// read under the plan lock the answers take ("Don't offer", "Played
	// right"), so a kind refused a moment earlier is never queued by a
	// proposal that started before the refusal, and two proposals do not both
	// take the same film.
	s.mu.Lock()
	defer s.mu.Unlock()
	p := Plan{ID: id, DeviceID: built.DeviceID, ReportID: built.ReportID, CreatedBy: req.By,
		IdempotencyKey: req.IdempotencyKey, When: req.When, Mode: req.Mode, TestWhen: req.TestWhen,
		Deadline: req.Deadline, State: StateProposed, Items: []Item{},
		Refused: append([]fixqueue.Refused{}, built.Refused...), CreatedAt: now, UpdatedAt: now}
	taken, err := s.taken()
	if err != nil {
		return Plan{}, false, err
	}
	named := len(req.SourceIDs) > 0
	for _, c := range built.Candidates {
		t := c.Target
		// A film another fix or another open plan already covers is not
		// offered again: counted nowhere in a report-wide plan, refused with
		// its reason when it was named.
		if why, ok := taken[t.SourceID]; ok {
			if named {
				p.Refused = append(p.Refused, fixqueue.Refused{SourceID: t.SourceID, Title: t.Title,
					Code: why.code, Reason: why.reason})
			}
			continue
		}
		it := Item{SourceID: t.SourceID, ItemID: t.ItemID, Title: t.Title, Remedy: t.Remedy,
			ActionClass: ClassLossless, Size: t.AnalysedSize, State: ItemPending, Kind: t.Kind,
			ServerPath: t.ServerPath, AnalysedSize: t.AnalysedSize, AnalysedModTime: t.AnalysedModTime, SubtitleTrack: t.SubtitleTrack,
			Grouping: t.Grouping, Alternative: alternativeTo(c.Choice), Also: alsoAfter(c.Choice)}
		switch {
		case fixqueue.Lossy(t.Remedy):
			it.ActionClass, it.Loss = ClassLossy, c.Loss
		case fixqueue.Additive(t.Remedy):
			it.ActionClass, it.Adds = ClassAdditive, c.Adds
		}
		it.ItemHash = ItemHash(it)
		p.Items = append(p.Items, it)
	}
	if p.perKind() {
		if err := s.sortKinds(&p, built.DeviceName, req.Tests); err != nil {
			return Plan{}, false, err
		}
	}
	if len(req.Tests) > 0 {
		if err := s.approveTests(&p, req.Tests, req.By); err != nil {
			return Plan{}, false, err
		}
	}
	p.PlanHash = PlanHash(p)
	// An agent's "fix everything without a test" waits for the owner: it
	// skips the check a person would otherwise make on the device.
	if len(req.Tests) == 0 && s.autoApproves(p) && (p.Mode != ModeUntested || req.By.Person()) {
		for i := range p.Items {
			if it := &p.Items[i]; !it.needsApproval() && it.State == ItemPending {
				it.State, it.ApprovedAt, it.ApprovedBy = ItemApproved, now, RoleServer
			}
		}
		p.ApprovedAt = now
	}
	p.ExpiresAt = p.expiryWith(nil)
	if req.DryRun {
		p.IdempotencyKey = ""
		return p, false, nil
	}

	row, err := toRow(p)
	if err != nil {
		return Plan{}, false, err
	}
	got, created, err := s.cfg.Store.CreatePlan(row)
	if err != nil {
		return Plan{}, false, err
	}
	if !created { // another request with the same key won the race
		old, err := fromRow(got)
		if err != nil {
			return Plan{}, false, err
		}
		old, err = s.advance(old, nil)
		return old, false, err
	}
	p, err = s.advance(p, nil)
	if len(req.Tests) > 0 {
		p, err = s.commitTests(p, req, err)
		return p, err == nil, err
	}
	if err != nil {
		return p, true, err
	}
	// Asked only of a plan that still has work to run: a plan that ended at
	// once (everything refused) opens no question and sends no link.
	if s.asksNow(p) && p.Open() && !s.windowOpen() {
		s.openDecision(KindWhenNow, p.ID, "", "", "This plan asks to run now, outside the work window.")
		p, err = s.advance(p, nil)
	}
	return p, true, err
}

// asksNow: the plan asks to run outside the work window and a person must
// say yes — its when is now, or an agent asked for its tests now.
func (s *Service) asksNow(p Plan) bool {
	if p.When == WhenNow {
		return true
	}
	if p.TestWhen != WhenNow || p.testNow() {
		return false
	}
	for _, it := range p.Items {
		if it.Test {
			return true
		}
	}
	return false
}

// sortKinds sorts a per-kind plan's items by kind of fix (its recipe) as the
// device remembers it: a kind the owner said does not work there is refused;
// a confirmed kind, and every kind of an untested plan, queues in its own
// batch with no first-copy check; any other kind of a test-first plan gets
// one test film (typical, then quickest) in its own batch, and its other
// films are held. With tests (an accepted consent card) the film that tests a
// kind is the one named there, and a kind with none is left out of the plan.
func (s *Service) sortKinds(p *Plan, deviceName string, tests []string) error {
	if deviceName == "" {
		deviceName = "this device"
	}
	var order []fix.Recipe
	byKind := map[fix.Recipe][]int{}
	for i := range p.Items {
		r := fixqueue.RecipeOf(p.Items[i].Remedy)
		p.Items[i].Recipe = string(r)
		if _, ok := byKind[r]; !ok {
			order = append(order, r)
		}
		byKind[r] = append(byKind[r], i)
	}
	drop := map[int]bool{}
	for _, r := range order {
		idx := byKind[r]
		st, err := s.KindStatus(p.DeviceID, r)
		if err != nil {
			return err
		}
		batch := KindBatch(p.ID, r)
		switch {
		case st.State == KindDoesNotWork:
			for _, i := range idx {
				it := p.Items[i]
				p.Refused = append(p.Refused, fixqueue.Refused{SourceID: it.SourceID, Title: it.Title, Code: RefuseDoesNotWork,
					Reason: fmt.Sprintf("this fix does not work on %s (%s); clear it under Devices to offer it again", deviceName, st.Name)})
				drop[i] = true
			}
		case len(tests) > 0 && (st.State == KindConfirmed || !slices.ContainsFunc(idx, func(i int) bool { return slices.Contains(tests, p.Items[i].SourceID) })):
			for _, i := range idx {
				drop[i] = true
			}
		case p.Mode == ModeUntested || st.State == KindConfirmed:
			for _, i := range idx {
				p.Items[i].Batch, p.Items[i].NoCanary = batch, true
			}
		default:
			test := testItem(p.Items, idx)
			for _, i := range idx {
				if len(tests) > 0 && slices.Contains(tests, p.Items[i].SourceID) || len(tests) == 0 && i == test {
					p.Items[i].Test, p.Items[i].Batch = true, batch
				} else {
					p.Items[i].State = ItemHeld
				}
			}
		}
	}
	if len(drop) > 0 {
		kept := p.Items[:0]
		for i, it := range p.Items {
			if !drop[i] {
				kept = append(kept, it)
			}
		}
		p.Items = kept
	}
	return nil
}

// testItem picks the film that tests a kind among the items at idx: typical
// of the kind — its most common remedy (a lossless one on a tie) — then
// quickest, the smallest analysed size (source id on a tie).
func testItem(items []Item, idx []int) int {
	count := map[string]int{}
	for _, i := range idx {
		count[items[i].Remedy]++
	}
	best := ""
	for rem, n := range count {
		switch {
		case best == "", n > count[best]:
			best = rem
		case n == count[best]:
			if l, b := fixqueue.NeedsApproval(rem), fixqueue.NeedsApproval(best); l != b {
				if !l {
					best = rem
				}
			} else if rem < best {
				best = rem
			}
		}
	}
	pick := -1
	for _, i := range idx {
		it := items[i]
		if it.Remedy != best {
			continue
		}
		if pick < 0 || it.AnalysedSize < items[pick].AnalysedSize ||
			(it.AnalysedSize == items[pick].AnalysedSize && it.SourceID < items[pick].SourceID) {
			pick = i
		}
	}
	return pick
}

func (s *Service) byKey(key string) (Plan, error) {
	row, err := s.cfg.Store.PlanByKey(key)
	if errors.Is(err, store.ErrNotFound) {
		return Plan{}, ErrNotFound
	}
	if err != nil {
		return Plan{}, err
	}
	p, err := fromRow(row)
	if err != nil {
		return Plan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.advance(p, nil)
}

// autoApproves: the server approves the plan's items that lose nothing itself
// only when the lossless consent is given, every such item's library preset
// writes a copy next to it (and, for an added audio track, the library is
// approved for it), and all of them fit tonight's nightly limit with what has
// run and is queued already. Lossy items are never approved here.
func (s *Service) autoApproves(p Plan) bool {
	var bytes int64
	n := 0
	for _, it := range p.Items {
		if it.needsApproval() || it.State != ItemPending || it.awaitsLibrary() {
			continue // a held film is approved by its own release, later
		}
		code, _, err := s.cfg.Fixes.PlacementAllows(it.ServerPath, it.Remedy)
		if err != nil || code != "" {
			return false
		}
		bytes += it.Size
		n++
	}
	if n == 0 || s.cfg.Work == nil {
		return false
	}
	ws, err := s.cfg.Work()
	if err != nil || !ws.LosslessConsent.Granted {
		return false
	}
	if lim := ws.NightlyLimitBytes; lim > 0 {
		recs, err := s.cfg.Fixes.Records()
		if err != nil {
			return false
		}
		used := s.cfg.Fixes.Status().TonightBytes
		for _, r := range recs {
			if r.State == fixqueue.StateQueued {
				used += fixqueue.NightlyBytes(r.Remedy, r.AnalysedSize)
			}
		}
		if used+bytes > lim {
			return false
		}
	}
	return true
}

func (s *Service) windowOpen() bool {
	if s.cfg.Work == nil {
		return false
	}
	ws, err := s.cfg.Work()
	if err != nil {
		return false
	}
	open, _, _ := work.Open(s.cfg.Now(), ws)
	return open
}

// Get returns one plan, brought up to date with its fixes (and expired, if
// its approval lapsed).
func (s *Service) Get(id string) (Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.load(id)
	if err != nil {
		return Plan{}, err
	}
	return s.advance(p, nil)
}

// takenWhy says why a film is not offered by a new plan.
type takenWhy struct{ code, reason string }

// Codes of a film a new plan leaves out.
const (
	RefuseInAnotherPlan = "in_another_plan"
)

// taken (the caller holds s.mu) is every film a new plan must leave out: one with a queued, running
// or finished fix, and one an open plan still holds (waiting for approval,
// for its test, or queued).
func (s *Service) taken() (map[string]takenWhy, error) {
	out := map[string]takenWhy{}
	if s.cfg.Fixes != nil {
		recs, err := s.cfg.Fixes.Records()
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			switch r.State {
			case fixqueue.StateQueued, fixqueue.StateRunning:
				out[r.SourceID] = takenWhy{fixqueue.AlreadyQueuedCode, "another fix of this file is queued or running"}
			case fixqueue.StateDone:
				if _, ok := out[r.SourceID]; !ok {
					out[r.SourceID] = takenWhy{fixqueue.AlreadyFixedCode, "this file was fixed already"}
				}
			}
		}
	}
	// List brings each plan up to date first: an approval or deadline that
	// lapsed since the plan was last read frees its films here too.
	open, err := s.listLocked("", 0, 0)
	if err != nil {
		return nil, err
	}
	for _, p := range open {
		if !p.Open() {
			continue
		}
		for _, it := range p.Items {
			switch it.State {
			case ItemPending, ItemApproved, ItemHeld:
				if _, ok := out[it.SourceID]; !ok {
					out[it.SourceID] = takenWhy{RefuseInAnotherPlan, "another open plan holds this file"}
				}
			}
		}
	}
	return out, nil
}

// List returns plans newest first (state "" = all), each brought up to date.
func (s *Service) List(state string, limit, offset int) ([]Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked(state, limit, offset)
}

// listLocked is List for a caller that holds s.mu.
func (s *Service) listLocked(state string, limit, offset int) ([]Plan, error) {
	// A plan's state moves on when it is read (fixes finish, approvals
	// lapse), so the stored state column may be behind: bring every plan up to
	// date first, then filter and page.
	rows, err := s.cfg.Store.Plans("", 0, 0)
	if err != nil {
		return nil, err
	}
	out := []Plan{}
	skipped := 0
	for _, r := range rows {
		p, err := fromRow(r)
		if err != nil {
			return nil, err
		}
		if !p.Open() && state != "" && p.State != state {
			continue // an ended plan keeps its state; no need to bring it up to date
		}
		if p, err = s.advance(p, nil); err != nil {
			return nil, err
		}
		if state != "" && p.State != state {
			continue
		}
		if skipped < offset {
			skipped++
			continue
		}
		out = append(out, p)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out, nil
}

// closeAs names how advance resolves the plan's own decisions whose question
// went away: by kind, the resolution and who gave it. A kind not named is
// closed by the server as ResolutionClosed.
type closeAs map[string]struct {
	resolution string
	by         Actor
}

// advance brings a plan up to date and saves it if anything changed: item
// states from their fixes, expiry, approved items queued, the plan's own
// decisions opened or closed, its state and waiting reason. The caller
// holds s.mu.
func (s *Service) advance(p Plan, how closeAs) (Plan, error) {
	// Compare with what is stored, not with p: the caller may have changed
	// p already (a cancel, a rejection), and that change must be saved.
	before, _ := json.Marshal(p)
	if stored, err := s.load(p.ID); err == nil {
		before, _ = json.Marshal(stored)
	}
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		return p, err
	}
	s.syncItems(&p, recs)
	now := s.cfg.Now()
	p.State = state(p)
	if p.Open() && p.perKind() {
		if recs, err = s.lapseItems(&p, recs, now); err != nil {
			return p, err
		}
	} else if p.Open() {
		if exp := p.expiry(); !exp.IsZero() && !now.Before(exp) {
			if err := s.end(&p, StateExpired, ItemExpired, fixqueue.ExpiredReason); err != nil {
				return p, err
			}
		}
	}
	if p.Open() {
		s.admitAdded(&p)
		if err := s.enqueue(&p, recs); err != nil {
			return p, err
		}
		if recs, err = s.cfg.Fixes.Records(); err != nil {
			return p, err
		}
		s.syncItems(&p, recs)
		p.State = state(p)
	}
	s.settleDecisions(p, how)
	p.ExpiresAt, p.Waiting = p.expiryWith(recs), s.waiting(p)
	p.PlanHash = PlanHash(p)
	after, _ := json.Marshal(p)
	if string(before) == string(after) {
		return p, nil
	}
	return s.save(p)
}

// lapseItems lapses the open items of a per-kind plan whose approval lapsed
// (lapseOf): a waiting or approved one expires, a queued one's fix is
// cancelled as expired. It returns the fix records as they are after. The
// caller holds s.mu.
func (s *Service) lapseItems(p *Plan, recs []fixqueue.Record, now time.Time) ([]fixqueue.Record, error) {
	started := startedBatches(recs)
	var cancel []string
	for i := range p.Items {
		it := &p.Items[i]
		at := p.lapseOf(*it, started)
		if at.IsZero() || now.Before(at) {
			continue
		}
		switch it.State {
		case ItemPending, ItemApproved:
			it.State, it.Reason = ItemExpired, fixqueue.ExpiredReason
		case string(fixqueue.StateQueued):
			cancel = append(cancel, it.FixID)
		}
	}
	if len(cancel) == 0 {
		return recs, nil
	}
	if _, err := s.cfg.Fixes.CancelFixesFor(cancel, fixqueue.ExpiredReason); err != nil {
		return recs, err
	}
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		return recs, err
	}
	s.syncItems(p, recs)
	p.State = state(*p)
	return recs, nil
}

// syncItems takes the state of each queued item from its fix. A fix the
// worker refused because its file changed makes the item stale. A fix of
// the plan the item does not name yet (a crash between queueing and saving
// the plan) is linked by its source id; a cancelled one never is (a test
// film swapped back to held keeps none).
func (s *Service) syncItems(p *Plan, recs []fixqueue.Record) {
	byID, bySource := map[string]fixqueue.Record{}, map[string]fixqueue.Record{}
	for _, r := range recs {
		byID[r.ID] = r
		if r.PlanID == p.ID && r.State != fixqueue.StateCancelled {
			bySource[r.SourceID] = r // queue order: the latest wins
		}
	}
	for i := range p.Items {
		it := &p.Items[i]
		if it.FixID == "" {
			if r, ok := bySource[it.SourceID]; ok && (it.State == ItemApproved || it.State == ItemPending) {
				it.FixID = r.ID
			}
		}
		r, ok := byID[it.FixID]
		if it.FixID == "" || !ok {
			continue
		}
		if r.Canary {
			it.CanaryState = r.CanaryStatus()
		}
		switch {
		case r.SourceChanged():
			it.State, it.Reason = ItemStale, r.Reason
		case r.State == fixqueue.StateFailed:
			it.State, it.Reason = string(r.State), r.Error
		default:
			it.State, it.Reason = string(r.State), r.Reason
		}
	}
}

// state is the plan's state from its items; a plan that ended stays ended.
func state(p Plan) string {
	if !p.Open() && p.State != "" {
		return p.State
	}
	// A held film keeps the plan open as a waiting one does: it waits for the
	// test of its kind.
	waiting, approved, active, started, cancelled, expired, rejected := 0, 0, 0, 0, 0, 0, 0
	for _, it := range p.Items {
		switch it.State {
		case ItemPending, ItemHeld:
			waiting++
		case ItemApproved:
			approved++
		case string(fixqueue.StateQueued):
			active++
		case string(fixqueue.StateRunning):
			active++
			started++
		case string(fixqueue.StateCancelled):
			if it.Reason == fixqueue.ExpiredReason {
				expired++ // the worker found its approval lapsed
			} else {
				cancelled++
			}
		case ItemExpired:
			expired++
		case ItemRejected:
			rejected++
		case string(fixqueue.StateFailed):
			if it.Reason == fixqueue.StoppedByPerson {
				cancelled++ // a person's Stop ended it, as it cancelled the rest
			} else if it.FixID != "" {
				started++
			}
		case ItemStale:
		default: // done, failed, refused, undone: a fix ran or was looked at
			if it.FixID != "" {
				started++
			}
		}
	}
	switch {
	case waiting == 0 && approved == 0 && active == 0 && cancelled > 0:
		// Its rest was cancelled (the global Stop, a failed canary): the
		// plan did not finish its work.
		return StateCancelled
	case waiting == 0 && approved == 0 && active == 0 && expired > 0:
		return StateExpired
	case waiting == 0 && approved == 0 && active == 0 && started == 0 && rejected > 0:
		return StateRejected // nothing ran: the person said no to all of it
	case waiting == 0 && approved == 0 && active == 0:
		return StateDone
	case started > 0:
		return StateRunning
	case approved > 0 || active > 0:
		return StateApproved
	}
	return StateProposed
}

// enqueue queues the plan's approved items, each in its batch: the plan's
// id for a whole-plan plan, its kind's batch otherwise. A per-kind item
// carries its own lapse, which holds only until its batch has started. The
// caller holds s.mu.
func (s *Service) enqueue(p *Plan, recs []fixqueue.Record) error {
	var batches []string
	targets := map[string][]fixqueue.Target{}
	tests := map[string]bool{}
	idx := map[string]int{}
	exp := p.expiry()
	started := startedBatches(recs)
	for i, it := range p.Items {
		if it.State != ItemApproved {
			continue
		}
		b := it.batchOf(p.ID)
		if _, ok := targets[b]; !ok {
			batches = append(batches, b)
		}
		idx[it.SourceID] = i
		t := fixqueue.Target{SourceID: it.SourceID, ItemID: it.ItemID, Title: it.Title,
			Kind: it.Kind, ServerPath: it.ServerPath, Remedy: it.Remedy, AnalysedSize: it.AnalysedSize,
			AnalysedModTime: it.AnalysedModTime, SubtitleTrack: it.SubtitleTrack, Approval: it.Approval, Grouping: it.Grouping, ExpiresAt: exp}
		if p.perKind() {
			t.ExpiresAt, t.NoCanary, t.LapseUntilStart = p.lapseOf(it, started), it.NoCanary, true
		}
		targets[b] = append(targets[b], t)
		tests[b] = tests[b] || it.Test
	}
	for _, b := range batches {
		outside := p.runNowCovers(b, tests[b]) || (tests[b] && p.testNow()) || slices.Contains(p.NowBatches, b)
		if err := s.enqueueBatch(p, b, outside, targets[b], idx); err != nil {
			return err
		}
	}
	return nil
}

// enqueueBatch queues one batch's targets and records what became of each
// item. A batch whose test failed takes nothing more: its items are
// cancelled. The caller holds s.mu.
func (s *Service) enqueueBatch(p *Plan, batch string, outside bool, targets []fixqueue.Target, idx map[string]int) error {
	res, err := s.cfg.Fixes.EnqueueBatch(p.ID, batch, outside, targets)
	if errors.Is(err, fixqueue.ErrBatchEnded) {
		for _, t := range targets {
			p.Items[idx[t.SourceID]].State = string(fixqueue.StateCancelled)
			p.Items[idx[t.SourceID]].Reason = "the test of this kind did not pass"
		}
		return nil
	}
	if err != nil {
		return err
	}
	for src, id := range res.FixIDs {
		p.Items[idx[src]].State, p.Items[idx[src]].FixID = string(fixqueue.StateQueued), id
	}
	for src, code := range res.Skipped {
		why := "another fix of this file is queued or running"
		if code == fixqueue.AlreadyFixedCode {
			why = "this file was fixed already"
		}
		p.Items[idx[src]].State, p.Items[idx[src]].Reason = string(fixqueue.StateRefused), why
	}
	for _, r := range res.Refused {
		if i, ok := idx[r.SourceID]; ok {
			p.Items[i].State, p.Items[i].Reason = string(fixqueue.StateRefused), r.Reason
		}
	}
	return nil
}

// end ends an open plan: its queued fixes are cancelled (a running one
// finishes), its waiting and approved items take itemState, and the plan
// takes planState. The caller holds s.mu.
func (s *Service) end(p *Plan, planState, itemState, why string) error {
	if _, err := s.cfg.Fixes.CancelPlanFor(p.ID, why); err != nil {
		return err
	}
	recs, err := s.cfg.Fixes.Records()
	if err != nil {
		return err
	}
	for i := range p.Items {
		if st := p.Items[i].State; st == ItemPending || st == ItemApproved || st == ItemHeld {
			p.Items[i].State, p.Items[i].Reason = itemState, why
		}
	}
	s.syncItems(p, recs)
	p.State = planState
	return nil
}

func (s *Service) waiting(p Plan) *Waiting {
	if !p.Open() {
		return nil
	}
	if s.asksNow(p) && p.RunNow == "" && s.hasOpen(KindWhenNow, p.ID, "") {
		detail := "the plan asks to run now, outside the work window; a person decides"
		if p.When != WhenNow {
			detail = "the plan asks to run its tests now, outside the work window; a person decides"
		}
		return &Waiting{Reason: fixqueue.WaitWhenNow, Detail: detail}
	}
	held, library := 0, ""
	for _, it := range p.Items {
		switch {
		case it.awaitsLibrary():
			library = it.Reason
		case it.waits():
			return &Waiting{Reason: WaitDecision, Detail: "items of this plan wait for a decision"}
		case it.State == ItemHeld:
			held++
		}
	}
	if library != "" {
		return &Waiting{Reason: WaitLibrary, Detail: library}
	}
	if held > 0 {
		return &Waiting{Reason: WaitTest, Detail: words.Count(held, "film waits", "films wait") + " for the test of their kind"}
	}
	return nil
}

// batchIDs are the fix batches the plan's items use, in item order.
func (p Plan) batchIDs() []string {
	seen := map[string]bool{}
	var out []string
	for _, it := range p.Items {
		if b := it.batchOf(p.ID); !seen[b] && it.State != ItemHeld {
			seen[b] = true
			out = append(out, b)
		}
	}
	return out
}

// checkOpen loads an open plan whose hash is planHash.
func (s *Service) checkOpen(id, planHash string) (Plan, error) {
	p, err := s.load(id)
	if err != nil {
		return Plan{}, err
	}
	if p, err = s.advance(p, nil); err != nil {
		return Plan{}, err
	}
	if !p.Open() {
		return p, fmt.Errorf("%w: it is %s", ErrPlanNotOpen, p.State)
	}
	if planHash != p.PlanHash {
		return p, &ChangedError{Plan: p}
	}
	return p, nil
}

// Approve approves the plan's waiting items (with losslessOnly, all but the
// lossy ones) and queues them; an added audio track whose library is not
// approved for it keeps waiting for that. planHash must be the plan's
// current hash.
// Every item's file is checked first: one that changed makes the item stale,
// nothing is approved, and the error is a *ChangedError naming the stale
// items. The route lets only the owner call it.
func (s *Service) Approve(id, planHash string, losslessOnly bool, by Actor, note string) (Plan, error) {
	if err := s.approveGate(); err != nil {
		return Plan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	how := closeAs{KindPlan: {ResolutionApprove, by}, KindLossy: {ResolutionApprove, by}}
	if losslessOnly {
		how = closeAs{KindPlan: {ResolutionLosslessOnly, by}}
	}
	return s.approve(id, planHash, func(it Item) bool { return !losslessOnly || !it.needsApproval() }, by, note, how)
}

// ApproveLossy approves the plan's waiting items that need a person's
// approval of each file: the lossy ones. An agent may do it only while the
// owner's agent_may_approve_lossy switch is on, and never on an untested
// plan: "fix everything without a test" skips the check a person would make
// on the device, so only the owner lets it run (ErrOwnerOnly).
func (s *Service) ApproveLossy(id, planHash string, by Actor, note string) (Plan, error) {
	if err := s.approveGate(); err != nil {
		return Plan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !by.Person() {
		if p, err := s.load(id); err == nil && p.Mode == ModeUntested {
			return p, fmt.Errorf("%w: an untested plan runs only by the owner's approval", ErrOwnerOnly)
		}
		if s.cfg.Work == nil {
			return Plan{}, ErrAgentSwitchOff
		}
		ws, err := s.cfg.Work()
		if err != nil {
			return Plan{}, err
		}
		if !ws.AgentMayApproveLossy {
			return Plan{}, ErrAgentSwitchOff
		}
	}
	return s.approve(id, planHash, Item.needsApproval, by, note, closeAs{KindLossy: {ResolutionApprove, by}})
}

// approveGate is Config.ApproveGate's answer; nil without one.
func (s *Service) approveGate() error {
	if s.cfg.ApproveGate == nil {
		return nil
	}
	return s.cfg.ApproveGate()
}

func (s *Service) approve(id, planHash string, which func(Item) bool, by Actor, note string, how closeAs) (Plan, error) {
	if utf8.RuneCountInString(note) > 500 {
		return Plan{}, fmt.Errorf("%w: a note is at most 500 characters", ErrBadRequest)
	}
	p, err := s.checkOpen(id, planHash)
	if err != nil {
		return p, err
	}
	var stale []Item
	for i := range p.Items {
		it := &p.Items[i]
		if !it.waits() || it.awaitsLibrary() || !which(*it) {
			continue
		}
		size, mod, err := s.cfg.Fixes.SourceState(it.ServerPath)
		switch {
		case err != nil:
			it.State, it.Reason = ItemStale, "the file cannot be read now: "+err.Error()
		case size != it.AnalysedSize || !mod.Equal(it.AnalysedModTime):
			it.State, it.Reason = ItemStale, "the file changed since file analysis read it; analyse it again and propose a new plan"
		default:
			continue
		}
		stale = append(stale, *it)
	}
	if len(stale) > 0 {
		p, err := s.advance(p, nil)
		if err != nil {
			return p, err
		}
		return p, &ChangedError{Plan: p, Stale: stale}
	}
	now := s.cfg.Now()
	for i := range p.Items {
		it := &p.Items[i]
		if !it.waits() || it.awaitsLibrary() || !which(*it) {
			continue
		}
		it.State, it.ApprovedAt, it.ApprovedBy = ItemApproved, now, by.Role
		if it.needsApproval() {
			it.Approval = &fixqueue.Approval{At: now, Loss: it.Loss, Client: by.Client, Note: note}
		}
	}
	if p.ApprovedAt.IsZero() {
		p.ApprovedAt = now
	}
	return s.advance(p, how)
}

// Reject rejects an open plan: its waiting items are rejected and anything
// it queued is cancelled (a running fix finishes). Owner only (the route).
func (s *Service) Reject(id string, by Actor) (Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stop(id, StateRejected, ItemRejected, "its plan was rejected", closeAs{KindPlan: {ResolutionReject, by}})
}

// StopAll ends every open plan as cancelled after a person's global Stop:
// waiting and approved items are cancelled and the plans' approval decisions
// close.
func (s *Service) StopAll(by Actor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.cfg.Store.Plans("", 0, 0)
	if err != nil {
		return err
	}
	for _, r := range rows {
		p, err := fromRow(r)
		if err != nil {
			return err
		}
		if !p.Open() {
			continue
		}
		if err := s.end(&p, StateCancelled, string(fixqueue.StateCancelled), fixqueue.StoppedByPerson); err != nil {
			return err
		}
		if _, err := s.advance(p, nil); err != nil {
			return err
		}
	}
	return nil
}

// Cancel cancels an open plan: its queued fixes become cancelled, the one
// running (if any) finishes, and its waiting items are cancelled.
func (s *Service) Cancel(id string, by Actor) (Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stop(id, StateCancelled, string(fixqueue.StateCancelled), "its plan was cancelled", nil)
}

// RollBack ends a plan as RolledBack.
func (s *Service) RollBack(id string) (Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stop(id, StateCancelled, string(fixqueue.StateCancelled), RolledBack, nil)
}

func (s *Service) stop(id, planState, itemState, why string, how closeAs) (Plan, error) {
	p, err := s.load(id)
	if err != nil {
		return Plan{}, err
	}
	if p, err = s.advance(p, nil); err != nil {
		return p, err
	}
	if !p.Open() {
		return p, fmt.Errorf("%w: it is %s", ErrPlanNotOpen, p.State)
	}
	if err := s.end(&p, planState, itemState, why); err != nil {
		return p, err
	}
	return s.advance(p, how)
}

// rejectLossy rejects the plan's waiting lossy items (the lossy decision's
// reject). The caller holds s.mu.
func (s *Service) rejectLossy(id string, by Actor) (Plan, error) {
	p, err := s.load(id)
	if err != nil {
		return Plan{}, err
	}
	if !p.Open() {
		return p, fmt.Errorf("%w: it is %s", ErrPlanNotOpen, p.State)
	}
	for i := range p.Items {
		if it := &p.Items[i]; it.waits() && it.needsApproval() {
			it.State, it.Reason = ItemRejected, "the loss was not approved"
		}
	}
	return s.advance(p, closeAs{KindLossy: {ResolutionReject, by}})
}

// SwapTest makes another held film of the same kind its kind's test (the
// owner's choice; the route lets only the owner call it). The test it
// replaces must not have started: it goes back to held, and its queued fix,
// if any, is cancelled. A test that ended without a copy (rejected, stale,
// refused, cancelled, expired, or failed: the tools could not make it) may be
// replaced too and keeps its end. The new test inherits the old one's
// approval (a failed one's included) when it is lossless; a lossy one waits
// for its own yes. Its file is checked first, as at an approval.
func (s *Service) SwapTest(planID, sourceID string, by Actor) (Plan, error) {
	if !by.Person() {
		return Plan{}, ErrOwnerOnly
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.load(planID)
	if err != nil {
		return Plan{}, err
	}
	if p, err = s.advance(p, nil); err != nil {
		return p, err
	}
	if !p.Open() {
		return p, fmt.Errorf("%w: it is %s", ErrPlanNotOpen, p.State)
	}
	if !p.perKind() {
		// An untested plan has a test only after "test another" (a problem
		// was reported with a kind); a whole-plan plan never has one.
		return p, fmt.Errorf("%w: only a plan by kind of fix has test films", ErrBadRequest)
	}
	ni := -1
	for i, it := range p.Items {
		if it.SourceID == sourceID {
			ni = i
		}
	}
	if ni < 0 {
		return p, fmt.Errorf("%w: no file %s in this plan", ErrNotFound, sourceID)
	}
	if p.Items[ni].State != ItemHeld {
		return p, fmt.Errorf("%w: only a film that waits for the test of its kind can become its test", ErrBadRequest)
	}
	// The kind's open test, else one that ended without a copy, else any:
	// an earlier test that failed keeps Test, and items keep proposal order,
	// so the position in the list says nothing about which test is current.
	oi, rank := -1, 0
	for i, it := range p.Items {
		if !it.Test || it.Recipe != p.Items[ni].Recipe {
			continue
		}
		r := 1
		if it.openTest() {
			r = 3
		} else if endedWithoutCopy(it) {
			r = 2
		}
		if r > rank {
			oi, rank = i, r
		}
	}
	if oi < 0 {
		return p, fmt.Errorf("%w: this kind has no test to replace", ErrBadRequest)
	}
	old := p.Items[oi]
	unstarted := old.unstartedTest()
	if !endedWithoutCopy(old) {
		if !unstarted {
			return p, fmt.Errorf("%w: the test film of this kind has started already", ErrBadRequest)
		}
	}
	nw := &p.Items[ni]
	size, mod, err := s.cfg.Fixes.SourceState(nw.ServerPath)
	switch {
	case err != nil:
		nw.State, nw.Reason = ItemStale, "the file cannot be read now: "+err.Error()
	case size != nw.AnalysedSize || !mod.Equal(nw.AnalysedModTime):
		nw.State, nw.Reason = ItemStale, "the file changed since file analysis read it; analyse it again and propose a new plan"
	}
	if nw.State == ItemStale {
		stale := *nw
		p, err := s.advance(p, nil)
		if err != nil {
			return p, err
		}
		return p, &ChangedError{Plan: p, Stale: []Item{stale}}
	}
	if old.State == string(fixqueue.StateQueued) && old.FixID != "" {
		// The worker may start the old test between the plan's read and
		// this cancel: then nothing was cancelled, and the started test
		// keeps its place.
		n, err := s.cfg.Fixes.CancelQueuedFixes([]string{old.FixID}, "another film became the test of its kind")
		if err != nil {
			return p, err
		}
		if n == 0 {
			if p, err = s.advance(p, nil); err != nil {
				return p, err
			}
			return p, fmt.Errorf("%w: the test film of this kind has started already", ErrBadRequest)
		}
	}
	// A failed test ran under its approval and made no copy: the new one
	// takes its place under the same approval.
	approvedBefore := old.State == ItemApproved || old.State == string(fixqueue.StateQueued) ||
		old.State == string(fixqueue.StateFailed)
	// The new test takes the old one's batch (a second test of a kind has
	// its own, fresh batch: the first one's may have ended). A failed test's
	// batch is not shared: its film must never run beside the new test.
	batch := old.Batch
	if batch == "" {
		batch = KindBatch(p.ID, fix.Recipe(nw.Recipe))
	}
	if old.State == string(fixqueue.StateFailed) {
		batch = s.freshBatch(p, KindBatch(p.ID, fix.Recipe(nw.Recipe)))
		// Its error card has nothing left to retry: the kind has another test.
		s.closeDecisions(KindError, "", old.FixID, ResolutionClosed, server, "another film became the test of its kind")
	}
	nw.Test, nw.Batch, nw.NoCanary, nw.Reason = true, batch, false, ""
	nw.State = ItemPending
	if approvedBefore && !nw.needsApproval() && !s.waitsForLibrary(nw) {
		nw.State, nw.ApprovedAt, nw.ApprovedBy = ItemApproved, s.cfg.Now(), by.Role
	}
	o := &p.Items[oi]
	o.Test = false
	if unstarted {
		o.State, o.FixID, o.Reason, o.Batch, o.CanaryState = ItemHeld, "", "", "", ""
		o.ApprovedAt, o.ApprovedBy, o.Approval = time.Time{}, "", nil
	}
	return s.advance(p, nil)
}

const (
	runNowApproved = "approved"
	runNowRejected = "rejected"
)

// releaseSuffix ends the batch of a kind's films a release let go (KindBatch
// + releaseSuffix, or + releaseSuffix-2, …): their own click said when.
const releaseSuffix = "/rest"

// runNowCovers: an approved when_now lets batch b run outside the work
// window. It answers what the plan asked: the whole plan when its when is
// now, else only its tests (an agent's test_when now). A kind's released
// films are never covered: their release said tonight or now when idle.
func (p Plan) runNowCovers(b string, test bool) bool {
	if p.RunNow != runNowApproved || p.releasedBatch(b) {
		return false
	}
	return p.When == WhenNow || test
}

// releasedBatch: b is a batch of films a release let go.
func (p Plan) releasedBatch(b string) bool {
	return b != "" && strings.Contains(strings.TrimPrefix(b, p.ID), releaseSuffix)
}

// runNow records the answer to a plan's when_now decision. Approved, what
// the plan asked may run outside the work window (runNowCovers: the whole
// plan when its when is now, else only its tests; never films a release let
// go); rejected, they wait for it. The caller holds s.mu.
func (s *Service) runNow(id string, allow bool, by Actor) (Plan, error) {
	p, err := s.load(id)
	if err != nil {
		return Plan{}, err
	}
	if !p.Open() {
		return p, fmt.Errorf("%w: it is %s", ErrPlanNotOpen, p.State)
	}
	res := ResolutionReject
	p.RunNow = runNowRejected
	if allow {
		res, p.RunNow = ResolutionApprove, runNowApproved
		tests := map[string]bool{}
		for _, it := range p.Items {
			tests[it.batchOf(p.ID)] = tests[it.batchOf(p.ID)] || it.Test
		}
		for _, b := range p.batchIDs() {
			if !p.runNowCovers(b, tests[b]) {
				continue
			}
			if _, err := s.cfg.Fixes.AllowOutsideWindow(b); err != nil {
				return p, err
			}
		}
	}
	return s.advance(p, closeAs{KindWhenNow: {res, by}})
}
