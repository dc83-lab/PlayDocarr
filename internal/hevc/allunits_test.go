package hevc

import (
	"bytes"
	"errors"
	"testing"
)

var (
	aud    = nal(TypeAUD, 0x50)
	sei    = nal(TypeSEIPrefix, 0x05, 0x01, 0x80)
	pps2   = nal(34, 0xCD) // same type as pps, other content
	rpu    = nal(TypeRPU, 0x07)
	filler = nal(TypeFiller, 0xFF, 0xFF)
)

func allUnits(t *testing.T, units ...[]byte) Digest {
	t.Helper()
	d, err := AllUnits(bytes.NewReader(stream(sc4, units...)))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAllUnitsIgnoresOnlyIdenticalParameterSetRepeats(t *testing.T) {
	base := allUnits(t, aud, vps, sps, pps, sei, idr, trl)
	if base.Units != 7 || base.Repeats != 0 {
		t.Fatalf("base: %+v", base)
	}
	repeated := allUnits(t, aud, vps, sps, pps, vps, sps, pps, sei, idr, trl)
	if !repeated.Equal(base) || repeated.Repeats != 3 {
		t.Fatalf("identical repeat changed the digest: %+v vs %+v", repeated, base)
	}
	// A delimiter inside the block does not end it, as in BaseLayer; the
	// delimiter itself is hashed, so it must be in the same place.
	if d := allUnits(t, aud, vps, sps, pps, filler, vps, sps, pps, sei, idr, trl); d.Equal(base) || d.Repeats != 3 {
		t.Fatalf("filler: %+v", d)
	}

	unequal := map[string][][]byte{
		"one slice byte changed":   {aud, vps, sps, pps, sei, nal(19, 0x11, 0x22, 0x00, 0x34), trl},
		"SEI dropped":              {aud, vps, sps, pps, idr, trl},
		"AUD dropped":              {vps, sps, pps, sei, idr, trl},
		"parameter set changed":    {aud, vps, sps, pps2, sei, idr, trl},
		"changed set in the block": {aud, vps, sps, pps, pps2, sei, idr, trl},
		"units reordered":          {aud, vps, sps, pps, sei, trl, idr},
		"parameter sets reordered": {aud, vps, pps, sps, sei, idr, trl},
		"parameter set missing":    {aud, vps, pps, sei, idr, trl},
		"set repeated after a slice": {aud, vps, sps, pps, sei, idr, vps, sps, pps,
			trl},
		"RPU added":            {aud, vps, sps, pps, sei, idr, rpu, trl},
		"enhancement layer on": {aud, vps, sps, pps, sei, idr, nal(TypeEL, 0x01), trl},
	}
	for name, units := range unequal {
		if d := allUnits(t, units...); d.Equal(base) {
			t.Errorf("%s: digest unchanged", name)
		}
	}
}

func TestAllUnitsHashesFramingIndependentlyOfStartCodes(t *testing.T) {
	a, err := AllUnits(bytes.NewReader(stream(sc4, vps, sps, pps, idr)))
	if err != nil {
		t.Fatal(err)
	}
	b, err := AllUnits(bytes.NewReader(stream(sc3, vps, sps, pps, idr)))
	if err != nil {
		t.Fatal(err)
	}
	if !a.Equal(b) {
		t.Fatal("3- and 4-byte start codes hash differently")
	}
}

func TestAllUnitsRefusesAnEmptyStream(t *testing.T) {
	if _, err := AllUnits(bytes.NewReader(nil)); !errors.Is(err, ErrNotAnnexB) {
		t.Fatalf("no bytes: %v", err)
	}
	if _, err := AllUnits(bytes.NewReader(sc4)); !errors.Is(err, ErrNoUnits) {
		t.Fatalf("start code only: %v", err)
	}
	if _, err := AllUnits(bytes.NewReader([]byte("MEDIA"))); !errors.Is(err, ErrNotAnnexB) {
		t.Fatalf("not Annex B: %v", err)
	}
}
