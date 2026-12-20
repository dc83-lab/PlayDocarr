package fix

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// keepBoth is the unjournaled placement, a stand-in publisher that runs on
// every platform; the journaled one is the fix queue's (swap.PublishSibling).
func keepBoth(_, partial, sibling string, _ fsops.Identity) (bool, error) {
	return swap.KeepBoth(partial, sibling)
}

// statCopyIdentity stands in for fsops.Identify, which some platforms do not
// support, in the replace job's read of its verified copy: device, inode,
// size, mtime and link count from one lstat.
func statCopyIdentity(t *testing.T) {
	t.Helper()
	prev := identifyCopy
	identifyCopy = func(p string) (fsops.Identity, error) {
		fi, err := os.Lstat(p)
		if err != nil {
			return fsops.Identity{}, err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return fsops.Identity{}, fsops.ErrUnsupported
		}
		return fsops.Identity{Device: uint64(st.Dev), Inode: uint64(st.Ino), Size: fi.Size(), //nolint:unconvert
			MTimeNanos: fi.ModTime().UnixNano(), Links: uint64(st.Nlink), SampleHash: "stat"}, nil //nolint:unconvert
	}
	t.Cleanup(func() { identifyCopy = prev })
}

// fakeTools stands in for the media tools: it knows the original by path
// and treats every other file as the copy.
type fakeTools struct {
	original               string
	origProbe, convProbe   tools.Probe
	origPTS, convPTS       []int64
	origDigest, convDigest hevc.Digest
	muxErr                 error
	muxHook                func(out string) // runs instead of writing the copy
	muxed                  tools.MuxSpec
	framesDiffer           bool
	origDD, convDD         int64       // video default durations; Mux sets convDD
	headerBroken           bool        // Mux leaves mkvmerge's derived 42 ms
	origPic, convPic       hevc.Digest // HDR10PlusDigest results
	converted              string      // which primitive wrote the stream
	// Reads of each file's video stream: separate ones (Packets, a digest)
	// and paired ones (VideoPacketsDigest, with the digest it was asked for).
	copySeparateReads, copyPairedReads int
	origSeparateReads, origPairedReads int
	pairedKind, origPairedKind         tools.DigestKind
	pairedErr                          error // VideoPacketsDigest of the copy fails with it
	origPairedErr                      error // VideoPacketsDigest of the original fails with it
	converts                           int   // conversions written
	versions                           map[string]string
	versionsErr                        error
	onMux, onOrigRead                  func()       // run as Mux, or the original's read, starts
	convertHook                        func() error // ConvertToP81 writes half and fails with its error
	// origHeader is the original's track header colour; Mux gives the copy
	// convHeader, or origHeader when convHeader is nil.
	origHeader   tools.HeaderColour
	convHeader   *tools.HeaderColour
	copyHeader   tools.HeaderColour // what VideoHeaderColour reads for the copy
	headerReads  []string
	clusterFirst bool // the copy's layout check finds a Cluster before Tracks
}

// matroskaLayout stands in for reading the copy's layout (layoutReader): the
// fake's copies are placeholder bytes, not Matroska files.
func (f *fakeTools) matroskaLayout(r *verify.Report, _ string) error {
	r.Checks = append(r.Checks, verify.Check{Name: verify.CheckMatroskaLayout, OK: !f.clusterFirst})
	return nil
}

func (f *fakeTools) ToolVersions(context.Context) (map[string]string, error) {
	if f.versionsErr != nil {
		return nil, f.versionsErr
	}
	return maps.Clone(f.versions), nil
}

func (f *fakeTools) VideoPacketsDigest(_ context.Context, p string, _ int, _ string, kind tools.DigestKind,
	fn func(tools.Packet) error) (hevc.Digest, error) {
	if p == f.original {
		f.origPairedReads++
		f.origPairedKind = kind
		if f.onOrigRead != nil {
			f.onOrigRead()
		}
		if f.origPairedErr != nil {
			// Half the list was read before the tool failed.
			for _, t := range f.origPTS[:len(f.origPTS)/2] {
				_ = fn(tools.Packet{PTS: t, HasPTS: true})
			}
			return hevc.Digest{}, f.origPairedErr
		}
	} else {
		f.copyPairedReads++
		f.pairedKind = kind
		if f.pairedErr != nil {
			return hevc.Digest{}, f.pairedErr
		}
	}
	if err := f.packets(p, fn); err != nil {
		return hevc.Digest{}, err
	}
	if kind == tools.DigestPictureStream {
		return f.picDigest(p), nil
	}
	return f.baseDigest(p), nil
}

func (f *fakeTools) countSeparate(p string) {
	if p == f.original {
		f.origSeparateReads++
	} else {
		f.copySeparateReads++
	}
}

// assertReadOnce: the original and the copy each had their timeline and
// digest from one read, with the recipe's digest.
func (f *fakeTools) assertReadOnce(t *testing.T, kind tools.DigestKind) {
	t.Helper()
	if f.copyPairedReads != 1 || f.copySeparateReads != 0 || f.pairedKind != kind {
		t.Fatalf("copy read %d times paired (%d), %d separately", f.copyPairedReads, f.pairedKind, f.copySeparateReads)
	}
	if f.origPairedReads != 1 || f.origSeparateReads != 0 || f.origPairedKind != kind {
		t.Fatalf("original read %d times paired (%d), %d separately", f.origPairedReads, f.origPairedKind, f.origSeparateReads)
	}
}

func (f *fakeTools) VideoHeaderColour(_ context.Context, p string) (tools.HeaderColour, error) {
	f.headerReads = append(f.headerReads, p)
	if p == f.original {
		return f.origHeader, nil
	}
	return f.copyHeader, nil
}

