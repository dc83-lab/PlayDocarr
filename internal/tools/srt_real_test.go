package tools

// Real-file test of ExtractSRT: an ASS script written here, muxed by ffmpeg
// into Matroska beside a picture and an SRT track, then converted. Skips when
// ffmpeg or ffprobe is not on PATH (or not where PLAYDOCARR_FFMPEG / PLAYDOCARR_FFPROBE
// point), or when this build lacks an encoder it needs.

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// sampleASS covers what a conversion meets in films: styled spans, a line
// placed by \pos, an empty event, two events that overlap in time (on
// different layers), a \N line break and non-ASCII text.
const sampleASS = "\ufeff[Script Info]\n" +
	"ScriptType: v4.00+\n" +
	"PlayResX: 320\n" +
	"PlayResY: 180\n" +
	"\n" +
	"[V4+ Styles]\n" +
	"Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\n" +
	"Style: Default,Sans,20,&H00FFFFFF,&H000000FF,&H00000000,&H00000000,0,0,0,0,100,100,0,0,1,1,0,2,10,10,10,1\n" +
	"Style: Sign,Serif,16,&H0000FFFF,&H000000FF,&H00000000,&H00000000,-1,0,0,0,100,100,0,0,1,1,0,8,10,10,10,1\n" +
	"\n" +
	"[Events]\n" +
	"Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n" +
	"Dialogue: 0,0:00:00.50,0:00:01.20,Default,,0,0,0,,{\\i1}Leaning{\\i0} words\n" +
	"Dialogue: 0,0:00:01.30,0:00:02.00,Sign,,0,0,0,,{\\pos(40,30)}A sign up top\n" +
	"Dialogue: 0,0:00:02.10,0:00:02.40,Default,,0,0,0,,\n" +
	"Dialogue: 0,0:00:02.50,0:00:03.50,Default,,0,0,0,,First voice\\Nsecond line\n" +
	"Dialogue: 1,0:00:03.00,0:00:04.00,Default,,0,0,0,,{\\b1}Over{\\b0} the top\n" +
	"Dialogue: 0,0:00:04.10,0:00:04.90,Default,,0,0,0,,Привіт, café — 日本語\n"

// srtCue is one parsed cue: times as written, text with its lines joined by
// "\n".
type srtCue struct {
	start, end, text string
}

var srtTiming = regexp.MustCompile(`^(\d\d:\d\d:\d\d,\d\d\d) --> (\d\d:\d\d:\d\d,\d\d\d)$`)

// parseSRTForTest reads cues: a number line, a timing line, text lines up to a
// blank line.
func parseSRTForTest(t *testing.T, b []byte) []srtCue {
	t.Helper()
	var cues []srtCue
	blocks := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(b), "\r\n", "\n")), "\n\n")
	for _, blk := range blocks {
		lines := strings.Split(blk, "\n")
		if len(lines) < 2 {
			t.Fatalf("cue %q has no timing line", blk)
		}
		m := srtTiming.FindStringSubmatch(lines[1])
		if m == nil {
			t.Fatalf("cue %q: timing line %q", blk, lines[1])
		}
		cues = append(cues, srtCue{m[1], m[2], strings.Join(lines[2:], "\n")})
	}
	return cues
}

