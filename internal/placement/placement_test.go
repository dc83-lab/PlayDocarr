package placement

import (
	"strings"
	"testing"
	"time"
)

// What a person reads before approving a lossy fix: nothing about deletion
// where the original stays, the time and "cannot come back" where it goes.
func TestLossyOriginalNote(t *testing.T) {
	s := Defaults()
	s.Preset = SideBySide
	if n := LossyOriginalNote(s, true); n != "" {
		t.Fatalf("keep both: %q", n)
	}
	s.Preset, s.AutoPurge, s.RetentionDays = WaitOneLink, true, 3
	if n := LossyOriginalNote(s, false); n != "" {
		t.Fatalf("gate shut: %q", n)
	}
	for _, c := range []struct {
		preset Preset
		auto   bool
		days   int
		want   string
	}{
		{WaitOneLink, true, 3, "deleted 3 days after the copy is verified"},
		{WaitOneLink, true, 1, "deleted 1 day after the copy is verified"},
		{ReplaceKeep, true, 0, "deleted at the first quiet moment after the copy is verified"},
		{WaitOneLink, false, 14, "when you delete it (a purge you start), 14 days"},
		{ReplaceKeep, false, 0, "when you delete it (a purge you start), as soon as"},
	} {
		s.Preset, s.AutoPurge, s.RetentionDays = c.preset, c.auto, c.days
		n := LossyOriginalNote(s, true)
		if !strings.Contains(n, c.want) || !strings.Contains(n, "cannot come back") || !strings.Contains(n, "seeding") {
			t.Fatalf("%+v: %q", c, n)
		}
	}
}

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }

func TestDecide(t *testing.T) {
	ok := Facts{GateOpen: true, ExchangeSupported: true, Links: 2, FreeBytes: 100, NeedBytes: 10}
	single := ok
	single.Links, single.SingleLinkScans = 1, 2
	cases := []struct {
		name  string
		s     Settings
		f     Facts
		want  Action
		offer bool
	}{
		{"report only acts on nothing", Settings{Preset: ReportOnly}, ok, None, false},
		{"unknown preset acts on nothing", Settings{Preset: "auto"}, ok, None, false},
		{"side by side acts before the gate", Settings{Preset: SideBySide}, Facts{FreeBytes: 100, NeedBytes: 10}, PlaceBy, false},
		{"unknown space need", Settings{Preset: SideBySide}, Facts{FreeBytes: 100}, None, false},
		{"below the floor", Settings{Preset: SideBySide, FloorBytes: 95}, Facts{FreeBytes: 100, NeedBytes: 10}, None, false},
		{"replace before the gate offers side by side", Settings{Preset: ReplaceKeep, SharedPath: no()}, Facts{ExchangeSupported: true, Links: 2, FreeBytes: 100, NeedBytes: 10}, None, true},
		{"replace with the shared-path question unanswered", Settings{Preset: ReplaceKeep}, ok, None, false},
		{"replace where the client seeds the library file", Settings{Preset: ReplaceKeep, SharedPath: yes()}, ok, None, true},
		{"replace on a filesystem that refused the exchange", Settings{Preset: ReplaceKeep, SharedPath: no()}, Facts{GateOpen: true, Links: 2, FreeBytes: 100, NeedBytes: 10}, None, true},
		{"replace when the extension changes", Settings{Preset: ReplaceKeep, SharedPath: no()}, Facts{GateOpen: true, ExchangeSupported: true, ExtensionChanges: true, Links: 2, FreeBytes: 100, NeedBytes: 10}, None, true},
		{"replace with unknown links", Settings{Preset: ReplaceKeep, SharedPath: no()}, Facts{GateOpen: true, ExchangeSupported: true, FreeBytes: 100, NeedBytes: 10}, None, false},
		{"replace while seeding", Settings{Preset: ReplaceKeep, SharedPath: no()}, ok, Exchange, false},
		{"wait while linked", Settings{Preset: WaitOneLink, SharedPath: no()}, ok, None, false},
		{"wait after one single-link scan", Settings{Preset: WaitOneLink, SharedPath: no()}, Facts{GateOpen: true, ExchangeSupported: true, Links: 1, SingleLinkScans: 1, FreeBytes: 100, NeedBytes: 10}, None, false},
		{"wait after two single-link scans", Settings{Preset: WaitOneLink, SharedPath: no()}, single, Exchange, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := Decide(c.s, c.f)
			if v.Action != c.want || v.OfferSideBySide != c.offer {
				t.Fatalf("got %+v, want action %s offer %v", v, c.want, c.offer)
			}
			if v.Action == None && v.Reason == "" {
				t.Fatal("a refusal must say why")
			}
		})
	}
}