func (f *fakeTools) RemoveHDR10Plus(_ context.Context, _, out string) error {
	f.converted = "hdr10plus"
	f.converts++
	return os.WriteFile(out, []byte("HDR10"), 0o600)
}

func (f *fakeTools) HDR10PlusDigest(_ context.Context, p string) (hevc.Digest, error) {
	f.countSeparate(p)
	return f.picDigest(p), nil
}

func (f *fakeTools) picDigest(p string) hevc.Digest {
	if p == f.original {
		return f.origPic
	}
	return f.convPic
}

func (f *fakeTools) VideoDefaultDuration(_ context.Context, p string) (int64, error) {
	if p == f.original {
		return f.origDD, nil
	}
	return f.convDD, nil
}

func (f *fakeTools) ProbeFile(_ context.Context, p string) (tools.Probe, error) {
	if p == f.original {
		return f.origProbe, nil
	}
	return f.convProbe, nil
}

func (f *fakeTools) Packets(_ context.Context, p string, _ int, fn func(tools.Packet) error) error {
	f.countSeparate(p)
	return f.packets(p, fn)
}

func (f *fakeTools) packets(p string, fn func(tools.Packet) error) error {
	pts := f.convPTS
	if p == f.original {
		pts = f.origPTS
	}
	for _, t := range pts {
		if err := fn(tools.Packet{PTS: t, HasPTS: true}); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeTools) ConvertToP81(_ context.Context, _, out string) error {
	f.converted = "p81"
	if f.convertHook != nil {
		os.WriteFile(out, []byte("P"), 0o600)
		return f.convertHook()
	}
	f.converts++
	return os.WriteFile(out, []byte("P81"), 0o600)
}

func (f *fakeTools) BaseLayerDigest(_ context.Context, p string) (hevc.Digest, error) {
	f.countSeparate(p)
	return f.baseDigest(p), nil
}

func (f *fakeTools) baseDigest(p string) hevc.Digest {
	if p == f.original {
		return f.origDigest
	}
	return f.convDigest
}

func (f *fakeTools) FrameHash(_ context.Context, p string, at time.Duration) (string, error) {
	if p != f.original && f.framesDiffer && at > time.Second {
		return "a different picture", nil
	}
	return fmt.Sprintf("picture at %v", at), nil
}

func (f *fakeTools) Mux(_ context.Context, m tools.MuxSpec) (tools.MuxResult, error) {
	f.muxed = m
	if f.onMux != nil {
		f.onMux()
	}
	f.convDD = m.DefaultDuration
	f.copyHeader = f.origHeader
	if f.convHeader != nil {
		f.copyHeader = *f.convHeader
	}
	if f.headerBroken {
		f.convDD = 42_000_000
	}
	if f.muxErr != nil {
		os.WriteFile(m.Out, []byte("HALF"), 0o600)
		return tools.MuxResult{}, f.muxErr
	}
	if f.muxHook != nil {
		f.muxHook(m.Out)
		return tools.MuxResult{}, nil
	}
	ts, _ := os.ReadFile(m.Timestamps)
	if !strings.HasPrefix(string(ts), "# timestamp format v2\n") {
		return tools.MuxResult{}, errors.New("no timestamps file")
	}
	return tools.MuxResult{Warnings: true, Messages: "Warning: something harmless"}, os.WriteFile(m.Out, []byte("converted film"), 0o600)
}

// The stream-copy primitives are not a conversion's: a conversion that
// called one fails.
var errNotAConversion = errors.New("fake: not used by a conversion")

func (f *fakeTools) Remux(context.Context, tools.RemuxSpec) (tools.RemuxResult, error) {
	return tools.RemuxResult{}, errNotAConversion
}

func (f *fakeTools) StreamPackets(context.Context, string, int, string) (tools.StreamHashes, error) {
	return tools.StreamHashes{}, errNotAConversion
}

func (f *fakeTools) EachPacketHash(context.Context, string, []tools.PacketStream, func(int, tools.PacketHash) error) ([]*tools.Blob, error) {
	return nil, errNotAConversion
}

func (f *fakeTools) AllPackets(context.Context, string, func(int, tools.Packet) error) error {
	return errNotAConversion
}

func (f *fakeTools) AnnexB(context.Context, string, int, string, func(io.Reader) error) error {
	return errNotAConversion
}

func (f *fakeTools) ADTSConfigs(context.Context, string, int) ([]tools.ADTSConfig, error) {
	return nil, errNotAConversion
}

func (f *fakeTools) PrerollFrameHash(context.Context, string, time.Duration) (string, error) {
	return "", errNotAConversion
}

func (f *fakeTools) AddAudio(context.Context, tools.AddAudioSpec) (tools.AddAudioResult, error) {
	return tools.AddAudioResult{}, errNotAConversion
}

func (f *fakeTools) DecodeAudio(context.Context, string, int, time.Duration, time.Duration, tools.AudioLayout) ([]float32, error) {
	return nil, errNotAConversion
}

func dvStream(profile, compat, el int) tools.Stream {
	return tools.Stream{Index: 0, CodecType: "video", CodecName: "hevc", Width: 3840, Height: 2160, PixFmt: "yuv420p10le",
		RFrameRate: "24000/1001", AvgFrameRate: "24000/1001", TimeBase: "1/1000",
		Disposition: map[string]int{"default": 1}, Tags: map[string]string{"language": "eng", "title": "Main"},
		SideData: []tools.SideData{{Type: tools.DoviConfigType, DVProfile: profile, Compatibility: compat, BLPresent: 1, RPUPresent: 1, ELPresent: el}}}
}

func setup(t *testing.T) (*fakeTools, Job) {
	t.Helper()
	lib := filepath.Join(t.TempDir(), "Film (2020)")
	if err := os.Mkdir(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := filepath.Join(lib, "Film (2020).mkv")
	if err := os.WriteFile(orig, []byte("original film"), 0o644); err != nil {
		t.Fatal(err)
	}
	audio := tools.Stream{Index: 1, CodecType: "audio", CodecName: "truehd", Channels: 8, SampleRate: "48000",
		Disposition: map[string]int{"default": 1}, Tags: map[string]string{"language": "eng"}}
	probe := func(v tools.Stream) tools.Probe {
		return tools.Probe{Streams: []tools.Stream{v, audio}, Format: tools.Format{FormatName: "matroska,webm", Duration: "4.170833"},
			Chapters: []tools.Chapter{{Start: 0, End: 4, TimeBase: "1/1", Tags: map[string]string{"title": "One"}}}}
	}
	pts := []int64{0, 125, 42, 83} // ms, decode order
	d := hevc.Digest{Units: 40, Sum: []byte("same base layer")}
	conv := d
	conv.RPUs, conv.Vision = 4, 4
	fi, err := os.Stat(orig)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeTools{original: orig, origProbe: probe(dvStream(7, 6, 1)), convProbe: probe(dvStream(8, 1, 0)),
			origPTS: pts, convPTS: pts, origDigest: d, convDigest: conv, origDD: 41_708_333,
			versions: map[string]string{tools.FFmpeg: "ffmpeg version 8.0", tools.DoviTool: "dovi_tool 2.3.4"}},
		Job{ID: "a1", Recipe: RecipeP7ToP81, Original: orig, Label: "direct play", ScratchRoot: t.TempDir(), Reserve: 1.75,
			ExpectSize: fi.Size(), ExpectModTime: fi.ModTime(), Publish: keepBoth}
}

// libraryNames lists the folder, so a test sees every name a run left.
func libraryNames(t *testing.T, j Job) []string {
	es, _ := os.ReadDir(filepath.Dir(j.Original))
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func assertClean(t *testing.T, j Job) {
	t.Helper()
	if b, _ := os.ReadFile(j.Original); string(b) != "original film" {
		t.Fatalf("original changed: %q", b)
	}
	if es, _ := os.ReadDir(j.ScratchRoot); len(es) != 0 {
		t.Fatalf("scratch left: %v", es)
	}
}

// A converted copy whose Cluster comes before its Tracks fails verification
// like any other check: nothing is published, the partial is gone.
func TestRunRefusesACopyWithAClusterBeforeItsTracks(t *testing.T) {
	f, j := setup(t)
	f.clusterFirst = true
	res, err := Run(context.Background(), f, j)
	if !errors.Is(err, ErrNotVerified) || !strings.Contains(err.Error(), verify.CheckMatroskaLayout) || res.Sibling != "" {
		t.Fatalf("%v %+v", err, res)
	}
	assertClean(t, j)
	if names := libraryNames(t, j); len(names) != 1 {
		t.Fatalf("left in the library: %v", names)
	}
}

// Without a test toolbox's stand-in the copy itself is read: placeholder
// bytes fail the check, a Matroska file with Tracks first passes, and a
// copy that cannot be opened is an error, not a pass.
func TestMatroskaLayoutReadsTheCopy(t *testing.T) {
	dir := t.TempDir()
	el := func(id []byte, body ...byte) []byte { return append(append(id, 0x80|byte(len(body))), body...) }
	head := el([]byte{0x1A, 0x45, 0xDF, 0xA3}, el([]byte{0x42, 0x82}, []byte("matroska")...)...)
	tracks := el([]byte{0x16, 0x54, 0xAE, 0x6B}, el([]byte{0xAE}, el([]byte{0xD7}, 1)...)...)
	cluster := el([]byte{0x1F, 0x43, 0xB6, 0x75}, el([]byte{0xE7}, 0)...)
	good := append(head, el([]byte{0x18, 0x53, 0x80, 0x67}, append(tracks, cluster...)...)...)
	for name, tc := range map[string]struct {
		body []byte
		ok   bool
	}{"placeholder": {[]byte("converted film"), false}, "tracks first": {good, true}} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, tc.body, 0o600); err != nil {
			t.Fatal(err)
		}
		var r verify.Report
		if err := matroskaLayout(nil, &r, p); err != nil || r.OK() != tc.ok || r.Checks[0].Name != verify.CheckMatroskaLayout {
			t.Fatalf("%s: %v %+v", name, err, r)
		}
	}
	var r verify.Report
	if err := matroskaLayout(nil, &r, filepath.Join(dir, "missing")); err == nil || len(r.Checks) != 0 {
		t.Fatalf("a missing copy: %v %+v", err, r)
	}
}

func TestRunPublishesAVerifiedCopy(t *testing.T) {
	f, j := setup(t)
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	assertClean(t, j)
	want := filepath.Join(filepath.Dir(j.Original), "Film (2020) - direct play.mkv")
	if b, _ := os.ReadFile(want); res.Sibling != want || string(b) != "converted film" {
		t.Fatalf("sibling %q: %q", res.Sibling, b)
	}
	if !res.Report.OK() || len(res.Report.Checks) != 9 || res.MuxWarnings == "" {
		t.Fatalf("report %+v warnings %q", res.Report, res.MuxWarnings)
	}
	if f.muxed.Language != "eng" || f.muxed.Name != "Main" || !f.muxed.Default || f.muxed.DefaultDuration != 41_708_333 {
		t.Fatalf("video metadata not carried: %+v", f.muxed)
	}
	// Each file's timeline and digest come from one read of it.
	f.assertReadOnce(t, tools.DigestBaseLayer)
	if f.muxed.Colour != (tools.HDRStatic{}) {
		t.Fatalf("the Dolby Vision conversion passed header colour options: %+v", f.muxed.Colour)
	}
	names := libraryNames(t, j)
	if res.LeftoverPartial == "" && len(names) != 2 {
		t.Fatalf("names: %v", names)
	}
	if res.LeftoverPartial != "" {
		a, _ := os.Stat(res.LeftoverPartial)
		b, _ := os.Stat(want)
		if len(names) != 3 || !os.SameFile(a, b) {
			t.Fatalf("leftover is not the published copy: %v", names)
		}
	}
	// A second attempt never touches the published copy.
	j.ID = "a2"
	if _, err := Run(context.Background(), f, j); !errors.Is(err, ErrTaken) {
		t.Fatalf("second attempt: %v", err)
	}
}

// A replace job writes its partial beside the original and hands the
// publisher the original's own name; the journaled exchange (stood in for
// here by two renames) puts the copy there and holds the original.
func TestRunReplacePublishesUnderTheOriginalsName(t *testing.T) {
	statCopyIdentity(t)
	f, j := setup(t)
	held := filepath.Join(filepath.Dir(j.Original), ".Film (2020).mkv.dpd-original-a1")
	var gotPartial, gotFinal string
	j.Replace = true
	j.Publish = func(jobID, partial, final string, verified fsops.Identity) (bool, error) {
		gotPartial, gotFinal = partial, final
		// The publisher is handed the verified copy's identity, so the
		// exchange can refuse a partial that is no longer that file.
		if now, err := identifyCopy(partial); err != nil || verified == (fsops.Identity{}) || !now.Same(verified) {
			t.Errorf("verified %+v, the partial now %+v %v", verified, now, err)
		}
		if err := os.Rename(final, held); err != nil {
			return false, err
		}
		return false, os.Rename(partial, final)
	}
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	wantPartial, _ := PartialPath(j.Original, j.ID)
	if gotFinal != j.Original || gotPartial != wantPartial {
		t.Fatalf("publisher got %q %q, want the original's name and %q", gotPartial, gotFinal, wantPartial)
	}
	if res.Sibling != j.Original || !res.Replaced || res.LeftoverPartial != "" {
		t.Fatalf("result %+v", res)
	}
	if b, _ := os.ReadFile(j.Original); string(b) != "converted film" {
		t.Fatalf("the original's name holds %q", b)
	}
	if b, _ := os.ReadFile(held); string(b) != "original film" {
		t.Fatalf("the held original holds %q", b)
	}
	if names := libraryNames(t, j); len(names) != 2 {
		t.Fatalf("names: %v", names)
	}
}

// A replace job does not need a free sibling name: a copy published side by
// side earlier does not stop it.
func TestRunReplaceIgnoresASiblingName(t *testing.T) {
	statCopyIdentity(t)
	f, j := setup(t)
	sib, _ := SiblingPath(j.Original, "", j.Label, ".mkv")
	if err := os.WriteFile(sib, []byte("an earlier copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	j.Replace = true
	var gotFinal string
	j.Publish = func(_, partial, final string, _ fsops.Identity) (bool, error) {
		gotFinal = final
		return false, errors.New("journal: disk full") // nothing journaled: the copy is discarded
	}
	if _, err := Run(context.Background(), f, j); err == nil || gotFinal != j.Original {
		t.Fatalf("err %v final %q", err, gotFinal)
	}
	assertClean(t, j)
	if b, _ := os.ReadFile(sib); string(b) != "an earlier copy" {
		t.Fatalf("the earlier copy changed: %q", b)
	}
}

// A replace job whose verified copy cannot be recognised later is not
// published: an identity that cannot be read, or one of another file than
// the claimed partial, stops the attempt before the publisher and the copy
// is discarded.
func TestRunReplaceNeedsTheVerifiedCopysIdentity(t *testing.T) {
	for name, read := range map[string]func(string) (fsops.Identity, error){
		"unreadable": func(string) (fsops.Identity, error) { return fsops.Identity{}, fsops.ErrUnsupported },
		"another file": func(string) (fsops.Identity, error) {
			return fsops.Identity{Device: 1, Inode: 2, Size: 3, MTimeNanos: 4, SampleHash: "h"}, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			prev := identifyCopy
			identifyCopy = read
			t.Cleanup(func() { identifyCopy = prev })
			f, j := setup(t)
			j.Replace = true
			j.Publish = func(string, string, string, fsops.Identity) (bool, error) {
				t.Error("published")
				return false, nil
			}
			if _, err := Run(context.Background(), f, j); err == nil {
				t.Fatal("ran to the end")
			}
			assertClean(t, j)
			if names := libraryNames(t, j); len(names) != 1 {
				t.Fatalf("names: %v", names)
			}
		})
	}
}

func TestRunDiscardsACopyThatFailsAnyCheck(t *testing.T) {
	for name, edit := range map[string]func(*fakeTools){
		"base layer":        func(f *fakeTools) { f.convDigest.Sum = []byte("another base layer") },
		"timeline":          func(f *fakeTools) { f.convPTS = []int64{0, 42, 83, 130} },
		"dv record":         func(f *fakeTools) { f.convProbe.Streams[0] = dvStream(8, 6, 0) },
		"lost track":        func(f *fakeTools) { f.convProbe.Streams = f.convProbe.Streams[:1] },
		"duration":          func(f *fakeTools) { f.convProbe.Format.Duration = "3.5" },
		"no chapters":       func(f *fakeTools) { f.convProbe.Chapters = nil },
		"pictures":          func(f *fakeTools) { f.framesDiffer = true },
		"frame rate header": func(f *fakeTools) { f.headerBroken = true },
		"frame rate":        func(f *fakeTools) { f.convProbe.Streams[0].RFrameRate = "500/21" },
	} {
		t.Run(name, func(t *testing.T) {
			f, j := setup(t)
			edit(f)
			res, err := Run(context.Background(), f, j)
			if !errors.Is(err, ErrNotVerified) || res.Report.OK() || res.Sibling != "" {
				t.Fatalf("%v %+v", err, res)
			}
			assertClean(t, j)
			if names := libraryNames(t, j); len(names) != 1 {
				t.Fatalf("left in the library: %v", names)
			}
		})
	}
}

// cover is a Matroska cover image as ffprobe lists it.
func cover() tools.Stream {
	return tools.Stream{Index: 2, CodecType: "video", CodecName: "mjpeg", Width: 1920, Height: 1080,
		Disposition: map[string]int{"attached_pic": 1}, Tags: map[string]string{"filename": "Cover.jpg", "mimetype": "image/jpeg"}}
}

func TestRunCarriesACoverImageAcross(t *testing.T) {
	f, j := setup(t)
	f.origProbe.Streams = append(f.origProbe.Streams, cover())
	f.convProbe.Streams = append(f.convProbe.Streams, cover())
	res, err := Run(context.Background(), f, j)
	if err != nil || res.Sibling == "" {
		t.Fatalf("a film with a cover image: %v %+v", err, res)
	}

	f, j = setup(t)
	f.origProbe.Streams = append(f.origProbe.Streams, cover())
	if _, err := Run(context.Background(), f, j); !errors.Is(err, ErrNotVerified) {
		t.Fatalf("a copy that lost the cover image: %v", err)
	}
	assertClean(t, j)
}

func TestRunRefusesWhatThisVersionCannotConvert(t *testing.T) {
	for name, edit := range map[string]func(*fakeTools){
		"profile 8":  func(f *fakeTools) { f.origProbe.Streams[0] = dvStream(8, 1, 0) },
		"mp4":        func(f *fakeTools) { f.origProbe.Format.FormatName = "mov,mp4,m4a" },
		"vfr":        func(f *fakeTools) { f.origProbe.Streams[0].AvgFrameRate = "23000/1001" },
		"two videos": func(f *fakeTools) { f.origProbe.Streams[1].CodecType = "video" },
		"two videos beside a cover": func(f *fakeTools) {
			f.origProbe.Streams[1].CodecType = "video"
			f.origProbe.Streams = append(f.origProbe.Streams, cover())
		},
		"cover first": func(f *fakeTools) {
			f.origProbe.Streams = append([]tools.Stream{cover()}, f.origProbe.Streams...)
		},
		"audio first": func(f *fakeTools) {
			s := f.origProbe.Streams
			s[0], s[1] = s[1], s[0]
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, j := setup(t)
			edit(f)
			if _, err := Run(context.Background(), f, j); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("got %v", err)
			}
			assertClean(t, j)
		})
	}
}

