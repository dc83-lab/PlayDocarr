package fix

import (
	"context"
	"errors"
	"fmt"
	"io"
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

// remuxFake stands in for the media tools in a remux job: the identity
// proof's reads come from identitySetup's MPEG-TS → Matroska pair, the
// original by its path and every other file as the copy.
type remuxFake struct {
	*identityFake
	original     string
	remuxErr     error
	secondName   string // with remuxErr: the partial gains this second name before the failure
	remuxed      []tools.RemuxSpec
	framesDiffer bool
	sampled      []time.Duration
}

func (f *remuxFake) side(p string) string {
	if p == f.original {
		return origFile
	}
	return convFile
}

func (f *remuxFake) ProbeFile(ctx context.Context, p string) (tools.Probe, error) {
	return f.identityFake.ProbeFile(ctx, f.side(p))
}

func (f *remuxFake) Packets(ctx context.Context, p string, s int, fn func(tools.Packet) error) error {
	return f.identityFake.Packets(ctx, f.side(p), s, fn)
}

func (f *remuxFake) StreamPackets(ctx context.Context, p string, s int, bsf string) (tools.StreamHashes, error) {
	return f.identityFake.StreamPackets(ctx, f.side(p), s, bsf)
}

func (f *remuxFake) EachPacketHash(ctx context.Context, p string, s []tools.PacketStream, fn func(int, tools.PacketHash) error) ([]*tools.Blob, error) {
	return f.identityFake.EachPacketHash(ctx, f.side(p), s, fn)
}

func (f *remuxFake) AllPackets(ctx context.Context, p string, fn func(int, tools.Packet) error) error {
	return f.identityFake.AllPackets(ctx, f.side(p), fn)
}

func (f *remuxFake) AnnexB(ctx context.Context, p string, s int, codec string, fn func(io.Reader) error) error {
	return f.identityFake.AnnexB(ctx, f.side(p), s, codec, fn)
}

func (f *remuxFake) ADTSConfigs(ctx context.Context, p string, s int) ([]tools.ADTSConfig, error) {
	return f.identityFake.ADTSConfigs(ctx, f.side(p), s)
}

// Remux writes the copy into the claimed file; with remuxErr it leaves a
// half-written file behind and fails, so Run's own discard is what removes it.
func (f *remuxFake) Remux(_ context.Context, r tools.RemuxSpec) (tools.RemuxResult, error) {
	f.remuxed = append(f.remuxed, r)
	if f.remuxErr != nil {
		os.WriteFile(r.Out, []byte("HALF"), 0o600)
		if f.secondName != "" {
			if err := os.Link(r.Out, f.secondName); err != nil {
				return tools.RemuxResult{}, err
			}
		}
		return tools.RemuxResult{}, f.remuxErr
	}
	return tools.RemuxResult{Messages: "Stream mapping: copy"}, os.WriteFile(r.Out, []byte("remuxed film"), 0o600)
}

// PrerollFrameHash: the samples sit at 30, 70 and 110 ms (identitySetup's
// pictures every 40 ms); framesDiffer changes those after the first.
func (f *remuxFake) PrerollFrameHash(_ context.Context, p string, at time.Duration) (string, error) {
	f.sampled = append(f.sampled, at)
	if p != f.original && f.framesDiffer && at > 50*time.Millisecond {
		return "a different picture", nil
	}
	return fmt.Sprintf("picture at %v", at), nil
}

func (f *remuxFake) FrameHash(context.Context, string, time.Duration) (string, error) {
	return "", errNotARemux
}

// A remux uses none of the conversion primitives.
var errNotARemux = errors.New("fake: not used by a remux")

func (f *remuxFake) ConvertToP81(context.Context, string, string) error { return errNotARemux }
func (f *remuxFake) ToolVersions(context.Context) (map[string]string, error) {
	return nil, errNotARemux
}
func (f *remuxFake) BaseLayerDigest(context.Context, string) (hevc.Digest, error) {
	return hevc.Digest{}, errNotARemux
}
func (f *remuxFake) RemoveHDR10Plus(context.Context, string, string) error { return errNotARemux }
func (f *remuxFake) VideoPacketsDigest(context.Context, string, int, string, tools.DigestKind, func(tools.Packet) error) (hevc.Digest, error) {
	return hevc.Digest{}, errNotARemux
}
func (f *remuxFake) HDR10PlusDigest(context.Context, string) (hevc.Digest, error) {
	return hevc.Digest{}, errNotARemux
}
func (f *remuxFake) Mux(context.Context, tools.MuxSpec) (tools.MuxResult, error) {
	return tools.MuxResult{}, errNotARemux
}
func (f *remuxFake) VideoDefaultDuration(context.Context, string) (int64, error) {
	return 0, errNotARemux
}
func (f *remuxFake) VideoHeaderColour(context.Context, string) (tools.HeaderColour, error) {
	return tools.HeaderColour{}, errNotARemux
}
func (f *remuxFake) AddAudio(context.Context, tools.AddAudioSpec) (tools.AddAudioResult, error) {
	return tools.AddAudioResult{}, errNotARemux
}
func (f *remuxFake) DecodeAudio(context.Context, string, int, time.Duration, time.Duration, tools.AudioLayout) ([]float32, error) {
	return nil, errNotARemux
}

var _ Toolbox = (*remuxFake)(nil)

// setupRemux is a remux job for an MPEG-TS film whose streams the copy
// carries unchanged.
func setupRemux(t *testing.T) (*remuxFake, Job) {
	t.Helper()
	lib := filepath.Join(t.TempDir(), "Film (2020)")
	if err := os.Mkdir(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := filepath.Join(lib, "Film (2020).ts")
	if err := os.WriteFile(orig, []byte("original film"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(orig)
	if err != nil {
		t.Fatal(err)
	}
	return &remuxFake{identityFake: identitySetup(), original: orig},
		Job{ID: "r1", Recipe: RecipeRemuxToMKV, Original: orig, Label: "direct play", ScratchRoot: t.TempDir(), Reserve: 1.75,
			ExpectSize: fi.Size(), ExpectModTime: fi.ModTime(), Publish: keepBoth}
}

func TestRunPublishesAVerifiedRemux(t *testing.T) {
	f, j := setupRemux(t)
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	assertClean(t, j) // the original's bytes, and no scratch directory was made
	want := filepath.Join(filepath.Dir(j.Original), "Film (2020) - direct play.mkv")
	if b, _ := os.ReadFile(want); res.Sibling != want || string(b) != "remuxed film" || res.Replaced {
		t.Fatalf("sibling %q: %q, %+v", res.Sibling, b, res)
	}
	wantChecks := []string{verify.CheckStreamIdentity, verify.CheckStreamIdentity, verify.CheckStreamIdentity,
		verify.CheckTracks, verify.CheckChapters, verify.CheckDuration, verify.CheckTimeline,
		verify.CheckStreamTimeline, verify.CheckStreamTimeline, verify.CheckMatroskaLayout, verify.CheckFrames}
	if got := checkNames(res.Report); !res.Report.OK() || !slices.Equal(got, wantChecks) {
		t.Fatalf("checks %v (want %v): %+v", got, wantChecks, res.Report)
	}
	if res.MuxWarnings != "Stream mapping: copy" {
		t.Fatalf("ffmpeg's messages of a verified copy: %q", res.MuxWarnings)
	}
	ms := time.Millisecond
	wantAt := []time.Duration{30 * ms, 30 * ms, 70 * ms, 70 * ms, 110 * ms}
	if !slices.Equal(f.sampled, append(slices.Clone(wantAt), wantAt...)) {
		t.Fatalf("sampled %v, want %v on each side", f.sampled, wantAt)
	}
	partial, _ := PartialPath(want, j.ID)
	if len(f.remuxed) != 1 || f.remuxed[0] != (tools.RemuxSpec{In: j.Original, Out: partial, Container: tools.ContainerMatroska}) {
		t.Fatalf("remux %+v", f.remuxed)
	}
	// A second attempt never touches the published copy.
	j.ID = "r2"
	if _, err := Run(context.Background(), f, j); !errors.Is(err, ErrTaken) {
		t.Fatalf("second attempt: %v", err)
	}
}

func TestRunRefusesARemuxInPlace(t *testing.T) {
	f, j := setupRemux(t)
	j.Replace = true
	j.Publish = func(string, string, string, fsops.Identity) (bool, error) { t.Error("published"); return false, nil }
	_, err := Run(context.Background(), f, j)
	if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "beside the original only") {
		t.Fatalf("got %v", err)
	}
	if len(f.remuxed) != 0 {
		t.Fatalf("remuxed: %+v", f.remuxed)
	}
	assertClean(t, j)
	if names := libraryNames(t, j); len(names) != 1 {
		t.Fatalf("left in the library: %v", names)
	}
}

func TestRunRefusesARemuxSourceItCannotProve(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(p *tools.Probe)
		want string
	}{
		"already matroska": {func(p *tools.Probe) { p.Format.FormatName = "matroska,webm" }, "already Matroska: nothing to remux"},
		"unknown container": {func(p *tools.Probe) { p.Format.FormatName = "flv" },
			"container flv: a remux from it is not proved in this version"},
		"part of the mp4 family": {func(p *tools.Probe) { p.Format.FormatName = "mov,mp4" }, "is not proved"},
		"data stream": {func(p *tools.Probe) {
			p.Streams = append(p.Streams, tools.Stream{Index: 3, CodecType: "data", CodecName: "bin_data"})
		}, "stream 3 is of type data; the copy would drop it"},
		"stream of no type": {func(p *tools.Probe) { p.Streams[2].CodecType = "" }, "stream 2 is of type unknown"},
		"no video":          {func(p *tools.Probe) { p.Streams = p.Streams[1:] }, "no video track"},
		"cover image first": {func(p *tools.Probe) {
			p.Streams = append([]tools.Stream{{Index: 0, CodecType: "video", CodecName: "mjpeg",
				Disposition: map[string]int{"attached_pic": 1}}}, p.Streams...)
		}, "cover image"},
	} {
		t.Run(name, func(t *testing.T) {
			f, j := setupRemux(t)
			p := f.probe[origFile]
			p.Streams = slices.Clone(p.Streams)
			tc.edit(&p)
			f.probe[origFile] = p
			_, err := Run(context.Background(), f, j)
			if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if len(f.remuxed) != 0 {
				t.Fatalf("remuxed: %+v", f.remuxed)
			}
			assertClean(t, j)
			if names := libraryNames(t, j); len(names) != 1 {
				t.Fatalf("left in the library: %v", names)
			}
		})
	}
}

func TestRunDiscardsARemuxThatFailsAnyCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		edit  func(f *remuxFake)
		check string
	}{
		"video units": {func(f *remuxFake) {
			f.annexB[key(convFile, 0)] = annexB(h264Units()[:4]...)
		}, verify.CheckStreamIdentity},
		"ac-3 packets": {func(f *remuxFake) {
			l := list(4, nil)
			l.Packets[2].Hash = sha(5)
			f.packets[key(convFile, 2)+"#"] = l
		}, verify.CheckStreamIdentity},
		"lost stream": {func(f *remuxFake) {
			p := f.probe[convFile]
			p.Streams = p.Streams[:2]
			f.probe[convFile] = p
		}, verify.CheckStreamIdentity},
		"timeline": {func(f *remuxFake) { f.pts[convFile] = []int64{0, 40, 80, 130} }, verify.CheckTimeline},
		"duration": {func(f *remuxFake) {
			p := f.probe[convFile]
			p.Format.Duration = "3.5"
			f.probe[convFile] = p
		}, verify.CheckDuration},
		"pictures": {func(f *remuxFake) { f.framesDiffer = true }, verify.CheckFrames},
		"cluster before tracks": {func(f *remuxFake) {
			f.fail = func(what string) error {
				if what == "layout" {
					return errors.New("a Cluster first")
				}
				return nil
			}
		}, verify.CheckMatroskaLayout},
	} {
		t.Run(name, func(t *testing.T) {
			f, j := setupRemux(t)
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
			assertClean(t, j)
			if names := libraryNames(t, j); len(names) != 1 {
				t.Fatalf("left in the library: %v", names)
			}
		})
	}
}

