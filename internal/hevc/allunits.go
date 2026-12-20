package hevc

import (
	"crypto/sha256"
	"errors"
	"io"
)

// ErrNoUnits means an Annex B stream held a start code but no NAL unit: there
// is nothing to prove equal, so the digest refuses it.
var ErrNoUnits = errors.New("the stream holds no NAL units")

// UnitKind is what the whole-stream digest needs to know about a NAL unit.
type UnitKind int

const (
	// Other units are hashed and end a block of parameter sets.
	Other UnitKind = iota
	// ParameterSet units are hashed unless they repeat, byte for byte, a set
	// already seen in the same unbroken block.
	ParameterSet
	// Delimiter units (access unit delimiters, filler) are hashed but do not
	// end a block of parameter sets, as in BaseLayer, where they are invisible.
	Delimiter
)

// KindOf classifies an HEVC NAL unit for AllUnits.
func KindOf(nal []byte) UnitKind {
	t := (nal[0] >> 1) & 0x3f
	switch {
	case t >= TypeVPS && t <= TypePPS:
		return ParameterSet
	case t == TypeAUD || t == TypeFiller:
		return Delimiter
	}
	return Other
}

// AllUnits reads an HEVC Annex B stream to the end and hashes every NAL unit
// of every layer, verbatim and in order: header and payload, SEI, access unit
// delimiters, parameter sets, Dolby Vision RPU and enhancement-layer units
// included. Only the Annex B framing (start codes, trailing zero bytes) is
// removed. This is the "every coded unit" digest of the stream-copy identity
// decision (docs/decisions/2026-12-07-stream-copy-mux-identity.md): two
// streams have equal digests only if they carry the same units.
//
// The one allowance is BaseLayer's: a parameter set that repeats, byte for
// byte, one already seen in the same unbroken block of parameter sets is
// left out, so the sets a bitstream filter writes in front of a key frame
// that already carries them are not a difference. A set with different
// content, a missing set or a set moved to another picture still is.
func AllUnits(r io.Reader) (Digest, error) {
	return HashAll(r, KindOf)
}

// HashAll is AllUnits for any codec whose Annex B stream Split can read:
// kind classifies the codec's NAL units. internal/avc uses it for H.264.
func HashAll(r io.Reader, kind func(nal []byte) UnitKind) (Digest, error) {
	var d Digest
	h := sha256.New()
	var block paramBlock
	err := Split(r, func(nal []byte) error {
		switch kind(nal) {
		case ParameterSet:
			if block.repeat(nal) {
				d.Repeats++
				return nil
			}
		case Delimiter:
			// hashed like any unit (Digest.Framing stays 0: it counts unhashed ones)
		default:
			block.reset()
		}
		d.Units++
		writeUnit(h, nal)
		return nil
	})
	if err == nil && d.Units == 0 {
		err = ErrNoUnits
	}
	d.Sum = h.Sum(nil)
	return d, err
}
