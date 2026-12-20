package plans

import (
	"encoding/json"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/store"
)

// askedPerFile: the plan's open lossy decision was opened by an older build
// and also asks for a yes per film that gets an added audio track.
func (s *Service) askedPerFile(planID string) bool {
	rows, err := s.cfg.Store.Decisions(store.DecisionFilter{State: store.DecisionOpen, Kind: KindLossy, PlanID: planID})
	if err != nil {
		s.cfg.Logf("decisions: reading open %s decisions: %v", KindLossy, err)
		return false
	}
	for _, r := range rows {
		var b decisionBody
		if json.Unmarshal(r.Body, &b) == nil && b.AddsTrack {
			return true
		}
	}
	return false
}

// admitAdded settles the plan's waiting added audio tracks by their library's
// approval, the only approval they need
// (docs/decisions/2026-12-12-added-track-approved-per-library.md). One whose
// library is not approved waits for that, with the reason that says where to
// approve it. One that waited for it, or for the yes per file an older build
// asked, goes on once the library is approved: a film its release let go at
// once (the release was its approval), any other as a new proposal would go —
// approved here when the standing rules allow it (autoApproves), else under
// the plan's own decision with its lossless films. The caller holds s.mu.
func (s *Service) admitAdded(p *Plan) {
	var freed []int
	asked := false
	plan := false // other films wait for a person's approval of the plan
	for i := range p.Items {
		it := &p.Items[i]
		if it.State != ItemPending {
			continue
		}
		if it.ActionClass != ClassAdditive {
			plan = plan || !it.needsApproval()
			continue
		}
		code, why, err := s.cfg.Fixes.PlacementAllows(it.ServerPath, it.Remedy)
		if err != nil {
			s.cfg.Logf("plans: checking the library of an added audio track in plan %s: %v", p.ID, err)
			continue
		}
		if code == fixqueue.RefuseLibraryNotApproved {
			it.Reason = why
			continue
		}
		if asked = asked || s.askedPerFile(p.ID); asked || it.awaitsLibrary() {
			freed = append(freed, i)
		} else {
			plan = true
		}
		it.Reason = ""
	}
	if len(freed) == 0 {
		return
	}
	auto := !plan && (p.Mode != ModeUntested || p.CreatedBy.Person()) && s.autoApproves(*p)
	now := s.cfg.Now()
	for _, i := range freed {
		it := &p.Items[i]
		if !auto && !p.releasedBatch(it.Batch) {
			continue
		}
		it.State, it.ApprovedAt, it.ApprovedBy = ItemApproved, now, RoleServer
		if p.ApprovedAt.IsZero() {
			p.ApprovedAt = now
		}
	}
}

// AdmitAddedTracks brings up to date the open plans in which an added audio
// track waits, so that it runs once its library is approved, and so that a
// question an older build asked per file goes away, whether or not anybody
// looks at the plan. The server calls it from time to time.
func (s *Service) AdmitAddedTracks() {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.cfg.Store.Plans("", 0, 0)
	if err != nil {
		s.cfg.Logf("plans: reading plans: %v", err)
		return
	}
	for _, r := range rows {
		p, err := fromRow(r)
		if err != nil {
			s.cfg.Logf("plans: %v", err)
			continue
		}
		waits := false
		for _, it := range p.Items {
			waits = waits || it.waits() && it.ActionClass == ClassAdditive
		}
		if !p.Open() || !waits {
			continue
		}
		if _, err := s.advance(p, nil); err != nil {
			s.cfg.Logf("plans: bringing plan %s up to date: %v", p.ID, err)
		}
	}
}

// waitsForLibrary leaves an added track waiting, pending with the reason that
// says where to approve its library, when its library is not approved for
// added tracks: a release or a new test lets it go only once the library is
// (admitAdded), never into a fix the worker would refuse for good. It says
// whether it did. A placement that cannot be read now is left to the worker's
// own check at run time.
func (s *Service) waitsForLibrary(it *Item) bool {
	if it.ActionClass != ClassAdditive {
		return false
	}
	code, why, err := s.cfg.Fixes.PlacementAllows(it.ServerPath, it.Remedy)
	if err != nil || code != fixqueue.RefuseLibraryNotApproved {
		return false
	}
	it.State, it.Reason = ItemPending, why
	return true
}
