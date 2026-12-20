package fixqueue

// What a purge's long read of a file could miss: a person changing, during
// the read, what the name was chosen on. It is read again after the read and
// right before the unlink (swap.PurgeCandidate.Recheck).

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// readThenRecheck answers a purge as swap.Swapper.Purge does around its long
// read: change runs during the read, then the candidate's Recheck; a refusal
// keeps the name, otherwise it is removed.
func readThenRecheck(t *testing.T, change func()) func(c swap.PurgeCandidate, p swap.Record) (swap.Record, error) {
	return func(c swap.PurgeCandidate, p swap.Record) (swap.Record, error) {
		change()
		if c.Recheck == nil {
			t.Error("a name read whole was handed over without its re-check")
			return removeOnDisk(p)
		}
		if why := c.Recheck(); why != "" {
			p.State, p.Note = swap.StateRefused, why+"; nothing removed"
			return p, fmt.Errorf("%w: %s", swap.ErrPurgeRefused, p.Note)
		}
		return removeOnDisk(p)
	}
}

func TestARetentionRaisedDuringTheReadKeepsTheName(t *testing.T) {
	r, j, sw := purgeRig(t)
	hidden, _ := r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	sw.purgeCand = readThenRecheck(t, func() {
		r.mu.Lock()
		r.ps.RetentionDays = 30
		r.mu.Unlock()
	})
	run, err := purgeShown(r.w)
	if err != nil || run.Removed != 0 || run.StopCode != PurgeStopSettingsChanged || len(run.Acted) != 1 ||
		run.Acted[0].Outcome != PurgeRefused || !strings.Contains(run.Stopped, "retention") {
		t.Fatalf("%+v %v", run, err)
	}
	if !present(t, hidden) {
		t.Fatal("the name went under the shorter retention")
	}
}

func TestAConsentWithdrawnDuringTheReadKeepsTheName(t *testing.T) {
	r, j, sw := purgeRig(t)
	r.consent(true)
	hidden, _ := r.undoneOnDisk(j, "a", 5, false)
	r.clk.Advance(15 * day)
	sw.purgeCand = readThenRecheck(t, func() { r.consent(false) })
	runs := r.turn()
	if len(runs) != 1 || runs[0].Removed != 0 || runs[0].StopCode != PurgeStopSettingsChanged {
		t.Fatalf("%+v", runs)
	}
	if !present(t, hidden) {
		t.Fatal("the name went after the consent was withdrawn")
	}
}

// For a held original, a problem reported or a kind no longer confirmed
// during the read keeps it too; anything unreadable keeps it.
func TestRecheckAfterReadOfAHeldOriginal(t *testing.T) {
	r, j, _ := purgeRig(t)
	rec, held := r.replacedOnDisk(j, "h1", nil)
	c := purge.Candidate{Kind: swap.PurgeHeldOriginal, FixID: rec.ID, Name: held}
	s := r.w.purgeSetup(false)
	run := &PurgeRun{At: r.clk.Now()}

	kinds, problem, seen := true, false, true
	r.w.cfg.CopySeenDirect = func([]Record) (map[string]bool, error) { return map[string]bool{rec.ID: seen}, nil }
	var problemErr error
	r.w.cfg.KindsConfirmed = func(Record) (bool, string) {
		if kinds {
			return true, ""
		}
		return false, "the fix's kind is marked as not working on the device"
	}
	r.w.cfg.ProblemOpen = func(recs []Record) (map[string]bool, error) {
		return map[string]bool{rec.ID: problem}, problemErr
	}
	if why, code := r.w.recheckAfterRead(s, run, c); why != "" {
		t.Fatalf("nothing changed, still kept: %s (%s)", why, code)
	}
	seen = false // its test's sighting was set aside meanwhile
	if why, code := r.w.recheckAfterRead(s, run, c); code != PurgeStopRefused || !strings.Contains(why, "no longer on record") {
		t.Errorf("sighting: %q %s", why, code)
	}
	seen, problem = true, true
	if why, code := r.w.recheckAfterRead(s, run, c); code != PurgeStopProblemReported || !strings.Contains(why, "something was wrong") {
		t.Errorf("problem: %q %s", why, code)
	}
	problem, problemErr = false, errors.New("database is locked")
	if why, code := r.w.recheckAfterRead(s, run, c); code != PurgeStopFailed || why == "" {
		t.Errorf("problems unreadable: %q %s", why, code)
	}
	problemErr, kinds = nil, false
	if why, code := r.w.recheckAfterRead(s, run, c); code != PurgeStopRefused || !strings.Contains(why, "not working") {
		t.Errorf("kind: %q %s", why, code)
	}
	r.w.cfg.KindsConfirmed = nil
	if why, _ := r.w.recheckAfterRead(s, run, c); !strings.Contains(why, purge.KindsNotRead) {
		t.Errorf("no kinds source: %q", why)
	}
}

// The fix record is read again after the read: a test answered "something
// was wrong" (rejected), an undo, the copy found superseded unseen, or a
// record that is gone or unreadable keeps the held original.
func TestRecheckAfterReadRereadsTheFixRecord(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*Record)
		gone bool
		code string
		has  string
	}{
		"test rejected": {edit: func(x *Record) { x.Canary, x.CanaryState = true, CanaryFailed }, code: PurgeStopProblemReported, has: "something was wrong"},
		"copy reported": {edit: func(x *Record) { x.Complaints = []Complaint{{ID: "c1", From: ComplaintFromReport}} }, code: PurgeStopProblemReported, has: "something was wrong"},
		"undone":        {edit: func(x *Record) { x.State = StateUndone }, code: PurgeStopRefused, has: "no longer done"},
		"superseded":    {edit: func(x *Record) { x.SupersededUnseenAt = time.Unix(1, 0) }, code: PurgeStopRefused, has: "kept for good"},
		"record gone":   {gone: true, code: PurgeStopFailed, has: "is gone"},
	} {
		t.Run(name, func(t *testing.T) {
			r, j, _ := purgeRig(t)
			rec, held := r.replacedOnDisk(j, "h2", nil)
			r.w.cfg.KindsConfirmed = func(Record) (bool, string) { return true, "" }
			r.w.cfg.CopySeenDirect = func([]Record) (map[string]bool, error) { return map[string]bool{rec.ID: true}, nil }
			c := purge.Candidate{Kind: swap.PurgeHeldOriginal, FixID: rec.ID, Name: held}
			if tc.gone {
				c.FixID = "no-such-fix"
			}
			s := r.w.purgeSetup(false)
			run := &PurgeRun{At: r.clk.Now()}
			if why, _ := r.w.recheckAfterRead(s, run, purge.Candidate{Kind: swap.PurgeHeldOriginal, FixID: rec.ID, Name: held}); why != "" {
				t.Fatalf("unchanged record refused: %s", why)
			}
			if tc.edit != nil {
				x := r.state(rec.ID)
				tc.edit(&x)
				if err := r.store.SaveFix(x); err != nil {
					t.Fatal(err)
				}
			}
			why, code := r.w.recheckAfterRead(s, run, c)
			if code != tc.code || !strings.Contains(why, tc.has) {
				t.Errorf("got %q %s, want %s with %q", why, code, tc.code, tc.has)
			}
		})
	}
}
