package mediaserver

import (
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// The number inside the film is the same whichever side of the film's streams
// the server numbers the separate files on, and however many there are. Where
// there is no such number, the selection says why.
func TestFilmSubtitleCountsInsideTheFilm(t *testing.T) {
	picture := func(i int) Stream { return Stream{Type: "Video", Index: i} }
	sound := func(i int) Stream { return Stream{Type: "Audio", Index: i} }
	sub := func(i int) Stream { return Stream{Type: "Subtitle", Index: i} }
	beside := func(s Stream) Stream { s.External = true; return s }
	const (
		unknown = diagnose.SelectionUnknown
		off     = diagnose.SelectionOff
		track   = diagnose.SelectionTrack
		file    = diagnose.SelectionFile
	)
	for _, c := range []struct {
		name    string
		streams []Stream
		on      int
		want    int // -1 = no track of the film
		sel     diagnose.SubtitleSelection
	}{
		{"no separate file", []Stream{picture(0), sound(1), sub(2), sub(3)}, 3, 3, track},
		{"one before", []Stream{beside(sub(0)), picture(1), sound(2), sub(3), sub(4)}, 4, 3, track},
		{"two before", []Stream{beside(sub(0)), beside(sub(1)), picture(2), sound(3), sub(4), sub(5)}, 4, 2, track},
		{"a subtitle and a sound file before", []Stream{beside(sub(0)), beside(sound(1)), picture(2), sound(3), sub(4)}, 4, 2, track},
		{"two after", []Stream{picture(0), sound(1), sub(2), sub(3), beside(sub(4)), beside(sub(5))}, 3, 3, track},
		{"numbered after, listed first", []Stream{beside(sub(4)), picture(0), sound(1), sub(2), sub(3)}, 2, 2, track},
		{"the separate file itself, before", []Stream{beside(sub(0)), picture(1), sound(2), sub(3)}, 0, -1, file},
		{"the separate file itself, after", []Stream{picture(0), sound(1), sub(2), beside(sub(3))}, 3, -1, file},
		{"not a subtitle", []Stream{picture(0), sound(1), sub(2)}, 1, -1, unknown},
		{"a separate sound file", []Stream{picture(0), sub(1), beside(sound(2))}, 2, -1, unknown},
		{"not in the list", []Stream{picture(0), sound(1), sub(2)}, 7, -1, unknown},
		{"two under one number", []Stream{picture(0), sub(2), beside(sub(2))}, 2, -1, unknown},
		{"no list", nil, 2, -1, unknown},
		{"off", []Stream{picture(0), sub(1)}, -1, -1, off},
		{"off, no list", nil, -1, -1, off},
		{"a number that means nothing", []Stream{picture(0), sub(1)}, -2, -1, unknown},
	} {
		got, sel := FilmSubtitle(c.streams, &c.on)
		if (got == nil) != (c.want < 0) || got != nil && *got != c.want || sel != c.sel {
			t.Errorf("%s: %v %q, want %d %q", c.name, got, sel, c.want, c.sel)
		}
	}
	if got, sel := FilmSubtitle([]Stream{sub(0)}, nil); got != nil || sel != unknown {
		t.Errorf("the server did not say: %v %q", got, sel)
	}
}
