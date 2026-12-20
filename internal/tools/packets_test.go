package tools

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/avc"
	"github.com/dc83-lab/playdocarr/internal/hevc"
)

// Framehash output in the layout of ffmpeg's framehash muxer, format
// version 2 (libavformat/hashenc.c): an AAC stream copied with -c copy, with
// codec configuration and one packet that carries side data. The real-file
// tests (release plan E1, Task 4) run the same parser on ffmpeg's own output.
const recordedFramehash = `#format: frame checksums
#version: 2
#hash: SHA256
#extradata 0,                               2, 3b2bd1b8a5f5c1a8e1f8a91d2f6b1f8e86b3d4f0a37a1a8f5b2e1d4c3b2a1908
#tb 0: 1/48000
#media_type 0: audio
#codec_id 0: aac
#sample_rate 0: 48000
#channel_layout_name 0: stereo
#stream#, dts, pts, duration, size, hash
0,      -1024,      -1024,     1024,        6, 0c1b1e4b7cbd3a9e1d7e3ee7b5e0f6f23d9a7e2b5a4c7b1d2e3f4a5b6c7d8e9f, S=1,       10, 8e4a1f0d6b2c3e5f7a9b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e2f
0,          0,          0,     1024,      371, 5f2b8c1d9e0a4b3c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c
0,       1024,       1024,     1024,      372, a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90
`

func TestParseStreamPacketsReadsRecordedOutput(t *testing.T) {
	got, err := parseStreamPackets(strings.NewReader(recordedFramehash))
	if err != nil {
		t.Fatal(err)
	}
	if got.Extradata == nil || got.Extradata.Size != 2 || !strings.HasPrefix(got.Extradata.Hash, "3b2bd1b8") {
		t.Fatalf("extradata: %+v", got.Extradata)
	}
	if len(got.Packets) != 3 {
		t.Fatalf("packets: %+v", got.Packets)
	}
	p0, p1 := got.Packets[0], got.Packets[1]
	if p0.Size != 6 || !strings.HasPrefix(p0.Hash, "0c1b1e4b") || len(p0.SideData) != 1 ||
		p0.SideData[0].Size != 10 || !strings.HasPrefix(p0.SideData[0].Hash, "8e4a1f0d") {
		t.Fatalf("first packet: %+v", p0)
	}
	if p1.Size != 371 || p1.SideData != nil {
		t.Fatalf("second packet: %+v", p1)
	}
}

func TestParseStreamPacketsWithoutExtradata(t *testing.T) {
	in := strings.Replace(recordedFramehash, "#extradata 0,                               2, 3b2bd1b8a5f5c1a8e1f8a91d2f6b1f8e86b3d4f0a37a1a8f5b2e1d4c3b2a1908\n", "", 1)
	got, err := parseStreamPackets(strings.NewReader(in))
	if err != nil || got.Extradata != nil || len(got.Packets) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	// The other separator after the stream number is read the same way.
	in = strings.Replace(recordedFramehash, "#extradata 0,", "#extradata 0:", 1)
	if got, err := parseStreamPackets(strings.NewReader(in)); err != nil || got.Extradata == nil {
		t.Fatalf("':' separator: %+v %v", got, err)
	}
}

