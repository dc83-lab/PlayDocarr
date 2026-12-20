package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// assJSON is ffprobe's output for one ASS track as ffprobeASSEventsArgs asks
// for it (recorded 2026-12-11 from a Matroska sample; the second packet's
// dump is one full line and a short one).
const assJSON = `{
    "packets": [
        {
            "pts": 510,
            "duration": 700,
            "data": "\n00000000: 302c 302c 4465 6661 756c 742c 2c30 2c30  0,0,Default,,0,0\n00000010: 2c30 2c2c 7b5c 6931 7d4c 6561 6e2c 2069  ,0,,{\\i1}Lean, i\n00000020: 6e67 7b5c 6930 7d20 776f 7264 735c 4e6e  ng{\\i0} words\\Nn\n00000030: 6578 74                                  ext\n"
        },
        {
            "pts": 2110,
            "duration": 300,
            "data": "\n00000000: 312c 302c 4465 6661 756c 742c 2c30 2c30  1,0,Default,,0,0\n00000010: 2c30 2c2c                                ,0,,\n"
        }
    ],
    "streams": [
        {
            "index": 2,
            "codec_name": "ass",
            "codec_type": "subtitle",
            "time_base": "1/1000"
        }
    ]
}`

func TestParseASSEvents(t *testing.T) {
	got, err := parseASSEvents([]byte(assJSON), 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []SubtitleEvent{
		{PTS: 510, HasPTS: true, Duration: 700, Text: `{\i1}Lean, ing{\i0} words\Nnext`},
		{PTS: 2110, HasPTS: true, Duration: 300, Text: ``},
	}
	if got.TimeBase != "1/1000" || got.Codec != "ass" || len(got.Events) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got.Events[i] != want[i] {
			t.Errorf("event %d: %+v, want %+v", i+1, got.Events[i], want[i])
		}
	}
}

func TestParseASSEventsRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		json   string
		stream int
		want   string
	}{
		"another stream": {assJSON, 3, "the file has no stream 3"},
		"not ASS": {strings.Replace(assJSON, `"codec_name": "ass"`, `"codec_name": "subrip"`, 1), 2,
			"stream 2 is subtitle subrip, not an ASS/SSA subtitle"},
		"no duration":   {strings.Replace(assJSON, `"duration": 300,`, ``, 1), 2, "packet 2 of stream 2 has no duration"},
		"zero duration": {strings.Replace(assJSON, `"duration": 300,`, `"duration": 0,`, 1), 2, "packet 2 of stream 2 has no duration"},
		"too few fields": {strings.Replace(assJSON, `2c30 2c2c                                ,0,,`, `2c30 2020                                ,0  `, 1), 2,
			"packet 2 of stream 2: not an ASS event"},
		"a gap in the dump": {strings.Replace(assJSON, `00000030: 6578 74`, `00000040: 6578 74`, 1), 2, "offset, want 00000030"},
		"not JSON":          {`{"packets": [`, 2, "output unreadable"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseASSEvents([]byte(tc.json), tc.stream)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
		})
	}
	_, err := parseASSEvents([]byte(strings.Replace(assJSON, `"codec_type": "subtitle"`, `"codec_type": "audio"`, 1)), 2)
	if !errors.Is(err, ErrExtractSRTRefused) {
		t.Errorf("an audio stream: %v, want ErrExtractSRTRefused", err)
	}
	// A packet without a timestamp is read; the proof decides about it.
	ev, err := parseASSEvents([]byte(strings.Replace(assJSON, `"pts": 2110,`, ``, 1)), 2)
	if err != nil || ev.Events[1].HasPTS {
		t.Errorf("no pts: %+v %v", ev, err)
	}
}

func TestParseHexDump(t *testing.T) {
	full := "00000000: 3031 3233 3435 3637 3839 6162 6364 6566  0123456789abcdef\n"
	for name, tc := range map[string]struct {
		dump, want, err string
	}{
		"empty":                {"\n", "", ""},
		"one short line":       {"\n00000000: 4869 21                                  Hi!\n", "Hi!", ""},
		"a full line":          {full, "0123456789abcdef", ""},
		"text with two spaces": {"00000000: 6120 2062                                a  b\n", "a  b", ""},
		"full then short":      {full + "00000010: 7a                                       z\n", "0123456789abcdefz", ""},
		"short then more":      {"00000000: 4869                                     Hi\n00000002: 21                                       !\n", "", "follows a short line"},
		"wrong offset":         {full + "00000020: 7a                                       z\n", "", "want 00000010"},
		"no offset":            {"4869 21  Hi!\n", "", "has no offset"},
		"not hex":              {"00000000: 48zz                                     H?\n", "", "unreadable bytes"},
		"too long":             {"00000000: 3031 3233 3435 3637 3839 6162 6364 6566 6768  x\n", "", "unreadable bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseHexDump(tc.dump)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("error %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || string(got) != tc.want {
				t.Fatalf("%q %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestASSEventsArgs(t *testing.T) {
	got := strings.Join(ffprobeASSEventsArgs("/media/a film.mkv", 3), " ")
	want := "-v error -select_streams 3 -show_entries stream=index,codec_type,codec_name,time_base:packet=pts,duration,data -show_data -of json file:/media/a film.mkv"
	if got != want {
		t.Errorf("args\n%s\nwant\n%s", got, want)
	}
}

func TestASSEventsNeedsFFprobe(t *testing.T) {
	var s *Set
	if _, err := s.ASSEvents(context.Background(), "/x.mkv", 0); !errors.Is(err, ErrToolMissing) {
		t.Errorf("nil set: %v", err)
	}
	if _, err := (&Set{FFprobePath: "/bin/ffprobe"}).ASSEvents(context.Background(), "/x.mkv", -1); err == nil {
		t.Error("a negative stream index was accepted")
	}
}
