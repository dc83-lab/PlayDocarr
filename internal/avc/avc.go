// Package avc reads H.264 (AVC) Annex B byte streams (the raw stream ffmpeg
// writes with `-c copy -bsf:v h264_mp4toannexb -f h264`) for the stream-copy
// identity proof: a remux must carry every coded unit of the video stream
// unchanged (docs/decisions/2026-12-07-stream-copy-mux-identity.md). The
// Annex B split and the hashing are internal/hevc's; only the NAL header
// differs.
package avc

import (
	"io"

	"github.com/dc83-lab/playdocarr/internal/hevc"
)

// H.264 NAL unit types the digest treats specially (nal_unit_type, the low
// five bits of the one-byte header).
const (
	TypeSPS       = 7  // sequence parameter set
	TypePPS       = 8  // picture parameter set
	TypeAUD       = 9  // access unit delimiter
	TypeFiller    = 12 // filler data
	TypeSPSExt    = 13 // sequence parameter set extension
	TypeSubsetSPS = 15 // subset sequence parameter set (SVC, MVC)
)

// KindOf classifies an H.264 NAL unit for AllUnits.
func KindOf(nal []byte) hevc.UnitKind {
	switch nal[0] & 0x1f {
	case TypeSPS, TypePPS, TypeSPSExt, TypeSubsetSPS:
		return hevc.ParameterSet
	case TypeAUD, TypeFiller:
		return hevc.Delimiter
	}
	return hevc.Other
}

// AllUnits reads an H.264 Annex B stream to the end and hashes every NAL unit
// verbatim and in order (header and payload; SEI, delimiters and parameter
// sets included), with hevc.AllUnits's one allowance: a parameter set that
// repeats, byte for byte, one already seen in the same unbroken block of
// parameter sets is left out. A stream with no NAL unit is an error.
func AllUnits(r io.Reader) (hevc.Digest, error) {
	return hevc.HashAll(r, KindOf)
}
