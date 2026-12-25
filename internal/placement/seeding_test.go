package placement

import (
	"strings"
	"testing"
	"time"
)

// The seeding answer in the decisions (docs/decisions/2026-12-09-seeding-signal-from-arr-history.md).

func TestSeedingQuiet(t *testing.T) {
	qNo := Seeding{State: SeedingNo, Source: SourceQBittorrent}
	qYes := Seeding{State: SeedingYes, Source: SourceQBittorrent}
	hint := Seeding{State: SeedingYes, Source: SourceQBittorrentHint}
	unknown := Seeding{State: SeedingUnknown}
	cases := []struct {
		s     Seeding
		links int
		want  bool
	}{
		{Seeding{}, 1, true}, {Seeding{}, 2, false}, {Seeding{}, 0, false}, // not asked: the link rule
		{qNo, 1, true}, {qNo, 3, true}, {qNo, 0, true}, // qBittorrent's "not seeding" counts with another link
		{qYes, 1, false}, {hint, 1, false}, // any seeding holds
		{unknown, 1, false}, {unknown, 2, false}, // qBittorrent cannot be read: one link says nothing
		{Seeding{State: SeedingNo, Source: SourceLinks}, 1, true},
	}
	for _, c := range cases {
		if got := c.s.Quiet(c.links); got != c.want {
			t.Fatalf("%+v links %d: %v", c.s, c.links, got)
		}
	}
}

func TestLaterReplaceDueWith(t *testing.T) {
	qNo := Seeding{State: SeedingNo, Source: SourceQBittorrent}
	if !LaterReplaceDueWith(qNo, 2, 2) || LaterReplaceDueWith(qNo, 2, 1) {
		t.Fatal("qBittorrent's not seeding: due after two quiet scans, whatever the links")
	}
	if LaterReplaceDueWith(Seeding{State: SeedingYes, Source: SourceQBittorrentHint}, 1, 5) {
		t.Fatal("the hint released")
	}
	for links := 0; links < 3; links++ {
		for scans := 0; scans < 4; scans++ {
			if LaterReplaceDueWith(Seeding{}, links, scans) != LaterReplaceDue(links, scans) {
				t.Fatalf("not asked differs from the link rule at %d/%d", links, scans)
			}
		}
	}
}

func TestDecideWaitsOnTheSeedingAnswer(t *testing.T) {
	no := false
	s := Settings{Preset: WaitOneLink, SharedPath: &no}
	f := Facts{GateOpen: true, ExchangeSupported: true, Links: 2, SingleLinkScans: 2, FreeBytes: 100, NeedBytes: 10,
		Seeding: Seeding{State: SeedingNo, Source: SourceQBittorrent}}
	if v := Decide(s, f); v.Action != Exchange {
		t.Fatalf("qBittorrent says not seeding, two quiet scans: %+v", v)
	}
	f.Links, f.Seeding = 1, Seeding{State: SeedingYes, Source: SourceQBittorrent, Reason: "qBittorrent: still seeding as A"}
	if v := Decide(s, f); v.Action != None || v.Reason != "waiting: qBittorrent: still seeding as A" {
		t.Fatalf("%+v", v)
	}
	f.Seeding = Seeding{}
	f.Links = 2
	if v := Decide(s, f); v.Reason != "waiting: the original has 2 links" {
		t.Fatalf("not asked: %+v", v)
	}
}

func TestPurgeAllowedReadsTheSeedingAnswer(t *testing.T) {
	now := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	s := Defaults()
	s.RetentionDays = 0
	h := Held{Since: now, KindsConfirmed: true, FixedHasLibraryName: true, Links: 1,
		Seeding: Seeding{State: SeedingYes, Source: SourceQBittorrent, Reason: "qBittorrent: still seeding as A"}}
	if ok, why := PurgeAllowed(s, h, now); ok || why != "qBittorrent: still seeding as A" {
		t.Fatalf("%v %q", ok, why)
	}
	h.Links, h.Seeding = 2, Seeding{State: SeedingNo, Source: SourceQBittorrent}
	if ok, why := PurgeAllowed(s, h, now); !ok {
		t.Fatalf("qBittorrent says not seeding: %s", why)
	}
	h.Seeding = Seeding{State: SeedingYes, Source: SourceLinks, Reason: "another link to this file exists"}
	if ok, why := PurgeAllowed(s, h, now); ok || !strings.Contains(why, "still linked") {
		t.Fatalf("%v %q", ok, why)
	}
	h.Links = 0
	if ok, why := PurgeAllowed(s, h, now); ok || why != "the link count is unknown" {
		t.Fatalf("%v %q", ok, why)
	}
}