func TestParseStreamPacketsRefusesWhatItCannotRead(t *testing.T) {
	const h = "5f2b8c1d9e0a4b3c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c"
	header := "#format: frame checksums\n#version: 2\n#hash: SHA256\n#tb 0: 1/1000\n#tb 1: 1/1000\n#stream#, dts, pts, duration, size, hash\n"
	cases := map[string]string{
		"several streams": header + "0, 0, 0, 1024, 371, " + h + "\n1, 0, 0, 42, 900, " + h + "\n",
		"extradata of stream 1": strings.Replace(header, "#tb 1", "#extradata 1, 2, "+h+"\n#tb 1", 1) +
			"0, 0, 0, 1024, 371, " + h + "\n",
		"hash cut short":        header + "0, 0, 0, 1024, 371, " + h[:40] + "\n",
		"size not a number":     header + "0, 0, 0, 1024, big, " + h + "\n",
		"negative size":         header + "0, 0, 0, 1024, -1, " + h + "\n",
		"too few fields":        header + "0, 0, 0, 371, " + h + "\n",
		"side data count short": header + "0, 0, 0, 1024, 371, " + h + ", S=2, 10, " + h + "\n",
		"side data no marker":   header + "0, 0, 0, 1024, 371, " + h + ", 10, " + h + "\n",
		"side data zero":        header + "0, 0, 0, 1024, 371, " + h + ", S=0\n",
		"side data bad hash":    header + "0, 0, 0, 1024, 371, " + h + ", S=1, 10, xyz\n",
		"other hash":            strings.Replace(header, "SHA256", "MD5", 1) + "0, 0, 0, 1024, 371, " + h + "\n",
		"no hash header":        "#tb 0: 1/1000\n0, 0, 0, 1024, 371, " + h + "\n",
		"no packets":            header,
		"nothing at all":        "",
		"plain text":            header + "this is not a packet\n",
	}
	for name, in := range cases {
		if got, err := parseStreamPackets(strings.NewReader(in)); err == nil {
			t.Errorf("%s: accepted %+v", name, got)
		}
	}
}

