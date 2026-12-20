package fix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

func subStream(index int, codec, lang string, flags ...string) tools.Stream {
	s := tools.Stream{Index: index, CodecType: "subtitle", CodecName: codec, Disposition: map[string]int{}, Tags: map[string]string{}}
	if lang != "" {
		s.Tags["language"] = lang
	}
	for _, f := range flags {
		s.Disposition[f] = 1
	}
	return s
}

func subProbe(start string, subs ...tools.Stream) tools.Probe {
	streams := []tools.Stream{{Index: 0, CodecType: "video", CodecName: "hevc"}, {Index: 1, CodecType: "audio", CodecName: "eac3"}}
	return tools.Probe{Streams: append(streams, subs...), Format: tools.Format{FormatName: "matroska,webm", StartTime: start, Duration: "60.0"}}
}

// The track is the delivered one (forced first, then default) when it is
// ASS/SSA, else the file's one ASS/SSA track; anything else is refused with a
// reason a person can read, as is a timeline that does not start at zero or a
// language that cannot go into a file name. A named track is that one or a
// refusal, never another.
func TestSRTSourcePicksTheDeliveredTrack(t *testing.T) {
	named := func(i int, lang string) *diagnose.SubtitleTrack {
		return &diagnose.SubtitleTrack{Index: i, Language: lang}
	}
	twins := subProbe("0", subStream(2, "ass", "eng", "default"), subStream(3, "ass", "eng"), subStream(4, "subrip", "eng"))
	titled := func(i int, title string) *diagnose.SubtitleTrack {
		return &diagnose.SubtitleTrack{Index: i, Language: "eng", Title: title}
	}
	first, second := subStream(2, "ass", "eng"), subStream(3, "ass", "eng")
	first.Tags["title"], second.Tags["title"] = "First translator", " Second\ttranslator "
	translators := subProbe("0", first, second, subStream(4, "ass", "eng"))
	for name, c := range map[string]struct {
		p      tools.Probe
		track  *diagnose.SubtitleTrack
		want   SRTPlan
		refuse string
	}{
		"forced first": {p: subProbe("0.000000", subStream(2, "ass", "eng", "default"), subStream(3, "ass", "fre", "forced")),
			want: SRTPlan{Stream: 3, Codec: "ass", Language: "fre", Forced: true}},
		"default": {p: subProbe("0", subStream(2, "subrip", "eng"), subStream(3, "ssa", "GER", "default")),
			want: SRTPlan{Stream: 3, Codec: "ssa", Language: "ger"}},
		"the one ASS track": {p: subProbe("", subStream(2, "subrip", "eng", "default"), subStream(3, "ass", "")),
			want: SRTPlan{Stream: 3, Codec: "ass", Language: "und"}},
		"a BCP 47 tag": {p: subProbe("0", subStream(2, "ass", "pt-br")),
			want: SRTPlan{Stream: 2, Codec: "ass", Language: "pt-br"}},
		"no ASS track": {p: subProbe("0", subStream(2, "subrip", "eng", "default")), refuse: "no ASS/SSA subtitle track"},
		"several, none shown": {p: subProbe("0", subStream(2, "ass", "eng"), subStream(3, "ass", "fre")),
			refuse: "2 ASS/SSA subtitle tracks and none is shown by default"},
		"late start":                    {p: subProbe("1.400000", subStream(2, "ass", "eng")), refuse: "starts at 1.400000s, not at zero"},
		"bad language":                  {p: subProbe("0", subStream(2, "ass", "../x")), refuse: `language tag "../x" cannot go into a file name`},
		"named, beside the default one": {p: twins, track: named(3, "eng"), want: SRTPlan{Stream: 3, Codec: "ass", Language: "eng"}},
		"named, none shown": {p: subProbe("0", subStream(2, "ass", "eng"), subStream(3, "ass", "fre")), track: named(3, "fre"),
			want: SRTPlan{Stream: 3, Codec: "ass", Language: "fre"}},
		"named, tagged otherwise": {p: subProbe("0", subStream(2, "ass", "en")), track: named(2, "eng"),
			want: SRTPlan{Stream: 2, Codec: "ass", Language: "en"}},
		"named, not there":         {p: twins, track: named(9, "eng"), refuse: "no subtitle track 9, the one asked for"},
		"named, the audio stream":  {p: twins, track: named(1, ""), refuse: "no subtitle track 1, the one asked for"},
		"named, not ASS":           {p: twins, track: named(4, "eng"), refuse: "track 4 of the file, the one asked for, is subrip, not ASS/SSA"},
		"named, another language":  {p: twins, track: named(3, "ukr"), refuse: `track 3 of the file is in language "eng", and the one asked for is in "ukr"`},
		"named, file starts late":  {p: subProbe("1.400000", subStream(2, "ass", "eng")), track: named(2, "eng"), refuse: "not at zero"},
		"named, bad language name": {p: subProbe("0", subStream(2, "ass", "../x")), track: named(2, ""), refuse: "cannot go into a file name"},
		"named, its title": {p: translators, track: titled(3, "Second translator"),
			want: SRTPlan{Stream: 3, Codec: "ass", Language: "eng"}},
		"named, the server gave no title": {p: translators, track: titled(3, ""),
			want: SRTPlan{Stream: 3, Codec: "ass", Language: "eng"}},
		"named, another title":     {p: translators, track: titled(2, "Second translator"), refuse: "track 2 of the file has another title than the one asked for"},
		"named, no title there":    {p: translators, track: titled(4, "Second translator"), refuse: "track 4 of the file has another title than the one asked for"},
		"named by an older number": {p: translators, track: named(-13, "eng"), refuse: "an earlier version named the track by the media server's number"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := SRTSource(c.p, c.track)
			if c.refuse != "" {
				if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), c.refuse) {
					t.Fatalf("err %v", err)
				}
				if why := SRTRefusal(c.p, c.track); why != strings.TrimPrefix(err.Error(), ErrUnsupported.Error()+": ") || !strings.Contains(why, c.refuse) {
					t.Fatalf("refusal %q", why)
				}
				return
			}
			if err != nil || got != c.want || SRTRefusal(c.p, c.track) != "" {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}

// The sidecar is `<film name>.<language>[.forced].srt` beside the film.
func TestSRTSidecarNames(t *testing.T) {
	orig := "/lib/Film (2020)/Film (2020) [Remux].mkv"
	for plan, want := range map[SRTPlan]string{
		{Language: "eng"}:               "/lib/Film (2020)/Film (2020) [Remux].eng.srt",
		{Language: "und", Forced: true}: "/lib/Film (2020)/Film (2020) [Remux].und.forced.srt",
	} {
		if got, err := SRTSidecarPath(orig, plan); err != nil || got != want {
			t.Errorf("%+v: %q %v", plan, got, err)
		}
		if lang, forced, ok := SRTSidecarTrack(want); !ok || lang != plan.Language || forced != plan.Forced {
			t.Errorf("%s read back as %q %v %v", want, lang, forced, ok)
		}
	}
	for _, notSidecar := range []string{"/lib/Film/Film.mkv", "/lib/Film/eng.srt", "/lib/Film/Film.e g.srt", "/lib/Film/Film.forced.srt"} {
		if _, _, ok := SRTSidecarTrack(notSidecar); ok {
			t.Errorf("%s read as a sidecar", notSidecar)
		}
	}
	if _, err := SRTSidecarPath(orig, SRTPlan{Language: "e/g"}); !errors.Is(err, ErrBadName) {
		t.Errorf("a bad language: %v", err)
	}
	if _, err := SRTSidecarPath("/lib/Film/"+strings.Repeat("x", 250)+".mkv", SRTPlan{Language: "eng"}); !errors.Is(err, ErrBadName) {
		t.Errorf("too long: %v", err)
	}
}

// srtFake stands in for the media tools in an SRT sidecar job: the original
// has one ASS track (stream 2) whose events are sampleASS; ExtractSRT writes
// out (or fails with extractErr after writing half).
type srtFake struct {
	*fakeTools
	probe      tools.Probe
	events     tools.SubtitleEvents
	out        string
	extractErr error
	extracted  []int
	read       []int
}

func (f *srtFake) ProbeFile(context.Context, string) (tools.Probe, error) { return f.probe, nil }

func (f *srtFake) ASSEvents(_ context.Context, p string, stream int) (tools.SubtitleEvents, error) {
	if p != f.original {
		return tools.SubtitleEvents{}, errors.New("fake: events read from another file")
	}
	f.read = append(f.read, stream)
	return f.events, nil
}

func (f *srtFake) ExtractSRT(_ context.Context, in string, stream int, out string) (tools.ExtractSRTResult, error) {
	if in != f.original {
		return tools.ExtractSRTResult{}, errors.New("fake: extracting from another file")
	}
	f.extracted = append(f.extracted, stream)
	if f.extractErr != nil {
		os.WriteFile(out, []byte("1\n00:00"), 0o600)
		return tools.ExtractSRTResult{}, f.extractErr
	}
	return tools.ExtractSRTResult{Messages: "Stream mapping: ass -> srt"}, os.WriteFile(out, []byte(f.out), 0o600)
}

func setupSRT(t *testing.T) (*srtFake, Job) {
	t.Helper()
	base, j := setup(t)
	j.Recipe = RecipeSRTSidecar
	ev := func(pts, dur int64, text string) tools.SubtitleEvent {
		return tools.SubtitleEvent{PTS: pts, HasPTS: true, Duration: dur, Text: text}
	}
	return &srtFake{fakeTools: base,
		probe: subProbe("0.000000", subStream(2, "ass", "eng", "default")),
		events: tools.SubtitleEvents{TimeBase: "1/1000", Codec: "ass", Events: []tools.SubtitleEvent{
			ev(500, 700, `{\i1}Leaning{\i0} words`), ev(2100, 300, ``), ev(2500, 1000, `First voice\Nsecond line`),
		}},
		out: "1\n00:00:00,500 --> 00:00:01,200\n<font face=\"Sans\"><i>Leaning</i> words</font>\n\n" +
			"2\n00:00:02,100 --> 00:00:02,400\n<font face=\"Sans\"></font>\n\n" +
			"3\n00:00:02,500 --> 00:00:03,500\n<font face=\"Sans\">First voice\nsecond line</font>\n\n"}, j
}

// A faithful SRT is published beside the film under its language's name;
// the film is not copied, sampled or touched, and the stages say so.
func TestRunPublishesAVerifiedSRTSidecar(t *testing.T) {
	f, j := setupSRT(t)
	var claimed []string
	j.BeforeClaim = func(p string) error {
		if names := libraryNames(t, j); len(names) != 1 {
			t.Errorf("written before the claim was told: %v", names)
		}
		claimed = append(claimed, p)
		return nil
	}
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	assertClean(t, j)
	want := filepath.Join(filepath.Dir(j.Original), "Film (2020).eng.srt")
	// The partial is the sidecar's, as for every copy; the queue learns it
	// before it is claimed.
	wantPartial := filepath.Join(filepath.Dir(j.Original), ".Film (2020).eng.srt.a1.dpd-partial")
	if !slices.Equal(claimed, []string{wantPartial}) {
		t.Fatalf("claimed %v", claimed)
	}
	if b, _ := os.ReadFile(want); res.Sibling != want || string(b) != f.out {
		t.Fatalf("sibling %q: %q", res.Sibling, b)
	}
	if !res.Report.OK() || len(res.Report.Checks) != 3 || res.MuxWarnings != "Stream mapping: ass -> srt" {
		t.Fatalf("report %+v warnings %q", res.Report, res.MuxWarnings)
	}
	for _, c := range []string{verify.CheckSRTCues, verify.CheckSRTTiming, verify.CheckSRTText} {
		if !slices.ContainsFunc(res.Report.Checks, func(x verify.Check) bool { return x.Name == c && x.OK }) {
			t.Errorf("check %s missing: %+v", c, res.Report.Checks)
		}
	}
	if !slices.Equal(f.read, []int{2}) || !slices.Equal(f.extracted, []int{2}) {
		t.Fatalf("read %v extracted %v", f.read, f.extracted)
	}
	var stages []string
	for _, s := range res.Stages {
		stages = append(stages, s.Name)
	}
	if !slices.Equal(stages, []string{StageRead, StageSRT, StageVerify, StageHash, StagePublish}) {
		t.Fatalf("stages %v", stages)
	}
	// Where only link(2) publishes, the partial stays as a second name of the
	// published file, for the retention purge.
	names := slices.DeleteFunc(libraryNames(t, j), func(n string) bool {
		return res.LeftoverPartial != "" && n == filepath.Base(res.LeftoverPartial)
	})
	if !slices.Equal(names, []string{"Film (2020).eng.srt", "Film (2020).mkv"}) {
		t.Fatalf("folder %v (leftover %q)", names, res.LeftoverPartial)
	}
	if res.LeftoverPartial != "" && res.LeftoverPartial != wantPartial {
		t.Fatalf("leftover %q", res.LeftoverPartial)
	}
}

// A job that names a track reads and converts that one, not the default one,
// and one the file does not bear out writes nothing.
func TestRunConvertsTheNamedTrack(t *testing.T) {
	f, j := setupSRT(t)
	f.probe = subProbe("0", subStream(2, "ass", "eng", "default"), subStream(3, "ass", "fre"))
	j.SubtitleTrack = &diagnose.SubtitleTrack{Index: 3, Language: "fre"}
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.read, []int{3}) || !slices.Equal(f.extracted, []int{3}) || filepath.Base(res.Sibling) != "Film (2020).fre.srt" {
		t.Fatalf("read %v extracted %v sibling %q", f.read, f.extracted, res.Sibling)
	}

	f, j = setupSRT(t)
	j.SubtitleTrack = &diagnose.SubtitleTrack{Index: 3, Language: "fre"}
	if _, err := Run(context.Background(), f, j); !errors.Is(err, ErrUnsupported) || len(f.read) != 0 {
		t.Fatalf("a track that is not there: %v, read %v", err, f.read)
	}
	if names := libraryNames(t, j); !slices.Equal(names, []string{"Film (2020).mkv"}) {
		t.Fatalf("folder %v", names)
	}
}

