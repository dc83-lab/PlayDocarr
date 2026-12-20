package tools

import (
	"bytes"
	"strings"
	"testing"
)

// adtsFrame builds one ADTS frame (no CRC) with the given configuration and
// payload length.
func adtsFrame(profile, freq, channels, payload int) []byte {
	n := 7 + payload
	h := []byte{
		0xFF, 0xF1,
		byte(profile<<6 | freq<<2 | channels>>2),
		byte((channels&3)<<6 | (n>>11)&3),
		byte(n >> 3),
		byte((n&7)<<5 | 0x1F),
		0xFC,
	}
	return append(h, bytes.Repeat([]byte{0xAA}, payload)...)
}

func TestParseADTS(t *testing.T) {
	var one []byte
	for range 3 {
		one = append(one, adtsFrame(1, 3, 2, 20)...)
	}
	got, err := parseADTS(bytes.NewReader(one))
	if err != nil || len(got) != 1 || got[0] != (ADTSConfig{Profile: 1, FrequencyIndex: 3, Channels: 2}) {
		t.Fatalf("one configuration: %+v %v", got, err)
	}

	change := append(append([]byte{}, one...), adtsFrame(1, 3, 6, 30)...)
	got, err = parseADTS(bytes.NewReader(change))
	if err != nil || len(got) != 2 || got[1].Channels != 6 {
		t.Fatalf("a channel change mid-stream: %+v %v", got, err)
	}

	for name, b := range map[string][]byte{
		"empty":          nil,
		"no sync":        append([]byte{0x00}, one...),
		"truncated":      one[:len(one)-5],
		"short header":   one[:4],
		"length too low": {0xFF, 0xF1, 0x50, 0x80, 0x00, 0x1F, 0xFC},
	} {
		if _, err := parseADTS(bytes.NewReader(b)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRawStreamArgs(t *testing.T) {
	a, err := ffmpegRawStreamArgs("/m/a.ts", 2)
	if err != nil || !strings.Contains(strings.Join(a, " "), "-map 0:2 -c copy -f data -") {
		t.Fatalf("%v %v", a, err)
	}
	if _, err := ffmpegRawStreamArgs("/m/a.ts", -1); err == nil {
		t.Fatal("a negative stream index was accepted")
	}
}
