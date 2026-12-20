package store

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// A pick is kept once per file and survives a restart; a second pick takes the
// first one's place; clearing says whether there was one; a pick dropped for
// its changed file never takes a newer pick along.
func TestSubtitlePicks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dpd.db")
	s := open(t, path)
	pick := func(id string, size int64, track int) diagnose.SubtitlePick {
		return diagnose.SubtitlePick{SourceID: id, ItemID: "i-" + id, Size: size, MTime: 1700000000, Streams: "streams",
			Track: diagnose.SubtitleTrack{Index: track, Language: "eng"}, PickedAt: time.Unix(1700000100, 5).UTC()}
	}
	old, now, other := pick("a", 10, 2), pick("a", 11, 3), pick("b", 10, 4)
	for _, p := range []diagnose.SubtitlePick{old, other, now} {
		if err := s.SaveSubtitlePick(p); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	s = open(t, path)
	defer s.Close()
	kept := func() []diagnose.SubtitlePick {
		t.Helper()
		got, err := s.SubtitlePicks()
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := kept(); !reflect.DeepEqual(got, []diagnose.SubtitlePick{now, other}) {
		t.Fatalf("%+v", got)
	}

	if err := s.DropSubtitlePick(old); err != nil || len(kept()) != 2 {
		t.Fatalf("dropping the pick of the file before: %v %+v", err, kept())
	}
	if err := s.DropSubtitlePick(now); err != nil || !reflect.DeepEqual(kept(), []diagnose.SubtitlePick{other}) {
		t.Fatalf("dropped: %v %+v", err, kept())
	}
	if ok, err := s.ClearSubtitlePick("b"); err != nil || !ok || len(kept()) != 0 {
		t.Fatalf("cleared: %v %v %+v", ok, err, kept())
	}
	if ok, err := s.ClearSubtitlePick("b"); err != nil || ok {
		t.Fatalf("cleared again: %v %v", ok, err)
	}
}
