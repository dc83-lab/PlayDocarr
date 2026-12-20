package fix

import "testing"

// The words a person approves follow the fix's own rule by channel count.
func TestAddedTrackWords(t *testing.T) {
	const tail = ", set as the default; the original track stays"
	for _, c := range []struct {
		codec    string
		channels int
		want     string
	}{
		{"dts", 6, "an E-AC-3 5.1 track at 640 kb/s made from the DTS track" + tail},
		{"truehd", 8, "an E-AC-3 5.1 (downmixed from 7.1) track at 640 kb/s made from the TrueHD track" + tail},
		{"dts", 2, "an E-AC-3 stereo track at 256 kb/s made from the DTS track" + tail},
		{"dts", 1, "an E-AC-3 mono track at 128 kb/s made from the DTS track" + tail},
		{"dts", 5, "an E-AC-3 5-channel track at 640 kb/s made from the DTS track" + tail},
		{"truehd", 0, "an E-AC-3 track made from the TrueHD track (its layout and bitrate follow the original's)" + tail},
	} {
		if got := AddedTrackWords(c.codec, c.channels); got != c.want {
			t.Errorf("%s %d: %q", c.codec, c.channels, got)
		}
	}
}
