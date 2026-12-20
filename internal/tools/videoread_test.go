package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dc83-lab/playdocarr/internal/hevc"
)

// envFrameCRC is the packet list the fake ffmpeg writes to descriptor 3.
const envFrameCRC = "PLAYDOCARR_FAKE_FRAMECRC"

// fakeVideoRead stands in for ffmpegVideoReadArgs: the media file (an Annex
// B stream) goes to stdout, envFrameCRC to descriptor 3, in the order and
// with the failures the mode asks for.
func fakeVideoRead(args []string, mode string) int {
	i := slices.Index(args, "-i")
	j := slices.Index(args, "-map")
	if i < 0 || j < 0 || i+1 >= len(args) || j+1 >= len(args) {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	in := strings.TrimPrefix(args[i+1], "file:")
	stream, err := strconv.Atoi(strings.TrimPrefix(args[j+1], "0:"))
	if want, werr := ffmpegVideoReadArgs(in, stream); err != nil || werr != nil || !slices.Equal(args, want) {
		fmt.Fprintf(os.Stderr, "unexpected arguments %q\n", args)
		return 64
	}
	notePid(FFmpeg)
	media, err := os.ReadFile(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fd3 := os.NewFile(videoReadFD, "framecrc")
	crc := []byte(os.Getenv(envFrameCRC))
	switch mode {
	case "pair_fail_mid":
		// Whole lines only, so the list itself reads well and the exit
		// status is what explains the failure.
		// The header and the first packet line: a list that parses, so
		// only ffmpeg's exit status can tell the read failed.
		first := bytes.Index(crc, []byte("\n0,")) + 1
		cut := first + bytes.IndexByte(crc[first:], '\n')
		_, _ = fd3.Write(crc[:cut+1])
		_, _ = os.Stdout.Write(media[:len(media)/2])
		fmt.Fprintln(os.Stderr, "Error while demuxing: I/O error")
		return 1
	case "pair_stall_out":
		// The packet list ends; the stream stops halfway and never ends.
		_, _ = fd3.Write(crc)
		fd3.Close()
		_, _ = os.Stdout.Write(media[:len(media)/2])
		time.Sleep(time.Minute)
		return 0
	case "pair_stall_fd3":
		_, _ = os.Stdout.Write(media)
		os.Stdout.Close()
		_, _ = fd3.Write(crc[:len(crc)/2])
		time.Sleep(time.Minute)
		return 0
	case "pair_endless_out":
		// An unreadable list, and a stream that goes on until ffmpeg is stopped.
		_, _ = fd3.Write([]byte("#tb 0: 1/1000\nnot a packet line\n"))
		fd3.Close()
		_, _ = os.Stdout.Write(media)
		for {
			if _, err := os.Stdout.Write(make([]byte, 64<<10)); err != nil {
				return 1
			}
		}
	case "pair_fd3_first":
		// Megabytes of packet list before the first byte of the stream: a
		// caller that read stdout first would wait forever.
		var b strings.Builder
		b.WriteString("#tb 0: 1/1000\n")
		for k := range 100_000 {
			fmt.Fprintf(&b, "0, %10d, %10d, %8d, %8d, 0x%08x, F=0x0\n", k*40, k*40, 40, 1000, k)
		}
		_, _ = fd3.Write([]byte(b.String()))
		fd3.Close()
		_, _ = os.Stdout.Write(media)
		return 0
	case "hang":
		time.Sleep(time.Minute)
		return 0
	}
	_, _ = fd3.Write(crc)
	fd3.Close()
	if _, err := os.Stdout.Write(media); err != nil {
		return 1
	}
	return 0
}

// frameCRC is a three-packet list as ffmpeg 9.1 writes it: a key frame,
// a non-key packet with side data, and one without a presentation timestamp.
const frameCRC = "#extradata 0:     2437, 0x47094398\n" +
	"#software: Lavf63.16.100\n" +
	"#tb 0: 1/1000\n" +
	"#media_type 0: video\n" +
	"#codec_id 0: hevc\n" +
	"#dimensions 0: 320x180\n" +
	"#sar 0: 1/1\n" +
	"0,        -80,          0,       40,     4358, 0x41b57dc3\n" +
	"0,        -40,        160,       40,     1805, 0x2cc8828f, F=0x0, S=1, MPEGTS Stream ID,        1, 0x00e000e0\n" +
	"0,          0, -9223372036854775808,        0,      961, 0x8e91cb3e, F=0x10\n"

func collectPackets(out *[]Packet) func(Packet) error {
	return func(p Packet) error {
		*out = append(*out, p)
		return nil
	}
}

func TestVideoPacketsDigestReadsBothOutputs(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envFrameCRC, frameCRC)
	media := annexB(t, "copy.mkv", unitVPS, unitHDR10Plus, unitRPU, unitIDR)
	for _, c := range []struct {
		kind DigestKind
		old  func(context.Context, string) (hevc.Digest, error)
	}{{DigestBaseLayer, s.BaseLayerDigest}, {DigestPictureStream, s.HDR10PlusDigest}} {
		var got []Packet
		d, err := s.VideoPacketsDigest(context.Background(), media, 0, "1/1000", c.kind, collectPackets(&got))
		if err != nil {
			t.Fatal(err)
		}
		old, err := c.old(context.Background(), media)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(d, old) {
			t.Errorf("kind %d: digest %+v, separate read %+v", c.kind, d, old)
		}
		want := []Packet{
			{PTS: 0, HasPTS: true, Duration: 40, Key: true},
			{PTS: 160, HasPTS: true, Duration: 40},
			{Duration: 0},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("kind %d: packets %+v", c.kind, got)
		}
	}
}

func TestVideoPacketsDigestReadsBothOutputsAtOnce(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "pair_fd3_first")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	n := 0
	d, err := s.VideoPacketsDigest(ctx, annexB(t, "copy.mkv", unitVPS, unitIDR), 0, "1/1000", DigestBaseLayer,
		func(Packet) error { n++; return nil })
	if err != nil || n != 100_000 || d.Units != 2 {
		t.Fatalf("err=%v packets=%d digest=%+v", err, n, d)
	}
}

