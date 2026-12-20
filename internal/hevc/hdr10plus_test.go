package hevc

import (
	"bytes"
	"errors"
	"testing"
)

// seiMsg encodes one SEI message: payloadType and payloadSize in the 0xFF
// extension coding, then the payload.
func seiMsg(typ int, payload ...byte) []byte {
	var b []byte
	for _, v := range []int{typ, len(payload)} {
		for ; v >= 0xFF; v -= 0xFF {
			b = append(b, 0xFF)
		}
		b = append(b, byte(v))
	}
	return append(b, payload...)
}

// seiNAL builds a prefix SEI NAL unit from messages, adds the trailing bits
// and inserts emulation-prevention bytes as an encoder would.
func seiNAL(msgs ...[]byte) []byte {
	var rbsp []byte
	for _, m := range msgs {
		rbsp = append(rbsp, m...)
	}
	rbsp = append(rbsp, 0x80)
	return nal(TypeSEIPrefix, escape(rbsp)...)
}

func escape(rbsp []byte) []byte {
	var out []byte
	zeros := 0
	for _, c := range rbsp {
		if zeros >= 2 && c <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

// t35 builds a T.35 user data message with the given provider codes.
func t35(provider, oriented uint16, app byte, body ...byte) []byte {
	p := []byte{0xB5, byte(provider >> 8), byte(provider), byte(oriented >> 8), byte(oriented), app}
	return seiMsg(seiUserDataRegistered, append(p, body...)...)
}

var (
	hdr10p     = t35(0x003C, 0x0001, 4, 0x01, 0x00, 0x00, 0x00, 0x42) // body needs escaping
	hdr10p2    = t35(0x003C, 0x0001, 4, 0x01, 0x07)
	mastering  = seiMsg(137, bytes.Repeat([]byte{0x00, 0x00, 0x01}, 8)...) // 24 bytes, escaped
	lightLevel = seiMsg(144, 0x03, 0xE8, 0x01, 0x90)
	otherT35   = t35(0x003B, 0x0001, 4, 0x11, 0x22) // another provider
	samsungApp = t35(0x003C, 0x0001, 5, 0x11, 0x22) // HDR10+ provider, another application
)

func digest(t *testing.T, units ...[]byte) Digest {
	t.Helper()
	d, err := WithoutHDR10Plus(bytes.NewReader(stream(sc4, units...)))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestWithoutHDR10PlusIgnoresAnHDR10PlusUnit(t *testing.T) {
	orig := digest(t, vps, sps, pps, seiNAL(hdr10p), idr, seiNAL(hdr10p2), trl)
	copied := digest(t, vps, sps, pps, idr, trl)
	if !orig.Equal(copied) {
		t.Fatalf("digests differ: %+v vs %+v", orig, copied)
	}
	if orig.HDR10Plus != 2 || copied.HDR10Plus != 0 {
		t.Fatalf("HDR10+ counts: original %d (want 2), copy %d (want 0)", orig.HDR10Plus, copied.HDR10Plus)
	}
	if orig.Units != 5 || orig.SEIMessages != 0 {
		t.Fatalf("counts: %+v", orig)
	}
}

func TestWithoutHDR10PlusIgnoresAnHDR10PlusMessageBesideOthers(t *testing.T) {
	orig := digest(t, vps, sps, pps, seiNAL(mastering, hdr10p, lightLevel), idr, trl)
	copied := digest(t, vps, sps, pps, seiNAL(mastering, lightLevel), idr, trl)
	if !orig.Equal(copied) {
		t.Fatalf("digests differ: %+v vs %+v", orig, copied)
	}
	if orig.HDR10Plus != 1 || orig.SEIMessages != 2 || copied.SEIMessages != 2 {
		t.Fatalf("counts: %+v %+v", orig, copied)
	}
}

func TestWithoutHDR10PlusAnHDR10PlusOnlyUnitDoesNotEndAParameterBlock(t *testing.T) {
	// The original carries in-band sets after its HDR10+ unit; the copy lost
	// the unit, so the in-band sets sit right after the ones the demuxer adds.
	orig := digest(t, vps, sps, pps, seiNAL(hdr10p), vps, sps, pps, idr, trl)
	copied := digest(t, vps, sps, pps, vps, sps, pps, idr, trl)
	if !orig.Equal(copied) {
		t.Fatalf("digests differ: %+v vs %+v", orig, copied)
	}
	if orig.Repeats != 3 || copied.Repeats != 3 {
		t.Fatalf("repeats: %d and %d, want 3", orig.Repeats, copied.Repeats)
	}
}

func TestWithoutHDR10PlusIgnoresFraming(t *testing.T) {
	aud := nal(TypeAUD, 0x50)
	orig := digest(t, vps, sps, pps, seiNAL(hdr10p), idr, trl)
	copied := digest(t, aud, vps, sps, pps, idr, aud, trl)
	if !orig.Equal(copied) || copied.Framing != 2 {
		t.Fatalf("framing changed the digest: %+v vs %+v", orig, copied)
	}
}

func TestWithoutHDR10PlusCatchesEveryOtherChange(t *testing.T) {
	orig := digest(t, vps, sps, pps, seiNAL(mastering, otherT35, samsungApp, hdr10p), idr, nal(40, 0x05, 0x01, 0x80), trl)
	cases := map[string][][]byte{
		"slice byte changed": {vps, sps, pps, seiNAL(mastering, otherT35, samsungApp),
			nal(19, 0x11, 0x22, 0x00, 0x34), nal(40, 0x05, 0x01, 0x80), trl},
		"another provider's T.35 removed": {vps, sps, pps, seiNAL(mastering, samsungApp),
			idr, nal(40, 0x05, 0x01, 0x80), trl},
		"another application's T.35 removed": {vps, sps, pps, seiNAL(mastering, otherT35),
			idr, nal(40, 0x05, 0x01, 0x80), trl},
		"mastering display removed": {vps, sps, pps, seiNAL(otherT35, samsungApp),
			idr, nal(40, 0x05, 0x01, 0x80), trl},
		"SEI message changed": {vps, sps, pps, seiNAL(mastering, otherT35, t35(0x003C, 0x0001, 5, 0x11, 0x23)),
			idr, nal(40, 0x05, 0x01, 0x80), trl},
		"SEI messages reordered": {vps, sps, pps, seiNAL(otherT35, mastering, samsungApp),
			idr, nal(40, 0x05, 0x01, 0x80), trl},
		"suffix SEI removed": {vps, sps, pps, seiNAL(mastering, otherT35, samsungApp), idr, trl},
		"unit dropped": {vps, sps, pps, seiNAL(mastering, otherT35, samsungApp),
			idr, nal(40, 0x05, 0x01, 0x80)},
		"parameter set changed": {vps, sps, nal(34, 0xCD), seiNAL(mastering, otherT35, samsungApp),
			idr, nal(40, 0x05, 0x01, 0x80), trl},
	}
	for name, units := range cases {
		d := digest(t, units...)
		if d.Equal(orig) {
			t.Errorf("%s: digest unchanged", name)
		}
	}
	if orig.HDR10Plus != 1 || orig.SEIMessages != 3 {
		t.Fatalf("counts: %+v", orig)
	}
}

func TestWithoutHDR10PlusRefusesMalformedSEI(t *testing.T) {
	cases := map[string][]byte{
		"no payload":        nal(TypeSEIPrefix),
		"only trailing":     nal(TypeSEIPrefix, 0x80),
		"no trailing bits":  nal(TypeSEIPrefix, seiMsg(144, 0x03, 0xE8, 0x01, 0x90)...),
		"payload too short": nal(TypeSEIPrefix, 0x04, 0x10, 0xB5, 0x00, 0x80),
		"truncated type":    nal(TypeSEIPrefix, 0xFF, 0xFF),
		"truncated size":    nal(TypeSEIPrefix, 0x04, 0xFF),
	}
	for name, sei := range cases {
		_, err := WithoutHDR10Plus(bytes.NewReader(stream(sc4, vps, sei, idr)))
		if !errors.Is(err, ErrMalformedSEI) {
			t.Errorf("%s: got %v, want ErrMalformedSEI", name, err)
		}
	}
}

func TestWithoutHDR10PlusRefusesWhatIsNotAnnexB(t *testing.T) {
	if _, err := WithoutHDR10Plus(bytes.NewReader([]byte{0x1A, 0x45, 0xDF, 0xA3})); !errors.Is(err, ErrNotAnnexB) {
		t.Fatalf("got %v", err)
	}
}

func TestSEIValueExtensionCoding(t *testing.T) {
	msg := seiMsg(300, bytes.Repeat([]byte{0x07}, 260)...)
	if msg[0] != 0xFF || msg[1] != 45 || msg[2] != 0xFF || msg[3] != 5 {
		t.Fatalf("encoding: % x", msg[:4])
	}
	orig := digest(t, vps, seiNAL(msg, hdr10p), idr)
	copied := digest(t, vps, seiNAL(msg), idr)
	if !orig.Equal(copied) || orig.SEIMessages != 1 || orig.HDR10Plus != 1 {
		t.Fatalf("long message: %+v vs %+v", orig, copied)
	}
}
