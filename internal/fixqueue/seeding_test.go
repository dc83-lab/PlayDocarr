package fixqueue

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/seeding"
)

// The seeding answer of the connectors (docs/decisions/2026-12-09-seeding-signal-from-arr-history.md)
// in the replace after seeding and in the originals list.

func qbitSays(state, torrent string) func(seeding.File) seeding.Answer {
	return func(seeding.File) seeding.Answer {
		a := seeding.Answer{State: state, Source: seeding.SourceQBittorrent, Torrent: torrent}
		if state == seeding.Seeding {
			a.Reason = "qBittorrent: still seeding as " + torrent
		} else {
			a.Reason = "qBittorrent: " + torrent + " is stopped, no longer seeding"
		}
		return a
	}
}

// laterRig is a fix on a `wait for one link` library, published side by side
// while a second link (a torrent client's) holds the original.
func laterRig(t *testing.T) (*rig, string, func() []string, func() LaterReplace) {
	t.Helper()
	openGate(t)
	r, _, _ := replaceRig(t, placement.WaitOneLink)
	r.start()
	target := r.film("A", 10)
	if err := os.Link(target.ServerPath, filepath.Join(r.scratch, "torrent-A.mkv")); err != nil {
		t.Fatal(err)
	}
	r.enqueue(target)
	r.until("published side by side", func() bool { recs, _ := r.store.Fixes(); return recs[0].State == StateDone })
	id := r.mustOneID()
	if _, err := r.w.Confirm(id); err != nil {
		t.Fatal(err)
	}
	turn := func() []string {
		r.clk.Advance(placement.LinkScanEvery)
		return r.w.laterReplaceTurn(context.Background())
	}
	lr := func() LaterReplace {
		rec := r.state(id)
		if rec.LaterReplace == nil {
			return LaterReplace{}
		}
		return *rec.LaterReplace
	}
	return r, id, turn, lr
}

// A definite "not seeding" from qBittorrent is a quiet scan although another
// link exists; the two-scans rule stays, and the copy then takes the
// original's place.
func TestReplaceAfterSeedingQBittorrentNotSeedingCountsWithAnotherLink(t *testing.T) {
	r, id, turn, lr := laterRig(t)
	r.setSeeding(qbitSays(seeding.NotSeeding, "A.2026.torrent"))
	if got := turn(); got != nil || lr().SingleLinkScans != 1 || lr().Links != 2 {
		t.Fatalf("first quiet scan: %v %+v", got, lr())
	}
	if n := lr().Note; !strings.Contains(n, "qBittorrent: A.2026.torrent is stopped") || !strings.Contains(n, "1 of 2 scans") {
		t.Fatalf("note %q", n)
	}
	if s := lr().Seeding; s == nil || s.Source != seeding.SourceQBittorrent || s.State != seeding.NotSeeding || s.Torrent != "A.2026.torrent" {
		t.Fatalf("seeding %+v", s)
	}
	if got := turn(); len(got) != 1 || got[0] != id {
		t.Fatalf("not replaced after two quiet scans: %v %+v", got, lr())
	}
	if rec := r.state(id); !rec.Result.Replaced {
		t.Fatalf("%+v", rec.Result)
	}
	r.mu.Lock()
	asked := append([]seeding.File(nil), r.seedAsked...)
	r.mu.Unlock()
	if len(asked) == 0 || asked[0].Path != r.state(id).LocalPath || asked[0].Size != 10 || asked[0].Links != 0 {
		t.Fatalf("asked %+v", asked)
	}
}

// Any "seeding" holds: qBittorrent's answer for a single-linked original
// resets the quiet scans and keeps the copy side by side.
func TestReplaceAfterSeedingQBittorrentSeedingHoldsAtOneLink(t *testing.T) {
	r, id, turn, lr := laterRig(t)
	os.Remove(filepath.Join(r.scratch, "torrent-A.mkv")) // one link now
	if got := turn(); got != nil || lr().SingleLinkScans != 1 {
		t.Fatalf("one link, nothing asked: %v %+v", got, lr())
	}
	r.setSeeding(qbitSays(seeding.Seeding, "A.2026.torrent"))
	if got := turn(); got != nil || lr().SingleLinkScans != 0 {
		t.Fatalf("held: %v %+v", got, lr())
	}
	if n := lr().Note; n != "qBittorrent: still seeding as A.2026.torrent; the copy stays side by side" {
		t.Fatalf("note %q", n)
	}
	r.setSeeding(func(seeding.File) seeding.Answer {
		return seeding.Answer{State: seeding.Seeding, Source: seeding.SourceQBittorrentHint, Torrent: "Pack",
			Reason: "may still be seeding: qBittorrent has a file of the same name and size in Pack"}
	})
	for range 3 {
		if got := turn(); got != nil || lr().SingleLinkScans != 0 || !strings.Contains(lr().Note, "same name and size") {
			t.Fatalf("the hint released: %v %+v", got, lr())
		}
	}
	if r.state(id).Result.Replaced {
		t.Fatal("replaced while seeding")
	}
}

