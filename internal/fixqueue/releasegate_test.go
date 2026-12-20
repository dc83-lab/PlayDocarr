package fixqueue

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
)

// The release build refuses replace by every route the fix queue has, with
// the gate as shipped (placement.ReplaceGateOpen false, no test hook): a
// library whose stored setting is a replace preset gets no fix queued —
// lossless, lossy-approved, plan-held or untested alike; the publisher that
// would exchange a copy into the original's name refuses; the copies that
// wait to replace later are never scanned; originals cannot be listed for
// deletion or deleted; a lossy approval says nothing about deleting the
// original. Nothing reaches the swapper.
func TestReleaseBuildRefusesReplaceByEveryRoute(t *testing.T) {
	if placement.ReplaceGateOpen {
		t.Fatal("the replace gate is open in shipped code: replace stays disabled until the A/A′/B acceptance test passes in CI")
	}
	if replaceGateForTests || replaceOpen() {
		t.Fatal("the test hook is left open")
	}
	for _, p := range []placement.Preset{placement.ReplaceKeep, placement.WaitOneLink} {
		t.Run(string(p), func(t *testing.T) {
			r, _, sw := replaceRig(t, p)
			r.start()
			lossless := r.film("A", 10)
			lossy := r.film("B", 10)
			lossy.Remedy, lossy.Approval = RemedyP7FELToP81, &Approval{At: time.Now(), Loss: "the enhancement layer", Client: "web"}
			planHeld := r.film("C", 10)
			planHeld.ExpiresAt, planHeld.LapseUntilStart = time.Now().Add(time.Hour), true
			untested := r.film("D", 10)
			untested.NoCanary = true
			for _, tg := range []Target{lossless, lossy, planHeld, untested} {
				res := r.enqueue(tg)
				if res.Queued != 0 || len(res.Refused) != 1 || res.Refused[0].Code != RefusePreset {
					t.Fatalf("%s queued behind the shut gate: %+v", tg.Title, res)
				}
			}
			if note, err := r.w.LossyOriginalNote(lossy.ServerPath); err != nil || note != "" {
				t.Fatalf("lossy note %q %v: an original is never deleted while replace is off", note, err)
			}
			if _, err := r.w.publishReplace(fsops.Identity{})("job", lossless.ServerPath+".partial", lossless.ServerPath, fsops.Identity{}); err == nil ||
				!strings.Contains(err.Error(), "not enabled") {
				t.Fatalf("publisher: %v", err)
			}
			if got := r.w.laterReplaceTurn(context.Background()); got != nil {
				t.Fatalf("later replace ran: %v", got)
			}
			if _, err := r.w.KeptOriginals(); !errors.Is(err, ErrReplaceGateClosed) {
				t.Fatalf("kept originals: %v", err)
			}
			if _, err := r.w.DeleteOriginals(context.Background(), map[string]string{"x": "t"}, "owner"); !errors.Is(err, ErrReplaceGateClosed) {
				t.Fatalf("delete originals: %v", err)
			}
			if len(sw.replaces()) != 0 || r.jobCount() != 0 {
				t.Fatal("a replace reached the swapper or a job ran")
			}
		})
	}
}