func TestPublishMode(t *testing.T) {
	qNo := Seeding{State: SeedingNo, Source: SourceQBittorrent}
	qYes := Seeding{State: SeedingYes, Source: SourceQBittorrent, Reason: "qBittorrent: still seeding as A"}
	hint := Seeding{State: SeedingYes, Source: SourceQBittorrentHint, Reason: "may still be seeding"}
	for _, c := range []struct {
		p     Preset
		s     Seeding
		links int
		want  Action
		why   string
	}{
		{ReplaceKeep, qYes, 3, Exchange, ""}, // at once whatever the seeding answer
		{ReplaceKeep, Seeding{}, 0, Exchange, ""},
		{WaitOneLink, Seeding{}, 1, Exchange, ""}, // nothing links it: not seeding
		{WaitOneLink, qNo, 3, Exchange, ""},       // qBittorrent's definite no beats the links
		{WaitOneLink, Seeding{State: SeedingNo, Source: SourceLinks}, 1, Exchange, ""},
		{WaitOneLink, Seeding{}, 2, PlaceBy, "2 links"},
		{WaitOneLink, Seeding{}, 0, PlaceBy, "not known"},
		{WaitOneLink, qYes, 1, PlaceBy, "still seeding as A"},
		{WaitOneLink, hint, 1, PlaceBy, "may still be seeding"},
		{WaitOneLink, Seeding{State: SeedingUnknown}, 0, PlaceBy, "not known"},
		{ReportOnly, qNo, 1, None, "not a replace preset"},
		{SideBySide, qNo, 1, None, "not a replace preset"},
		{"auto", qNo, 1, None, "not a replace preset"},
	} {
		if a, why := PublishMode(c.p, c.s, c.links); a != c.want || !strings.Contains(why, c.why) || (c.why == "") != (why == "") {
			t.Errorf("%s %+v links %d: %s %q, want %s %q", c.p, c.s, c.links, a, why, c.want, c.why)
		}
	}
}

func TestLaterReplaceDue(t *testing.T) {
	cases := []struct {
		links, scans int
		want         bool
	}{
		{0, 5, false}, // unknown link count
		{2, 5, false}, // still linked
		{1, 0, false},
		{1, 1, false},
		{1, 2, true},
		{1, 3, true},
	}
	for _, c := range cases {
		if got := LaterReplaceDue(c.links, c.scans); got != c.want {
			t.Fatalf("links %d scans %d: got %v", c.links, c.scans, got)
		}
	}
}

func TestRecommended(t *testing.T) {
	cases := []struct {
		gate, m1 bool
		want     Preset
	}{
		{false, true, SideBySide},
		{false, false, SideBySide},
		{true, false, WaitOneLink},
		{true, true, ReplaceKeep},
	}
	for _, c := range cases {
		if got := Recommended(c.gate, c.m1); got != c.want {
			t.Errorf("Recommended(%v,%v) = %s, want %s", c.gate, c.m1, got, c.want)
		}
	}
}

func TestPurgeAllowed(t *testing.T) {
	now := time.Date(2026, 11, 21, 3, 0, 0, 0, time.UTC)
	old := now.Add(-15 * 24 * time.Hour)
	s := Defaults()
	cases := []struct {
		name string
		h    Held
		hold bool
		want bool
	}{
		{"all conditions, one link", Held{Since: old, KindsConfirmed: true, FixedHasLibraryName: true, Links: 1}, true, true},
		{"still linked, hold on", Held{Since: old, KindsConfirmed: true, FixedHasLibraryName: true, Links: 2}, true, false},
		{"still linked, hold off", Held{Since: old, KindsConfirmed: true, FixedHasLibraryName: true, Links: 2}, false, true},
		{"superseded by an upgrade, linked, kinds confirmed", Held{Since: old, KindsConfirmed: true, Links: 2}, true, true},
		{"kinds not confirmed is never purged", Held{Since: old, Links: 1}, true, false},
		{"retention not passed", Held{Since: now.Add(-time.Hour), KindsConfirmed: true, FixedHasLibraryName: true, Links: 1}, true, false},
		{"open conflict", Held{Since: old, KindsConfirmed: true, OpenConflict: true, FixedHasLibraryName: true, Links: 1}, true, false},
		{"unknown link count", Held{Since: old, KindsConfirmed: true, FixedHasLibraryName: true}, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := s
			st.HoldWhileLinked = c.hold
			got, why := PurgeAllowed(st, c.h, now)
			if got != c.want || (!got && why == "") {
				t.Fatalf("got %v %q, want %v", got, why, c.want)
			}
		})
	}
}

