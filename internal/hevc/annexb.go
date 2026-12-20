// Package hevc reads HEVC Annex B byte streams (the raw stream ffmpeg writes
// with `-c:v copy -bsf:v hevc_mp4toannexb -f hevc`). It exists for two proofs:
// a Dolby Vision profile 7 MEL → 8.1 conversion must leave the base layer bit
// for bit as it was (BaseLayer: only the metadata (RPU) and enhancement-layer
// NAL units may change or go), and an HDR10+ → HDR10 copy may drop the HDR10+
// dynamic metadata messages and nothing else (WithoutHDR10Plus). Everything
// else must hash the same, in the same order.
package hevc

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
)

// NAL unit types that a profile 7 → 8.1 conversion is allowed to touch.
const (
	TypeVPS    = 32 // video parameter set
	TypePPS    = 34 // picture parameter set (SPS is 33, between them)
	TypeAUD    = 35 // access unit delimiter: framing, no picture data
	TypeFiller = 38 // filler data: padding, no picture data
	TypeRPU    = 62 // UNSPEC62: Dolby Vision RPU
	TypeEL     = 63 // UNSPEC63: Dolby Vision enhancement layer
)

// Layer is what a NAL unit carries, as far as the proof is concerned.
type Layer int

const (
	Base    Layer = iota // everything a profile 8.1 decoder needs
	Vision               // RPU or enhancement layer
	Framing              // delimiters and filler, which tools add or drop freely
)

// LayerOf classifies a NAL unit by its header. The enhancement layer of a
// dual-layer stream is carried inside type 63 units; an EL NAL with
// nuh_layer_id > 0 is counted as Vision too, so either packing passes.
// dovi_tool adds an access unit delimiter before every picture it rewrites
// (measured 2026-11-21), so delimiters and filler are left out of the proof.
func LayerOf(nal []byte) Layer {
	if len(nal) < 2 {
		return Base
	}
	t := (nal[0] >> 1) & 0x3f
	layerID := (nal[0]&1)<<5 | nal[1]>>3
	switch {
	case t == TypeRPU || t == TypeEL || layerID > 0:
		return Vision
	case t == TypeAUD || t == TypeFiller:
		return Framing
	}
	return Base
}

// Digest summarises the NAL units of one stream that the function filling it
// hashes: the base layer (BaseLayer), every unit but HDR10+ messages,
// delimiters, filler and repeated parameter sets (WithoutHDR10Plus), or every
// unit of every layer (AllUnits, HashAll).
type Digest struct {
	Units   int64  // NAL units hashed
	Vision  int64  // RPU and EL units seen and not hashed (BaseLayer only)
	Framing int64  // delimiters and filler seen and not hashed (BaseLayer and WithoutHDR10Plus)
	Repeats int64  // parameter sets dropped as byte-identical repeats inside one block (not hashed)
	RPUs    int64  // RPU units alone (BaseLayer only)
	Sum     []byte // SHA-256 over every hashed unit, each prefixed by its length

	// Set by WithoutHDR10Plus only.
	SEIMessages int64 // prefix SEI messages hashed one by one
	HDR10Plus   int64 // HDR10+ messages seen (not hashed)
}

// Equal reports whether two digests, filled by the same function, hashed the
// same units.
func (d Digest) Equal(o Digest) bool {
	return d.Units == o.Units && string(d.Sum) == string(o.Sum)
}

// ErrNotAnnexB means the input did not start with a start code.
var ErrNotAnnexB = errors.New("hevc: input is not an Annex B stream")

