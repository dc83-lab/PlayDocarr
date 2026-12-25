package plans

// The plan of an accepted consent card
// (docs/decisions/2026-12-22-new-user-journey.md, screen 7): a test-first plan
// whose test films a person picked, one per kind. The click that accepts the
// card approves exactly those films, all or nothing: the tests are queued
// first, then Commit records the consent, and without it none of them stays
// queued. The rest of each kind is held as in any test-first plan. Loss is
// never approved here.

import (
	"errors"
	"fmt"
	"slices"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
)

// Codes of a TestRefusedError.
const (
	RefuseTestNotEligible   = "film_not_eligible" // not offered (any more), or its file changed
	RefuseTestNeedsApproval = "needs_approval"    // its fix loses something
)

// TestRefusedError: a film named for a consent card cannot test its kind, so
// nothing of the card was done.
type TestRefusedError struct{ SourceID, Title, Code, Reason string }

func (e *TestRefusedError) Error() string {
	name := e.Title
	if name == "" {
		name = e.SourceID
	}
	return fmt.Sprintf("%q cannot be tested: %s. Nothing was allowed or queued", name, e.Reason)
}

// TestFilm is the film a test-first plan would pick among items of one kind
// (its position; -1 for none).
func TestFilm(items []Item) int {
	idx := make([]int, len(items))
	for i := range idx {
		idx[i] = i
	}
	return testItem(items, idx)
}

// Placeable says whether the library of the item's film takes its fix now.
func (s *Service) Placeable(it Item) (bool, error) {
	code, _, err := s.cfg.Fixes.PlacementAllows(it.ServerPath, it.Remedy)
	return code == "", err
}

func (s *Service) checkTestsRequest(req ProposeRequest) error {
	switch {
	case !req.By.Person():
		return ErrOwnerOnly
	case req.Commit == nil || req.DryRun || req.IdempotencyKey != "" || req.Mode != ModeTestFirst ||
		req.ReportID == "" || len(req.SourceIDs) == 0:
		return fmt.Errorf("%w: test films go with a report, its files and a test-first plan", ErrBadRequest)
	}
	return s.approveGate()
}

// approveTests checks each named film as at an approval and approves it. The
// caller holds s.mu.
func (s *Service) approveTests(p *Plan, tests []string, by Actor) error {
	kinds := map[string]bool{}
	for _, id := range tests {
		i := slices.IndexFunc(p.Items, func(it Item) bool { return it.SourceID == id })
		if i < 0 || !p.Items[i].Test {
			e := &TestRefusedError{SourceID: id, Code: RefuseTestNotEligible, Reason: "it is not offered for a test any more"}
			for _, r := range p.Refused {
				if r.SourceID == id {
					e.Title, e.Reason = r.Title, r.Reason
				}
			}
			return e
		}
		it := &p.Items[i]
		refuse := func(code, why string) error {
			return &TestRefusedError{SourceID: id, Title: it.Title, Code: code, Reason: why}
		}
		if it.needsApproval() {
			return refuse(RefuseTestNeedsApproval, "its fix loses something ("+it.Loss+"), so it needs its own approval")
		}
		if kinds[it.Recipe] {
			return refuse(RefuseTestNotEligible, "another film tests the same kind of fix")
		}
		kinds[it.Recipe] = true
		code, why, err := s.cfg.Fixes.PlacementAllows(it.ServerPath, it.Remedy)
		if err != nil {
			return err
		}
		if code != "" {
			return refuse(RefuseTestNotEligible, why)
		}
		size, mod, err := s.cfg.Fixes.SourceState(it.ServerPath)
		switch {
		case err != nil:
			return refuse(RefuseTestNotEligible, "the file cannot be read now: "+err.Error())
		case size != it.AnalysedSize || !mod.Equal(it.AnalysedModTime):
			return refuse(RefuseTestNotEligible, "the file changed since file analysis read it")
		}
		it.State, it.ApprovedAt, it.ApprovedBy = ItemApproved, p.CreatedAt, by.Role
	}
	p.ApprovedAt = p.CreatedAt
	return nil
}

// RolledBack is why the films of a plan ended whose consent did not hold until
// all of it was queued: no person cancelled them.
const RolledBack = "the consent card was not accepted: nothing of it was allowed"

// commitTests finishes the plan of an accepted card: queued is the error of
// queueing it. When a test is not queued or Commit fails, the plan is
// cancelled and the error returned. The caller holds s.mu.
func (s *Service) commitTests(p Plan, req ProposeRequest, queued error) (Plan, error) {
	err := queued
	for _, it := range p.Items {
		if err == nil && it.Test && it.FixID == "" {
			err = &TestRefusedError{SourceID: it.SourceID, Title: it.Title, Code: RefuseTestNotEligible, Reason: it.Reason}
		}
	}
	if err == nil {
		err = req.Commit()
	}
	if err == nil {
		return p, nil
	}
	undo := s.end(&p, StateCancelled, string(fixqueue.StateCancelled), RolledBack)
	if undo == nil {
		p, undo = s.advance(p, nil)
	}
	return p, errors.Join(err, undo)
}