func TestRunWithoutRoomWritesNothing(t *testing.T) {
	f, j := setup(t)
	j.Floor = 1 << 62
	var room *ErrNoRoom
	if _, err := Run(context.Background(), f, j); !errors.As(err, &room) {
		t.Fatalf("got %v", err)
	}
	assertClean(t, j)
	if names := libraryNames(t, j); len(names) != 1 {
		t.Fatalf("%v", names)
	}
}

func TestRunDiscardsAFailedMux(t *testing.T) {
	f, j := setup(t)
	f.muxErr = errors.New("mkvmerge: exit status 2")
	if _, err := Run(context.Background(), f, j); err == nil || !strings.Contains(err.Error(), "exit status 2") {
		t.Fatalf("got %v", err)
	}
	assertClean(t, j)
	if names := libraryNames(t, j); len(names) != 1 {
		t.Fatalf("%v", names)
	}
}

func TestRunNeverRemovesAFileItDidNotClaim(t *testing.T) {
	f, j := setup(t)
	// Something else puts its own file at the partial's name during the mux.
	f.muxHook = func(out string) {
		os.Rename(out, out+".moved")
		os.WriteFile(out, []byte("not ours"), 0o600)
	}
	_, err := Run(context.Background(), f, j)
	if !errors.Is(err, ErrClaimChanged) {
		t.Fatalf("got %v", err)
	}
	p, _ := PartialPath(filepath.Join(filepath.Dir(j.Original), "Film (2020) - direct play.mkv"), j.ID)
	if b, _ := os.ReadFile(p); string(b) != "not ours" {
		t.Fatalf("a file the job did not claim was touched: %q", b)
	}
}

