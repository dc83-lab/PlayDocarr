package fixqueue

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
)

var historyT0 = time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC)

// finished is a measured done fix: size GB, seconds, a peak of factor × size
// split over scratch and the library, finished n minutes after historyT0.
func finished(n int, remedy string, sizeGB, seconds, factor float64) Record {
	size := int64(sizeGB * 1e9)
	peak := int64(factor * float64(size))
	return Record{ID: "f" + strconv.Itoa(n), Remedy: remedy, State: StateDone, Size: size, Seconds: seconds,
		PeakScratchBytes: peak / 2, PeakLibraryBytes: peak - peak/2, FinishedAt: historyT0.Add(time.Duration(n) * time.Minute)}
}

func TestHistoryNeedsThreeFinishedFixes(t *testing.T) {
	recs := []Record{finished(1, RemedyRemuxToMKV, 10, 100, 1.1), finished(2, RemedyRemuxToMKV, 20, 300, 1.2)}
	// Records that do not count: failed, queued, and a done fix stored before
	// the measures were kept.
	failed := finished(3, RemedyRemuxToMKV, 10, 100, 1.1)
	failed.State = StateFailed
	old := finished(4, RemedyRemuxToMKV, 10, 100, 1.1)
	old.PeakScratchBytes, old.PeakLibraryBytes = 0, 0
	queued := Record{ID: "q", Remedy: RemedyRemuxToMKV, State: StateQueued, Size: 1e9}
	recs = append(recs, failed, old, queued)
	h := LearnHistory(recs)
	if _, ok := h.For(RemedyRemuxToMKV); ok {
		t.Fatalf("two measured fixes made a history: %+v", h)
	}
	if e := h.Estimate(RemedyRemuxToMKV, 5e9); e != (Estimate{From: EstimateNone}) {
		t.Fatalf("estimate without history: %+v", e)
	}
	if b, _ := json.Marshal(h.Estimate(RemedyRemuxToMKV, 5e9)); string(b) != `{"from":"none"}` {
		t.Fatalf("%s", b)
	}

	// The third (an undone copy counts: its attempt finished) makes one.
	third := finished(5, RemedyRemuxToMKV, 40, 400, 1.05)
	third.State = StateUndone
	h = LearnHistory(append(recs, third))
	l, ok := h.For(RemedyRemuxToMKV)
	// Seconds per GB 10, 15, 10 → median 10; peak factor max 1.2.
	if !ok || l.Fixes != 3 || l.SecondsPerGB != 10 || l.PeakFactor < 1.1999 || l.PeakFactor > 1.2001 {
		t.Fatalf("%+v %v", l, ok)
	}
	e := h.Estimate(RemedyRemuxToMKV, 30e9)
	if e.From != EstimateHistory || e.Seconds != 300 || e.PeakBytes < 35_999_000_000 || e.PeakBytes > 36_001_000_000 {
		t.Fatalf("%+v", e)
	}
	if e := h.Estimate(RemedyRemuxToMKV, 0); e.From != EstimateNone {
		t.Fatalf("an unknown size: %+v", e)
	}
}

func TestHistoryMedianOfAnEvenCount(t *testing.T) {
	recs := []Record{finished(1, RemedyRemuxToMKV, 1, 10, 1), finished(2, RemedyRemuxToMKV, 1, 20, 1),
		finished(3, RemedyRemuxToMKV, 1, 40, 1), finished(4, RemedyRemuxToMKV, 1, 1000, 1)}
	if l, _ := LearnHistory(recs).For(RemedyRemuxToMKV); l.SecondsPerGB != 30 {
		t.Fatalf("median of 10, 20, 40, 1000: %+v", l)
	}
}

