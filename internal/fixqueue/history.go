package fixqueue

import (
	"math"
	"slices"

	"github.com/dc83-lab/playdocarr/internal/fix"
)

// How much history an estimate reads: the latest HistoryWindow finished fixes
// of a recipe, and none at all with fewer than HistoryMin of them.
const (
	HistoryWindow = 20
	HistoryMin    = 3
)

// Where an estimate comes from.
const (
	EstimateHistory = "history" // past fixes of the same recipe on this server
	EstimateNone    = "none"    // fewer than HistoryMin of them: no estimate
)

// Learned is what the finished fixes of one recipe say: the median seconds
// per GB of the original, and the largest peak space a fix used as a share of
// its original (scratch and beside the original added together; on one
// filesystem that is what the reserve covers). Fixes is how many it read.
type Learned struct {
	SecondsPerGB float64
	PeakFactor   float64
	Fixes        int
}

// History is Learned per recipe; a recipe with fewer than HistoryMin
// measured finished fixes is absent.
type History map[fix.Recipe]Learned

// Estimate is what a fix of one file is expected to take, from History.
// From is EstimateHistory or EstimateNone; Seconds and PeakBytes are 0 with
// none.
type Estimate struct {
	Seconds   int64  `json:"seconds,omitempty"`
	PeakBytes int64  `json:"peak_bytes,omitempty"`
	From      string `json:"from"`
}

// measured is a finished fix whose attempt left the measures History reads:
// a published copy (done, or undone later: the attempt itself finished), its
// seconds, the original's size and a peak. Records stored before the measures
// were kept have no peak and are skipped.
func measured(r Record) (size int64, ok bool) {
	if r.State != StateDone && r.State != StateUndone {
		return 0, false
	}
	size = r.Size
	if size <= 0 {
		size = r.AnalysedSize
	}
	return size, size > 0 && r.Seconds > 0 && r.PeakScratchBytes+r.PeakLibraryBytes > 0 && !r.FinishedAt.IsZero()
}

// reusedKept: r's last attempt reused a conversion an earlier attempt kept
// (its stages include fix.StageReuse).
func reusedKept(r Record) bool {
	for _, s := range r.Stages {
		if s.Name == fix.StageReuse {
			return true
		}
	}
	return false
}

// LearnHistory reads, per recipe, the latest HistoryWindow measured finished
// fixes (by when they finished) and keeps the recipes with at least
// HistoryMin of them.
func LearnHistory(recs []Record) History {
	byRecipe := map[fix.Recipe][]Record{}
	for _, r := range recs {
		if _, ok := measured(r); !ok {
			continue
		}
		if rc := recipeFor(r.Remedy); rc != "" {
			byRecipe[rc] = append(byRecipe[rc], r)
		}
	}
	h := History{}
	for rc, rs := range byRecipe {
		if len(rs) < HistoryMin {
			continue
		}
		slices.SortFunc(rs, func(a, b Record) int { return b.FinishedAt.Compare(a.FinishedAt) })
		if len(rs) > HistoryWindow {
			rs = rs[:HistoryWindow]
		}
		perGB := make([]float64, 0, len(rs))
		var peak float64
		for _, r := range rs {
			size, _ := measured(r)
			peak = max(peak, float64(r.PeakScratchBytes+r.PeakLibraryBytes)/float64(size))
			// A last attempt that reused an earlier one's kept conversion
			// measured only part of the work: its time would bias the
			// estimate low. Its peak still counts.
			if reusedKept(r) {
				continue
			}
			perGB = append(perGB, r.Seconds/(float64(size)/1e9))
		}
		if len(perGB) < HistoryMin {
			continue // too few full attempts to learn a speed from
		}
		h[rc] = Learned{SecondsPerGB: median(perGB), PeakFactor: peak, Fixes: len(rs)}
	}
	return h
}

// median of a non-empty list (the mean of the two middle values of an even
// one).
func median(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// For is what the history of the remedy's recipe holds, false when it holds
// too little.
func (h History) For(remedy string) (Learned, bool) {
	l, ok := h[recipeFor(remedy)]
	return l, ok
}

// Estimate is the expected time and peak space of a fix of a file of size
// bytes by remedy; From is EstimateNone when the history is too short or the
// size unknown.
func (h History) Estimate(remedy string, size int64) Estimate {
	l, ok := h.For(remedy)
	if !ok || size <= 0 {
		return Estimate{From: EstimateNone}
	}
	gb := float64(size) / 1e9
	return Estimate{Seconds: int64(math.Round(l.SecondsPerGB * gb)), PeakBytes: int64(math.Ceil(l.PeakFactor * float64(size))),
		From: EstimateHistory}
}
