package fix

// Real-file tests of the added-track recipe end to end: fix.Run with
// RecipeAddEAC3 on Matroska films built with ffmpeg's generators (the
// experimental dca and truehd encoders, -strict -2) publishes a verified copy
// beside the original and leaves the original's bytes as they were; files the
// source rule does not accept are refused before anything is written. They
// skip when ffmpeg or ffprobe is missing, and when this ffmpeg lacks an
// encoder a case needs.

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// noiseTrack is one generated audio track: a pink noise of its own per
// channel, each at its own level (a swapped, lost or shifted channel shows),
// encoded by encoder in layout at rate.
type noiseTrack struct {
	encoder, layout string
	channels, rate  int
	language        string
	isDefault       bool
}

// audioSample builds a three-second Matroska film: H.264, then tracks in
// order; with extras an SRT subtitle, a font attachment and two chapters.
// In a six-channel track the fourth channel (the LFE) is low-passed at
// 80 Hz, as an LFE is.
func audioSample(t *testing.T, s *tools.Set, dir, name string, extras bool, tracks ...noiseTrack) string {
	t.Helper()
	need := []string{"libx264", "eac3"}
	for _, tr := range tracks {
		need = append(need, tr.encoder)
	}
	if extras {
		need = append(need, "srt")
	}
	requireEncoders(t, s, need...)
	args := []string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=3"}
	var filters, maps []string
	in := 1
	for k, tr := range tracks {
		var pads string
		for c := range tr.channels {
			amp := strconv.FormatFloat(0.3-0.03*float64(c)-0.05*float64(k), 'f', 2, 64)
			args = append(args, "-f", "lavfi", "-i", "anoisesrc=color=pink:duration=3:sample_rate="+strconv.Itoa(tr.rate)+
				":amplitude="+amp+":seed="+strconv.Itoa(100*k+c+1))
			pad := "[" + strconv.Itoa(in) + ":a]"
			if tr.channels == 6 && c == 3 {
				lfe := "[lfe" + strconv.Itoa(k) + "]"
				filters = append(filters, pad+"lowpass=f=80"+lfe)
				pad = lfe
			}
			pads += pad
			in++
		}
		out := "[a" + strconv.Itoa(k) + "]"
		if tr.channels == 1 {
			filters = append(filters, pads+"anull"+out)
		} else {
			filters = append(filters, pads+"join=inputs="+strconv.Itoa(tr.channels)+":channel_layout="+tr.layout+out)
		}
		maps = append(maps, "-map", out)
	}
	var extraOut []string // output options of the extras, after every input
	if extras {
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
		args = append(args, "-f", "ffmetadata", "-i", meta, "-i", srt)
		extraOut = []string{"-map", strconv.Itoa(in+1) + ":s", "-map_chapters", strconv.Itoa(in),
			"-c:s", "srt", "-attach", font, "-metadata:s:t", "mimetype=application/x-truetype-font"}
	}
	args = append(args, "-filter_complex", strings.Join(filters, ";"), "-map", "0:v")
	args = append(args, maps...)
	args = append(args, extraOut...)
	args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p", "-strict", "-2")
	for k, tr := range tracks {
		n := strconv.Itoa(k)
		disp := "0"
		if tr.isDefault {
			disp = "default"
		}
		args = append(args, "-c:a:"+n, tr.encoder, "-ar:a:"+n, strconv.Itoa(tr.rate), "-disposition:a:"+n, disp,
			"-metadata:s:a:"+n, "language="+tr.language)
	}
	p := filepath.Join(dir, name)
	ffmpegRun(t, s, append(args, "-f", "matroska", p)...)
	return p
}

// realAddJob builds the sample inside a film folder of its own and returns a
// keep-both added-track job for it.
func realAddJob(t *testing.T, s *tools.Set, sample func(t *testing.T, s *tools.Set, dir string) string) Job {
	t.Helper()
	j := realRemuxJob(t, s, sample)
	j.Recipe = RecipeAddEAC3
	return j
}

