package server

import (
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/purge"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// An automatic purge run is kept as a run summary of who "automatic", one
// audit row as the server's own act naming the library and the consent, and
// a notification that says no person started it — counts only, no path.
func TestAnAutomaticPurgeIsKeptAuditedAndTold(t *testing.T) {
	nr := newNotifyRig(t, "")
	rc := newReceiver(t)
	nr.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":["purge"],"include_paths":true}`)
	s := New(Config{PurgeRuns: nr.db, Audit: nr.db, Notifier: nr.n})
	since := time.Date(2025, 12, 20, 9, 0, 0, 0, time.UTC)
	item := purge.Candidate{Kind: swap.PurgeUndoneCopy, FixID: "a", Job: "a-1", Name: "/lib/a/.a - copy.mkv.dpd-undone-a-1",
		Size: 4_200_000_000, State: purge.Eligible}
	run := fixqueue.PurgeRun{At: time.Date(2026, 1, 20, 3, 0, 0, 0, time.UTC), Removed: 1, FreedBytes: 4_200_000_000,
		Root: "/lib", Consent: &since, Acted: []fixqueue.PurgeAction{{Item: item, JobID: "a-1-purge-x", Outcome: fixqueue.PurgeRemoved}}}
	s.AutoPurgeFinished(run)

	last, ok, err := nr.db.LastPurgeRun()
	if err != nil || !ok || last.Who != store.PurgeWhoAutomatic || last.Removed != 1 || last.FreedBytes != 4_200_000_000 {
		t.Fatalf("summary: %+v %v %v", last, ok, err)
	}
	rows, err := nr.db.AuditRows(10, 0)
	if err != nil || len(rows) == 0 {
		t.Fatalf("audit: %v %v", rows, err)
	}
	a := rows[0]
	if a.Method != "SERVER" || a.Route != AutoPurgeRoute || a.Role != "server" || a.Target != "/lib" ||
		a.TokenName != "automatic, consent given 2025-12-20" || a.Outcome != store.AuditOK {
		t.Fatalf("audit row: %+v", a)
	}
	eventuallyTrue(t, "the notification", func() bool { return len(rc.got()) == 1 })
	got := rc.got()[0]
	if got["kind"] != "purge" || got["title"] != "Automatic purge: 1 hidden name deleted" {
		t.Fatalf("%v", got)
	}
	if text := got["text"].(string); !strings.Contains(text, "automatic, consent given 2025-12-20") ||
		!strings.Contains(text, "4.2 GB freed") || strings.Contains(text, "/lib") {
		t.Fatalf("text %q", text)
	}

	// A refused run is audited as an error and kept, but tells nobody.
	refused := fixqueue.PurgeRun{At: run.At.Add(time.Hour), Root: "/lib", Consent: &since, StopCode: fixqueue.PurgeStopRefused,
		Stopped: "refused", Acted: []fixqueue.PurgeAction{{Item: item, Outcome: fixqueue.PurgeRefused}}}
	s.AutoPurgeFinished(refused)
	rows, _ = nr.db.AuditRows(10, 0)
	if rows[0].Outcome != store.AuditError || rows[0].Code != fixqueue.PurgeStopRefused {
		t.Fatalf("refused audit row: %+v", rows[0])
	}
	time.Sleep(20 * time.Millisecond)
	if len(rc.got()) != 1 {
		t.Fatalf("a refused run was told: %v", rc.got())
	}
}

// An automatic run on a library without the purge consent removed an
// original a person asked to delete: the audit row, the notification and the
// summary say so, never "automatic" alone or a consent that was not given.
func TestAnAutomaticPurgeOfAReleasedOriginalSaysWhoAsked(t *testing.T) {
	nr := newNotifyRig(t, "")
	rc := newReceiver(t)
	nr.put(`{"webhook":{"enabled":true,"url":"` + rc.srv.URL + `"},"events":["purge"],"include_paths":true}`)
	s := New(Config{PurgeRuns: nr.db, Audit: nr.db, Notifier: nr.n})
	item := purge.Candidate{Kind: swap.PurgeReleasedOriginal, FixID: "a", Job: "a-1-later", Name: "/lib/a/.a.mkv.dpd-original-a-1-later",
		Size: 9_000_000_000, State: purge.Eligible}
	run := fixqueue.PurgeRun{At: time.Date(2026, 1, 20, 3, 0, 0, 0, time.UTC), Removed: 1, FreedBytes: 9_000_000_000,
		Root: "/lib", Acted: []fixqueue.PurgeAction{{Item: item, JobID: "a-1-later-purge-x", Outcome: fixqueue.PurgeRemoved}}}
	s.AutoPurgeFinished(run)

	rows, err := nr.db.AuditRows(10, 0)
	if err != nil || len(rows) == 0 || rows[0].TokenName != fixqueue.ReleasedBy || rows[0].Route != AutoPurgeRoute {
		t.Fatalf("audit: %+v %v", rows, err)
	}
	eventuallyTrue(t, "the notification", func() bool { return len(rc.got()) == 1 })
	text := rc.got()[0]["text"].(string)
	if !strings.Contains(text, "originals a person asked to delete") || strings.Contains(text, "for that library") ||
		strings.Contains(text, "consent given") || strings.Contains(text, "/lib") {
		t.Fatalf("text %q", text)
	}
}