// A connector that could not answer falls to the link count: two links hold
// as before, and the note of the failure is kept on the scan.
func TestReplaceAfterSeedingConnectorDownFallsToLinks(t *testing.T) {
	r, _, turn, lr := laterRig(t)
	r.setSeeding(func(seeding.File) seeding.Answer {
		return seeding.Answer{State: seeding.NotKnown, Reason: "the link count is unknown",
			Notes: []string{"qBittorrent could not be read: unreachable"}}
	})
	if got := turn(); got != nil || lr().SingleLinkScans != 0 || !strings.Contains(lr().Note, "2 links") {
		t.Fatalf("%v %+v", got, lr())
	}
	s := lr().Seeding
	if s == nil || s.State != seeding.Seeding || s.Source != seeding.SourceLinks || len(s.Notes) != 1 {
		t.Fatalf("seeding %+v", s)
	}
}

// Without connectors the scan stores the link count's own answer, so the
// seeding list and notice always name the signal that holds the copy.
func TestReplaceAfterSeedingWithoutConnectorsRecordsTheLinkAnswer(t *testing.T) {
	_, _, turn, lr := laterRig(t)
	if got := turn(); got != nil || !strings.Contains(lr().Note, "still has 2 links") {
		t.Fatalf("%v %+v", got, lr())
	}
	if s := lr().Seeding; s == nil || s.State != seeding.Seeding || s.Source != seeding.SourceLinks || len(s.Notes) != 0 {
		t.Fatalf("seeding %+v", s)
	}
}

// The originals list says which signal held a film.
func TestKeptOriginalSaysWhichSignalHeldIt(t *testing.T) {
	cases := []struct {
		name     string
		link     bool
		answer   func(seeding.File) seeding.Answer
		eligible bool
		hold     string
		source   string
		reason   string
	}{
		{"qBittorrent seeding at one link", false, qbitSays(seeding.Seeding, "A.2026.torrent"), false, HoldSeeding,
			seeding.SourceQBittorrent, "qBittorrent: still seeding as A.2026.torrent; it can be deleted once seeding ends"},
		{"same-name hint", false, func(seeding.File) seeding.Answer {
			return seeding.Answer{State: seeding.Seeding, Source: seeding.SourceQBittorrentHint, Torrent: "Pack",
				Reason: "may still be seeding: qBittorrent has a file of the same name and size in Pack"}
		}, false, HoldSeeding, seeding.SourceQBittorrentHint, "may still be seeding"},
		{"another link, connectors asked", true, func(seeding.File) seeding.Answer {
			return seeding.Answer{State: seeding.NotKnown, Reason: "the link count is unknown"}
		}, false, HoldSeeding, seeding.SourceLinks, "2 links, probably still seeding"},
		{"qBittorrent stopped, another link", true, qbitSays(seeding.NotSeeding, "A.2026.torrent"), false, "", "",
			"another name still holds this file, so deleting it would free nothing"},
		{"qBittorrent stopped, one link", false, qbitSays(seeding.NotSeeding, "A.2026.torrent"), true, "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			openGate(t)
			r, _, sw, rec := keptRig(t)
			if tc.link {
				if err := os.Link(rec.LocalPath, filepath.Join(r.scratch, "torrent.mkv")); err != nil {
					t.Fatal(err)
				}
			}
			r.setSeeding(tc.answer)
			ko := onlyKept(t, r.w)
			if ko.Eligible != tc.eligible || ko.Hold != tc.hold || ko.HoldSource != tc.source || !strings.Contains(ko.Reason, tc.reason) {
				t.Fatalf("%+v", ko)
			}
			if tc.eligible {
				return
			}
			_, err := r.w.DeleteOriginals(context.Background(), map[string]string{rec.ID: "x"}, "owner")
			if err == nil || len(sw.replaces()) != 0 {
				t.Fatalf("deleted while held: %v", err)
			}
		})
	}
}

// One link while qBittorrent cannot be read: the note promises no replace.
func TestReplaceAfterSeedingUnreadQBittorrentPromisesNothing(t *testing.T) {
	r, _, turn, lr := laterRig(t)
	r.setSeeding(func(seeding.File) seeding.Answer { return seeding.Unread("unreachable") })
	os.Remove(filepath.Join(r.scratch, "torrent-A.mkv")) // one link now
	for range 3 {
		if got := turn(); got != nil || lr().SingleLinkScans != 0 || lr().Note != "qBittorrent could not be read: unreachable; the copy stays side by side" {
			t.Fatalf("%v %+v", got, lr())
		}
	}
}
