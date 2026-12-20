package fixqueue

import (
	"errors"
	"testing"
	"time"
)

func TestNewIDsKeepsTheReplacedOnesOnce(t *testing.T) {
	r := newRig(t)
	r.build()
	was := FileIDs{ItemID: "i1", SourceID: "s1", CopySourceID: "c1"}
	if err := r.store.SaveFix(Record{ID: "f1", ItemID: "i1", SourceID: "s1", CopySourceID: "c1", State: StateDone}); err != nil {
		t.Fatal(err)
	}
	now := FileIDs{ItemID: "i7", SourceID: "s7", CopySourceID: "c7"}
	rec, changed, err := r.w.NewIDs("f1", was, now)
	if err != nil || !changed || rec.IDs() != now || len(rec.PastIDs) != 1 || rec.PastIDs[0].FileIDs != was ||
		!rec.PastIDs[0].Until.Equal(r.clk.Now()) {
		t.Fatalf("%+v %v %v", rec, changed, err)
	}
	if got, _, _ := r.store.Fix("f1"); got.IDs() != now || len(got.PastIDs) != 1 {
		t.Fatalf("stored: %+v", got)
	}
	// The same change again, or one from a stale reading, stores nothing.
	for _, to := range []FileIDs{now, {ItemID: "i9", SourceID: "s9"}} {
		if rec, changed, err := r.w.NewIDs("f1", was, to); err != nil || changed || rec.IDs() != now || len(rec.PastIDs) != 1 {
			t.Fatalf("%v: %+v %v %v", to, rec, changed, err)
		}
	}
	if rec, changed, _ := r.w.NewIDs("f1", now, now); changed || len(rec.PastIDs) != 1 {
		t.Fatalf("an unchanged set: %+v", rec)
	}
	if _, _, err := r.w.NewIDs("none", was, now); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestNewIDsLearnsTheCopyIDQuietly(t *testing.T) {
	r := newRig(t)
	r.build()
	if err := r.store.SaveFix(Record{ID: "f1", ItemID: "i1", SourceID: "s1", State: StateDone}); err != nil {
		t.Fatal(err)
	}
	was := FileIDs{ItemID: "i1", SourceID: "s1"}
	now := FileIDs{ItemID: "i1", SourceID: "s1", CopySourceID: "c1"}
	rec, changed, err := r.w.NewIDs("f1", was, now)
	if err != nil || changed || rec.CopySourceID != "c1" || len(rec.PastIDs) != 0 {
		t.Fatalf("%+v %v %v", rec, changed, err)
	}
	// An empty source id is never stored.
	if rec, _, _ := r.w.NewIDs("f1", now, FileIDs{ItemID: "i1"}); rec.SourceID != "s1" {
		t.Fatalf("%+v", rec)
	}
}

func TestNewIDsKeepsAtMostMaxPastIDs(t *testing.T) {
	r := newRig(t)
	r.build()
	if err := r.store.SaveFix(Record{ID: "f1", SourceID: "s0", State: StateDone}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= MaxPastIDs+3; i++ {
		r.clk.Advance(time.Minute)
		was := FileIDs{SourceID: "s" + string(rune('a'+i-1))}
		if i == 1 {
			was.SourceID = "s0"
		}
		if _, changed, err := r.w.NewIDs("f1", was, FileIDs{SourceID: "s" + string(rune('a'+i))}); err != nil || !changed {
			t.Fatal(i, changed, err)
		}
	}
	got, _, _ := r.store.Fix("f1")
	if len(got.PastIDs) != MaxPastIDs || got.PastIDs[len(got.PastIDs)-1].SourceID != "s"+string(rune('a'+MaxPastIDs+2)) {
		t.Fatalf("%+v", got.PastIDs)
	}
}