func TestSettingsValidate(t *testing.T) {
	if err := Defaults().Validate(); err != nil {
		t.Fatalf("defaults invalid: %v", err)
	}
	if Defaults().Preset != ReportOnly {
		t.Fatal("the default must be report only")
	}
	bad := []Settings{
		{Preset: "auto", Label: "x", RetentionDays: 1},
		{Preset: ReplaceKeep, Label: "x", RetentionDays: 1},
		{Preset: WaitOneLink, Label: "x", RetentionDays: 1},
		{Preset: SideBySide, Label: "", RetentionDays: 1},
		{Preset: SideBySide, Label: "x", RetentionDays: -1},
		{Preset: SideBySide, Label: "x", RetentionDays: MaxRetentionDays + 1},
		{Preset: SideBySide, Label: "x", RetentionDays: 1, FloorBytes: -1},
		{Preset: ReplaceKeep, SharedPath: yes(), Label: "x", RetentionDays: 1},
		{Preset: WaitOneLink, SharedPath: yes(), Label: "x", RetentionDays: 1},
	}
	for i, s := range bad {
		if s.Validate() == nil {
			t.Errorf("case %d: %+v accepted", i, s)
		}
	}
	good := Settings{Preset: ReplaceKeep, SharedPath: no(), Label: "x", RetentionDays: 1}
	if err := good.Validate(); err != nil {
		t.Fatalf("answered replace rejected: %v", err)
	}
	seeded := Settings{Preset: SideBySide, SharedPath: yes(), Label: "x", RetentionDays: 1}
	if err := seeded.Validate(); err != nil {
		t.Fatalf("side by side on a seeded library rejected: %v", err)
	}
	// 0 days: at the first idle moment after the copy is verified and published.
	zero := Settings{Preset: WaitOneLink, SharedPath: no(), Label: "x", RetentionDays: 0}
	if err := zero.Validate(); err != nil {
		t.Fatalf("retention 0 rejected: %v", err)
	}
}

func TestPurgeAllowedWithNoRetention(t *testing.T) {
	now := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	s := Defaults()
	s.RetentionDays = 0
	h := Held{Since: now, KindsConfirmed: true, FixedHasLibraryName: true, Links: 1}
	if ok, why := PurgeAllowed(s, h, now); !ok {
		t.Fatalf("0 days: held at the moment of the publish: %s", why)
	}
	// Every other rule still holds at 0 days.
	h.Links = 2
	if ok, _ := PurgeAllowed(s, h, now); ok {
		t.Fatal("0 days must not lift hold-while-linked")
	}
	h.Links, h.KindsConfirmed = 1, false
	if ok, why := PurgeAllowed(s, h, now); ok || why != "the fix kind is not confirmed on the device" {
		t.Fatalf("0 days must not lift the confirmed kinds: %v %q", ok, why)
	}
	// The caller's reason why the kinds are not confirmed is the one given.
	h.KindsWhy = "the kind is not tested on the device"
	if ok, why := PurgeAllowed(s, h, now); ok || why != h.KindsWhy {
		t.Fatalf("%v %q", ok, why)
	}
}

func TestReplacePreset(t *testing.T) {
	cases := []struct {
		m1   bool
		want Preset
	}{
		{false, WaitOneLink},
		{true, ReplaceKeep},
	}
	for _, c := range cases {
		if got := ReplacePreset(c.m1); got != c.want {
			t.Errorf("ReplacePreset(%v) = %s, want %s", c.m1, got, c.want)
		}
	}
}

