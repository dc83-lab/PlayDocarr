package hevc

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
)

// TypeSEIPrefix is the prefix SEI NAL unit type, the one that carries HDR10+.
const TypeSEIPrefix = 39

// SEI payload type of ITU-T T.35 registered user data, and the T.35 header
// that marks an HDR10+ (SMPTE ST 2094-40) dynamic metadata message.
const (
	seiUserDataRegistered = 4
	t35CountryUS          = 0xB5
	t35ProviderSamsung    = 0x003C
	t35ProviderOriented   = 0x0001
	hdr10PlusAppID        = 4
)

// ErrMalformedSEI means a prefix SEI NAL unit could not be parsed. The digest
// refuses rather than guessing, so a damaged stream never passes as equal.
var ErrMalformedSEI = errors.New("hevc: malformed SEI NAL unit")

// WithoutHDR10Plus reads an Annex B stream to the end and hashes everything
// in it except HDR10+ dynamic metadata. Two streams have equal digests if and
// only if they differ by HDR10+ messages alone.
//
// Every NAL unit is hashed verbatim except prefix SEI units: those are parsed
// and each SEI message (NAL header, payload type, payload bytes) is hashed on
// its own, skipping HDR10+ messages, which are counted in Digest.HDR10Plus. A
// tool may therefore drop a whole SEI unit that carried only HDR10+, or
// rewrite one that also carried other messages; either way the rest hashes
// the same. An SEI unit that carried only HDR10+ is treated as absent, so it
// does not end a block of parameter sets.
//
// Parameter-set repeats are handled exactly as BaseLayer handles them, and
// access unit delimiters and filler are left out for the same reason: they
// carry no picture data and stream rewriters add or drop them freely.
func WithoutHDR10Plus(r io.Reader) (Digest, error) {
	var d Digest
	h := sha256.New()
	var block paramBlock
	err := Split(r, func(nal []byte) error {
		t := (nal[0] >> 1) & 0x3f
		switch {
		case t == TypeAUD || t == TypeFiller:
			d.Framing++
			return nil
		case isParameterSet(nal):
			if block.repeat(nal) {
				d.Repeats++
				return nil
			}
			d.Units++
			writeTagged(h, 'N', nal)
			return nil
		case t == TypeSEIPrefix:
			hashed, err := hashSEI(h, nal, &d)
			if err != nil {
				return err
			}
			if hashed == 0 {
				return nil // only HDR10+: the unit is as if absent
			}
			block.reset()
			return nil
		}
		block.reset()
		d.Units++
		writeTagged(h, 'N', nal)
		return nil
	})
	d.Sum = h.Sum(nil)
	return d, err
}

// hashSEI hashes the messages of one prefix SEI NAL unit, skipping and
// counting HDR10+ ones, and returns how many messages it hashed.
func hashSEI(h hash.Hash, nal []byte, d *Digest) (int, error) {
	if len(nal) < 3 {
		return 0, fmt.Errorf("%w: no SEI message", ErrMalformedSEI)
	}
	rbsp := unescape(nal[2:])
	hashed, seen := 0, 0
	for len(rbsp) > 0 && !trailingBits(rbsp) {
		var typ, size int
		var err error
		if typ, rbsp, err = seiValue(rbsp); err != nil {
			return 0, err
		}
		if size, rbsp, err = seiValue(rbsp); err != nil {
			return 0, err
		}
		if size > len(rbsp) {
			return 0, fmt.Errorf("%w: payload of %d bytes, %d left", ErrMalformedSEI, size, len(rbsp))
		}
		payload := rbsp[:size]
		rbsp = rbsp[size:]
		seen++
		if typ == seiUserDataRegistered && isHDR10Plus(payload) {
			d.HDR10Plus++
			continue
		}
		msg := make([]byte, 0, 6+len(payload))
		msg = append(msg, nal[0], nal[1], byte(typ>>24), byte(typ>>16), byte(typ>>8), byte(typ))
		msg = append(msg, payload...)
		writeTagged(h, 'S', msg)
		d.SEIMessages++
		hashed++
	}
	if len(rbsp) == 0 {
		return 0, fmt.Errorf("%w: no trailing bits", ErrMalformedSEI)
	}
	if seen == 0 {
		return 0, fmt.Errorf("%w: no SEI message", ErrMalformedSEI)
	}
	return hashed, nil
}

// seiValue reads a payloadType or payloadSize: a run of 0xFF bytes, each
// adding 255, ended by one byte below 0xFF.
func seiValue(b []byte) (int, []byte, error) {
	v := 0
	for i, c := range b {
		v += int(c)
		if c != 0xFF {
			return v, b[i+1:], nil
		}
		if v > maxNAL {
			break
		}
	}
	return 0, nil, fmt.Errorf("%w: truncated message header", ErrMalformedSEI)
}

// isHDR10Plus reports whether a T.35 payload is an HDR10+ message: country
// United States, provider Samsung, provider-oriented code 1, application 4.
func isHDR10Plus(p []byte) bool {
	return len(p) >= 6 &&
		p[0] == t35CountryUS &&
		int(p[1])<<8|int(p[2]) == t35ProviderSamsung &&
		int(p[3])<<8|int(p[4]) == t35ProviderOriented &&
		p[5] == hdr10PlusAppID
}

// trailingBits reports whether b is rbsp_trailing_bits: the stop bit in a
// 0x80 byte, then only zero bytes.
func trailingBits(b []byte) bool {
	if b[0] != 0x80 {
		return false
	}
	for _, c := range b[1:] {
		if c != 0 {
			return false
		}
	}
	return true
}

// unescape removes emulation-prevention bytes: the 0x03 after two zero bytes.
func unescape(b []byte) []byte {
	out := make([]byte, 0, len(b))
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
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

// writeTagged hashes one item with a kind tag, so a verbatim NAL unit and an
// SEI message can never hash alike.
func writeTagged(h hash.Hash, kind byte, b []byte) {
	h.Write([]byte{kind})
	writeUnit(h, b)
}