func TestVideoPacketsDigestRefusesAFailedRead(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envFrameCRC, frameCRC)
	t.Setenv(envMode, "pair_fail_mid")
	d, err := s.VideoPacketsDigest(context.Background(), annexB(t, "copy.mkv", unitVPS, unitIDR, unitIDR), 0, "1/1000",
		DigestBaseLayer, func(Packet) error { return nil })
	var te *ToolError
	if !errors.As(err, &te) || te.Tool != FFmpeg || !strings.Contains(te.Stderr, "I/O error") {
		t.Fatalf("got %v", err)
	}
	if !reflect.DeepEqual(d, hevc.Digest{}) {
		t.Fatalf("a failed read handed out %+v", d)
	}
}

// One output stalls while the other has ended: the read waits for the
// caller's deadline, never longer, and hands out nothing.
func TestVideoPacketsDigestStopsWhenAnOutputStalls(t *testing.T) {
	for _, mode := range []string{"pair_stall_out", "pair_stall_fd3", "hang"} {
		t.Run(mode, func(t *testing.T) {
			s := fakeSet(t)
			t.Setenv(envFrameCRC, frameCRC)
			t.Setenv(envMode, mode)
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			start := time.Now()
			d, err := s.VideoPacketsDigest(ctx, annexB(t, "copy.mkv", unitVPS, unitIDR, unitIDR), 0, "1/1000",
				DigestBaseLayer, func(Packet) error { return nil })
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
				t.Fatalf("err=%v after %v", err, time.Since(start))
			}
			if !reflect.DeepEqual(d, hevc.Digest{}) {
				t.Fatalf("a stalled read handed out %+v", d)
			}
		})
	}
}

// An unreadable packet list stops ffmpeg while it still writes the stream:
// no deadlock, the list's error, no digest.
func TestVideoPacketsDigestStopsOnAnUnreadableList(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "pair_endless_out")
	start := time.Now()
	d, err := s.VideoPacketsDigest(context.Background(), annexB(t, "copy.mkv", unitVPS, unitIDR), 0, "1/1000",
		DigestBaseLayer, func(Packet) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "not a packet line") || time.Since(start) > 10*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
	if !reflect.DeepEqual(d, hevc.Digest{}) {
		t.Fatalf("a failed read handed out %+v", d)
	}
}

