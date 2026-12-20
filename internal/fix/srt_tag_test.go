package fix

import "testing"

// ffprobe gives a Matroska track-level TITLE tag as "TITLE": the title check
// reads it whatever the letter case.
func TestTagFoldReadsTheTitleInAnyCase(t *testing.T) {
	for tags, want := range map[*map[string]string]string{
		{"title": "Full"}:                    "Full",
		{"TITLE": "Full", "language": "eng"}: "Full",
		{"Title": "Full"}:                    "Full",
		{"language": "eng"}:                  "",
	} {
		if got := tagFold(*tags, "title"); got != want {
			t.Errorf("%v: %q, want %q", *tags, got, want)
		}
	}
}