func TestRealExtractSRT(t *testing.T) {
	s := realSet(t)
	needEncoders(t, s, "libx264", "srt", "ass")
	ctx := realCtx(t)
	dir := t.TempDir()
	ass := filepath.Join(dir, "sample.ass")
	srt := filepath.Join(dir, "sample.srt")
	for p, b := range map[string]string{
		ass: sampleASS,
		srt: "1\n00:00:00,500 --> 00:00:01,000\nPlain line\n",
	} {
		if err := os.WriteFile(p, []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	in := filepath.Join(dir, "h264-srt-ass.mkv")
	ffGen(t, s, "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=5", "-i", srt, "-i", ass,
		"-map", "0:v", "-map", "1:s", "-map", "2:s",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		"-c:s:0", "srt", "-c:s:1", "ass",
		"-metadata:s:s:1", "language=ukr",
		"-f", "matroska", in)
	p, err := s.ProbeFile(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Streams) != 3 || p.Streams[1].CodecName != "subrip" || p.Streams[2].CodecName != "ass" {
		t.Fatalf("sample is not what the test built: %+v", p.Streams)
	}

	// The SRT track is refused before anything runs.
	out := claim(t, in, ".h264-srt-ass.ukr.srt.dpd-partial")
	if _, err := s.ExtractSRT(ctx, in, 1, out); err == nil || !strings.Contains(err.Error(), "subrip") {
		t.Fatalf("an SRT source was not refused: %v", err)
	}

	if _, err := s.ExtractSRT(ctx, in, 2, out); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("converted:\n%s", b)
	// No ASS override tag survives but the alignment SRT players read.
	if left := regexp.MustCompile(`\{\\[^}]*\}`).FindAllString(string(b), -1); len(left) != 1 || left[0] != `{\an8}` {
		t.Errorf("ASS override tags left in the SRT: %q", left)
	}
	got := parseSRTForTest(t, b)
	// Every event at its own times, in time order, the overlapping pair kept
	// as overlapping cues. Italic and bold come out as SRT's tags, each
	// style's face, size and colour as a <font> tag, the Sign style's top
	// alignment as {\an8}; the \pos is lost. The empty event is a cue with
	// nothing to show. Observed on 2026-12-11 with the Homebrew ffmpeg.
	const sans = `<font face="Sans" size="20">`
	want := []srtCue{
		{"00:00:00,500", "00:00:01,200", sans + "<i>Leaning</i> words</font>"},
		{"00:00:01,300", "00:00:02,000", `<font face="Serif" color="#ffff00"><b>{\an8}A sign up top</b></font>`},
		{"00:00:02,100", "00:00:02,400", sans + "</font>"},
		{"00:00:02,500", "00:00:03,500", sans + "First voice\nsecond line</font>"},
		{"00:00:03,000", "00:00:04,000", sans + "<b>Over</b> the top</font>"},
		{"00:00:04,100", "00:00:04,900", sans + "Привіт, café — 日本語</font>"},
	}
	if len(got) != len(want) {
		t.Fatalf("%d cues, want %d: %q", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("cue %d: %q, want %q", i+1, got[i], want[i])
		}
	}
	if b, _ := os.ReadFile(in); len(b) == 0 {
		t.Fatal("the source is gone")
	}

	// The source's events as the proof reads them: every Dialogue line of
	// the script in its packet, times in milliseconds, Text as written.
	ev, err := s.ASSEvents(ctx, in, 2)
	if err != nil {
		t.Fatal(err)
	}
	wantEv := []SubtitleEvent{
		{PTS: 500, HasPTS: true, Duration: 700, Text: `{\i1}Leaning{\i0} words`},
		{PTS: 1300, HasPTS: true, Duration: 700, Text: `{\pos(40,30)}A sign up top`},
		{PTS: 2100, HasPTS: true, Duration: 300, Text: ``},
		{PTS: 2500, HasPTS: true, Duration: 1000, Text: `First voice\Nsecond line`},
		{PTS: 3000, HasPTS: true, Duration: 1000, Text: `{\b1}Over{\b0} the top`},
		{PTS: 4100, HasPTS: true, Duration: 800, Text: `Привіт, café — 日本語`},
	}
	if ev.TimeBase != "1/1000" || ev.Codec != "ass" || len(ev.Events) != len(wantEv) {
		t.Fatalf("events %+v", ev)
	}
	for i := range wantEv {
		if ev.Events[i] != wantEv[i] {
			t.Errorf("event %d: %+v, want %+v", i+1, ev.Events[i], wantEv[i])
		}
	}
	if _, err := s.ASSEvents(ctx, in, 1); !errors.Is(err, ErrExtractSRTRefused) {
		t.Errorf("events of the SRT track: %v, want ErrExtractSRTRefused", err)
	}
}