// Each recipe learns from its own fixes; both profile 7 remedies run one
// recipe and share it.
func TestHistoryIsPerRecipe(t *testing.T) {
	var recs []Record
	for i := range 3 {
		recs = append(recs, finished(i, RemedyRemuxToMKV, 10, 60, 1.05))
	}
	recs = append(recs, finished(10, RemedyP7MELToP81, 50, 5000, 1.7), finished(11, RemedyP7FELToP81, 50, 6000, 1.8),
		finished(12, RemedyP7MELToP81, 50, 7000, 1.6))
	recs = append(recs, finished(20, RemedyHDR10PlusToHDR10, 10, 60, 1.1)) // one only
	h := LearnHistory(recs)
	if l, ok := h.For(RemedyRemuxToMKV); !ok || l.SecondsPerGB != 6 || l.PeakFactor > 1.0501 {
		t.Fatalf("remux: %+v", l)
	}
	mel, ok1 := h.For(RemedyP7MELToP81)
	fel, ok2 := h.For(RemedyP7FELToP81)
	if !ok1 || !ok2 || mel != fel || mel.SecondsPerGB != 120 || mel.PeakFactor < 1.7999 || mel.Fixes != 3 {
		t.Fatalf("profile 7: %+v %+v", mel, fel)
	}
	if _, ok := h.For(RemedyHDR10PlusToHDR10); ok {
		t.Fatal("one HDR10+ fix made a history")
	}
	if len(h) != 2 || h[fix.RecipeRemuxToMKV].Fixes != 3 {
		t.Fatalf("%+v", h)
	}
}

// Only the latest 20 finished fixes count: an old slow era drops out.
func TestHistoryReadsTheLatestTwenty(t *testing.T) {
	var recs []Record
	for i := range 10 { // the oldest: slow and space-hungry
		recs = append(recs, finished(i, RemedyRemuxToMKV, 1, 900, 3))
	}
	for i := 10; i < 30; i++ {
		recs = append(recs, finished(i, RemedyRemuxToMKV, 1, 60, 1.1))
	}
	// Out of order on purpose: the list is sorted by when each finished.
	recs[0], recs[29] = recs[29], recs[0]
	l, ok := LearnHistory(recs).For(RemedyRemuxToMKV)
	if !ok || l.Fixes != HistoryWindow || l.SecondsPerGB != 60 || l.PeakFactor > 1.1001 {
		t.Fatalf("%+v", l)
	}
}

// A record without its own size uses the size file analysis read.
func TestHistoryFallsBackToTheAnalysedSize(t *testing.T) {
	var recs []Record
	for i := range 3 {
		r := finished(i, RemedyRemuxToMKV, 2, 100, 1.2)
		r.AnalysedSize, r.Size = r.Size, 0
		recs = append(recs, r)
	}
	if l, ok := LearnHistory(recs).For(RemedyRemuxToMKV); !ok || l.SecondsPerGB != 50 {
		t.Fatalf("%+v %v", l, ok)
	}
}

// A fix whose last attempt reused a kept conversion measured only part of
// the work: its peak counts, its time does not.
func TestHistoryLeavesAReusedAttemptsTimeOut(t *testing.T) {
	reused := finished(4, RemedyRemuxToMKV, 10, 1, 3.0)
	reused.Stages = []fix.StageTime{{Name: fix.StageReuse, Seconds: 0.5}, {Name: "mux", Seconds: 0.5}}
	recs := []Record{finished(1, RemedyRemuxToMKV, 10, 100, 1.1), finished(2, RemedyRemuxToMKV, 10, 100, 1.2),
		finished(3, RemedyRemuxToMKV, 10, 100, 1.3), reused}
	l, ok := LearnHistory(recs).For(RemedyRemuxToMKV)
	if !ok || l.SecondsPerGB != 10 || l.PeakFactor != 3.0 {
		t.Fatalf("%+v %v", l, ok)
	}
	// Too few full attempts: no speed is learned.
	if _, ok := LearnHistory(append(recs[1:3:3], reused)).For(RemedyRemuxToMKV); ok {
		t.Fatal("a history learned from two full attempts")
	}
}
