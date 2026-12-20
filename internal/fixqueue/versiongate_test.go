package fixqueue

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

// The media server's version is asked again at every attempt: a server
// upgraded to an untested version while a fix waits holds the queue (the fix
// stays queued, nothing runs), and the queue goes on once the version is
// tested again or allowed.
func TestTheQueueReChecksTheServerVersionAtEachAttempt(t *testing.T) {
	r := newRig(t)
	var untested atomic.Bool
	refusal := errors.New("Jellyfin 12.5.0 has not been tested with this release")
	asked := atomic.Int32{}
	r.versionGate = func(context.Context) error {
		asked.Add(1)
		if untested.Load() {
			return refusal
		}
		return nil
	}
	r.start()
	first := r.enqueue(r.film("A", 10))
	r.until("first copy published", func() bool { return r.state(first.FixIDs["src-A"]).State == StateDone })
	if asked.Load() == 0 {
		t.Fatal("the version was not asked before the first attempt")
	}

	untested.Store(true) // the server was upgraded while the next fix waited
	second := r.enqueue(r.film("B", 10))
	id := second.FixIDs["src-B"]
	if second.Queued != 1 || id == "" {
		t.Fatalf("enqueue: %+v", second)
	}
	r.until("held by the server version", r.waitingFor(WaitServerVersion))
	if st := r.w.Status(); st.Waiting.Detail != refusal.Error() {
		t.Fatalf("detail: %+v", st.Waiting)
	}
	if r.jobCount() != 1 || r.state(id).State != StateQueued {
		t.Fatalf("ran on an untested server: jobs %d, %+v", r.jobCount(), r.state(id))
	}

	untested.Store(false) // back on a tested version, or allowed by the operator
	r.until("second copy published", func() bool { return r.state(id).State == StateDone })
	if r.jobCount() != 2 {
		t.Fatalf("jobs %d", r.jobCount())
	}
}