// An attachment stream carries its bytes as codec configuration and no packet.
func TestParseStreamPacketsReadsAnAttachment(t *testing.T) {
	const h = "5f2b8c1d9e0a4b3c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c"
	in := "#format: frame checksums\n#version: 2\n#hash: SHA256\n#extradata 0, 52144, " + h +
		"\n#tb 0: 1/90000\n#media_type 0: attachment\n#codec_id 0: ttf\n#stream#, dts, pts, duration, size, hash\n"
	got, err := parseStreamPackets(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if got.Extradata == nil || *got.Extradata != (Blob{Size: 52144, Hash: h}) || len(got.Packets) != 0 {
		t.Fatalf("got %+v", got)
	}
}

// packetFile writes one fake packet per line.
func packetFile(t *testing.T, name string, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStreamPacketsArgs(t *testing.T) {
	got, err := ffmpegStreamPacketsArgs("/m/a b.ts", []PacketStream{{Index: 2}})
	want := []string{"-nostdin", "-v", "error", "-copyts", "-i", "file:/m/a b.ts", "-map", "0:2", "-c", "copy",
		"-f", "framehash", "-hash", "sha256", "-"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("no filter: %q %v", got, err)
	}
	got, err = ffmpegStreamPacketsArgs("/m/a.ts", []PacketStream{{Index: 1, BSF: BSFADTSToASC}})
	want = []string{"-nostdin", "-v", "error", "-copyts", "-i", "file:/m/a.ts", "-map", "0:1", "-c", "copy",
		"-bsf:0", "aac_adtstoasc", "-f", "framehash", "-hash", "sha256", "-"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("ADTS filter: %q %v", got, err)
	}
	// Several streams: one map each, in order; the filter goes to its own
	// output stream only.
	got, err = ffmpegStreamPacketsArgs("/m/a.ts", []PacketStream{{Index: 3}, {Index: 1, BSF: BSFADTSToASC}, {Index: 5}})
	want = []string{"-nostdin", "-v", "error", "-copyts", "-i", "file:/m/a.ts", "-map", "0:3", "-map", "0:1", "-map", "0:5",
		"-c", "copy", "-bsf:1", "aac_adtstoasc", "-f", "framehash", "-hash", "sha256", "-"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("several streams: %q %v", got, err)
	}
	for _, bsf := range []string{"h264_mp4toannexb", "noise", "aac_adtstoasc,noise", "null"} {
		if _, err := ffmpegStreamPacketsArgs("/m/a.ts", []PacketStream{{Index: 1, BSF: bsf}}); err == nil {
			t.Errorf("filter %q accepted", bsf)
		}
	}
	for name, s := range map[string][]PacketStream{
		"negative stream": {{Index: -1}},
		"no stream":       nil,
		"stream twice":    {{Index: 1}, {Index: 1}},
	} {
		if _, err := ffmpegStreamPacketsArgs("/m/a.ts", s); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestStreamPackets(t *testing.T) {
	s := fakeSet(t)
	ctx := context.Background()
	orig := packetFile(t, "orig.ts", "ADTS:frame one", "ADTS:frame two")
	copyMKV := packetFile(t, "copy.mkv", "frame one", "frame two")

	a, err := s.StreamPackets(ctx, orig, 1, BSFADTSToASC)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.StreamPackets(ctx, copyMKV, 1, BSFNone)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Packets) != 2 || a.Packets[0].Size != int64(len("frame one")) || a.Extradata == nil {
		t.Fatalf("listing: %+v", a)
	}
	if !slices.EqualFunc(a.Packets, b.Packets, func(x, y PacketHash) bool { return x.Size == y.Size && x.Hash == y.Hash }) {
		t.Fatalf("filtered source and copy differ: %+v %+v", a.Packets, b.Packets)
	}
	raw, err := s.StreamPackets(ctx, orig, 1, BSFNone)
	if err != nil {
		t.Fatal(err)
	}
	if raw.Packets[0].Hash == b.Packets[0].Hash {
		t.Fatal("unfiltered ADTS packets hashed like the copy's")
	}

	t.Setenv(envMode, "side_data")
	sd, err := s.StreamPackets(ctx, copyMKV, 1, BSFNone)
	if err != nil || len(sd.Packets[1].SideData) != 1 {
		t.Fatalf("side data: %+v %v", sd, err)
	}
}

func TestStreamPacketsFailures(t *testing.T) {
	s := fakeSet(t)
	ctx := context.Background()
	media := packetFile(t, "a.mkv", "frame")

	if _, err := s.StreamPackets(ctx, media, 0, "noise"); err == nil || !strings.Contains(err.Error(), "allowed list") {
		t.Fatalf("unknown filter: %v", err)
	}
	if _, err := (&Set{}).StreamPackets(ctx, media, 0, BSFNone); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("no ffmpeg: %v", err)
	}
	if _, err := s.StreamPackets(ctx, filepath.Join(t.TempDir(), "missing.mkv"), 0, BSFNone); err == nil {
		t.Fatal("missing file accepted")
	}

	t.Setenv(envMode, "ffmpeg_fail")
	_, err := s.StreamPackets(ctx, media, 9, BSFNone)
	var te *ToolError
	if !errors.As(err, &te) || te.Tool != FFmpeg || !strings.Contains(te.Stderr, "matches no streams") {
		t.Fatalf("ffmpeg failure: %v", err)
	}

	t.Setenv(envMode, "framehash_garbage")
	if got, err := s.StreamPackets(ctx, media, 0, BSFNone); err == nil {
		t.Fatalf("garbage accepted: %+v", got)
	}

	t.Setenv(envMode, "hang")
	cctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := s.StreamPackets(cctx, media, 0, BSFNone); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
		t.Fatalf("cancel: %v after %v", err, time.Since(start))
	}
}

func TestEachPacketHash(t *testing.T) {
	s := fakeSet(t)
	ctx := context.Background()
	orig := packetFile(t, "orig.ts", "ADTS:frame one", "ADTS:frame two")
	got := map[int][]PacketHash{}
	extra, err := s.EachPacketHash(ctx, orig, []PacketStream{{Index: 4}, {Index: 1, BSF: BSFADTSToASC}}, func(i int, p PacketHash) error {
		got[i] = append(got[i], p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(extra) != 2 || extra[0] == nil || extra[1] == nil {
		t.Fatalf("codec configurations: %+v", extra)
	}
	if len(got[0]) != 2 || len(got[1]) != 2 {
		t.Fatalf("packets by stream: %+v", got)
	}
	// Only the second output stream went through the filter.
	if got[0][0].Size != int64(len("ADTS:frame one")) || got[1][0].Size != int64(len("frame one")) {
		t.Fatalf("filter on the wrong stream: %+v", got)
	}
	// The same stream read alone gives the same packets.
	alone, err := s.StreamPackets(ctx, orig, 1, BSFADTSToASC)
	if err != nil || !slices.EqualFunc(alone.Packets, got[1], func(x, y PacketHash) bool { return x.Size == y.Size && x.Hash == y.Hash }) {
		t.Fatalf("alone %+v, together %+v (%v)", alone.Packets, got[1], err)
	}
	stop := errors.New("stop")
	if _, err := s.EachPacketHash(ctx, orig, []PacketStream{{Index: 0}, {Index: 1}}, func(int, PacketHash) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("callback error: %v", err)
	}
}

func TestEachPacketHashParse(t *testing.T) {
	const head = "#format: frame checksums\n#version: 2\n#hash: SHA256\n"
	h := strings.Repeat("ab", 32)
	two := []PacketStream{{Index: 0}, {Index: 3}}
	read := func(in string) ([]*Blob, map[int]int, error) {
		n := map[int]int{}
		extra, err := eachPacketHash(strings.NewReader(in), two, func(i int, _ PacketHash) error { n[i]++; return nil })
		return extra, n, err
	}
	extra, n, err := read(head + "#extradata 1, 2, " + h + "\n0, 0, 0, 1, 5, " + h + "\n1, 0, 0, 1, 6, " + h + "\n0, 1, 1, 1, 5, " + h + "\n")
	if err != nil || n[0] != 2 || n[1] != 1 || extra[0] != nil || extra[1] == nil {
		t.Fatalf("interleaved: %+v %v %v", extra, n, err)
	}
	// An attachment-like stream: configuration, no packets.
	if _, _, err := read(head + "#extradata 1, 2, " + h + "\n0, 0, 0, 1, 5, " + h + "\n"); err != nil {
		t.Fatalf("configuration only: %v", err)
	}
	for name, in := range map[string]string{
		"unmapped stream":      head + "2, 0, 0, 1, 5, " + h + "\n",
		"stream not a number":  head + "0x1, 0, 0, 1, 5, " + h + "\n",
		"unmapped extradata":   head + "#extradata 2, 2, " + h + "\n0, 0, 0, 1, 5, " + h + "\n1, 0, 0, 1, 5, " + h + "\n",
		"second configuration": head + "#extradata 1, 2, " + h + "\n#extradata 1, 2, " + h + "\n0, 0, 0, 1, 5, " + h + "\n",
		"empty stream":         head + "0, 0, 0, 1, 5, " + h + "\n",
	} {
		if _, _, err := read(in); err == nil {
			t.Errorf("%s accepted", name)
		} else if name == "empty stream" && (!errors.Is(err, errNoPackets) || !strings.Contains(err.Error(), "stream 3")) {
			t.Errorf("empty stream: %v", err)
		}
	}
}

// Each packet carries its presentation timestamp, duration and its output
// stream's time base; a missing timestamp (AV_NOPTS_VALUE) is told apart.
func TestEachPacketHashTimestamps(t *testing.T) {
	const head = "#format: frame checksums\n#version: 2\n#hash: SHA256\n"
	h := strings.Repeat("ab", 32)
	two := []PacketStream{{Index: 0}, {Index: 3, BSF: BSFPGSFrameMerge}}
	var got []PacketHash
	_, err := eachPacketHash(strings.NewReader(head+"#tb 0: 1/48000\n#tb 1: 1/90000\n"+
		"0, 0, 0, 1024, 5, "+h+"\n1, 90000, 93600, 0, 6, "+h+"\n1, -9223372036854775808, -9223372036854775808, 0, 6, "+h+"\n"),
		two, func(_ int, p PacketHash) error { got = append(got, p); return nil })
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	if p := got[0]; !p.HasPTS || p.PTS != 0 || p.Duration != 1024 || p.TimeBase != "1/48000" {
		t.Errorf("audio packet: %+v", p)
	}
	if p := got[1]; !p.HasPTS || p.PTS != 93600 || p.TimeBase != "1/90000" {
		t.Errorf("subtitle packet: %+v", p)
	}
	if p := got[2]; p.HasPTS {
		t.Errorf("a packet without a timestamp: %+v", p)
	}
	for name, in := range map[string]string{
		"second time base":     head + "#tb 0: 1/48000\n#tb 0: 1/1000\n0, 0, 0, 1, 5, " + h + "\n1, 0, 0, 1, 5, " + h + "\n",
		"unmapped time base":   head + "#tb 2: 1/48000\n0, 0, 0, 1, 5, " + h + "\n1, 0, 0, 1, 5, " + h + "\n",
		"zero time base":       head + "#tb 0: 0/48000\n0, 0, 0, 1, 5, " + h + "\n1, 0, 0, 1, 5, " + h + "\n",
		"unreadable time base": head + "#tb 0: 1:48000\n0, 0, 0, 1, 5, " + h + "\n1, 0, 0, 1, 5, " + h + "\n",
		"unreadable pts":       head + "0, 0, x, 1, 5, " + h + "\n1, 0, 0, 1, 5, " + h + "\n",
	} {
		if _, err := eachPacketHash(strings.NewReader(in), two, func(int, PacketHash) error { return nil }); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := ffmpegStreamPacketsArgs("/a.m2ts", two); err != nil {
		t.Errorf("the display-set filter is refused: %v", err)
	}
}

func TestAllPackets(t *testing.T) {
	s := fakeSet(t)
	ctx := context.Background()
	media := packetFile(t, "a.mkv", "frame")
	got := map[int][]Packet{}
	if err := s.AllPackets(ctx, media, func(st int, p Packet) error { got[st] = append(got[st], p); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got[0]) != 2 || len(got[1]) != 2 || got[0][0].HasDTS || got[0][1].PTS != 125 || got[1][1].PTS != 1024 || !got[1][1].Key {
		t.Fatalf("packets by stream: %+v", got)
	}
	t.Setenv(envMode, "packets_garbage")
	if err := s.AllPackets(ctx, media, func(int, Packet) error { return nil }); err == nil {
		t.Fatal("line without a stream index accepted")
	}
	if err := (&Set{}).AllPackets(ctx, media, func(int, Packet) error { return nil }); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("no ffprobe: %v", err)
	}
}

func TestAnnexBArgs(t *testing.T) {
	got, err := ffmpegAnnexBArgs("/m/a.mkv", 3, "h264")
	want := []string{"-nostdin", "-v", "error", "-i", "file:/m/a.mkv", "-map", "0:3", "-c", "copy",
		"-bsf:v", "h264_mp4toannexb", "-f", "h264", "-"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("h264: %q %v", got, err)
	}
	got, err = ffmpegAnnexBArgs("/m/a.mkv", 0, "hevc")
	want = []string{"-nostdin", "-v", "error", "-i", "file:/m/a.mkv", "-map", "0:0", "-c", "copy",
		"-bsf:v", "hevc_mp4toannexb", "-f", "hevc", "-"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("hevc: %q %v", got, err)
	}
	for _, c := range []string{"", "av1", "vp9", "mpeg2video", "H264", "hevc -f"} {
		if _, err := ffmpegAnnexBArgs("/m/a.mkv", 0, c); err == nil {
			t.Errorf("codec %q accepted", c)
		}
	}
	if _, err := ffmpegAnnexBArgs("/m/a.mkv", -1, "h264"); err == nil {
		t.Error("negative stream accepted")
	}
	// The first-video-stream extraction the profile 7 and HDR10+ paths use is
	// unchanged.
	if !slices.Equal(ffmpegExtractHEVCArgs("/m/a.mkv"), []string{"-nostdin", "-v", "error", "-i", "file:/m/a.mkv",
		"-map", "0:v:0", "-c:v", "copy", "-bsf:v", "hevc_mp4toannexb", "-f", "hevc", "-"}) {
		t.Fatal("ffmpegExtractHEVCArgs changed")
	}
}

func TestAnnexBFeedsTheDigests(t *testing.T) {
	s := fakeSet(t)
	ctx := context.Background()
	h264 := annexB(t, "avc.mkv", []byte{0x67, 0x64}, []byte{0x68, 0xEE}, []byte{0x65, 0x88})
	h264Copy := annexB(t, "avc-copy.mkv", []byte{0x67, 0x64}, []byte{0x68, 0xEE}, []byte{0x67, 0x64}, []byte{0x68, 0xEE}, []byte{0x65, 0x88})
	var a, b hevc.Digest
	if err := s.AnnexB(ctx, h264, 0, "h264", func(r io.Reader) (err error) { a, err = avc.AllUnits(r); return }); err != nil {
		t.Fatal(err)
	}
	if err := s.AnnexB(ctx, h264Copy, 0, "h264", func(r io.Reader) (err error) { b, err = avc.AllUnits(r); return }); err != nil {
		t.Fatal(err)
	}
	if !a.Equal(b) || a.Units != 3 || b.Repeats != 2 {
		t.Fatalf("h264 digests: %+v %+v", a, b)
	}

	h265 := annexB(t, "hevc.mkv", unitVPS, unitRPU, unitIDR)
	var c hevc.Digest
	if err := s.AnnexB(ctx, h265, 0, "hevc", func(r io.Reader) (err error) { c, err = hevc.AllUnits(r); return }); err != nil {
		t.Fatal(err)
	}
	if c.Units != 3 {
		t.Fatalf("every HEVC unit, RPU included: %+v", c)
	}
}

func TestAnnexBFailures(t *testing.T) {
	s := fakeSet(t)
	ctx := context.Background()
	media := annexB(t, "a.mkv", unitVPS, unitIDR)
	nop := func(io.Reader) error { return nil }

	if err := s.AnnexB(ctx, media, 0, "av1", nop); err == nil || !strings.Contains(err.Error(), "av1") {
		t.Fatalf("unknown codec: %v", err)
	}
	if err := (&Set{}).AnnexB(ctx, media, 0, "hevc", nop); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("no ffmpeg: %v", err)
	}
	// A reader that stops early still gets a clean result: the rest is drained.
	if err := s.AnnexB(ctx, media, 0, "hevc", nop); err != nil {
		t.Fatalf("early stop: %v", err)
	}
	// A reader's error is the result, wrapped with the stream it was reading.
	if err := s.AnnexB(ctx, packetFile(t, "b.mkv", "MEDIA"), 0, "hevc", func(r io.Reader) error {
		_, err := hevc.AllUnits(r)
		return err
	}); !errors.Is(err, hevc.ErrNotAnnexB) || !strings.Contains(err.Error(), "hevc stream 0") {
		t.Fatalf("reader error: %v", err)
	}

	t.Setenv(envMode, "ffmpeg_fail")
	var te *ToolError
	if err := s.AnnexB(ctx, media, 0, "hevc", func(r io.Reader) error {
		_, err := hevc.AllUnits(r)
		return err
	}); !errors.As(err, &te) || te.Tool != FFmpeg {
		t.Fatalf("ffmpeg failure: %v", err)
	}

	t.Setenv(envMode, "hang")
	cctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := s.AnnexB(cctx, media, 0, "h264", nop); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
		t.Fatalf("cancel: %v after %v", err, time.Since(start))
	}
}