// BaseLayer reads an Annex B stream to the end and hashes its base layer.
// Memory stays bounded by the largest NAL unit, which is capped at maxNAL.
//
// A parameter set (VPS, SPS, PPS) that repeats, byte for byte, one already
// seen in the same unbroken block of parameter sets is a no-op for a decoder
// and is left out: Matroska keeps the sets in CodecPrivate, and ffmpeg's
// hevc_mp4toannexb writes them in front of key frames that already carry
// their own in-band copy (measured 2026-11-21 on a real film: the copy
// showed `VPS SPS PPS VPS SPS PPS` where the original had `VPS SPS PPS`).
// Only a repeat inside one block is dropped: a set missing, moved to
// another picture or changed in content still changes the digest.
func BaseLayer(r io.Reader) (Digest, error) {
	var d Digest
	h := sha256.New()
	var block paramBlock
	err := Split(r, func(nal []byte) error {
		layer := LayerOf(nal)
		if layer == Framing {
			d.Framing++
			return nil
		}
		if layer == Base && isParameterSet(nal) {
			if block.repeat(nal) {
				d.Repeats++
				return nil
			}
			d.Units++
			writeUnit(h, nal)
			return nil
		}
		block.reset()
		if layer == Vision {
			d.Vision++
			if (nal[0]>>1)&0x3f == TypeRPU {
				d.RPUs++
			}
			return nil
		}
		d.Units++
		writeUnit(h, nal)
		return nil
	})
	d.Sum = h.Sum(nil)
	return d, err
}

// paramBlock holds the parameter sets of the current unbroken block, so a
// byte-identical repeat inside the block can be recognised and left out.
type paramBlock struct{ sets [][]byte }

// repeat reports whether nal repeats a set already in the block; a new set is
// remembered.
func (b *paramBlock) repeat(nal []byte) bool {
	for _, seen := range b.sets {
		if bytes.Equal(seen, nal) {
			return true
		}
	}
	b.sets = append(b.sets, append([]byte(nil), nal...))
	return false
}

// reset ends the block: any later set is hashed again.
func (b *paramBlock) reset() { b.sets = b.sets[:0] }

func isParameterSet(nal []byte) bool {
	t := (nal[0] >> 1) & 0x3f
	return t >= TypeVPS && t <= TypePPS
}

func writeUnit(h hash.Hash, nal []byte) {
	n := uint64(len(nal))
	var l [8]byte
	for i := range l {
		l[i] = byte(n >> (56 - 8*i))
	}
	h.Write(l[:])
	h.Write(nal)
}

// maxNAL bounds one NAL unit. A UHD intra frame is a few MB; 64 MB means the
// stream is not what it claims to be.
const maxNAL = 64 << 20

// Split calls fn for every NAL unit of an Annex B stream, without the start
// code and without trailing zero bytes (which belong to the next start code
// or are trailing_zero_8bits). The slice is valid only during the call.
func Split(r io.Reader, fn func(nal []byte) error) error {
	br := bufio.NewReaderSize(r, 1<<20)
	if err := skipFirstStartCode(br); err != nil {
		return err
	}
	var unit []byte
	zeros := 0 // zero bytes seen and not yet appended
	flush := func() error {
		if len(unit) == 0 {
			return nil
		}
		err := fn(unit)
		unit = unit[:0]
		return err
	}
	for {
		b, err := br.ReadByte()
		if err == io.EOF {
			return flush()
		}
		if err != nil {
			return err
		}
		switch {
		case b == 0:
			zeros++
			continue
		case b == 1 && zeros >= 2:
			if err := flush(); err != nil {
				return err
			}
			zeros = 0
			continue
		}
		for ; zeros > 0; zeros-- {
			unit = append(unit, 0)
		}
		unit = append(unit, b)
		if len(unit) > maxNAL {
			return fmt.Errorf("hevc: a NAL unit is larger than %d bytes", maxNAL)
		}
	}
}

func skipFirstStartCode(br *bufio.Reader) error {
	zeros := 0
	for {
		b, err := br.ReadByte()
		if err == io.EOF {
			return ErrNotAnnexB
		}
		if err != nil {
			return err
		}
		switch {
		case b == 0:
			zeros++
		case b == 1 && zeros >= 2:
			return nil
		default:
			return ErrNotAnnexB
		}
	}
}
