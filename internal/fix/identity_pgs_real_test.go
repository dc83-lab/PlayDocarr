package fix

// Real-file tests for Blu-ray PGS subtitles carried out of MPEG-TS, and for
// the remux keeping every stream's default flag. The PGS stream is written
// segment by segment here (a .sup file: the format ffmpeg's sup demuxer
// reads), because ffmpeg has no PGS encoder. Passing run recorded with
// ffmpeg version 9.1: the MPEG-TS sample holds 16 segment packets, the
// Matroska copy 4 display-set blocks.

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// pgsSegment is one PGS segment as a .sup file holds it: "PG", presentation
// and decoding timestamps (90 kHz), segment type, payload size, payload.
func pgsSegment(pts uint32, kind byte, payload []byte) []byte {
	b := []byte{'P', 'G'}
	b = binary.BigEndian.AppendUint32(b, pts)
	b = binary.BigEndian.AppendUint32(b, 0)
	b = append(b, kind)
	b = binary.BigEndian.AppendUint16(b, uint16(len(payload)))
	return append(b, payload...)
}

// pgsShow is a display set that shows one 8×2 object of palette colour 1
// (luma y): composition, window, palette, object, end.
func pgsShow(pts uint32, n uint16, y byte) []byte {
	pcs := binary.BigEndian.AppendUint16(nil, 320)
	pcs = binary.BigEndian.AppendUint16(pcs, 180)
	pcs = append(pcs, 0x10)
	pcs = binary.BigEndian.AppendUint16(pcs, n)
	pcs = append(pcs, 0x80, 0, 0, 1) // epoch start, no palette update, palette 0, one object
	pcs = append(pcs, 0, 0, 0, 0)    // object 0, window 0, not cropped
	pcs = append(pcs, 0, 16, 0, 16)  // at 16,16
	wds := []byte{1, 0, 0, 16, 0, 16, 0, 8, 0, 2}
	pds := []byte{0, 0, 1, y, 128, 128, 255}
	line := []byte{0x00, 0x88, 0x01, 0x00, 0x00} // 8 pixels of colour 1, end of line
	rle := append(append([]byte{}, line...), line...)
	ods := []byte{0, 0, 0, 0xC0} // object 0, version 0, first and last fragment
	size := 4 + len(rle)
	ods = append(ods, byte(size>>16), byte(size>>8), byte(size))
	ods = append(ods, 0, 8, 0, 2)
	ods = append(ods, rle...)
	var b []byte
	for _, s := range []struct {
		kind byte
		p    []byte
	}{{0x16, pcs}, {0x17, wds}, {0x14, pds}, {0x15, ods}, {0x80, nil}} {
		b = append(b, pgsSegment(pts, s.kind, s.p)...)
	}
	return b
}

// pgsClear is a display set that clears the screen: composition with no
// object, window, end.
func pgsClear(pts uint32, n uint16) []byte {
	pcs := binary.BigEndian.AppendUint16(nil, 320)
	pcs = binary.BigEndian.AppendUint16(pcs, 180)
	pcs = append(pcs, 0x10)
	pcs = binary.BigEndian.AppendUint16(pcs, n)
	pcs = append(pcs, 0, 0, 0, 0)
	wds := []byte{1, 0, 0, 16, 0, 16, 0, 8, 0, 2}
	return append(append(pgsSegment(pts, 0x16, pcs), pgsSegment(pts, 0x17, wds)...), pgsSegment(pts, 0x80, nil)...)
}

