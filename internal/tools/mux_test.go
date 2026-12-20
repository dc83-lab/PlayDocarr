package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func muxFixture(t *testing.T) MuxSpec {
	t.Helper()
	dir := t.TempDir()
	m := MuxSpec{
		Video:      filepath.Join(dir, "video.hevc"),
		Timestamps: filepath.Join(dir, "ts.txt"),
		Original:   filepath.Join(dir, "Film.mkv"),
		Out:        filepath.Join(dir, ".Film - direct play.mkv.j1.dpd-partial"),
		Language:   "eng", Name: "Main video", Default: true, DefaultDuration: 41_708_333,
	}
	for p, b := range map[string]string{m.Video: "P81 stream", m.Timestamps: "# timestamp format v2\n0\n", m.Original: "orig", m.Out: ""} {
		if err := os.WriteFile(p, []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func expectArgs(t *testing.T, m MuxSpec) {
	a := mkvmergeMuxArgs(muxArgs{out: m.Out, timestamps: m.Timestamps, video: m.Video, original: m.Original,
		language: m.Language, name: m.Name, isDefault: m.Default, colour: m.Colour})
	t.Setenv(envArgs, strings.Join(a, "\x1f"))
}

func TestMuxArgs(t *testing.T) {
	got := strings.Join(mkvmergeMuxArgs(muxArgs{out: "/o", timestamps: "/t", video: "/v", original: "/f", language: "ger", name: "Main", isDefault: true}), " ")
	want := "--command-line-charset UTF-8 --output-charset UTF-8 --quiet --flush-on-close --output /o --timestamps 0:/t --language 0:ger --track-name 0:Main --default-track-flag 0:1 /v --no-video /f"
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	got = strings.Join(mkvmergeMuxArgs(muxArgs{out: "/o", timestamps: "/t", video: "/v", original: "/f"}), " ")
	if got != "--command-line-charset UTF-8 --output-charset UTF-8 --quiet --flush-on-close --output /o --timestamps 0:/t --default-track-flag 0:0 /v --no-video /f" {
		t.Fatalf("no metadata: %s", got)
	}
}

func TestMuxWritesTheClaimedFile(t *testing.T) {
	s := fakeSet(t)
	m := muxFixture(t)
	expectArgs(t, m)
	before, _ := os.Stat(m.Out)
	res, err := s.Mux(context.Background(), m)
	if err != nil || res.Warnings {
		t.Fatalf("%+v %v", res, err)
	}
	after, _ := os.Stat(m.Out)
	if b, _ := os.ReadFile(m.Out); string(b) != "MKV:P81 stream" || !os.SameFile(before, after) {
		t.Fatalf("output %q, same file %v", b, os.SameFile(before, after))
	}
	if dd, err := s.VideoDefaultDuration(context.Background(), m.Out); err != nil || dd != 41_708_333 {
		t.Fatalf("default duration %d %v, want the original's", dd, err)
	}
}

func TestMuxRemovesADefaultDurationTheOriginalLacks(t *testing.T) {
	s := fakeSet(t)
	m := muxFixture(t)
	m.DefaultDuration = 0
	expectArgs(t, m)
	if _, err := s.Mux(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if dd, err := s.VideoDefaultDuration(context.Background(), m.Out); err != nil || dd != 0 {
		t.Fatalf("default duration %d %v, want none", dd, err)
	}
}

func TestMuxHeaderFixFailures(t *testing.T) {
	s := fakeSet(t)
	m := muxFixture(t)
	expectArgs(t, m)
	t.Setenv(envMode, "propedit_fail")
	if _, err := s.Mux(context.Background(), m); err == nil || !strings.Contains(err.Error(), "mkvpropedit") {
		t.Fatalf("got %v", err)
	}
	t.Setenv(envMode, "")
	s.MKVPropEditPath = ""
	m = muxFixture(t)
	expectArgs(t, m)
	if _, err := s.Mux(context.Background(), m); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("no mkvpropedit: %v", err)
	}
	if b, _ := os.ReadFile(m.Out); len(b) != 0 {
		t.Fatalf("mkvmerge ran without mkvpropedit: %q", b)
	}
}

func TestPropEditArgs(t *testing.T) {
	if got := strings.Join(mkvpropeditDefaultDurationArgs("/o.mkv", 41708333), " "); got != "--command-line-charset UTF-8 --output-charset UTF-8 --quiet --flush-on-close /o.mkv --edit track:v1 --set default-duration=41708333" {
		t.Fatal(got)
	}
	if got := strings.Join(mkvpropeditDefaultDurationArgs("/o.mkv", 0), " "); got != "--command-line-charset UTF-8 --output-charset UTF-8 --quiet --flush-on-close /o.mkv --edit track:v1 --delete default-duration" {
		t.Fatal(got)
	}
}

func TestParseVideoDefaultDuration(t *testing.T) {
	for in, want := range map[string]int64{
		`{"tracks":[{"type":"audio","properties":{"default_duration":32000000}},{"type":"video","properties":{"default_duration":41708333}}]}`: 41708333,
		`{"tracks":[{"type":"video","properties":{}}]}`: 0,
	} {
		if got, err := parseVideoDefaultDuration(in); err != nil || got != want {
			t.Errorf("%s: %d %v", in, got, err)
		}
	}
	for _, bad := range []string{`{"tracks":[{"type":"audio","properties":{}}]}`, `{not json`, `{"tracks":[{"type":"video","properties":{"default_duration":-1}}]}`} {
		if _, err := parseVideoDefaultDuration(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	s := fakeSet(t)
	media, _ := fixture(t, "film.mkv")
	t.Setenv(envMode, "identify_garbled")
	if _, err := s.VideoDefaultDuration(context.Background(), media); err == nil {
		t.Error("garbled identification accepted")
	}
	if _, err := s.VideoDefaultDuration(context.Background(), "film.mkv"); err == nil {
		t.Error("relative path accepted")
	}
}

func TestMuxWarningsAreNotFailures(t *testing.T) {
	s := fakeSet(t)
	m := muxFixture(t)
	expectArgs(t, m)
	t.Setenv(envMode, "mux_warn")
	res, err := s.Mux(context.Background(), m)
	if err != nil || !res.Warnings || !strings.Contains(res.Messages, "Warning:") {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestMuxFailures(t *testing.T) {
	s := fakeSet(t)
	for mode, want := range map[string]string{"mux_fail": "fewer entries", "mkvmerge_old": "older than 90", "mkvmerge_garbled": "unrecognised version"} {
		t.Run(mode, func(t *testing.T) {
			m := muxFixture(t)
			expectArgs(t, m)
			t.Setenv(envMode, mode)
			_, err := s.Mux(context.Background(), m)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("got %v", err)
			}
			if mode == "mkvmerge_old" && !errors.Is(err, ErrToolTooOld) {
				t.Fatalf("not ErrToolTooOld: %v", err)
			}
		})
	}
}

func TestMuxRefusesBadSpecs(t *testing.T) {
	s := fakeSet(t)
	for name, edit := range map[string]func(*MuxSpec){
		"relative output":   func(m *MuxSpec) { m.Out = "out.mkv" },
		"unclean path":      func(m *MuxSpec) { m.Video = filepath.Dir(m.Video) + "/../x/video.hevc" },
		"bad language":      func(m *MuxSpec) { m.Language = "--split" },
		"control in name":   func(m *MuxSpec) { m.Name = "a\nb" },
		"missing original":  func(m *MuxSpec) { m.Original = filepath.Join(filepath.Dir(m.Original), "nope.mkv") },
		"output not empty":  func(m *MuxSpec) { os.WriteFile(m.Out, []byte("published copy"), 0o600) },
		"output missing":    func(m *MuxSpec) { os.Remove(m.Out) },
		"negative duration": func(m *MuxSpec) { m.DefaultDuration = -1 },
	} {
		m := muxFixture(t)
		edit(&m)
		if _, err := s.Mux(context.Background(), m); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	var nilSet *Set
	if _, err := nilSet.Mux(context.Background(), muxFixture(t)); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("nil set: %v", err)
	}
}

func TestMuxCancel(t *testing.T) {
	s := fakeSet(t)
	m := muxFixture(t)
	expectArgs(t, m)
	t.Setenv(envMode, "hang")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.Mux(ctx, m); err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("cancel took too long")
	}
}

func TestMKVMergeMajor(t *testing.T) {
	for in, want := range map[string]int{"mkvmerge v103.0 ('x') 64-bit\n": 103, "\ufeffmkvmerge v90.0.1 ('y')": 90, "mkvmerge v74.0.0 ('z')": 74} {
		if got, err := MKVMergeMajor(in); err != nil || got != want {
			t.Errorf("%q: %d %v", in, got, err)
		}
	}
	if _, err := MKVMergeMajor("mkvextract v103.0"); err == nil {
		t.Error("another tool's version accepted")
	}
}
