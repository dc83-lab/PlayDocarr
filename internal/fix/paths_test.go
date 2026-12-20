package fix

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

func TestSiblingPath(t *testing.T) {
	const film = "/lib/films/A Film (2001)/A Film (2001) [Remux-2160p].mkv"
	const ep = "/lib/shows/A Show/Season 01/A Show - S01E02 - Pilot [WEBDL-2160p].mkv"
	for name, c := range map[string]struct{ original, kind, want string }{
		"movie":   {film, diagnose.KindMovie, "/lib/films/A Film (2001)/A Film (2001) - direct play.mkv"},
		"unknown": {film, "", "/lib/films/A Film (2001)/A Film (2001) - direct play.mkv"},
		"episode keeps its episode id": {ep, diagnose.KindEpisode,
			"/lib/shows/A Show/Season 01/A Show - S01E02 - Pilot [WEBDL-2160p] - direct play.mkv"},
		"episode in an mp4": {"/lib/S/Season 1/S S01E01.mp4", diagnose.KindEpisode, "/lib/S/Season 1/S S01E01 - direct play.mkv"},
		// A record journaled before kinds were kept has none: the movie form,
		// the name the job started with, so a resumed attempt finds its copy.
		"pre-change episode record": {ep, "", "/lib/shows/A Show/Season 01/Season 01 - direct play.mkv"},
	} {
		got, err := SiblingPath(c.original, c.kind, "direct play", ".mkv")
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, c.want)
		}
	}
	for name, c := range map[string][4]string{
		"label with slash":    {"/lib/F/F.mkv", "", "a/b", ".mkv"},
		"dot label":           {"/lib/F/F.mkv", "", ".hidden", ".mkv"},
		"empty label":         {"/lib/F/F.mkv", "", "", ".mkv"},
		"control character":   {"/lib/F/F.mkv", "", "a\nb", ".mkv"},
		"no folder":           {"/F.mkv", "", "direct play", ".mkv"},
		"bad extension":       {"/lib/F/F.mkv", "", "x", "mkv"},
		"takes its own name":  {"/lib/F/F - x.mkv", "", "x", ".mkv"},
		"too long":            {"/lib/F/F.mkv", "", strings.Repeat("a", 260), ".mkv"},
		"episode hidden name": {"/lib/S/Season 1/.E1.mkv", diagnose.KindEpisode, "x", ".mkv"},
		"episode no folder":   {"/E1.mkv", diagnose.KindEpisode, "x", ".mkv"},
	} {
		if _, err := SiblingPath(c[0], c[1], c[2], c[3]); !errors.Is(err, ErrBadName) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// A long episode name fits as an original yet not with " - <label>" added:
// the cap holds on the copy's name, and the movie form is not affected.
func TestSiblingPathEpisodeLengthCap(t *testing.T) {
	label, ext := "direct play", ".mkv"
	room := maxName - len(" - "+label+ext)
	fits := "/lib/S/Season 1/" + strings.Repeat("e", room) + ext
	got, err := SiblingPath(fits, diagnose.KindEpisode, label, ext)
	if err != nil || len(filepath.Base(got)) != maxName {
		t.Fatalf("at the cap: %q (%d bytes), %v", filepath.Base(got), len(filepath.Base(got)), err)
	}
	over := "/lib/S/Season 1/" + strings.Repeat("e", room+1) + ext
	if _, err := SiblingPath(over, diagnose.KindEpisode, label, ext); !errors.Is(err, ErrBadName) {
		t.Fatalf("one byte over the cap: %v", err)
	}
	if got, err := SiblingPath(over, diagnose.KindMovie, label, ext); err != nil || got != "/lib/S/Season 1/Season 1 - direct play.mkv" {
		t.Fatalf("movie form of the same file: %q, %v", got, err)
	}
}

func TestPartialPath(t *testing.T) {
	got, err := PartialPath("/lib/F/F - direct play.mkv", "j-42")
	if err != nil || got != "/lib/F/.F - direct play.mkv.j-42.dpd-partial" {
		t.Fatalf("got %q, %v", got, err)
	}
	if filepath.Dir(got) != "/lib/F" {
		t.Fatal("the partial name left the folder")
	}
	long := "/lib/F/" + strings.Repeat("é", 200) + ".mkv"
	got, err = PartialPath(long, "j1")
	base := filepath.Base(got)
	if err != nil || len(base) > maxName || !utf8.ValidString(base) || !strings.HasSuffix(base, ".j1"+PartialSuffix) {
		t.Fatalf("long: %q (%d bytes), %v", base, len(base), err)
	}
	for _, id := range []string{"", "UP", "a/b", "../x", strings.Repeat("a", 33)} {
		if _, err := PartialPath("/lib/F/F.mkv", id); !errors.Is(err, ErrBadName) {
			t.Errorf("job id %q accepted", id)
		}
		if _, err := ScratchDir("/scratch", id); !errors.Is(err, ErrBadName) {
			t.Errorf("job id %q accepted for scratch", id)
		}
	}
}

func TestSpace(t *testing.T) {
	const gB = int64(1e9)
	ok := []Space{
		{FileSize: 46 * gB, SameFS: true, TargetFree: 131 * gB, Reserve: 1.75, Floor: 50 * gB},
		{FileSize: 46 * gB, ScratchFree: 40 * gB, TargetFree: 96 * gB, Reserve: 1.75, Floor: 50 * gB},
	}
	for i, s := range ok {
		if err := s.Check(); err != nil {
			t.Errorf("case %d: %v", i, err)
		}
	}
	short := map[string]Space{
		"one disk":     {FileSize: 46 * gB, SameFS: true, TargetFree: 130 * gB, Reserve: 1.75, Floor: 50 * gB},
		"scratch":      {FileSize: 46 * gB, ScratchFree: 39 * gB, TargetFree: 500 * gB, Reserve: 1.75},
		"target floor": {FileSize: 46 * gB, ScratchFree: 500 * gB, TargetFree: 95 * gB, Reserve: 1.75, Floor: 50 * gB},
	}
	for name, s := range short {
		var nr *ErrNoRoom
		if err := s.Check(); !errors.As(err, &nr) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if err := (Space{FileSize: 0, Reserve: 1.75}).Check(); err == nil {
		t.Error("a zero-size file passed")
	}
}

func TestFreeBytesAndSameFilesystem(t *testing.T) {
	dir := t.TempDir()
	if n, err := FreeBytes(dir); err != nil || n <= 0 {
		t.Fatalf("free %d, %v", n, err)
	}
	same, err := SameFilesystem(dir, filepath.Dir(dir))
	if err != nil || !same {
		t.Fatalf("same %v, %v", same, err)
	}
	if _, err := FreeBytes(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing path gave a free size")
	}
}
