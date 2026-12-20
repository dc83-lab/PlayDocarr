package fix

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// addFake stands in for the media tools in an added-track job: the proof's
// reads come from addedSetup's film and copy, the original by its path and
// every other file as the copy. Every window decodes as the same noise on
// both sides (seeded by the window's start), unless silent.
type addFake struct {
	*identityFake
	original     string
	addErr       error
	added        []tools.AddAudioSpec
	silent       bool // the new track decodes as silence
	framesDiffer bool
	decoded      int
	sampled      []time.Duration
}

func (f *addFake) side(p string) string {
	if p == f.original {
		return addOrig
	}
	return addConv
}

func (f *addFake) ProbeFile(ctx context.Context, p string) (tools.Probe, error) {
	return f.identityFake.ProbeFile(ctx, f.side(p))
}

func (f *addFake) Packets(ctx context.Context, p string, s int, fn func(tools.Packet) error) error {
	return f.identityFake.Packets(ctx, f.side(p), s, fn)
}

func (f *addFake) StreamPackets(ctx context.Context, p string, s int, bsf string) (tools.StreamHashes, error) {
	return f.identityFake.StreamPackets(ctx, f.side(p), s, bsf)
}

func (f *addFake) EachPacketHash(ctx context.Context, p string, s []tools.PacketStream, fn func(int, tools.PacketHash) error) ([]*tools.Blob, error) {
	return f.identityFake.EachPacketHash(ctx, f.side(p), s, fn)
}

func (f *addFake) AllPackets(ctx context.Context, p string, fn func(int, tools.Packet) error) error {
	return f.identityFake.AllPackets(ctx, f.side(p), fn)
}

func (f *addFake) AnnexB(ctx context.Context, p string, s int, codec string, fn func(io.Reader) error) error {
	return f.identityFake.AnnexB(ctx, f.side(p), s, codec, fn)
}

func (f *addFake) ADTSConfigs(ctx context.Context, p string, s int) ([]tools.ADTSConfig, error) {
	return f.identityFake.ADTSConfigs(ctx, f.side(p), s)
}

// AddAudio writes the copy into the claimed file; with addErr it leaves a
// half-written file behind and fails, so Run's own discard is what removes it.
func (f *addFake) AddAudio(_ context.Context, a tools.AddAudioSpec) (tools.AddAudioResult, error) {
	f.added = append(f.added, a)
	if f.addErr != nil {
		os.WriteFile(a.Out, []byte("HALF"), 0o600)
		return tools.AddAudioResult{}, f.addErr
	}
	return tools.AddAudioResult{Messages: "Stream mapping: copy, dts -> eac3"}, os.WriteFile(a.Out, []byte("film with an added track"), 0o600)
}

func (f *addFake) DecodeAudio(_ context.Context, p string, _ int, at, dur time.Duration, layout tools.AudioLayout) ([]float32, error) {
	f.decoded++
	ch := layout.Channels()
	out := make([]float32, int(dur.Seconds()*tools.DecodeRate)*ch)
	if f.silent && p != f.original {
		return out, nil
	}
	rng := rand.New(rand.NewPCG(uint64(at), 7))
	for i := range out {
		out[i] = float32(rng.NormFloat64() * 0.05 * float64(i%ch+1))
	}
	return out, nil
}

// PrerollFrameHash: the samples sit at 30, 70 and 110 ms (addedSetup's
// pictures every 40 ms); framesDiffer changes those after the first.
func (f *addFake) PrerollFrameHash(_ context.Context, p string, at time.Duration) (string, error) {
	f.sampled = append(f.sampled, at)
	if p != f.original && f.framesDiffer && at > 50*time.Millisecond {
		return "a different picture", nil
	}
	return fmt.Sprintf("picture at %v", at), nil
}

// An added track uses neither the conversion nor the remux primitives.
var errNotAnAddedTrack = errors.New("fake: not used by an added track")

