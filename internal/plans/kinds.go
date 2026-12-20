package plans

import (
	"errors"
	"fmt"
	"slices"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// What a device remembers about a kind of fix (design user-flow-v1): a kind
// is the fix recipe a plan item runs. Each record is per device, player app,
// recipe and recipe revision.
const (
	// KindConfirmed: a person said the test copy played right and the copy
	// was seen playing directly on the device (an SRT sidecar, which has no
	// copy of its own: the person's answer alone). Plans skip the test.
	KindConfirmed = "confirmed"
	// KindNotTested: nothing confirms it (the rest was fixed without a test,
	// or a confirmed kind was reported wrong). Plans offer a test.
	KindNotTested = "not_tested"
	// KindDoesNotWork: the owner said not to offer this fix for the device.
	// Plans refuse its items.
	KindDoesNotWork = "does_not_work"
)

// How a kind's state became known, as cards and the devices page say it.
const (
	HowSeenDirect = "seen playing directly"
	// HowPersonSaid: a person said an SRT sidecar's test played right and the
	// server saw no direct play of the film to support it (a sidecar has no
	// copy of its own to be seen; decision G2's own route).
	HowPersonSaid = "a person said it played right"
	HowUntested   = "rest fixed without a test"
	HowProblem    = "a problem was reported"
	HowDontOffer  = "the owner said not to offer it"
)

// ErrNoBoundClient: the device has no player app bound to it, so there is no
// app to remember a kind for.
var ErrNoBoundClient = errors.New("plans: the device has no player bound to it")

// KindStatus is what counts for one device and one kind of fix now.
type KindStatus struct {
	DeviceID string `json:"device_id"`
	Recipe   string `json:"recipe"`
	Revision int    `json:"revision"`
	// Name is the kind in plain words ("the TV needs Dolby Vision profile 8.1").
	Name  string `json:"name"`
	State string `json:"state"` // confirmed, not_tested or does_not_work
	// Record is the record that decided the state; nil when no app bound to
	// the device has one at the recipe's current revision.
	Record *store.FixKind `json:"record,omitempty"`
}

// KindRecord is a stored record as the API shows it: whether it counts now —
// its app is bound to the device and its revision is the recipe's current
// one — and the kind in plain words.
type KindRecord struct {
	store.FixKind
	Name    string `json:"name"`
	Bound   bool   `json:"bound"`
	Current bool   `json:"current"`
}

// DeviceKinds is everything a device remembers about kinds of fix: the
// status of every recipe this build runs, and every record.
type DeviceKinds struct {
	DeviceID string       `json:"device_id"`
	Kinds    []KindStatus `json:"kinds"`
	Records  []KindRecord `json:"records"`
}

// boundClients is the set of player app names bound to the device now.
func (s *Service) boundClients(deviceID string) (map[string]bool, error) {
	if s.cfg.BoundClients == nil {
		return map[string]bool{}, nil
	}
	cs, err := s.cfg.BoundClients(deviceID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrUnknownDevice
	}
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(cs))
	for _, c := range cs {
		if c != "" {
			out[c] = true
		}
	}
	return out, nil
}

// kindStatus decides one recipe's state from a device's records: a
// does_not_work record of a bound app at the current revision wins; else a
// confirmed one confirms; else the kind is not tested. Records of apps no
// longer bound, or of an older revision, do not count.
func kindStatus(deviceID string, r fix.Recipe, recs []store.FixKind, bound map[string]bool) KindStatus {
	st := KindStatus{DeviceID: deviceID, Recipe: string(r), Revision: fix.RecipeRevision(r), Name: fix.KindName(r),
		State: KindNotTested}
	var confirmed, notTested *store.FixKind
	for i := range recs {
		k := &recs[i]
		if k.Recipe != string(r) || k.Revision != st.Revision || st.Revision == 0 || !bound[k.Client] {
			continue
		}
		switch k.State {
		case KindDoesNotWork:
			st.State, st.Record = KindDoesNotWork, k
			return st
		case KindConfirmed:
			if confirmed == nil || k.UpdatedAt.After(confirmed.UpdatedAt) {
				confirmed = k
			}
		case KindNotTested:
			if notTested == nil || k.UpdatedAt.After(notTested.UpdatedAt) {
				notTested = k
			}
		}
	}
	switch {
	case confirmed != nil:
		st.State, st.Record = KindConfirmed, confirmed
	case notTested != nil:
		st.Record = notTested
	}
	return st
}

