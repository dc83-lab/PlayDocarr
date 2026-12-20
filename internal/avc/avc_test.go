package avc

import (
	"bytes"
	"errors"
	"testing"

	"github.com/dc83-lab/playdocarr/internal/hevc"
)

// nal builds an H.264 NAL unit: nal_ref_idc 3 for parameter sets and IDR
// slices, 0 for the rest, then payload.
func nal(t byte, payload ...byte) []byte {
	ref := byte(0)
	if t == TypeSPS || t == TypePPS || t == 5 {
		ref = 3 << 5
	}
	return append([]byte{ref | t}, payload...)
}

var (
	aud    = nal(TypeAUD, 0xF0)
	sps    = nal(TypeSPS, 0x64, 0x00, 0x1F, 0x00, 0x00, 0x03, 0x01) // emulation prevention inside
	spsExt = nal(TypeSPSExt, 0x01)
	subset = nal(TypeSubsetSPS, 0x76, 0x00)
	pps    = nal(TypePPS, 0xEE, 0x3C, 0x80)
	pps2   = nal(TypePPS, 0xEE, 0x3C, 0x81)
	sei    = nal(6, 0x05, 0x01, 0x80)
	idr    = nal(5, 0x88, 0x84, 0x00, 0x21)
	slice  = nal(1, 0x9A, 0x02)
	filler = nal(TypeFiller, 0xFF)
)

func annexB(units ...[]byte) []byte {
	var b []byte
	for _, u := range units {
		b = append(b, 0, 0, 0, 1)
		b = append(b, u...)
	}
	return b
}

func allUnits(t *testing.T, units ...[]byte) hevc.Digest {
	t.Helper()
	d, err := AllUnits(bytes.NewReader(annexB(units...)))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestKindOf(t *testing.T) {
	for _, u := range [][]byte{sps, pps, spsExt, subset} {
		if KindOf(u) != hevc.ParameterSet {
			t.Errorf("%x: not a parameter set", u[0])
		}
	}
	for _, u := range [][]byte{aud, filler} {
		if KindOf(u) != hevc.Delimiter {
			t.Errorf("%x: not a delimiter", u[0])
		}
	}
	for _, u := range [][]byte{sei, idr, slice} {
		if KindOf(u) != hevc.Other {
			t.Errorf("%x: not a plain unit", u[0])
		}
	}
}

func TestAllUnitsIgnoresOnlyIdenticalParameterSetRepeats(t *testing.T) {
	base := allUnits(t, aud, sps, spsExt, pps, sei, idr, slice)
	if base.Units != 7 || base.Repeats != 0 {
		t.Fatalf("base: %+v", base)
	}
	repeated := allUnits(t, aud, sps, spsExt, pps, sps, pps, spsExt, sei, idr, slice)
	if !repeated.Equal(base) || repeated.Repeats != 3 {
		t.Fatalf("identical repeat changed the digest: %+v vs %+v", repeated, base)
	}

	unequal := map[string][][]byte{
		"one slice byte changed":     {aud, sps, spsExt, pps, sei, idr, nal(1, 0x9A, 0x03)},
		"SEI dropped":                {aud, sps, spsExt, pps, idr, slice},
		"AUD dropped":                {sps, spsExt, pps, sei, idr, slice},
		"parameter set changed":      {aud, sps, spsExt, pps2, sei, idr, slice},
		"changed set in the block":   {aud, sps, spsExt, pps, pps2, sei, idr, slice},
		"units reordered":            {aud, sps, spsExt, pps, idr, sei, slice},
		"SPS extension dropped":      {aud, sps, pps, sei, idr, slice},
		"subset SPS added":           {aud, sps, spsExt, subset, pps, sei, idr, slice},
		"set repeated after a slice": {aud, sps, spsExt, pps, sei, idr, pps, slice},
		"filler added":               {aud, sps, spsExt, pps, sei, idr, filler, slice},
	}
	for name, units := range unequal {
		if d := allUnits(t, units...); d.Equal(base) {
			t.Errorf("%s: digest unchanged", name)
		}
	}
}

func TestAllUnitsRefusesAnEmptyStream(t *testing.T) {
	if _, err := AllUnits(bytes.NewReader(nil)); !errors.Is(err, hevc.ErrNotAnnexB) {
		t.Fatalf("no bytes: %v", err)
	}
	if _, err := AllUnits(bytes.NewReader([]byte{0, 0, 1})); !errors.Is(err, hevc.ErrNoUnits) {
		t.Fatalf("start code only: %v", err)
	}
}