func (f *addFake) FrameHash(context.Context, string, time.Duration) (string, error) {
	return "", errNotAnAddedTrack
}
func (f *addFake) ConvertToP81(context.Context, string, string) error { return errNotAnAddedTrack }
func (f *addFake) ToolVersions(context.Context) (map[string]string, error) {
	return nil, errNotAnAddedTrack
}
func (f *addFake) BaseLayerDigest(context.Context, string) (hevc.Digest, error) {
	return hevc.Digest{}, errNotAnAddedTrack
}
func (f *addFake) RemoveHDR10Plus(context.Context, string, string) error { return errNotAnAddedTrack }
func (f *addFake) HDR10PlusDigest(context.Context, string) (hevc.Digest, error) {
	return hevc.Digest{}, errNotAnAddedTrack
}
func (f *addFake) VideoPacketsDigest(context.Context, string, int, string, tools.DigestKind, func(tools.Packet) error) (hevc.Digest, error) {
	return hevc.Digest{}, errNotAnAddedTrack
}
func (f *addFake) Mux(context.Context, tools.MuxSpec) (tools.MuxResult, error) {
	return tools.MuxResult{}, errNotAnAddedTrack
}
func (f *addFake) Remux(context.Context, tools.RemuxSpec) (tools.RemuxResult, error) {
	return tools.RemuxResult{}, errNotAnAddedTrack
}
func (f *addFake) VideoDefaultDuration(context.Context, string) (int64, error) {
	return 0, errNotAnAddedTrack
}
func (f *addFake) VideoHeaderColour(context.Context, string) (tools.HeaderColour, error) {
	return tools.HeaderColour{}, errNotAnAddedTrack
}

var _ Toolbox = (*addFake)(nil)