func TestVideoPacketsDigestStopsOnTheCallersError(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envMode, "pair_fd3_first")
	stop := errors.New("enough")
	n := 0
	d, err := s.VideoPacketsDigest(context.Background(), annexB(t, "copy.mkv", unitVPS, unitIDR), 0, "1/1000", DigestBaseLayer,
		func(Packet) error {
			if n++; n == 10 {
				return stop
			}
			return nil
		})
	if !errors.Is(err, stop) || n != 10 || !reflect.DeepEqual(d, hevc.Digest{}) {
		t.Fatalf("err=%v packets=%d digest=%+v", err, n, d)
	}
}

func TestVideoPacketsDigestRefusesAnotherTimeBase(t *testing.T) {
	s := fakeSet(t)
	t.Setenv(envFrameCRC, frameCRC)
	_, err := s.VideoPacketsDigest(context.Background(), annexB(t, "copy.mkv", unitVPS, unitIDR), 0, "1/90000", DigestBaseLayer,
		func(Packet) error { return nil })
	if !errors.Is(err, errFrameCRCTimeBase) {
		t.Fatalf("got %v", err)
	}
}

func TestVideoPacketsDigestRefusesBadArguments(t *testing.T) {
	s := fakeSet(t)
	media := annexB(t, "copy.mkv", unitVPS, unitIDR)
	noop := func(Packet) error { return nil }
	if _, err := (&Set{}).VideoPacketsDigest(context.Background(), media, 0, "1/1000", DigestBaseLayer, noop); !errors.Is(err, ErrToolMissing) {
		t.Errorf("without ffmpeg: %v", err)
	}
	for name, call := range map[string]func() error{
		"kind": func() error {
			_, err := s.VideoPacketsDigest(context.Background(), media, 0, "1/1000", 0, noop)
			return err
		},
		"stream": func() error {
			_, err := s.VideoPacketsDigest(context.Background(), media, -1, "1/1000", DigestBaseLayer, noop)
			return err
		},
		"time base": func() error {
			_, err := s.VideoPacketsDigest(context.Background(), media, 0, "0/1000", DigestBaseLayer, noop)
			return err
		},
	} {
		if err := call(); err == nil {
			t.Errorf("bad %s accepted", name)
		}
	}
}

func TestEachFrameCRCRefusesWhatItCannotRead(t *testing.T) {
	const tb = "#tb 0: 1/1000\n"
	for name, in := range map[string]string{
		"no packets":       tb,
		"packet before tb": "0, 0, 0, 40, 10, 0x00000001\n" + tb,
		"second tb":        tb + tb + "0, 0, 0, 40, 10, 0x00000001\n",
		"tb of stream 1":   "#tb 1: 1/1000\n0, 0, 0, 40, 10, 0x00000001\n",
		"stream 1":         tb + "1, 0, 0, 40, 10, 0x00000001\n",
		"short line":       tb + "0, 0, 0, 40, 10\n",
		"bad checksum":     tb + "0, 0, 0, 40, 10, 0x1\n",
		"sha-256 checksum": tb + "0, 0, 0, 40, 10, " + strings.Repeat("ab", 32) + "\n",
		"negative size":    tb + "0, 0, 0, 40, -1, 0x00000001\n",
		"bad pts":          tb + "0, 0, x, 40, 10, 0x00000001\n",
		"bad flags":        tb + "0, 0, 0, 40, 10, 0x00000001, F=zz\n",
		"unknown field":    tb + "0, 0, 0, 40, 10, 0x00000001, Q=1\n",
	} {
		err := eachFrameCRC(strings.NewReader(in), "1/1000", func(Packet) error { return nil })
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	var got []Packet
	if err := eachFrameCRC(strings.NewReader(tb+"0, 1, -9223372036854775808, 0, 10, 0x00000001, F=0x3\n"), "1/1000", collectPackets(&got)); err != nil {
		t.Fatal(err)
	}
	if want := []Packet{{Key: true}}; !reflect.DeepEqual(got, want) || got[0].PTS == math.MinInt64 {
		t.Fatalf("got %+v", got)
	}
}