func TestRunLeavesNoPartialAfterAFailedRemux(t *testing.T) {
	f, j := setupRemux(t)
	f.remuxErr = errors.New("ffmpeg: exit status 1")
	res, err := Run(context.Background(), f, j)
	if err == nil || !strings.Contains(err.Error(), "exit status 1") || res.Sibling != "" {
		t.Fatalf("got %v %+v", err, res)
	}
	assertClean(t, j)
	if names := libraryNames(t, j); len(names) != 1 {
		t.Fatalf("left in the library: %v", names)
	}
}

// A failed remux's partial goes only through Claim.Discard, the owner's
// exception to the no-overwrite invariant: a partial that gained a second
// name while ffmpeg wrote it is not one name any more, so nothing is
// unlinked and the job says the partial was left in place.
func TestAFailedRemuxNeverUnlinksAPartialWithASecondName(t *testing.T) {
	f, j := setupRemux(t)
	f.remuxErr = errors.New("ffmpeg: exit status 1")
	f.secondName = filepath.Join(t.TempDir(), "second name")
	_, err := Run(context.Background(), f, j)
	if err == nil || !strings.Contains(err.Error(), "partial left in place") || !errors.Is(err, ErrClaimChanged) {
		t.Fatalf("got %v", err)
	}
	if len(f.remuxed) != 1 {
		t.Fatalf("remuxed %d times", len(f.remuxed))
	}
	var pl *PartialLeftError
	if !errors.As(err, &pl) || pl.Path != f.remuxed[0].Out {
		t.Fatalf("the error does not name the partial left in place: %v", err)
	}
	if _, err := os.Lstat(f.remuxed[0].Out); err != nil {
		t.Fatalf("the partial with a second name was unlinked: %v", err)
	}
	if b, err := os.ReadFile(f.secondName); err != nil || string(b) != "HALF" {
		t.Fatalf("second name: %q %v", b, err)
	}
}