// setupAddEAC3 is an added-track job for addedSetup's Matroska film (H.264,
// DTS 5.1(side) default, a subtitle, a font).
func setupAddEAC3(t *testing.T) (*addFake, Job) {
	t.Helper()
	lib := filepath.Join(t.TempDir(), "Film (2020)")
	if err := os.Mkdir(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := filepath.Join(lib, "Film (2020).mkv")
	if err := os.WriteFile(orig, []byte("original film"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(orig)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := addedSetup()
	return &addFake{identityFake: f, original: orig},
		Job{ID: "e1", Recipe: RecipeAddEAC3, Original: orig, Label: "direct play", ScratchRoot: t.TempDir(), Reserve: 1.75,
			ExpectSize: fi.Size(), ExpectModTime: fi.ModTime(), Publish: keepBoth}
}

// wantDTSPlan is AudioSource's plan for addedSetup's original.
var wantDTSPlan = AudioPlan{Streams: []int{0, 1, 2, 3}, Source: 1, After: 3, Layout: tools.Layout51Side, Rate: tools.Rate48k,
	Bitrate: tools.Bitrate640, Language: "eng", Title: "E-AC-3 5.1(side) (from DTS)", ClearDefault: 1}

func TestRunPublishesAVerifiedAddedTrack(t *testing.T) {
	f, j := setupAddEAC3(t)
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatalf("%v\n%+v", err, res.Report.Failed())
	}
	assertClean(t, j) // the original's bytes, and no scratch directory was made
	want := filepath.Join(filepath.Dir(j.Original), "Film (2020) - direct play.mkv")
	if b, _ := os.ReadFile(want); res.Sibling != want || string(b) != "film with an added track" || res.Replaced {
		t.Fatalf("sibling %q: %q, %+v", res.Sibling, b, res)
	}
	wantChecks := slices.Concat(slices.Repeat([]string{verify.CheckStreamIdentity}, 4),
		[]string{verify.CheckTracks, verify.CheckChapters, verify.CheckDuration, verify.CheckTimeline,
			verify.CheckStreamTimeline, verify.CheckStreamTimeline, verify.CheckAddedTrack, verify.CheckAddedTimeline},
		slices.Repeat([]string{verify.CheckAddedSound}, 5), []string{verify.CheckMatroskaLayout, verify.CheckFrames})
	if got := checkNames(res.Report); !res.Report.OK() || !slices.Equal(got, wantChecks) {
		t.Fatalf("checks %v (want %v): %+v", got, wantChecks, res.Report)
	}
	if res.MuxWarnings != "Stream mapping: copy, dts -> eac3" {
		t.Fatalf("ffmpeg's messages of a verified copy: %q", res.MuxWarnings)
	}
	partial, _ := PartialPath(want, j.ID)
	spec := wantDTSPlan.Spec(j.Original, partial)
	if len(f.added) != 1 || !equalSpec(f.added[0], spec) {
		t.Fatalf("added %+v, want %+v", f.added, spec)
	}
	if f.decoded != 10 {
		t.Fatalf("%d windows decoded, want five on each side", f.decoded)
	}
	ms := time.Millisecond
	wantAt := []time.Duration{30 * ms, 30 * ms, 70 * ms, 70 * ms, 110 * ms}
	if !slices.Equal(f.sampled, append(slices.Clone(wantAt), wantAt...)) {
		t.Fatalf("sampled %v, want %v on each side", f.sampled, wantAt)
	}
	// A second attempt never touches the published copy.
	j.ID = "e2"
	if _, err := Run(context.Background(), f, j); !errors.Is(err, ErrTaken) {
		t.Fatalf("second attempt: %v", err)
	}
}

func equalSpec(a, b tools.AddAudioSpec) bool {
	streams := slices.Equal(a.Streams, b.Streams)
	a.Streams, b.Streams = nil, nil
	return streams && fmt.Sprint(a) == fmt.Sprint(b)
}

func TestRunRefusesAnAddedTrackInPlace(t *testing.T) {
	f, j := setupAddEAC3(t)
	j.Replace = true
	j.Publish = func(string, string, string, fsops.Identity) (bool, error) { t.Error("published"); return false, nil }
	_, err := Run(context.Background(), f, j)
	if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "an added track is written beside the original only") {
		t.Fatalf("got %v", err)
	}
	if len(f.added) != 0 {
		t.Fatalf("added: %+v", f.added)
	}
	assertClean(t, j)
	if names := libraryNames(t, j); len(names) != 1 {
		t.Fatalf("left in the library: %v", names)
	}
}

// Every refusal of the source rule, and a film too short to listen to, come
// before anything is claimed or written.
func TestRunRefusesAnAddedTrackSourceItCannotProve(t *testing.T) {
	dts2 := tools.Stream{Index: 2, CodecType: "audio", CodecName: "dts", ChannelLayout: "stereo", SampleRate: "48000",
		Disposition: map[string]int{"default": 1}}
	for name, tc := range map[string]struct {
		edit func(p *tools.Probe)
		want string
	}{
		"mp4": {func(p *tools.Probe) { p.Format.FormatName = "mov,mp4,m4a,3gp,3g2,mj2" },
			"container mov,mp4,m4a,3gp,3g2,mj2: a track is added only to a Matroska file in this version"},
		"aac only":       {func(p *tools.Probe) { p.Streams[1].CodecName = "aac" }, "aac: adding a track from it is not proved in this version"},
		"no audio codec": {func(p *tools.Probe) { p.Streams[1].CodecName = "" }, "unknown: adding a track from it is not proved"},
		"already eac3": {func(p *tools.Probe) {
			p.Streams[2] = tools.Stream{Index: 2, CodecType: "audio", CodecName: "eac3"}
		}, "the file already has an E-AC-3 track (stream 2)"},
		"no audio": {func(p *tools.Probe) { p.Streams = slices.Delete(p.Streams, 1, 2) }, "no audio track"},
		"no video": {func(p *tools.Probe) { p.Streams = p.Streams[1:] }, "no video track"},
		"cover image": {func(p *tools.Probe) {
			p.Streams[3] = tools.Stream{Index: 3, CodecType: "video", CodecName: "mjpeg", Disposition: map[string]int{"attached_pic": 1}}
		}, "stream 3 is a cover image"},
		"a track after an attachment": {func(p *tools.Probe) {
			p.Streams = append(p.Streams, tools.Stream{Index: 4, CodecType: "subtitle", CodecName: "subrip"})
		}, "stream 4 follows an attachment"},
		"data stream": {func(p *tools.Probe) { p.Streams[2] = tools.Stream{Index: 2, CodecType: "data", CodecName: "bin_data"} },
			"stream 2 is of type data; the copy would drop it"},
		"mov_text subtitle": {func(p *tools.Probe) { p.Streams[2].CodecName = "mov_text" },
			"stream 2 is a mov_text subtitle, not known to be carried by copy"},
		"two default audio tracks": {func(p *tools.Probe) { p.Streams[2] = dts2 }, "2 audio tracks are marked default"},
		"unnamed layout":           {func(p *tools.Probe) { p.Streams[1].ChannelLayout = "" }, "channel layout unknown"},
		"6.1 layout":               {func(p *tools.Probe) { p.Streams[1].ChannelLayout = "6.1" }, "channel layout 6.1: adding a track"},
		"unreadable rate":          {func(p *tools.Probe) { p.Streams[1].SampleRate = "" }, `unreadable sample rate ""`},
		"control character in the language": {func(p *tools.Probe) {
			p.Streams[1].Tags = map[string]string{"language": "en\ng"}
		}, "language tag: contains a control character"},
		"too short to listen to": {func(p *tools.Probe) { p.Format.Duration = "0.900000" }, "too short to sample"},
	} {
		t.Run(name, func(t *testing.T) {
			f, j := setupAddEAC3(t)
			p := f.probe[addOrig]
			p.Streams = slices.Clone(p.Streams)
			tc.edit(&p)
			f.probe[addOrig] = p
			_, err := Run(context.Background(), f, j)
			if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if len(f.added) != 0 || f.decoded != 0 {
				t.Fatalf("added %+v, decoded %d", f.added, f.decoded)
			}
			assertClean(t, j)
			if names := libraryNames(t, j); len(names) != 1 {
				t.Fatalf("left in the library: %v", names)
			}
		})
	}
}

func TestRunDiscardsAnAddedTrackThatFailsAnyCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		edit     func(f *addFake)
		check    string
		listened bool // the decoded sound was compared
	}{
		"a copied packet": {func(f *addFake) {
			l := list(4, nil)
			l.Packets[1].Hash = sha(5)
			f.packets[key(addConv, 1)+"#"] = l
		}, verify.CheckStreamIdentity, false},
		"a lost stream": {func(f *addFake) {
			p := f.probe[addConv]
			p.Streams = p.Streams[:4]
			f.probe[addConv] = p
		}, verify.CheckAddedTrack, false},
		"the new track's layout": {func(f *addFake) { f.probe[addConv].Streams[3].ChannelLayout = "5.1" }, verify.CheckAddedTrack, false},
		"the new track is late": {func(f *addFake) { f.spts[key(addConv, 3)] = []int64{100, 140, 180, 220} },
			verify.CheckAddedTimeline, false},
		"the new track is silent": {func(f *addFake) { f.silent = true }, verify.CheckAddedSound, true},
		"pictures":                {func(f *addFake) { f.framesDiffer = true }, verify.CheckFrames, true},
		"a Cluster before Tracks": {func(f *addFake) {
			f.fail = func(what string) error {
				if what == "layout" {
					return errors.New("a Cluster first")
				}
				return nil
			}
		}, verify.CheckMatroskaLayout, true},
	} {
		t.Run(name, func(t *testing.T) {
			f, j := setupAddEAC3(t)
			tc.edit(f)
			res, err := Run(context.Background(), f, j)
			if !errors.Is(err, ErrNotVerified) || res.Report.OK() || res.Sibling != "" || res.MuxWarnings != "" {
				t.Fatalf("%v %+v", err, res)
			}
			found := false
			for _, c := range res.Report.Failed() {
				found = found || c.Name == tc.check
			}
			if !found || !strings.Contains(err.Error(), tc.check) {
				t.Fatalf("no failed %s check: %v", tc.check, err)
			}
			if listened := f.decoded > 0; listened != tc.listened {
				t.Fatalf("decoded %d windows; a copy whose streams failed is not listened to", f.decoded)
			}
			assertClean(t, j)
			if names := libraryNames(t, j); len(names) != 1 {
				t.Fatalf("left in the library: %v", names)
			}
		})
	}
}