// Passing run recorded with ffmpeg 9.1 (Homebrew, macOS arm64) on 2026-12-10
// (go test -v logs every check). The new track's first packet −5 ms (DTS
// 5.1, TrueHD 96 kHz) and −6 ms (DTS stereo 44.1 kHz) from the source's, its
// end +0 to +1 ms; at the five points every channel within 0.10 dB, lag 0 to
// +0.33 ms, correlation 0.965 to 0.975.
func TestRealAddEAC3PublishesAVerifiedCopy(t *testing.T) {
	s := realTools(t)
	for _, tc := range []struct {
		name      string
		sample    func(t *testing.T, s *tools.Set, dir string) string
		source    int    // the source track's stream index
		layout    string // the new track's
		rate      string
		from      string // in the title
		others    int    // audio tracks beside the source, left as they were
		hasExtras bool
	}{
		{"dts 5.1(side) with a second dts track", func(t *testing.T, s *tools.Set, dir string) string {
			return audioSample(t, s, dir, "Film (2020).mkv", true,
				noiseTrack{"dca", "5.1(side)", 6, 48000, "eng", true},
				noiseTrack{"dca", "stereo", 2, 48000, "ger", false})
		}, 1, "5.1(side)", "48000", "DTS", 1, true},
		{"dts stereo 44.1 kHz", func(t *testing.T, s *tools.Set, dir string) string {
			return audioSample(t, s, dir, "Film (2020).mkv", false, noiseTrack{"dca", "stereo", 2, 44100, "eng", true})
		}, 1, "stereo", "44100", "DTS", 0, false},
		{"truehd 5.1(side) 96 kHz", func(t *testing.T, s *tools.Set, dir string) string {
			return audioSample(t, s, dir, "Film (2020).mkv", false, noiseTrack{"truehd", "5.1(side)", 6, 96000, "fre", true})
		}, 1, "5.1(side)", "48000", "TrueHD", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := realAddJob(t, s, tc.sample)
			ctx := realCtx(t)
			op, err := s.ProbeFile(ctx, j.Original)
			if err != nil {
				t.Fatal(err)
			}
			src := op.Streams[tc.source]
			if _, listed := addAudioSources[src.CodecName]; !listed {
				t.Fatalf("source codec %q is not in addAudioSources", src.CodecName)
			}
			plan, err := AudioSource(op)
			if err != nil || plan.Source != tc.source {
				t.Fatalf("plan %+v: %v", plan, err)
			}
			before := fileSum(t, j.Original)
			res, err := Run(ctx, s, j)
			for _, c := range res.Report.Checks {
				t.Logf("%s ok=%v %s", c.Name, c.OK, c.Detail)
			}
			if err != nil {
				t.Fatalf("add track: %v", err)
			}
			if fileSum(t, j.Original) != before {
				t.Fatal("the original's bytes changed")
			}
			want := filepath.Join(filepath.Dir(j.Original), "Film (2020) - direct play.mkv")
			if res.Sibling != want || res.Replaced {
				t.Fatalf("published as %q, want %q: %+v", res.Sibling, want, res)
			}
			names := map[string]int{}
			for _, c := range res.Report.Checks {
				if !c.OK {
					t.Errorf("check %s did not pass: %s", c.Name, c.Detail)
				}
				names[c.Name]++
			}
			if !res.Report.OK() || names[verify.CheckStreamIdentity] != len(op.Streams) || names[verify.CheckAddedTrack] != 1 ||
				names[verify.CheckAddedTimeline] != 1 || names[verify.CheckAddedSound] != 5 || names[verify.CheckFrames] != 1 ||
				names[verify.CheckMatroskaLayout] != 1 {
				t.Fatalf("checks run: %v", names)
			}

			cp, err := s.ProbeFile(ctx, res.Sibling)
			if err != nil || len(cp.Streams) != len(op.Streams)+1 {
				t.Fatalf("the copy: %+v %v", cp.Streams, err)
			}
			added := cp.Streams[plan.After]
			title := "E-AC-3 " + tc.layout + " (from " + tc.from + ")"
			if added.CodecName != "eac3" || added.ChannelLayout != tc.layout || added.SampleRate != tc.rate ||
				added.Disposition["default"] != 1 || added.Tags["title"] != title || added.Tags["language"] != src.Tags["language"] {
				t.Fatalf("the new track: %+v", added)
			}
			if c := cp.Streams[tc.source]; c.CodecName != src.CodecName || c.Disposition["default"] != 0 {
				t.Fatalf("the source's copy: %+v", c)
			}
			audio := 0
			for _, st := range cp.Streams {
				if st.CodecType == "audio" {
					audio++
				}
			}
			if audio != tc.others+2 {
				t.Fatalf("%d audio tracks in the copy, want %d", audio, tc.others+2)
			}
			if tc.hasExtras {
				last := cp.Streams[len(cp.Streams)-1]
				if last.CodecType != "attachment" || len(cp.Chapters) != 2 || cp.Streams[2].Tags["language"] != "ger" ||
					cp.Streams[2].Disposition["default"] != 0 {
					t.Fatalf("attachment, chapters or the second track not carried: %+v %+v", cp.Streams, cp.Chapters)
				}
			}
			if es, _ := os.ReadDir(j.ScratchRoot); len(es) != 0 {
				t.Fatalf("scratch used: %v", es)
			}
		})
	}
}

func TestRealAddEAC3RefusesWhatItCannotProve(t *testing.T) {
	s := realTools(t)
	for _, tc := range []struct {
		name   string
		sample func(t *testing.T, s *tools.Set, dir string) string
		want   string
	}{
		{"an mp4 source", sampleH264AACMP4, "a track is added only to a Matroska file in this version"},
		{"an aac-only matroska file", sampleMKV, "aac: adding a track from it is not proved in this version"},
		{"a file that already has an e-ac-3 track", func(t *testing.T, s *tools.Set, dir string) string {
			return audioSample(t, s, dir, "Film (2020).mkv", false,
				noiseTrack{"dca", "5.1(side)", 6, 48000, "eng", true},
				noiseTrack{"eac3", "stereo", 2, 48000, "eng", false})
		}, "the file already has an E-AC-3 track (stream 2)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := realAddJob(t, s, tc.sample)
			before, names := fileSum(t, j.Original), libraryNames(t, j) // the sample's own sources sit beside it
			res, err := Run(realCtx(t), s, j)
			if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), tc.want) || res.Sibling != "" {
				t.Fatalf("got %v %+v, want %q", err, res, tc.want)
			}
			if fileSum(t, j.Original) != before {
				t.Fatal("the original's bytes changed")
			}
			if after := libraryNames(t, j); !slices.Equal(after, names) {
				t.Fatalf("left in the library: %v (before: %v)", after, names)
			}
		})
	}
}