// A remux's sample points sit a quarter frame before a picture's start, the
// picture nearest each fraction of the span, whatever order the packets
// came in.
func TestRemuxSamplePositions(t *testing.T) {
	const frame = 40_000_000 // 25 fps
	var pts []int64
	for i := range 241 { // 9.6 s, starting 21.333 ms after the file (an MPEG-TS video)
		pts = append(pts, 21_333_333+int64(i)*frame)
	}
	// Decode order with B-pictures, and a repeated timestamp.
	pts[1], pts[2] = pts[2], pts[1]
	pts = append(pts, pts[10])
	got, err := remuxSamplePositions(pts)
	if err != nil {
		t.Fatal(err)
	}
	var want []time.Duration
	for _, k := range []int64{12, 60, 120, 180, 228} { // at 5, 25, 50, 75, 95 % of the 9.6 s span
		want = append(want, time.Duration(21_333_333+k*frame-frame/4))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// Never before the second picture: the point must follow one.
	got, err = remuxSamplePositions([]int64{0, frame})
	if err != nil || !slices.Equal(got, slices.Repeat([]time.Duration{frame * 3 / 4}, 5)) {
		t.Fatalf("two pictures: %v %v", got, err)
	}
	for _, bad := range [][]int64{nil, {0}, {5, 5}, {-1, 0, frame}} {
		if _, err := remuxSamplePositions(bad); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%v: %v", bad, err)
		}
	}
}