func TestRunLeavesNoPartialAfterAFailedAddAudio(t *testing.T) {
	f, j := setupAddEAC3(t)
	f.addErr = errors.New("ffmpeg: exit status 1")
	res, err := Run(context.Background(), f, j)
	if err == nil || !strings.Contains(err.Error(), "exit status 1") || res.Sibling != "" || len(f.added) != 1 {
		t.Fatalf("got %v %+v", err, res)
	}
	assertClean(t, j)
	if names := libraryNames(t, j); len(names) != 1 {
		t.Fatalf("left in the library: %v", names)
	}
}

// The plan AudioSource makes: the source track, the layout, rate and bitrate
// by the design's tables, the title, and where the new track goes.
func TestAudioSourcePlans(t *testing.T) {
	base := func() tools.Probe {
		f, _ := addedSetup()
		p := f.probe[addOrig]
		p.Streams = slices.Clone(p.Streams)
		return p
	}
	p, err := AudioSource(base())
	if err != nil || fmt.Sprint(p) != fmt.Sprint(wantDTSPlan) {
		t.Fatalf("%+v %v, want %+v", p, err, wantDTSPlan)
	}
	if tr := p.Track(); tr != (verify.AddedTrack{Index: 3, Source: 1, Layout: "5.1(side)", Channels: 6, Rate: "48000"}) {
		t.Fatalf("track %+v", tr)
	}
	for _, tc := range []struct {
		layout, rate string
		want         tools.AudioLayout
		wantRate     tools.AudioRate
		wantBitrate  tools.AudioBitrate
	}{
		{"5.1", "48000", tools.Layout51Side, tools.Rate48k, tools.Bitrate640},
		{"7.1", "96000", tools.Layout51Side, tools.Rate48k, tools.Bitrate640},
		{"5.0", "44100", tools.Layout50Side, tools.Rate44k1, tools.Bitrate640},
		{"quad", "32000", tools.LayoutQuadSide, tools.Rate32k, tools.Bitrate640},
		{"3.0(back)", "88200", tools.Layout30Back, tools.Rate48k, tools.Bitrate640},
		{"stereo", "44100", tools.LayoutStereo, tools.Rate44k1, tools.Bitrate256},
		{"mono", "22050", tools.LayoutMono, tools.Rate48k, tools.Bitrate128},
	} {
		q := base()
		q.Streams[1].ChannelLayout, q.Streams[1].SampleRate = tc.layout, tc.rate
		got, err := AudioSource(q)
		if err != nil || got.Layout != tc.want || got.Rate != tc.wantRate || got.Bitrate != tc.wantBitrate ||
			got.Title != "E-AC-3 "+string(tc.want)+" (from DTS)" {
			t.Errorf("%s %s: %+v %v", tc.layout, tc.rate, got, err)
		}
	}
	// Every layout the table maps to is one the encoder takes.
	for from, to := range addedLayouts {
		if to.Channels() == 0 {
			t.Errorf("%s maps to %q, not an encoder layout", from, to)
		}
	}

	// TrueHD, no attachment, no language: the new track goes last.
	q := base()
	q.Streams = q.Streams[:3]
	q.Streams[1].CodecName, q.Streams[1].Tags = "truehd", nil
	got, err := AudioSource(q)
	if err != nil || got.After != 3 || got.Title != "E-AC-3 5.1(side) (from TrueHD)" || got.Language != "" || got.ClearDefault != 1 {
		t.Fatalf("truehd: %+v %v", got, err)
	}

	// No default audio track: the first is the source, and no flag changes.
	q = base()
	q.Streams[1].Disposition = map[string]int{"default": 0}
	q.Streams = slices.Insert(q.Streams, 2, tools.Stream{Index: 2, CodecType: "audio", CodecName: "aac", Disposition: map[string]int{}})
	q.Streams[3].Index, q.Streams[4].Index = 3, 4
	got, err = AudioSource(q)
	if err != nil || got.Source != 1 || got.ClearDefault != -1 || got.After != 4 || !slices.Equal(got.Streams, []int{0, 1, 2, 3, 4}) {
		t.Fatalf("no default: %+v %v", got, err)
	}

	// The default track is the source even when it is not the first.
	q = base()
	q.Streams[1].Disposition = map[string]int{"default": 0}
	q.Streams[1].CodecName = "aac"
	q.Streams = slices.Insert(q.Streams, 2, tools.Stream{Index: 2, CodecType: "audio", CodecName: "dts", ChannelLayout: "stereo",
		SampleRate: "48000", Disposition: map[string]int{"default": 1}, Tags: map[string]string{"language": "ger"}})
	q.Streams[3].Index, q.Streams[4].Index = 3, 4
	got, err = AudioSource(q)
	if err != nil || got.Source != 2 || got.ClearDefault != 2 || got.Language != "ger" || got.Layout != tools.LayoutStereo {
		t.Fatalf("second track default: %+v %v", got, err)
	}
}