// writeSup writes two shown-then-cleared subtitles; y sets the text colour,
// so two files with different y differ in one palette entry.
func writeSup(t *testing.T, path string, y byte) {
	t.Helper()
	var b []byte
	b = append(b, pgsShow(22500, 0, y)...)
	b = append(b, pgsClear(54000, 1)...)
	b = append(b, pgsShow(90000, 2, y)...)
	b = append(b, pgsClear(135000, 3)...)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// samplePGSM2TS: H.264 and a PGS subtitle track in Blu-ray MPEG-TS (m2ts),
// every PGS segment its own packet, the first a second after the picture.
func samplePGSM2TS(t *testing.T, s *tools.Set, dir string) string {
	requireEncoders(t, s, "libx264")
	sup := filepath.Join(dir, "sub.sup")
	writeSup(t, sup, 235)
	p := filepath.Join(dir, "h264-pgs.m2ts")
	// The subtitles start a second after the picture: ffmpeg measures a
	// read's timestamps from the earliest stream it maps, and the picture
	// is never in the packet read (it is compared by its coded units).
	ffmpegRun(t, s, concat(genVideo, []string{
		"-itsoffset", "1", "-i", sup,
		"-map", "0:v", "-map", "1:s",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p",
		"-c:s", "copy",
		"-f", "mpegts", "-mpegts_m2ts_mode", "1", p,
	})...)
	return p
}

// sampleTwoAudioTS: H.264 and two AC-3 tracks in MPEG-TS, neither marked
// default: ffmpeg marks the first of two as default unless told not to.
func sampleTwoAudioTS(t *testing.T, s *tools.Set, dir string) string {
	requireEncoders(t, s, "libx264", "ac3")
	p := filepath.Join(dir, "h264-2ac3.ts")
	ffmpegRun(t, s, concat(genVideo, genAudio, genAudio, []string{
		"-map", "0:v", "-map", "1:a", "-map", "2:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p",
		"-c:a", "ac3", "-b:a", "128k",
		"-f", "mpegts", p,
	})...)
	return p
}

func TestRealStreamIdentityPGSFromMPEGTS(t *testing.T) {
	s := realTools(t)
	dir := t.TempDir()
	orig := samplePGSM2TS(t, s, dir)

	mkv, err := remuxTo(t, s, orig, "copy.mkv", tools.ContainerMatroska)
	if err != nil {
		t.Fatalf("remux to Matroska: %v", err)
	}
	mustProve(t, s, orig, mkv)
	r := identityReport(t, s, orig, mkv)
	found := false
	for _, c := range r.Checks {
		if c.Name == verify.CheckStreamIdentity && c.Detail == "stream 1 (subtitle hdmv_pgs_subtitle) identical (packets, the original's PGS segments joined into display sets)" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the subtitle track was not proved by its display sets: %+v", r.Checks)
	}

	t.Run("one palette entry changed", func(t *testing.T) {
		sup := filepath.Join(dir, "other.sup")
		writeSup(t, sup, 16)
		other := filepath.Join(dir, "other.m2ts")
		ffmpegRun(t, s, "-i", orig, "-i", sup, "-map", "0:v", "-map", "1:s", "-c", "copy",
			"-f", "mpegts", "-mpegts_m2ts_mode", "1", other)
		bad, err := remuxTo(t, s, other, "other.mkv", tools.ContainerMatroska)
		if err != nil {
			t.Fatalf("remux: %v", err)
		}
		mustRefuse(t, s, orig, bad, verify.CheckStreamIdentity, "stream 1 (subtitle hdmv_pgs_subtitle)")
	})

	t.Run("subtitles 200 ms late", func(t *testing.T) {
		bad := filepath.Join(dir, "late.mkv")
		ffmpegRun(t, s, "-i", orig, "-itsoffset", "0.2", "-i", orig, "-map", "0:v", "-map", "1:s",
			"-c", "copy", "-f", "matroska", bad)
		mustRefuse(t, s, orig, bad, verify.CheckStreamTimeline, "stream 1 (subtitle hdmv_pgs_subtitle)")
	})
}

// The copy keeps "no default track" where the original had it.
func TestRealRemuxKeepsTheDefaultFlags(t *testing.T) {
	s := realTools(t)
	dir := t.TempDir()
	orig := sampleTwoAudioTS(t, s, dir)
	for _, c := range []struct {
		name string
		c    tools.Container
	}{{"copy.mkv", tools.ContainerMatroska}, {"copy.mp4", tools.ContainerMP4}} {
		out, err := remuxTo(t, s, orig, c.name, c.c)
		if err != nil {
			t.Fatalf("remux to %s: %v", c.name, err)
		}
		mustProve(t, s, orig, out)
	}
}