// KindStatus says whether a kind of fix counts as confirmed, not tested or
// not working for a device now: confirmed when an app bound to the device
// has a confirmed record at the recipe's current revision and no bound app
// has a does_not_work one. An unknown device is ErrUnknownDevice.
func (s *Service) KindStatus(deviceID string, r fix.Recipe) (KindStatus, error) {
	bound, err := s.boundClients(deviceID)
	if err != nil {
		return KindStatus{}, err
	}
	recs, err := s.cfg.Store.FixKinds(deviceID)
	if err != nil {
		return KindStatus{}, err
	}
	return kindStatus(deviceID, r, recs, bound), nil
}

// KindsConfirmed says whether every fix kind rec's job applied is confirmed
// now for the device of its plan (or, for a fix queued directly, of its
// report) and that device's bound player app, at the recipe's current
// revision, and why not in plain words
// (docs/decisions/2026-12-18-held-original-purge-evidence.md, O5 = B: the
// retention purge of a replace's held original reads it). A fix applies one
// kind, its remedy's recipe. No device, no bound app, a kind not confirmed
// or a read that fails: not confirmed.
func (s *Service) KindsConfirmed(rec fixqueue.Record) (bool, string) {
	recipe := fixqueue.RecipeOf(rec.Remedy)
	if fix.RecipeRevision(recipe) == 0 {
		return false, "this version does not know the fix's kind (" + rec.Remedy + "); the original stays"
	}
	dev := rec.DeviceID
	if rec.PlanID != "" {
		p, err := s.load(rec.PlanID)
		if err != nil {
			return false, "the plan of this fix could not be read (" + err.Error() + "); the original stays"
		}
		dev = p.DeviceID
	}
	if dev == "" {
		return false, "this fix names no device, so no kind of it can be confirmed; the original stays"
	}
	bound, err := s.boundClients(dev)
	if err != nil {
		return false, "the player apps bound to the device could not be read (" + err.Error() + "); the original stays"
	}
	if len(bound) == 0 {
		return false, "no player app is bound to the device, so no kind of fix is confirmed there; the original stays"
	}
	st, err := s.KindStatus(dev, recipe)
	if err != nil {
		return false, "whether the fix's kind is confirmed on the device could not be read (" + err.Error() + "); the original stays"
	}
	if st.State != KindConfirmed {
		what := "not tested"
		if st.State == KindDoesNotWork {
			what = "marked as not working"
		}
		return false, "the fix's kind (" + st.Name + ") is " + what + " on the device; the original stays until it is confirmed there"
	}
	return true, ""
}

// CopiesSeenDirect is fixqueue.Config.CopySeenDirect: which of recs have the
// server's direct play of their own copy on record — the fix's own sighting
// after a replace (Record.SeenDirect), or a test decision of the fix, open or
// answered, holding a direct sighting (Seen.Direct) of a copy; never of an SRT
// sidecar (there the original's own source plays), nor of a copy tested in its
// original's place (Seen.InPlace: only Record.SeenDirect, which rules out a
// playback begun on the original, counts there). A person's
// "played right" with nothing seen is not a sighting (owner rule
// 2026-12-07); a sighting set aside as unbound is not counted either. The
// held-original rules read it: a film upgraded before its copy was seen
// playing keeps its original for good
// (docs/decisions/2026-12-18-held-original-purge-evidence.md, item 3).
func (s *Service) CopiesSeenDirect(recs []fixqueue.Record) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{Kind: KindCanary})
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for _, r := range rows {
		d := decisionOf(r)
		if d.FixID != "" && d.Seen != nil && d.Seen.Direct != nil && !d.Seen.Sidecar && !d.Seen.InPlace {
			seen[d.FixID] = true
		}
	}
	for _, rec := range recs {
		if seen[rec.ID] || (rec.SeenDirect != nil && rec.Remedy != fixqueue.RemedySRTSidecar) {
			out[rec.ID] = true
		}
	}
	return out, nil
}