// AudioRefusal is the source rule's answer as a sentence: the same verdict,
// without the generic ErrUnsupported prefix.
func TestAudioRefusalSaysWhyInWords(t *testing.T) {
	f, _ := addedSetup()
	p := f.probe[addOrig]
	if got := AudioRefusal(p); got != "" {
		t.Fatalf("an accepted source has a refusal: %q", got)
	}
	p.Streams = slices.Clone(p.Streams)
	p.Streams[1].CodecName = "flac"
	if got := AudioRefusal(p); got != "flac: adding a track from it is not proved in this version" {
		t.Fatalf("got %q", got)
	}
	p.Format.FormatName = "avi"
	if got := AudioRefusal(p); got != "container avi: a track is added only to a Matroska file in this version" {
		t.Fatalf("got %q", got)
	}
}

// The image's ffmpeg cannot decode an AVS2, AVS3 or EVC picture, so the added
// track's sample pictures could not be compared: refused before any read.
func TestAudioRefusalNamesAnUndecodablePicture(t *testing.T) {
	f, _ := addedSetup()
	for _, c := range []string{"avs2", "avs3", "evc"} {
		p := f.probe[addOrig]
		p.Streams = slices.Clone(p.Streams)
		for i := range p.Streams {
			if p.Streams[i].CodecType == "video" {
				p.Streams[i].CodecName = c
				break
			}
		}
		if _, err := AudioSource(p); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: %v, want a refusal", c, err)
		}
		want := "the picture track is " + c + ", which the image's ffmpeg cannot decode, so its sample pictures cannot be compared"
		if got := AudioRefusal(p); got != want {
			t.Errorf("%s: %q", c, got)
		}
	}
}

func TestAddedTrackBytesBoundsTheNewTrack(t *testing.T) {
	// 2.5 h at 640 kb/s is 720 MB of E-AC-3.
	got, err := addedTrackBytes("9000.000000", tools.Bitrate640)
	if err != nil || got < 720_000_000 || got > 760_000_000 {
		t.Fatalf("%d %v", got, err)
	}
	for _, d := range []string{"", "N/A", "0", "-1", "inf", "NaN"} {
		if _, err := addedTrackBytes(d, tools.Bitrate640); !errors.Is(err, ErrUnsupported) {
			t.Errorf("duration %q: %v, want a refusal", d, err)
		}
	}
}

func (f *addFake) ExtractSRT(context.Context, string, int, string) (tools.ExtractSRTResult, error) {
	return tools.ExtractSRTResult{}, errNotAnAddedTrack
}
func (f *addFake) ASSEvents(context.Context, string, int) (tools.SubtitleEvents, error) {
	return tools.SubtitleEvents{}, errNotAnAddedTrack
}
