package hevc

import (
	"bytes"
	"errors"
	"testing"
)

// nal builds a NAL unit header for type t on layer 0, followed by payload.
func nal(t byte, payload ...byte) []byte {
	return append([]byte{t << 1, 1}, payload...)
}

func stream(startCode []byte, units ...[]byte) []byte {
	var b []byte
	for _, u := range units {
		b = append(b, startCode...)
		b = append(b, u...)
	}
	return b
}

var (
	sc3 = []byte{0, 0, 1}
	sc4 = []byte{0, 0, 0, 1}
	vps = nal(32, 0xAA)
	sps = nal(33, 0xBB, 0x00, 0x00, 0x03, 0x01) // emulation prevention inside
	pps = nal(34, 0xCC)
	idr = nal(19, 0x11, 0x22, 0x00, 0x33)
	trl = nal(1, 0x44)
)

func TestSplitReturnsUnitsWithoutStartCodes(t *testing.T) {
	in := stream(sc4, vps, sps, pps)
	in = append(in, stream(sc3, idr, trl)...)
	var got [][]byte
	if err := Split(bytes.NewReader(in), func(u []byte) error {
		got = append(got, append([]byte(nil), u...))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := [][]byte{vps, sps, pps, idr, trl}
	if len(got) != len(want) {
		t.Fatalf("got %d units, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("unit %d: got % x, want % x", i, got[i], want[i])
		}
	}
}

func TestBaseLayerIgnoresVisionUnits(t *testing.T) {
	rpuP7 := nal(TypeRPU, 0x07, 0x07)
	rpuP81 := nal(TypeRPU, 0x08, 0x01, 0x99)
	el := nal(TypeEL, 0xEE, 0xEE)
	p7 := stream(sc4, vps, sps, pps, idr, rpuP7, el, trl, rpuP7, el)
	aud := nal(TypeAUD, 0x50)
	p81 := stream(sc3, aud, vps, sps, pps, idr, rpuP81, aud, trl, rpuP81)
	a, err := BaseLayer(bytes.NewReader(p7))
	if err != nil {
		t.Fatal(err)
	}
	b, err := BaseLayer(bytes.NewReader(p81))
	if err != nil {
		t.Fatal(err)
	}
	if !a.Equal(b) {
		t.Fatalf("base layers differ: %+v vs %+v", a, b)
	}
	if a.Units != 5 || a.RPUs != 2 || a.Vision != 4 || b.Vision != 2 || b.Framing != 2 {
		t.Fatalf("counts: %+v %+v", a, b)
	}
}

func TestBaseLayerCatchesAnyChange(t *testing.T) {
	orig, _ := BaseLayer(bytes.NewReader(stream(sc4, vps, sps, pps, idr, trl)))
	cases := map[string][]byte{
		"one byte":      stream(sc4, vps, sps, pps, nal(19, 0x11, 0x22, 0x00, 0x34), trl),
		"unit dropped":  stream(sc4, vps, sps, pps, idr),
		"order swapped": stream(sc4, vps, sps, pps, trl, idr),
		"split differently": stream(sc4, vps, sps, pps,
			nal(19, 0x11), []byte{0x22, 0x00, 0x33}, trl),
	}
	for name, in := range cases {
		d, err := BaseLayer(bytes.NewReader(in))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if d.Equal(orig) {
			t.Fatalf("%s: digest unchanged", name)
		}
	}
}

func TestLayerOfCountsHigherLayersAsVision(t *testing.T) {
	// nuh_layer_id = 1: an enhancement layer carried as a second HEVC layer.
	if LayerOf([]byte{19 << 1, 1 << 3}) != Vision {
		t.Fatal("layer 1 slice counted as base")
	}
	if LayerOf(idr) != Base {
		t.Fatal("IDR counted as vision")
	}
}

func TestNotAnnexB(t *testing.T) {
	for _, in := range [][]byte{nil, {0x1A, 0x45, 0xDF, 0xA3}, {0, 0, 2}} {
		if _, err := BaseLayer(bytes.NewReader(in)); !errors.Is(err, ErrNotAnnexB) {
			t.Fatalf("% x: got %v", in, err)
		}
	}
}

func TestOversizedUnitIsRefused(t *testing.T) {
	big := bytes.Repeat([]byte{0xFF}, maxNAL+1)
	in := append(append([]byte{}, sc3...), big...)
	if _, err := BaseLayer(bytes.NewReader(in)); err == nil {
		t.Fatal("an oversized unit was accepted")
	}
}

func TestBaseLayerDropsRepeatedParameterSetsInOneBlock(t *testing.T) {
	orig := stream(sc4, vps, sps, pps, idr, trl, vps, sps, pps, idr, trl)
	// What mkvmerge + hevc_mp4toannexb produced: CodecPrivate sets written
	// in front of the in-band ones at every key frame.
	copied := stream(sc4, vps, sps, pps, vps, sps, pps, idr, trl, vps, sps, pps, vps, sps, pps, idr, trl)
	a, err := BaseLayer(bytes.NewReader(orig))
	if err != nil {
		t.Fatal(err)
	}
	b, err := BaseLayer(bytes.NewReader(copied))
	if err != nil {
		t.Fatal(err)
	}
	if !a.Equal(b) {
		t.Fatalf("repeated sets changed the digest: %d vs %d units", a.Units, b.Units)
	}
	if b.Repeats != 6 || a.Repeats != 0 {
		t.Fatalf("repeats: copy %d (want 6), original %d (want 0)", b.Repeats, a.Repeats)
	}
}

func TestBaseLayerStillCatchesParameterSetChanges(t *testing.T) {
	orig := stream(sc4, vps, sps, pps, idr, trl, vps, sps, pps, idr, trl)
	pps2 := nal(34, 0xCD)
	cases := map[string][]byte{
		// The second key frame lost its in-band sets.
		"missing at a later key frame": stream(sc4, vps, sps, pps, idr, trl, idr, trl),
		// A repeat across pictures is not a repeat inside one block.
		"moved to another picture": stream(sc4, vps, sps, pps, idr, vps, sps, pps, trl, idr, trl),
		// A different PPS next to the original one is a change.
		"changed content": stream(sc4, vps, sps, pps, pps2, idr, trl, vps, sps, pps, idr, trl),
		"reordered":       stream(sc4, sps, vps, pps, idr, trl, vps, sps, pps, idr, trl),
	}
	a, err := BaseLayer(bytes.NewReader(orig))
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range cases {
		b, err := BaseLayer(bytes.NewReader(in))
		if err != nil {
			t.Fatal(err)
		}
		if a.Equal(b) {
			t.Errorf("%s: digest unchanged", name)
		}
	}
}

func TestBaseLayerRepeatBrokenByAnotherUnitCounts(t *testing.T) {
	// An SEI between two copies ends the block: the second copy is hashed.
	sei := nal(39, 0x05)
	a, _ := BaseLayer(bytes.NewReader(stream(sc4, vps, sps, pps, sei, idr)))
	b, _ := BaseLayer(bytes.NewReader(stream(sc4, vps, sps, pps, sei, vps, idr)))
	if a.Equal(b) {
		t.Fatal("a set after an SEI was dropped as a repeat")
	}
}