func TestOriginalsView(t *testing.T) {
	now := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	cur := Defaults()
	cur.SharedPath, cur.FloorBytes, cur.Label = no(), 7, "dp"
	if o := OriginalsOf(cur); o.Choice != NotFixing {
		t.Fatalf("report only reads as %q", o.Choice)
	}

	rep, err := WithOriginals(cur, Replace, "", 3, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Preset != WaitOneLink || rep.RetentionDays != 3 || !rep.AutoPurge || rep.AutoPurgeSince == nil || !rep.AutoPurgeSince.Equal(now) {
		t.Fatalf("replace: %+v", rep)
	}
	if rep.FloorBytes != 7 || rep.Label != "dp" || *rep.SharedPath {
		t.Fatalf("replace changed other fields: %+v", rep)
	}
	if err := rep.Validate(); err != nil {
		t.Fatalf("replace invalid: %v", err)
	}
	if o := OriginalsOf(rep); o.Choice != Replace || o.KeepOriginalDays != 3 || !o.AutoPurge {
		t.Fatalf("replace view: %+v", o)
	}

	// Changing the days later keeps the time the consent was first given.
	again, err := WithOriginals(rep, Replace, "", 0, false, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if again.RetentionDays != 0 || !again.AutoPurgeSince.Equal(now) {
		t.Fatalf("consent time moved: %+v", again)
	}

	// Keep both withdraws the consent.
	kb, err := WithOriginals(again, KeepBoth, "", 99, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if kb.Preset != SideBySide || kb.AutoPurge || kb.AutoPurgeSince != nil || kb.RetentionDays != 0 {
		t.Fatalf("keep both: %+v", kb)
	}
	if o := OriginalsOf(kb); o.Choice != KeepBoth {
		t.Fatalf("keep both view: %+v", o)
	}

	// Report only stops fixing and withdraws the consent; the days, floor and label stay.
	ro, err := WithOriginals(rep, NotFixing, "", 99, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if ro.Preset != ReportOnly || ro.AutoPurge || ro.AutoPurgeSince != nil || ro.RetentionDays != 3 || ro.FloorBytes != 7 || ro.Label != "dp" {
		t.Fatalf("report only: %+v", ro)
	}
	if o := OriginalsOf(ro); o.Choice != NotFixing {
		t.Fatalf("report only view: %+v", o)
	}

	if s, _ := WithOriginals(cur, Replace, "", 14, true, now); s.Preset != ReplaceKeep {
		t.Fatalf("after M1: %s", s.Preset)
	}

	// The two ways to replace; a save that names none keeps the one in force.
	once, err := WithOriginals(cur, Replace, AtOnce, 3, false, now)
	if err != nil || once.Preset != ReplaceKeep || OriginalsOf(once).ReplaceWhen != AtOnce {
		t.Fatalf("at once: %v %+v", err, once)
	}
	if kept, err := WithOriginals(once, Replace, "", 5, false, now); err != nil || kept.Preset != ReplaceKeep || kept.RetentionDays != 5 {
		t.Fatalf("the way was changed by a save that did not name it: %v %+v", err, kept)
	}
	if back, err := WithOriginals(once, Replace, PerFilm, 3, false, now); err != nil || back.Preset != WaitOneLink || OriginalsOf(back).ReplaceWhen != PerFilm {
		t.Fatalf("per film: %v %+v", err, back)
	}
	if o := OriginalsOf(kb); o.ReplaceWhen != "" {
		t.Fatalf("keep both has a way to replace: %+v", o)
	}

	for _, bad := range []struct {
		choice, when string
		days         int
	}{{"delete", "", 3}, {"", "", 3}, {Replace, "", -1}, {Replace, "", MaxRetentionDays + 1}, {Replace, "later", 3}, {KeepBoth, PerFilm, 3}} {
		if _, err := WithOriginals(cur, bad.choice, bad.when, bad.days, false, now); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

func TestStampConsent(t *testing.T) {
	now := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	forged := now.Add(-365 * 24 * time.Hour)
	off := Defaults()
	on := off
	on.AutoPurge, on.AutoPurgeSince = true, &forged // a client sent its own date
	if s := on.StampConsent(off, now); !s.AutoPurgeSince.Equal(now) {
		t.Fatalf("a client's date was kept: %v", s.AutoPurgeSince)
	}
	prev := off
	prev.AutoPurge, prev.AutoPurgeSince = true, &now
	if s := on.StampConsent(prev, now.Add(time.Hour)); !s.AutoPurgeSince.Equal(now) {
		t.Fatalf("a standing consent was re-dated: %v", s.AutoPurgeSince)
	}
	if s := off.StampConsent(prev, now); s.AutoPurgeSince != nil {
		t.Fatal("a withdrawn consent kept its date")
	}
}
