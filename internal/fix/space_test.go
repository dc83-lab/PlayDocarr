package fix

import (
	"errors"
	"math"
	"strings"
	"testing"
)

// A factor learned from past fixes raises the reserve above the setting and
// the refusal says so; a learned factor at or below the setting changes
// nothing; on two filesystems the reserve does not apply.
func TestSpaceLearnedFactorOnlyRaisesTheReserve(t *testing.T) {
	// 10 GB at the 1.75 setting needs 17.5 GB; 20 GB free fits.
	base := Space{FileSize: 10e9, Reserve: 1.75, SameFS: true, TargetFree: 20e9}
	if err := base.Check(); err != nil {
		t.Fatalf("setting alone: %v", err)
	}
	if f, why := base.Factor(); f != 1.75 || !strings.Contains(why, "from the scratch reserve setting") || strings.Contains(why, "peaked") {
		t.Fatalf("factor %g: %s", f, why)
	}

	// Past fixes peaked at 2 ×: 1.1 × 2 = 2.2 × 10 GB = 22 GB does not fit.
	raised := base
	raised.Learned, raised.LearnedFixes = 2, 4
	f, why := raised.Factor()
	if math.Abs(f-2.2) > 1e-9 || !strings.Contains(why, "largest peak (2 ×) of the last 4 fixes") || !strings.Contains(why, "above the 1.75 × setting") {
		t.Fatalf("factor %g: %s", f, why)
	}
	var room *ErrNoRoom
	err := raised.Check()
	if !errors.As(err, &room) || room.Need != "22.0 GB" || !strings.Contains(err.Error(), "reserve 2.2 × the file") {
		t.Fatalf("learned above the setting: %v", err)
	}
	raised.TargetFree = 23e9
	if err := raised.Check(); err != nil {
		t.Fatalf("room for the learned need: %v", err)
	}

	// Past fixes peaked at 1.5 ×: 1.65 < 1.75, the setting stands.
	lower := base
	lower.Learned, lower.LearnedFixes = 1.5, 3
	if f, why := lower.Factor(); f != 1.75 || !strings.Contains(why, "peaked at 1.5 ×") {
		t.Fatalf("factor %g: %s", f, why)
	}
	if err := lower.Check(); err != nil {
		t.Fatalf("learned below the setting refused: %v", err)
	}
	lower.TargetFree = 17e9
	err = lower.Check()
	if !errors.As(err, &room) || room.Need != "17.5 GB" || !strings.Contains(err.Error(), "from the scratch reserve setting") {
		t.Fatalf("learned below the setting changed the need: %v", err)
	}

	// An absurd learned peak is held at the settings' upper bound, which is
	// still never below the setting.
	if f, _ := (Space{FileSize: 1, Reserve: 1.75, Learned: 50, LearnedFixes: 3}).Factor(); f != maxReserve {
		t.Fatalf("factor %g", f)
	}
	for _, bad := range []float64{-1, math.NaN(), math.Inf(1)} {
		s := base
		s.Learned = bad
		if err := s.Check(); err == nil {
			t.Errorf("learned %g accepted", bad)
		}
	}

	// Two filesystems: the shares apply, the learned factor does not.
	two := Space{FileSize: 10e9, Reserve: 1.75, Learned: 3, LearnedFixes: 5, ScratchFree: 9e9, TargetFree: 11e9}
	if err := two.Check(); err != nil {
		t.Fatalf("two filesystems: %v", err)
	}
}

// An added track counts once: the learned peak is a multiple of the original
// alone, so a job of original + track needs the larger of the setting over
// the whole job and the learned factor over the original.
func TestLearnedFactorTakesTheOriginalAlone(t *testing.T) {
	s := Space{FileSize: 10.58e9, Original: 10e9, Reserve: 1.75, Learned: 2, LearnedFixes: 3, SameFS: true}
	s.TargetFree = 22e9 // 1.1 × 2 × 10 GB; would be 23.3 GB if the track were counted twice
	if err := s.Check(); err != nil {
		t.Fatalf("fits under the documented rule: %v", err)
	}
	s.TargetFree = 21.9e9
	err := s.Check()
	var no *ErrNoRoom
	if !errors.As(err, &no) || !strings.Contains(no.Factor, "× the original") || no.Need != "22.0 GB" {
		t.Fatalf("err %v", err)
	}
	// The setting over the whole job asks for more: it decides.
	s = Space{FileSize: 10.58e9, Original: 10e9, Reserve: 2.1, Learned: 1.95, LearnedFixes: 3, SameFS: true, TargetFree: 22e9}
	if err := s.Check(); !errors.As(err, &no) || !strings.Contains(no.Factor, "from the scratch reserve setting") || no.Need != "22.2 GB" {
		t.Fatalf("err %v", err)
	}
}
