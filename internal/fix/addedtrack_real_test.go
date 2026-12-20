package fix

// Real-file tests of the added-track proof: a DTS film built with ffmpeg's
// generators (the experimental dca encoder, -strict -2), a copy made by
// tools.AddAudio, then StreamIdentityAdded and the decoded-sound check; and
// three copies damaged with plain ffmpeg, each refused by the named check.
// They skip when ffmpeg or ffprobe is missing, and when this ffmpeg lacks an
// encoder they need.
//
// Passing run recorded with ffmpeg 9.1 (Homebrew, macOS arm64) on 2026-12-10:
// the new track's first packet −5 ms and its end +0 ms from the DTS track's;
// at the five points every channel within 0.08 dB, lag 0 to +0.33 ms,
// correlation 0.968 to 0.976. The damaged copies: silent → −131.5 dBFS and
// correlation 0.00; 100 ms late → first packet +95 ms, lag +100 ms;
// re-encoded DTS → packet 1 differs.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// sampleDTSNoise: H.264 + DTS 5.1(side) 48 kHz (default, English) + an SRT
// subtitle + a font attachment + two chapters, in Matroska; three seconds.
// Each channel is its own pink noise at its own level, so a swapped, lost or
// shifted channel shows; the LFE's is low-passed at 80 Hz, as an LFE is.
// Streams: 0 video, 1 DTS, 2 subtitle, 3 attachment.
func sampleDTSNoise(t *testing.T, s *tools.Set, dir string) string {
	requireEncoders(t, s, "libx264", "dca", "srt", "eac3")
	meta := filepath.Join(dir, "chapters.txt")
	srt := filepath.Join(dir, "sample.srt")
	font := filepath.Join(dir, "sample.ttf")
	for p, b := range map[string]string{
		meta: ";FFMETADATA1\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=1500\ntitle=One\n" +
			"[CHAPTER]\nTIMEBASE=1/1000\nSTART=1500\nEND=3000\ntitle=Two\n",
		srt:  "1\n00:00:00,500 --> 00:00:01,200\nFirst line\n\n2\n00:00:01,300 --> 00:00:01,900\nSecond line\n",
		font: strings.Repeat("not really a font\n", 64),
	} {
		if err := os.WriteFile(p, []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=3"}
	for i, amp := range []string{"0.3", "0.25", "0.2", "0.5", "0.15", "0.1"} {
		args = append(args, "-f", "lavfi", "-i",
			"anoisesrc=color=pink:sample_rate=48000:duration=3:amplitude="+amp+":seed="+strconv.Itoa(i+11))
	}
	p := filepath.Join(dir, "h264-dts-noise.mkv")
	args = append(args,
		"-f", "ffmetadata", "-i", meta, "-i", srt,
		"-filter_complex", "[4:a]lowpass=f=80[lfe];[1:a][2:a][3:a][lfe][5:a][6:a]join=inputs=6:channel_layout=5.1(side)[a]",
		"-map", "0:v", "-map", "[a]", "-map", "8:s", "-map_chapters", "7",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p",
		"-c:a", "dca", "-strict", "-2",
		"-c:s", "srt",
		"-attach", font, "-metadata:s:t", "mimetype=application/x-truetype-font",
		"-metadata:s:a:0", "language=eng", "-metadata:s:a:0", "title=DTS 5.1",
		"-disposition:a:0", "default",
		"-f", "matroska", p)
	ffmpegRun(t, s, args...)
	return p
}

// addedDTS is what the encode of sampleDTSNoise's DTS track asks for.
var addedDTS = verify.AddedTrack{Index: 3, Source: 1, Layout: "5.1(side)", Channels: 6, Rate: "48000"}

const addedTitle = "E-AC-3 5.1(side) (from DTS)"

// addedReport runs every added-track check: StreamIdentityAdded, then the
// decoded sound at the five sample points.
func addedReport(t *testing.T, s *tools.Set, orig, conv string) verify.Report {
	t.Helper()
	ctx := realCtx(t)
	r, err := StreamIdentityAdded(ctx, s, orig, conv, addedDTS)
	if err != nil {
		t.Fatalf("StreamIdentityAdded: %v", err)
	}
	op, err := s.ProbeFile(ctx, orig)
	if err != nil {
		t.Fatal(err)
	}
	at, err := addedWindowStarts(op.Format.Duration)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := addedSoundWindows(ctx, s, orig, conv, addedDTS, at)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	verify.AddedLevels(&r, ws)
	return r
}

func failedWith(r verify.Report, check, want string) bool {
	for _, c := range r.Failed() {
		if c.Name == check && strings.Contains(c.Detail, want) {
			return true
		}
	}
	return false
}

func TestRealAddedTrackProved(t *testing.T) {
	s := realTools(t)
	dir := t.TempDir()
	orig := sampleDTSNoise(t, s, dir)
	conv := filepath.Join(dir, "copy.mkv")
	if err := os.WriteFile(conv, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddAudio(realCtx(t), tools.AddAudioSpec{
		In: orig, Out: conv, Streams: []int{0, 1, 2, 3}, Source: 1, After: 3,
		Layout: tools.Layout51Side, Rate: tools.Rate48k, Bitrate: tools.Bitrate640,
		Language: "eng", Title: addedTitle, ClearDefault: 1,
	}); err != nil {
		t.Fatalf("AddAudio: %v", err)
	}
	r := addedReport(t, s, orig, conv)
	for _, c := range r.Checks {
		t.Logf("%s ok=%v %s", c.Name, c.OK, c.Detail)
	}
	if !r.OK() {
		t.Fatalf("a faithful added track was refused: %+v", r.Failed())
	}
	count := map[string]int{}
	for _, c := range r.Checks {
		count[c.Name]++
	}
	if count[verify.CheckStreamIdentity] != 4 || count[verify.CheckAddedTrack] != 1 || count[verify.CheckAddedTimeline] != 1 ||
		count[verify.CheckAddedSound] != 5 || count[verify.CheckChapters] != 1 {
		t.Fatalf("checks run: %v", count)
	}
}

func TestRealAddedTrackRefusesDamagedCopies(t *testing.T) {
	s := realTools(t)
	dir := t.TempDir()
	orig := sampleDTSNoise(t, s, dir)
	// The tail every damaged copy shares: streams in AddAudio's order, the
	// new track's codec, flags and tags as AddAudio writes them.
	tail := func(newTrack string) []string {
		return []string{
			"-map", "0:0", "-map", "0:1", "-map", "0:2", "-map", newTrack, "-map", "0:3",
			"-map_metadata", "0", "-map_chapters", "0",
			"-c", "copy", "-c:3", "eac3", "-b:3", "640k", "-ch_layout:3", "5.1(side)", "-ar:3", "48000",
			"-disposition:3", "default", "-disposition:1", "-default",
			"-metadata:s:3", "language=eng", "-metadata:s:3", "title=" + addedTitle,
			"-f", "matroska",
		}
	}
	for _, c := range []struct {
		name   string
		inputs []string
		track  string
		extra  []string
		check  string
		want   string
	}{
		{"a silent new track", []string{"-t", "3", "-f", "lavfi", "-i", "anullsrc=channel_layout=5.1(side):sample_rate=48000"}, "1:a", nil,
			verify.CheckAddedSound, "-inf dBFS in the added track"},
		{"a new track 100 ms late", []string{"-itsoffset", "0.1", "-i", orig}, "1:1", nil,
			verify.CheckAddedTimeline, "the added track starts +"},
		{"the original DTS track re-encoded", nil, "0:1", []string{"-c:1", "dca", "-strict", "-2"},
			verify.CheckStreamIdentity, "stream 1 (audio dts)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bad := filepath.Join(dir, strings.ReplaceAll(c.name, " ", "-")+".mkv")
			args := append([]string{"-i", orig}, c.inputs...)
			tl := tail(c.track)
			args = append(args, tl[:len(tl)-2]...)
			args = append(args, c.extra...)
			args = append(args, "-f", "matroska", bad)
			ffmpegRun(t, s, args...)
			r := addedReport(t, s, orig, bad)
			if r.OK() {
				t.Fatalf("passed: %+v", r.Checks)
			}
			if !failedWith(r, c.check, c.want) {
				t.Fatalf("no failed %s check mentioning %q: %+v", c.check, c.want, r.Failed())
			}
			for _, f := range r.Failed() {
				t.Logf("refused: %s %s", f.Name, f.Detail)
			}
		})
	}
}