// The remux source rule refuses before anything is read but the probe, and
// lists the proved containers only.
func TestRemuxSourceAcceptsTheProvedContainers(t *testing.T) {
	p := identitySetup().probe[origFile]
	for _, f := range []string{"mpegts", "mov,mp4,m4a,3gp,3g2,mj2", "avi"} {
		p.Format.FormatName = f
		if err := RemuxSource(p); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	for _, c := range []string{"subrip", "text", "ass", "ssa", "webvtt", "dvd_subtitle", "hdmv_pgs_subtitle"} {
		q := p
		q.Streams = append(slices.Clone(p.Streams), tools.Stream{Index: 3, CodecType: "subtitle", CodecName: c})
		if err := RemuxSource(q); err != nil {
			t.Errorf("a %s subtitle: %v", c, err)
		}
	}
	p.Streams = append(p.Streams,
		tools.Stream{Index: 3, CodecType: "subtitle", CodecName: "dvb_subtitle"},
		tools.Stream{Index: 4, CodecType: "attachment", CodecName: "ttf"},
		tools.Stream{Index: 5, CodecType: "video", CodecName: "mjpeg", Disposition: map[string]int{"attached_pic": 1}})
	if err := RemuxSource(p); err != nil {
		t.Errorf("subtitles, an attachment and a cover image after the picture track: %v", err)
	}
	if got := RemuxRefusal(p); got != "" {
		t.Errorf("an accepted source has no refusal: %q", got)
	}
}

// RemuxRefusal is the source rule's answer as a sentence: the same verdict,
// without the generic ErrUnsupported prefix.
func TestRemuxRefusalSaysWhyInWords(t *testing.T) {
	base := identitySetup().probe[origFile]
	for _, tc := range []struct {
		name string
		edit func(p *tools.Probe)
		want string
	}{
		{"matroska", func(p *tools.Probe) { p.Format.FormatName = "matroska,webm" }, "already Matroska: nothing to remux"},
		{"unknown", func(p *tools.Probe) { p.Format.FormatName = "flv" }, "container flv: a remux from it is not proved in this version"},
		{"data", func(p *tools.Probe) {
			p.Streams = append(slices.Clone(p.Streams), tools.Stream{Index: 7, CodecType: "data", CodecName: "bin_data"})
		}, "stream 7 is of type data; the copy would drop it"},
		// MP4's own text subtitles: ffmpeg's Matroska muxer cannot take them by copy.
		{"mov_text", func(p *tools.Probe) {
			p.Format.FormatName = "mov,mp4,m4a,3gp,3g2,mj2"
			p.Streams = append(slices.Clone(p.Streams), tools.Stream{Index: 2, CodecType: "subtitle", CodecName: "mov_text"})
		}, "stream 2 is a mov_text subtitle, not known to be carried into Matroska by copy"},
		{"unnamed subtitle codec", func(p *tools.Probe) {
			p.Streams = append(slices.Clone(p.Streams), tools.Stream{Index: 3, CodecType: "subtitle"})
		}, "stream 3 is a unknown subtitle, not known to be carried into Matroska by copy"},
		{"teletext", func(p *tools.Probe) {
			p.Streams = append(slices.Clone(p.Streams), tools.Stream{Index: 4, CodecType: "subtitle", CodecName: "dvb_teletext"})
		}, "stream 4 is a dvb_teletext subtitle, not known to be carried into Matroska by copy"},
		// The image's ffmpeg has no AVS2 or AVS3 decoder, so no sample picture could be compared.
		{"avs3 picture", func(p *tools.Probe) {
			p.Streams = slices.Clone(p.Streams)
			for i := range p.Streams {
				if p.Streams[i].CodecType == "video" {
					p.Streams[i].CodecName = "avs3"
					break
				}
			}
		}, "the picture track is avs3, which the image's ffmpeg cannot decode, so its sample pictures cannot be compared"},
		{"evc picture", func(p *tools.Probe) {
			p.Format.FormatName = "mov,mp4,m4a,3gp,3g2,mj2"
			p.Streams = slices.Clone(p.Streams)
			for i := range p.Streams {
				if p.Streams[i].CodecType == "video" {
					p.Streams[i].CodecName = "evc"
					break
				}
			}
		}, "the picture track is evc, which the image's ffmpeg cannot decode, so its sample pictures cannot be compared"},
	} {
		p := base
		tc.edit(&p)
		if !errors.Is(RemuxSource(p), ErrUnsupported) {
			t.Errorf("%s: the rule must refuse with ErrUnsupported", tc.name)
		}
		if got := RemuxRefusal(p); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func (f *remuxFake) ExtractSRT(context.Context, string, int, string) (tools.ExtractSRTResult, error) {
	return tools.ExtractSRTResult{}, errNotARemux
}
func (f *remuxFake) ASSEvents(context.Context, string, int) (tools.SubtitleEvents, error) {
	return tools.SubtitleEvents{}, errNotARemux
}