func TestRunRefusesAFileReplacedSinceAnalysis(t *testing.T) {
	t.Run("before the run", func(t *testing.T) {
		f, j := setup(t)
		j.ExpectSize++
		if _, err := Run(context.Background(), f, j); !errors.Is(err, ErrChanged) {
			t.Fatalf("got %v", err)
		}
		assertClean(t, j)
	})
	t.Run("no analysis attached", func(t *testing.T) {
		f, j := setup(t)
		j.ExpectSize, j.ExpectModTime = 0, time.Time{}
		if _, err := Run(context.Background(), f, j); !errors.Is(err, ErrChanged) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("during the run", func(t *testing.T) {
		f, j := setup(t)
		// The library manager upgrades the film under the same name mid-run.
		f.muxHook = func(out string) {
			os.WriteFile(out, []byte("converted film"), 0o600)
			os.WriteFile(j.Original, []byte("an upgraded film"), 0o644)
		}
		res, err := Run(context.Background(), f, j)
		if !errors.Is(err, ErrChanged) || res.Sibling != "" {
			t.Fatalf("got %v %+v", err, res)
		}
		if names := libraryNames(t, j); len(names) != 1 {
			t.Fatalf("left in the library: %v", names)
		}
	})
}

func TestRunPublishesOnlyAfterBeforePublishAndNotOnceStopped(t *testing.T) {
	t.Run("candidate is the published copy", func(t *testing.T) {
		f, j := setup(t)
		var got Candidate
		j.BeforePublish = func(c Candidate) error { got = c; return nil }
		res, err := Run(context.Background(), f, j)
		if err != nil {
			t.Fatal(err)
		}
		fi, _ := os.Stat(res.Sibling)
		st := fi.Sys().(*syscall.Stat_t)
		if got.Sibling != res.Sibling || got.Ino != uint64(st.Ino) || !got.Report.OK() { //nolint:unconvert
			t.Fatalf("candidate %+v vs %s", got, res.Sibling)
		}
	})
	t.Run("an error keeps it unpublished", func(t *testing.T) {
		f, j := setup(t)
		j.BeforePublish = func(Candidate) error { return errors.New("store down") }
		if res, err := Run(context.Background(), f, j); err == nil || res.Sibling != "" {
			t.Fatalf("got %v %+v", err, res)
		}
		if names := libraryNames(t, j); len(names) != 1 {
			t.Fatalf("left in the library: %v", names)
		}
	})
	t.Run("a stop before the publish wins", func(t *testing.T) {
		f, j := setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f.muxHook = func(out string) { os.WriteFile(out, []byte("converted film"), 0o600); cancel() }
		j.BeforePublish = func(Candidate) error { t.Error("publish started after the stop"); return nil }
		if res, err := Run(ctx, f, j); !errors.Is(err, context.Canceled) || res.Sibling != "" {
			t.Fatalf("got %v %+v", err, res)
		}
		if names := libraryNames(t, j); len(names) != 1 {
			t.Fatalf("left in the library: %v", names)
		}
	})
}

func TestSpaceRefusesWhatWouldOverflow(t *testing.T) {
	for _, s := range []Space{
		{FileSize: 10, Reserve: 2, Floor: math.MaxInt64, SameFS: true, TargetFree: 0},
		{FileSize: 10, Reserve: 1, Floor: math.MaxInt64, ScratchFree: 100, TargetFree: 100},
		{FileSize: 10, Reserve: math.NaN(), SameFS: true, TargetFree: 100},
		{FileSize: 10, Reserve: math.Inf(1), SameFS: true, TargetFree: 100},
	} {
		if err := s.Check(); err == nil {
			t.Errorf("%+v fits", s)
		}
	}
	if err := (Space{FileSize: 10, Reserve: 2, Floor: 5, SameFS: true, TargetFree: 25}).Check(); err != nil {
		t.Errorf("an ordinary fit: %v", err)
	}
}

func TestRunKeepsACopyTheJournalHoldsAndDiscardsOneItDoesNot(t *testing.T) {
	t.Run("kept", func(t *testing.T) {
		f, j := setup(t)
		var partial string
		j.Publish = func(_, p, _ string, _ fsops.Identity) (bool, error) {
			partial = p
			return false, &KeptError{Copy: p, Reason: "nothing was overwritten; the verified copy was left at " + p, Err: swap.ErrConflict}
		}
		res, err := Run(context.Background(), f, j)
		if !errors.Is(err, swap.ErrConflict) || res.Sibling != "" || res.KeptCopy != partial {
			t.Fatalf("got %v %+v", err, res)
		}
		if b, _ := os.ReadFile(partial); string(b) != "converted film" {
			t.Fatalf("the kept copy is gone: %q", b)
		}
		assertClean(t, j)
	})
	t.Run("not journaled", func(t *testing.T) {
		f, j := setup(t)
		j.Publish = func(string, string, string, fsops.Identity) (bool, error) {
			return false, errors.New("journal unreadable")
		}
		res, err := Run(context.Background(), f, j)
		if err == nil || res.Sibling != "" || res.KeptCopy != "" {
			t.Fatalf("got %v %+v", err, res)
		}
		if names := libraryNames(t, j); len(names) != 1 {
			t.Fatalf("left in the library: %v", names)
		}
	})
	t.Run("no publisher", func(t *testing.T) {
		f, j := setup(t)
		j.Publish = nil
		if _, err := Run(context.Background(), f, j); err == nil {
			t.Fatal("ran without a publisher")
		}
		if names := libraryNames(t, j); len(names) != 1 {
			t.Fatalf("left in the library: %v", names)
		}
	})
}

func TestRunChecksArguments(t *testing.T) {
	f, j := setup(t)
	for _, bad := range []Job{{ID: "BAD ID", Original: j.Original, Publish: keepBoth}, {ID: "a1", Original: "relative.mkv", Publish: keepBoth},
		{ID: "a1", Original: j.Original + "/../x.mkv", Publish: keepBoth}} {
		if _, err := Run(context.Background(), f, bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

func checkNames(r verify.Report) []string {
	var out []string
	for _, c := range r.Checks {
		out = append(out, c.Name)
	}
	return out
}

// The profile 7 recipe runs the same checks, in the same order, as before
// recipes existed.
func TestRunProfile7ChecksAreUnchanged(t *testing.T) {
	f, j := setup(t)
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{verify.CheckDoviRecord, verify.CheckTracks, verify.CheckChapters, verify.CheckDuration,
		verify.CheckTimeline, verify.CheckBaseLayer, verify.CheckFrameDuration, verify.CheckMatroskaLayout, verify.CheckFrames}
	if got := checkNames(res.Report); !slices.Equal(got, want) || f.converted != "p81" {
		t.Fatalf("checks %v (want %v), converted by %q", got, want, f.converted)
	}
}

func TestRunRefusesAJobWithoutAKnownRecipe(t *testing.T) {
	for _, r := range []Recipe{"", "dv_p5_to_p81"} {
		f, j := setup(t)
		j.Recipe = r
		if _, err := Run(context.Background(), f, j); err == nil || f.converted != "" {
			t.Errorf("recipe %q: %v, converted by %q", r, err, f.converted)
		}
		assertClean(t, j)
	}
}

// hdr10Stream is an HDR10+ (or, as the copy, HDR10) video stream as ffprobe
// lists it: HEVC, PQ, BT.2020, mastering display and content light level.
func hdr10Stream() tools.Stream {
	s := dvStream(7, 6, 1)
	s.SideData = []tools.SideData{
		{Type: tools.MasteringDisplayType, RedX: "34000/50000", RedY: "16000/50000", GreenX: "13250/50000", GreenY: "34500/50000",
			BlueX: "7500/50000", BlueY: "3000/50000", WhitePointX: "15635/50000", WhitePointY: "16450/50000",
			MinLuminance: "50/10000", MaxLuminance: "10000000/10000"},
		{Type: tools.ContentLightType, MaxContent: 1000, MaxAverage: 400},
	}
	s.ColorTransfer, s.ColorPrimaries, s.ColorSpace = "smpte2084", "bt2020", "bt2020nc"
	return s
}

func setupHDR10Plus(t *testing.T) (*fakeTools, Job) {
	t.Helper()
	f, j := setup(t)
	j.Recipe = RecipeHDR10PlusToHDR10
	f.origProbe.Streams[0], f.convProbe.Streams[0] = hdr10Stream(), hdr10Stream()
	f.origPic = hevc.Digest{Units: 40, SEIMessages: 8, HDR10Plus: 4, Sum: []byte("same picture stream")}
	f.convPic = hevc.Digest{Units: 40, SEIMessages: 8, Sum: []byte("same picture stream")}
	// The base-layer digest is not this recipe's: make it disagree, so a
	// run that compared it would fail.
	f.convDigest.Sum = []byte("not consulted")
	return f, j
}

func TestRunPublishesAVerifiedHDR10Copy(t *testing.T) {
	f, j := setupHDR10Plus(t)
	res, err := Run(context.Background(), f, j)
	if err != nil {
		t.Fatal(err)
	}
	assertClean(t, j)
	want := filepath.Join(filepath.Dir(j.Original), "Film (2020) - direct play.mkv")
	if b, _ := os.ReadFile(want); res.Sibling != want || string(b) != "converted film" || f.converted != "hdr10plus" {
		t.Fatalf("sibling %q: %q, converted by %q", res.Sibling, b, f.converted)
	}
	wantChecks := []string{verify.CheckHDR10Static, verify.CheckTracks, verify.CheckChapters, verify.CheckDuration,
		verify.CheckTimeline, verify.CheckPictureStream, verify.CheckNoHDR10Plus, verify.CheckFrameDuration, verify.CheckMatroskaLayout, verify.CheckFrames}
	if got := checkNames(res.Report); !res.Report.OK() || !slices.Equal(got, wantChecks) {
		t.Fatalf("checks %v (want %v): %+v", got, wantChecks, res.Report)
	}
	if f.muxed.DefaultDuration != 41_708_333 || !f.muxed.Default || f.muxed.Language != "eng" {
		t.Fatalf("mux: %+v", f.muxed)
	}
	// The original's colour description and HDR10 static metadata go to
	// the copy's track header, wherever the original kept them.
	if want := tools.HDRStaticOf(hdr10Stream(), tools.HeaderColour{}); f.muxed.Colour != want || want == (tools.HDRStatic{}) {
		t.Fatalf("colour options %+v, want %+v", f.muxed.Colour, want)
	}
	if len(f.headerReads) != 2 || f.headerReads[0] != j.Original {
		t.Fatalf("track headers read: %v", f.headerReads)
	}
	f.assertReadOnce(t, tools.DigestPictureStream)
}

// An original whose one read failed is never converted further: nothing is
// claimed beside it, the scratch folder goes, and the stages say where it
// stopped.
func TestRunStopsWhenTheOriginalsReadFailed(t *testing.T) {
	for _, hdr := range []bool{false, true} {
		f, j := setup(t)
		if hdr {
			f, j = setupHDR10Plus(t)
		}
		readErr := errors.New("ffmpeg stopped halfway through the original")
		f.origPairedErr = readErr
		res, err := Run(context.Background(), f, j)
		if !errors.Is(err, readErr) || res.Sibling != "" {
			t.Fatalf("%v %+v", err, res)
		}
		assertStages(t, res, StageConvert, StageRead)
		assertClean(t, j)
		if names := libraryNames(t, j); len(names) != 1 {
			t.Fatalf("left in the library: %v", names)
		}
		if f.muxed.Out != "" || f.copyPairedReads != 0 {
			t.Fatalf("went on after the failed read: mux %+v, copy reads %d", f.muxed, f.copyPairedReads)
		}
	}
}

// A copy whose one read of timeline and digest failed is never published:
// no check is taken from half a read.
func TestRunDiscardsACopyWhoseReadFailed(t *testing.T) {
	f, j := setup(t)
	readErr := errors.New("ffmpeg stopped halfway through the copy")
	f.pairedErr = readErr
	res, err := Run(context.Background(), f, j)
	if !errors.Is(err, readErr) || res.Sibling != "" {
		t.Fatalf("%v %+v", err, res)
	}
	assertClean(t, j)
	if names := libraryNames(t, j); len(names) != 1 {
		t.Fatalf("left in the library: %v", names)
	}
}

// A content light level with MaxCLL but no MaxFALL lives only in the track
// header: ffprobe drops it. The mux takes it from the header and the check
// reads it back from the copy's header.
func TestRunKeepsHeaderOnlyHDR10Values(t *testing.T) {
	header := tools.HeaderColour{MaxCLL: "1000", MaxLuminance: "1000", MinLuminance: "0.005"}
	stream := func() tools.Stream {
		s := hdr10Stream()
		s.SideData = nil // ffprobe sees neither the light level nor the chromaticity-less block
		return s
	}
	t.Run("kept", func(t *testing.T) {
		f, j := setupHDR10Plus(t)
		f.origProbe.Streams[0], f.convProbe.Streams[0] = stream(), stream()
		f.origHeader = header
		res, err := Run(context.Background(), f, j)
		if err != nil || !res.Report.OK() {
			t.Fatalf("%v %+v", err, res.Report)
		}
		if want := tools.HDRStaticOf(stream(), header); f.muxed.Colour != want {
			t.Fatalf("colour options %+v, want %+v", f.muxed.Colour, want)
		}
	})
	for name, conv := range map[string]tools.HeaderColour{
		"maxcll lost":    {MaxLuminance: "1000", MinLuminance: "0.005"},
		"min lost":       {MaxCLL: "1000", MaxLuminance: "1000"},
		"maxcll differs": {MaxCLL: "1001", MaxLuminance: "1000", MinLuminance: "0.005"},
	} {
		t.Run(name, func(t *testing.T) {
			f, j := setupHDR10Plus(t)
			f.origProbe.Streams[0], f.convProbe.Streams[0] = stream(), stream()
			f.origHeader, f.convHeader = header, &conv
			res, err := Run(context.Background(), f, j)
			if !errors.Is(err, ErrNotVerified) || res.Sibling != "" {
				t.Fatalf("%v %+v", err, res)
			}
			if failed := res.Report.Failed(); len(failed) != 1 || failed[0].Name != verify.CheckHDR10Static {
				t.Fatalf("failed: %+v", failed)
			}
			assertClean(t, j)
		})
	}
}

func TestRunReadsNoTrackHeaderForAProfile7Copy(t *testing.T) {
	f, j := setup(t)
	if _, err := Run(context.Background(), f, j); err != nil {
		t.Fatal(err)
	}
	if len(f.headerReads) != 0 || f.muxed.Colour != (tools.HDRStatic{}) {
		t.Fatalf("headers read %v, colour %+v", f.headerReads, f.muxed.Colour)
	}
}

func TestRunDiscardsAnHDR10CopyThatFailsAnyCheck(t *testing.T) {
	for name, edit := range map[string]func(*fakeTools){
		"picture stream": func(f *fakeTools) { f.convPic.Sum = []byte("another picture stream") },
		"lost unit":      func(f *fakeTools) { f.convPic.Units-- },
		"hdr10+ left":    func(f *fakeTools) { f.convPic.HDR10Plus = 4 },
		"mastering lost": func(f *fakeTools) { f.convProbe.Streams[0].SideData = f.convProbe.Streams[0].SideData[1:] },
		"not pq":         func(f *fakeTools) { f.convProbe.Streams[0].ColorTransfer = "bt709" },
		"lost track":     func(f *fakeTools) { f.convProbe.Streams = f.convProbe.Streams[:1] },
		"pictures":       func(f *fakeTools) { f.framesDiffer = true },
		"timeline":       func(f *fakeTools) { f.convPTS = []int64{0, 42, 83, 130} },
	} {
		t.Run(name, func(t *testing.T) {
			f, j := setupHDR10Plus(t)
			edit(f)
			res, err := Run(context.Background(), f, j)
			if !errors.Is(err, ErrNotVerified) || res.Report.OK() || res.Sibling != "" {
				t.Fatalf("%v %+v", err, res)
			}
			assertClean(t, j)
			if names := libraryNames(t, j); len(names) != 1 {
				t.Fatalf("left in the library: %v", names)
			}
		})
	}
}

func TestRunRefusesWhatTheHDR10RecipeCannotConvert(t *testing.T) {
	for name, edit := range map[string]func(*fakeTools){
		"dolby vision": func(f *fakeTools) { f.origProbe.Streams[0] = dvStream(8, 1, 0) },
		"no hdr10+":    func(f *fakeTools) { f.origPic.HDR10Plus = 0 },
		"mp4":          func(f *fakeTools) { f.origProbe.Format.FormatName = "mov,mp4,m4a" },
		"vfr":          func(f *fakeTools) { f.origProbe.Streams[0].AvgFrameRate = "23000/1001" },
		"not hevc":     func(f *fakeTools) { f.origProbe.Streams[0].CodecName = "av1" },
		"sdr":          func(f *fakeTools) { f.origProbe.Streams[0].ColorTransfer = "bt709" },
		"two videos":   func(f *fakeTools) { f.origProbe.Streams[1].CodecType = "video" },
	} {
		t.Run(name, func(t *testing.T) {
			f, j := setupHDR10Plus(t)
			edit(f)
			if _, err := Run(context.Background(), f, j); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("got %v", err)
			}
			assertClean(t, j)
			if names := libraryNames(t, j); len(names) != 1 {
				t.Fatalf("left in the library: %v", names)
			}
		})
	}
}

func (f *fakeTools) ExtractSRT(context.Context, string, int, string) (tools.ExtractSRTResult, error) {
	return tools.ExtractSRTResult{}, errNotAConversion
}

func (f *fakeTools) ASSEvents(context.Context, string, int) (tools.SubtitleEvents, error) {
	return tools.SubtitleEvents{}, errNotAConversion
}
