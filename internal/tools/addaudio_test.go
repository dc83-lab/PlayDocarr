package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// capturedEncoders is the start and a few lines of `ffmpeg -hide_banner
// -encoders` from ffmpeg 9.1 (2026-12-10), with lines whose names merely
// contain "eac3" or "ac3".
const capturedEncoders = `Encoders:
 V..... = Video
 A..... = Audio
 S..... = Subtitle
 .F.... = Frame-level multithreading
 ..S... = Slice-level multithreading
 ...X.. = Codec is experimental
 ....B. = Supports draw_horiz_band
 .....D = Supports direct rendering method 1
 ------
 V....D libx264              libx264 H.264 / AVC / MPEG-4 AVC / MPEG-4 part 10 (codec h264)
 A....D ac3                  ATSC A/52A (AC-3)
 A....D ac3_fixed            ATSC A/52A (AC-3) (codec ac3)
 A..X.D dca                  DCA (DTS Coherent Acoustics) (codec dts)
 A....D eac3                 ATSC A/52 E-AC-3
 A..X.D truehd               TrueHD
 S..... srt                  SubRip subtitle (codec subrip)
`

// addAudioFixture is a DTS-like 5.1 source with video (0), the DTS track (1),
// a second audio track (2), a subtitle (3) and a font attachment (4), and the
// empty output a job claimed next to it.
func addAudioFixture(t *testing.T) AddAudioSpec {
	t.Helper()
	dir := t.TempDir()
	a := AddAudioSpec{
		In: filepath.Join(dir, "Film: part 1.mkv"), Out: filepath.Join(dir, ".Film.mkv.j1.dpd-partial"),
		Streams: []int{0, 1, 2, 3, 4}, Source: 1, After: 4,
		Layout: Layout51Side, Rate: Rate48k, Bitrate: Bitrate640,
		Language: "eng", Title: "E-AC-3 5.1(side) (from DTS)", ClearDefault: 1,
	}
	if err := os.WriteFile(a.In, []byte("MEDIA bytes"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.Out, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAddAudioArgs(t *testing.T) {
	a := AddAudioSpec{In: "/in.mkv", Out: "/out.mkv", Streams: []int{0, 1, 2, 3, 4}, Source: 1, After: 4,
		Layout: Layout51Side, Rate: Rate48k, Bitrate: Bitrate640, Language: "eng", Title: "E-AC-3 5.1(side) (from DTS)", ClearDefault: 1}
	want := []string{"-nostdin", "-hide_banner", "-y", "-i", "file:/in.mkv",
		"-map", "0:0", "-map", "0:1", "-map", "0:2", "-map", "0:3", "-map", "0:1", "-map", "0:4",
		"-map_metadata", "0", "-map_chapters", "0",
		"-c", "copy", "-c:4", "eac3", "-b:4", "640k", "-ch_layout:4", "5.1(side)", "-ar:4", "48000",
		"-disposition:4", "default", "-disposition:1", "-default",
		"-metadata:s:4", "language=eng", "-metadata:s:4", "title=E-AC-3 5.1(side) (from DTS)",
		"-f", "matroska", "file:/out.mkv"}
	if got := ffmpegAddAudioArgs(a); !slices.Equal(got, want) {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}

	// The new track last, no flag cleared, no tags: stereo at 44.1 kHz.
	a = AddAudioSpec{In: "/in.mkv", Out: "/out.mkv", Streams: []int{0, 1}, Source: 1, After: 2,
		Layout: LayoutStereo, Rate: Rate44k1, Bitrate: Bitrate256, ClearDefault: -1}
	got := strings.Join(ffmpegAddAudioArgs(a), " ")
	wantS := "-nostdin -hide_banner -y -i file:/in.mkv -map 0:0 -map 0:1 -map 0:1 -map_metadata 0 -map_chapters 0 " +
		"-c copy -c:2 eac3 -b:2 256k -ch_layout:2 stereo -ar:2 44100 -disposition:2 default -f matroska file:/out.mkv"
	if got != wantS {
		t.Fatalf("\n got %s\nwant %s", got, wantS)
	}

	// The new track first: every copied stream moves up by one.
	a = AddAudioSpec{In: "/in.mkv", Out: "/out.mkv", Streams: []int{1, 0}, Source: 1, After: 0,
		Layout: LayoutMono, Rate: Rate32k, Bitrate: Bitrate128, ClearDefault: 1}
	got = strings.Join(ffmpegAddAudioArgs(a), " ")
	wantS = "-nostdin -hide_banner -y -i file:/in.mkv -map 0:1 -map 0:1 -map 0:0 -map_metadata 0 -map_chapters 0 " +
		"-c copy -c:0 eac3 -b:0 128k -ch_layout:0 mono -ar:0 32000 -disposition:0 default -disposition:1 -default -f matroska file:/out.mkv"
	if got != wantS {
		t.Fatalf("\n got %s\nwant %s", got, wantS)
	}
}

func TestAddAudioWritesTheClaimedFile(t *testing.T) {
	s := fakeSet(t)
	a := addAudioFixture(t)
	t.Setenv(envArgs, strings.Join(ffmpegAddAudioArgs(a), "\x1f"))
	before, _ := os.Stat(a.Out)
	res, err := s.AddAudio(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(a.Out)
	if b, _ := os.ReadFile(a.Out); string(b) != "ADDAUDIO:MEDIA bytes" || !os.SameFile(before, after) {
		t.Fatalf("output %q, same file %v", b, os.SameFile(before, after))
	}
	if !strings.Contains(res.Messages, "harmless warning") {
		t.Fatalf("messages %q", res.Messages)
	}
	if b, _ := os.ReadFile(a.In); string(b) != "MEDIA bytes" {
		t.Fatal("the source changed")
	}
}

func TestAddAudioFailureLeavesTheClaimToItsOwner(t *testing.T) {
	for _, mode := range []string{"addaudio_fail", "no_output"} {
		t.Run(mode, func(t *testing.T) {
			s := fakeSet(t)
			a := addAudioFixture(t)
			t.Setenv(envArgs, strings.Join(ffmpegAddAudioArgs(a), "\x1f"))
			t.Setenv(envMode, mode)
			_, err := s.AddAudio(context.Background(), a)
			var te *ToolError
			if !errors.As(err, &te) || te.Tool != FFmpeg {
				t.Fatalf("want an ffmpeg tool error, got %v", err)
			}
			if mode == "addaudio_fail" && !strings.Contains(err.Error(), "Error while opening encoder") {
				t.Fatalf("stderr not kept: %v", err)
			}
			if mode == "no_output" && !strings.Contains(err.Error(), "wrote no file") {
				t.Fatalf("got %v", err)
			}
			if _, err := os.Lstat(a.Out); err != nil {
				t.Fatalf("the primitive removed the caller's claim: %v", err)
			}
		})
	}
}

func TestAddAudioRefusesBadSpecs(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "addaudio_fail") // were anything to run, the claim would change
	for name, edit := range map[string]func(*AddAudioSpec){
		"relative output":       func(a *AddAudioSpec) { a.Out = "out.mkv" },
		"relative input":        func(a *AddAudioSpec) { a.In = "in.mkv" },
		"unclean path":          func(a *AddAudioSpec) { a.In = filepath.Dir(a.In) + "/../x/in.mkv" },
		"same path":             func(a *AddAudioSpec) { a.In = a.Out },
		"missing input":         func(a *AddAudioSpec) { a.In = filepath.Join(filepath.Dir(a.In), "nope.mkv") },
		"output not empty":      func(a *AddAudioSpec) { os.WriteFile(a.Out, []byte("published copy"), 0o600) },
		"output missing":        func(a *AddAudioSpec) { os.Remove(a.Out) },
		"output is a dir":       func(a *AddAudioSpec) { os.Remove(a.Out); os.Mkdir(a.Out, 0o700) },
		"no streams":            func(a *AddAudioSpec) { a.Streams = nil },
		"stream twice":          func(a *AddAudioSpec) { a.Streams = []int{0, 1, 1, 3} },
		"negative stream":       func(a *AddAudioSpec) { a.Streams = []int{0, 1, -2} },
		"source not copied":     func(a *AddAudioSpec) { a.Source = 7 },
		"position past the end": func(a *AddAudioSpec) { a.After = 6 },
		"negative position":     func(a *AddAudioSpec) { a.After = -1 },
		"clears another flag":   func(a *AddAudioSpec) { a.ClearDefault = 2 },
		"clears the new track":  func(a *AddAudioSpec) { a.ClearDefault = 4 },
		"unknown layout":        func(a *AddAudioSpec) { a.Layout = "7.1" },
		"unnamed layout":        func(a *AddAudioSpec) { a.Layout = "FC+LFE" },
		"empty layout":          func(a *AddAudioSpec) { a.Layout = "" },
		"96 kHz":                func(a *AddAudioSpec) { a.Rate = 96000 },
		"zero rate":             func(a *AddAudioSpec) { a.Rate = 0 },
		"odd bitrate":           func(a *AddAudioSpec) { a.Bitrate = 1536 },
		"control in title":      func(a *AddAudioSpec) { a.Title = "E-AC-3\nlanguage=fra" },
		"long title":            func(a *AddAudioSpec) { a.Title = strings.Repeat("x", 65) },
		"bad UTF-8 language":    func(a *AddAudioSpec) { a.Language = "\xff" },
		"control in language":   func(a *AddAudioSpec) { a.Language = "en\x00g" },
	} {
		a := addAudioFixture(t)
		edit(&a)
		before, _ := os.ReadFile(a.Out)
		if _, err := s.AddAudio(context.Background(), a); err == nil || errors.As(err, new(*ToolError)) {
			t.Errorf("%s: not refused before running: %v", name, err)
		}
		if after, _ := os.ReadFile(a.Out); string(after) != string(before) {
			t.Errorf("%s: the output was touched", name)
		}
	}
	// The source copy before the new track keeps its own index.
	a := addAudioFixture(t)
	a.After, a.ClearDefault = 1, 2
	t.Setenv(envArgs, strings.Join(ffmpegAddAudioArgs(a), "\x1f"))
	t.Setenv(envMode, "")
	if _, err := s.AddAudio(context.Background(), a); err != nil {
		t.Fatalf("source copy after the new track: %v", err)
	}
	// A title of exactly 64 bytes is accepted.
	a = addAudioFixture(t)
	a.Title = strings.Repeat("é", 32)
	t.Setenv(envArgs, strings.Join(ffmpegAddAudioArgs(a), "\x1f"))
	if _, err := s.AddAudio(context.Background(), a); err != nil {
		t.Fatalf("64-byte title: %v", err)
	}
}

func TestAddAudioMissingToolAndCancel(t *testing.T) {
	var nilSet *Set
	if _, err := nilSet.AddAudio(context.Background(), addAudioFixture(t)); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("nil set: %v", err)
	}
	s := fakeSet(t)
	a := addAudioFixture(t)
	t.Setenv(envArgs, strings.Join(ffmpegAddAudioArgs(a), "\x1f"))
	t.Setenv(envMode, "hang")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.AddAudio(ctx, a); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "add audio cancelled") {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("cancel took too long")
	}
	if _, err := os.Lstat(a.Out); err != nil {
		t.Fatalf("the primitive removed the caller's claim: %v", err)
	}
}

func TestAudioLayouts(t *testing.T) {
	ls := AudioLayouts()
	if len(ls) != 14 || ls[0] != LayoutMono || ls[len(ls)-1].Channels() != 6 {
		t.Fatalf("layouts %v", ls)
	}
	for name, ch := range map[string]int{"mono": 1, "stereo": 2, "5.1(side)": 6, "5.1": 6, "5.0(side)": 5, "quad": 4, "3.0(back)": 3} {
		if l, ok := AudioLayoutNamed(name); !ok || l.Channels() != ch {
			t.Errorf("%s: %v %d", name, ok, l.Channels())
		}
	}
	for _, name := range []string{"7.1", "6.1", "hexagonal", "2 channels (FC+LFE)", "", "downmix"} {
		if _, ok := AudioLayoutNamed(name); ok {
			t.Errorf("%q accepted", name)
		}
	}
}

func TestDecodeAudioArgs(t *testing.T) {
	got := strings.Join(ffmpegDecodeAudioArgs("/a b.mkv", 2, "11.500000", "1.000000", "1.250000", LayoutStereo), " ")
	want := "-nostdin -v error -ss 11.500000 -i file:/a b.mkv -ss 1.000000 -t 1.250000 -map 0:2 -vn -sn -dn " +
		"-ch_layout stereo -ar 48000 -c:a pcm_f32le -f f32le -"
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	got = strings.Join(ffmpegDecodeAudioArgs("/a.mkv", 1, "", "0.500000", "1.250000", LayoutMono), " ")
	want = "-nostdin -v error -i file:/a.mkv -ss 0.500000 -t 1.250000 -map 0:1 -vn -sn -dn " +
		"-ch_layout mono -ar 48000 -c:a pcm_f32le -f f32le -"
	if got != want {
		t.Fatalf("no seek:\n got %s\nwant %s", got, want)
	}
}

// The demuxer seeks DecodePreroll before the window, never before the
// start; the decoder cuts the rest.
func TestDecodeSeek(t *testing.T) {
	for _, tc := range []struct {
		at         time.Duration
		seek, trim string
	}{
		{0, "", "0.000000"},
		{500 * time.Millisecond, "", "0.500000"},
		{time.Second, "", "1.000000"},
		{1500 * time.Millisecond, "0.500000", "1.000000"},
		{95*time.Second + 250*time.Millisecond, "94.250000", "1.000000"},
	} {
		if seek, trim := decodeSeek(tc.at); seek != tc.seek || trim != tc.trim {
			t.Errorf("at %v: %q %q, want %q %q", tc.at, seek, trim, tc.seek, tc.trim)
		}
	}
}

func TestDecodeAudio(t *testing.T) {
	s := fakeSet(t)
	media, _ := fixture(t, "film.mkv")
	got, err := s.DecodeAudio(context.Background(), media, 2, 3*time.Second, 500*time.Millisecond, Layout51Side)
	if err != nil {
		t.Fatal(err)
	}
	want := float32(0.25) + float32(2)/10 // the fake's value for stream 2
	if len(got) != 24000*6 || got[0] != want || got[len(got)-1] != want {
		t.Fatalf("%d samples, first %v", len(got), got[0])
	}
}

func TestDecodeAudioRefusals(t *testing.T) {
	s := fakeSet(t)
	media, _ := fixture(t, "film.mkv")
	ctx := context.Background()
	type call struct {
		set     *Set
		path    string
		stream  int
		at, dur time.Duration
		layout  AudioLayout
	}
	for name, c := range map[string]call{
		"negative stream":  {s, media, -1, 0, time.Second, LayoutStereo},
		"negative start":   {s, media, 1, -time.Second, time.Second, LayoutStereo},
		"empty window":     {s, media, 1, 0, 0, LayoutStereo},
		"too long":         {s, media, 1, 0, 11 * time.Second, LayoutStereo},
		"unknown layout":   {s, media, 1, 0, time.Second, "7.1"},
		"not a file":       {s, filepath.Dir(media), 1, 0, time.Second, LayoutStereo},
		"no ffmpeg (nil)":  {nil, media, 1, 0, time.Second, LayoutStereo},
		"no ffmpeg (path)": {&Set{}, media, 1, 0, time.Second, LayoutStereo},
	} {
		if _, err := c.set.DecodeAudio(ctx, c.path, c.stream, c.at, c.dur, c.layout); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for mode, want := range map[string]string{
		"decode_flood":  "longer than the window",
		"decode_ragged": "mid-frame",
		"ffmpeg_fail":   "matches no streams",
	} {
		t.Setenv(envMode, mode)
		_, err := s.DecodeAudio(ctx, media, 1, 0, time.Second, LayoutStereo)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", mode, err)
		}
	}
}

// The cap holds the window asked for plus one second, never the whole film.
func TestDecodeCap(t *testing.T) {
	if got, want := decodeCap(MaxDecodeWindow, Layout51Side), int64(11*48000*6*4); got != want {
		t.Fatalf("cap %d, want %d", got, want)
	}
	if got, want := decodeCap(500*time.Millisecond, LayoutMono), int64((24000+48000)*4); got != want {
		t.Fatalf("cap %d, want %d", got, want)
	}
}

func TestParseEncoders(t *testing.T) {
	names, err := parseEncoders(capturedEncoders)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"libx264", "ac3", "ac3_fixed", "dca", "eac3", "truehd", "srt"}; !slices.Equal(names, want) {
		t.Fatalf("names %v", names)
	}
	for _, bad := range []string{"", "Encoders:\n V..... = Video\n", "ffmpeg: unrecognized option\n"} {
		if _, err := parseEncoders(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestHasEncoder(t *testing.T) {
	s := fakeSet(t)
	ctx := context.Background()
	for name, want := range map[string]bool{"eac3": true, "dca": true, "ac3": true, "e": false, "eac": false, "ac3_fixe": false, "libfdk_aac": false} {
		got, err := s.HasEncoder(ctx, name)
		if err != nil || got != want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	for _, bad := range []string{"", "eac3 ", "-encoders", "EAC3"} {
		if _, err := s.HasEncoder(ctx, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := (*Set)(nil).HasEncoder(ctx, "eac3"); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("nil set: %v", err)
	}
}
