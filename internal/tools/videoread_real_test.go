package tools

// Real-file tests of VideoPacketsDigest: on x265 samples it must give exactly
// what Packets and BaseLayerDigest / HDR10PlusDigest give in separate reads.
// They skip when ffmpeg or ffprobe is not on PATH, or ffmpeg has no libx265.
//
// Passing run recorded with ffmpeg 9.1 (Homebrew, macOS arm64) on 2026-12-16.

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/hevc"
)

// x265Args encodes two seconds of a test picture with x265 (ultrafast: B
// pictures, so presentation order differs from file order unless extra
// x265 parameters turn them off).
func x265Args(params string) []string {
	return []string{"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=2",
		"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "keyint=25:log-level=error" + params, "-pix_fmt", "yuv420p"}
}

// sampleHEVCMKV: x265 with B pictures in Matroska (1 ms time base; the first
// packets carry no decoding timestamp).
func sampleHEVCMKV(t *testing.T, s *Set, dir string) string {
	p := filepath.Join(dir, "hevc.mkv")
	ffGen(t, s, append(x265Args(""), "-f", "matroska", p)...)
	return p
}

// sampleHEVCTS: x265 with B pictures in MPEG-TS (90 kHz, a start time of
// 1.4 s, side data on every packet).
func sampleHEVCTS(t *testing.T, s *Set, dir string) string {
	p := filepath.Join(dir, "hevc.ts")
	ffGen(t, s, append(x265Args(""), "-f", "mpegts", p)...)
	return p
}

// sampleHEVCLayers: x265 without B pictures whose every picture carries an
// HDR10+ message (a prefix SEI before its slice) and a Dolby Vision RPU unit
// (after it), in Matroska: both digests see what they leave out.
func sampleHEVCLayers(t *testing.T, s *Set, dir string) string {
	raw := filepath.Join(dir, "plain.hevc")
	ffGen(t, s, append(x265Args(":bframes=0"), "-f", "hevc", raw)...)
	f, err := os.Open(raw)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out bytes.Buffer
	unit := func(nal []byte) {
		out.Write([]byte{0, 0, 0, 1})
		out.Write(nal)
	}
	err = hevc.Split(f, func(nal []byte) error {
		vcl := (nal[0]>>1)&0x3f < 32
		if vcl {
			unit(unitHDR10Plus)
		}
		unit(nal)
		if vcl {
			unit(unitRPU)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	layered := filepath.Join(dir, "layered.hevc")
	if err := os.WriteFile(layered, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "layers.mkv")
	ffGen(t, s, "-f", "hevc", "-framerate", "25", "-i", layered, "-c", "copy", "-f", "matroska", p)
	return p
}

// packetsOf lists a stream's packets as Packets reads them, without the
// decoding timestamp VideoPacketsDigest does not report.
func packetsOf(t *testing.T, s *Set, p string, stream int) []Packet {
	t.Helper()
	var out []Packet
	if err := s.Packets(realCtx(t), p, stream, func(pk Packet) error {
		pk.DTS, pk.HasDTS = 0, false
		out = append(out, pk)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRealVideoPacketsDigestMatchesTheSeparateReads(t *testing.T) {
	s := realSet(t)
	needEncoders(t, s, "libx265")
	for _, c := range []struct {
		name    string
		sample  func(*testing.T, *Set, string) string
		reorder bool // B pictures: presentation order differs from file order
		layers  bool // HDR10+ messages and RPU units in every picture
	}{
		{"matroska with B pictures", sampleHEVCMKV, true, false},
		{"mpeg-ts with B pictures", sampleHEVCTS, true, false},
		{"matroska with HDR10+ and RPU units", sampleHEVCLayers, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := c.sample(t, s, t.TempDir())
			probe, err := s.ProbeFile(realCtx(t), p)
			if err != nil {
				t.Fatal(err)
			}
			v := probe.Streams[0]
			want := packetsOf(t, s, p, v.Index)
			if len(want) < 40 {
				t.Fatalf("%d packets in the sample", len(want))
			}
			pts := make([]int64, len(want))
			for i, pk := range want {
				pts[i] = pk.PTS
			}
			if slices.IsSorted(pts) == c.reorder {
				t.Fatalf("presentation order reordered=%v, want %v: the sample does not test what it should", !slices.IsSorted(pts), c.reorder)
			}
			for _, k := range []struct {
				kind DigestKind
				old  func(*Set, string) (hevc.Digest, error)
			}{
				{DigestBaseLayer, func(s *Set, p string) (hevc.Digest, error) { return s.BaseLayerDigest(realCtx(t), p) }},
				{DigestPictureStream, func(s *Set, p string) (hevc.Digest, error) { return s.HDR10PlusDigest(realCtx(t), p) }},
			} {
				oldD, err := k.old(s, p)
				if err != nil {
					t.Fatal(err)
				}
				var got []Packet
				d, err := s.VideoPacketsDigest(realCtx(t), p, v.Index, v.TimeBase, k.kind, func(pk Packet) error {
					got = append(got, pk)
					return nil
				})
				if err != nil {
					t.Fatalf("kind %d: %v", k.kind, err)
				}
				if !reflect.DeepEqual(d, oldD) {
					t.Errorf("kind %d: digest %+v, separate read %+v", k.kind, d, oldD)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("kind %d: %d packets differ from Packets' %d; first %+v vs %+v", k.kind, len(got), len(want), got[:3], want[:3])
				}
				// The layered sample must exercise what each digest leaves out.
				if c.layers && ((k.kind == DigestBaseLayer && d.RPUs < 40) || (k.kind == DigestPictureStream && d.HDR10Plus < 40)) {
					t.Errorf("kind %d: the layered sample's digest skipped too little: %+v", k.kind, d)
				}
			}
		})
	}
}