// DeviceKinds is what a device remembers about every kind of fix.
func (s *Service) DeviceKinds(deviceID string) (DeviceKinds, error) {
	bound, err := s.boundClients(deviceID)
	if err != nil {
		return DeviceKinds{}, err
	}
	recs, err := s.cfg.Store.FixKinds(deviceID)
	if err != nil {
		return DeviceKinds{}, err
	}
	out := DeviceKinds{DeviceID: deviceID, Kinds: []KindStatus{}, Records: []KindRecord{}}
	for _, r := range fix.Recipes() {
		out.Kinds = append(out.Kinds, kindStatus(deviceID, r, recs, bound))
	}
	for _, k := range recs {
		r := fix.Recipe(k.Recipe)
		out.Records = append(out.Records, KindRecord{FixKind: k, Name: fix.KindName(r), Bound: bound[k.Client],
			Current: k.Revision == fix.RecipeRevision(r)})
	}
	return out, nil
}

// KindChange is a record to write: its state, how it was known, the film
// that tested it and a note. Clients names the apps it is about; none = every
// app bound to the device now.
type KindChange struct {
	DeviceID  string
	Clients   []string
	Recipe    fix.Recipe
	State     string
	How       string
	TestFixID string
	TestTitle string
	Note      string
}

func validKindState(st string) bool {
	switch st {
	case KindConfirmed, KindNotTested, KindDoesNotWork:
		return true
	}
	return false
}

// SetKind writes the records of a change at the recipe's current revision,
// one per app, and an audit row for each. A device with no bound app (and no
// app named) is ErrNoBoundClient; an unknown recipe or state ErrBadRequest.
func (s *Service) SetKind(by Actor, c KindChange) ([]store.FixKind, error) {
	rev := fix.RecipeRevision(c.Recipe)
	if rev == 0 || !validKindState(c.State) || c.DeviceID == "" {
		return nil, fmt.Errorf("%w: a kind needs a device, a known recipe and a state", ErrBadRequest)
	}
	clients := c.Clients
	if len(clients) == 0 {
		bound, err := s.boundClients(c.DeviceID)
		if err != nil {
			return nil, err
		}
		for cl := range bound {
			clients = append(clients, cl)
		}
	}
	if len(clients) == 0 {
		return nil, ErrNoBoundClient
	}
	clients = slices.Clone(clients)
	slices.Sort(clients)
	now := s.cfg.Now()
	out := make([]store.FixKind, 0, len(clients))
	for _, cl := range clients {
		k, err := s.cfg.Store.UpsertFixKind(store.FixKind{DeviceID: c.DeviceID, Client: cl, Recipe: string(c.Recipe),
			Revision: rev, State: c.State, How: c.How, TestFixID: c.TestFixID, TestTitle: c.TestTitle,
			Note: c.Note, UpdatedAt: now})
		if err != nil {
			return out, err
		}
		s.auditKind(by, "fix kind set", "fix_kind_"+k.State, k)
		out = append(out, k)
	}
	return out, nil
}

// ClearKind forgets one record of a device (the owner's "clear"): one app's.
// The kind then counts from the device's other records, so the next plan
// with it offers a test again only when none of them confirms it or rules it
// out. A record of another device is ErrNotFound.
func (s *Service) ClearKind(by Actor, deviceID, kindID string) (store.FixKind, error) {
	k, err := s.cfg.Store.FixKind(kindID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && k.DeviceID != deviceID) {
		return store.FixKind{}, ErrNotFound
	}
	if err != nil {
		return store.FixKind{}, err
	}
	gone, err := s.cfg.Store.ClearFixKind(kindID)
	if errors.Is(err, store.ErrNotFound) {
		return store.FixKind{}, ErrNotFound
	}
	if err != nil {
		return store.FixKind{}, err
	}
	s.auditKind(by, "fix kind cleared", "fix_kind_cleared", gone)
	return gone, nil
}

// auditKind keeps a change of a device's memory in the audit journal: who,
// which device, recipe, revision and app, and the new state as the code.
func (s *Service) auditKind(by Actor, route, code string, k store.FixKind) {
	if s.cfg.Audit == nil {
		s.cfg.Logf("plans: %s: %s %s r%d %q → %s", route, k.DeviceID, k.Recipe, k.Revision, k.Client, code)
		return
	}
	row := store.AuditRow{At: s.cfg.Now(), TokenName: by.TokenName, Role: by.Role, Client: by.Client,
		Method: "SERVER", Route: route, Target: fmt.Sprintf("%s/%s@%d/%s", k.DeviceID, k.Recipe, k.Revision, k.Client),
		Outcome: store.AuditOK, Status: 200, Code: code}
	if _, err := s.cfg.Audit.AppendAudit(row); err != nil {
		s.cfg.Logf("plans: the audit row of %s %s: %v", route, k.ID, err)
	}
}