// An SRT already there under the sidecar's name is never written over: the
// fix is refused before anything is claimed, in words that say why.
func TestRunNeverWritesOverAnExistingSRT(t *testing.T) {
	f, j := setupSRT(t)
	mine := filepath.Join(filepath.Dir(j.Original), "Film (2020).eng.srt")
	if err := os.WriteFile(mine, []byte("a person's own subtitles"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Run(context.Background(), f, j)
	if !errors.Is(err, ErrTaken) || !strings.Contains(err.Error(), "already exists beside the film") ||
		!strings.Contains(err.Error(), "nothing is written over it") {
		t.Fatalf("err %v", err)
	}
	if b, _ := os.ReadFile(mine); string(b) != "a person's own subtitles" || len(f.extracted) != 0 {
		t.Fatalf("the person's file %q, extracted %v", b, f.extracted)
	}
	if names := libraryNames(t, j); len(names) != 2 {
		t.Fatalf("folder %v", names)
	}
}

// A conversion that does not match its source — a dropped cue, altered text,
// or a tool that failed halfway — publishes nothing and leaves no partial.
func TestRunDiscardsAnUnprovedSRT(t *testing.T) {
	for name, c := range map[string]struct {
		mutate func(f *srtFake)
		want   string
	}{
		"dropped cue": {func(f *srtFake) {
			f.out = "1\n00:00:00,500 --> 00:00:01,200\nLeaning words\n\n"
		}, verify.CheckSRTCues},
		"altered text": {func(f *srtFake) { f.out = strings.Replace(f.out, "second line", "another line", 1) }, verify.CheckSRTText},
		"tool failed":  {func(f *srtFake) { f.extractErr = errors.New("ffmpeg exited 1") }, "ffmpeg exited 1"},
	} {
		t.Run(name, func(t *testing.T) {
			f, j := setupSRT(t)
			c.mutate(f)
			_, err := Run(context.Background(), f, j)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v", err)
			}
			assertClean(t, j)
			if names := libraryNames(t, j); !slices.Equal(names, []string{"Film (2020).mkv"}) {
				t.Fatalf("folder %v", names)
			}
		})
	}
}

// A subtitle file is never a replace, and a refused source writes nothing.
func TestRunSRTRefusals(t *testing.T) {
	f, j := setupSRT(t)
	j.Replace = true
	if _, err := Run(context.Background(), f, j); !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "beside the original only") {
		t.Fatalf("replace: %v", err)
	}
	f, j = setupSRT(t)
	f.probe = subProbe("0", subStream(2, "subrip", "eng", "default"))
	if _, err := Run(context.Background(), f, j); !errors.Is(err, ErrUnsupported) || len(f.read) != 0 {
		t.Fatalf("no ASS track: %v, read %v", err, f.read)
	}
	if names := libraryNames(t, j); !slices.Equal(names, []string{"Film (2020).mkv"}) {
		t.Fatalf("folder %v", names)
	}
}
