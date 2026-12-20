package fixqueue

import (
	"math"
	"testing"
)

// A fix runs with the peak its recipe's finished fixes on this server used;
// another recipe's history does not count, and with too little history the
// job carries none (the setting alone applies).
func TestTheJobCarriesTheLearnedPeakOfItsRecipe(t *testing.T) {
	r := newRig(t)
	for i, factor := range []float64{1.6, 2.0, 1.8} {
		rec := finished(i+1, RemedyP7MELToP81, 40, 4000, factor)
		rec.ServerPath = "/elsewhere/past" + rec.ID + ".mkv"
		r.store.SaveFix(rec)
	}
	// A remux peaked far higher; it is another recipe.
	for i := range 3 {
		rec := finished(10+i, RemedyRemuxToMKV, 1, 10, 6)
		rec.ServerPath = "/elsewhere/remux" + rec.ID + ".mkv"
		r.store.SaveFix(rec)
	}
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("a job ran", func() bool { return r.jobCount() == 1 })
	r.mu.Lock()
	j := r.jobs[0]
	r.mu.Unlock()
	if j.LearnedFixes != 3 || math.Abs(j.LearnedPeak-2.0) > 1e-6 || j.Reserve != r.ws.ScratchReserve {
		t.Fatalf("learned %g from %d, reserve %g", j.LearnedPeak, j.LearnedFixes, j.Reserve)
	}
}

func TestWithoutHistoryTheJobCarriesNoLearnedPeak(t *testing.T) {
	r := newRig(t)
	for i := range 2 {
		rec := finished(i+1, RemedyP7MELToP81, 40, 4000, 3)
		rec.ServerPath = "/elsewhere/past" + rec.ID + ".mkv"
		r.store.SaveFix(rec)
	}
	r.start()
	r.enqueue(r.film("A", 10))
	r.until("a job ran", func() bool { return r.jobCount() == 1 })
	r.mu.Lock()
	j := r.jobs[0]
	r.mu.Unlock()
	if j.LearnedPeak != 0 || j.LearnedFixes != 0 {
		t.Fatalf("learned %g from %d with two past fixes", j.LearnedPeak, j.LearnedFixes)
	}
}
