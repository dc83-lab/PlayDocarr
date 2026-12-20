package tools

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

// HDRStatic is a video track's colour description and HDR10 static metadata,
// read from the original's probe and its Matroska track header and
// validated, as the mkvmerge track options that write them into the copy's
// track header (Colour and MasteringMetadata elements). A converted raw HEVC
// stream carries only what its own VUI and SEI hold, so values the original
// keeps only in its track header would otherwise not reach the copy. Each
// field is the option's value or empty, which passes no option: an unknown
// code, a value neither source carries, two sources that disagree or an
// out-of-range number leave the copy without it and the verification
// decides. The zero value passes nothing. Only HDRStaticOf
// fills it, so every value is one it formatted itself.
type HDRStatic struct {
	matrix, colourRange, transfer, primaries string // ISO/IEC 23091-2 (H.273) codes
	maxCLL, maxFALL                          string // cd/m², integers
	chromaticity, white                      string // CIE 1931 x,y lists
	maxLuminance, minLuminance               string // cd/m²
}

// The ISO/IEC 23091-2 codes that Matroska's Colour element and mkvmerge's
// --colour-* options take, by the names ffprobe prints. ffprobe's
// "unknown", "reserved" and any name not listed here pass no option.
var (
	matrixCodes = map[string]int{
		"gbr": 0, "bt709": 1, "fcc": 4, "bt470bg": 5, "smpte170m": 6, "smpte240m": 7, "ycgco": 8,
		"bt2020nc": 9, "bt2020c": 10, "smpte2085": 11, "chroma-derived-nc": 12, "chroma-derived-c": 13, "ictcp": 14,
	}
	transferCodes = map[string]int{
		"bt709": 1, "gamma22": 4, "gamma28": 5, "smpte170m": 6, "smpte240m": 7, "linear": 8, "log100": 9,
		"log316": 10, "iec61966-2-4": 11, "bt1361e": 12, "iec61966-2-1": 13, "bt2020-10": 14, "bt2020-12": 15,
		"smpte2084": 16, "smpte428": 17, "arib-std-b67": 18,
	}
	primariesCodes = map[string]int{
		"bt709": 1, "bt470m": 4, "bt470bg": 5, "smpte170m": 6, "smpte240m": 7, "film": 8, "bt2020": 9,
		"smpte428": 10, "smpte431": 11, "smpte432": 12, "ebu3213": 22,
	}
	// Matroska ColourRange: 1 broadcast (limited) range, 2 full range.
	rangeCodes = map[string]int{"tv": 1, "pc": 2}
)

// Bounds a value must keep to be passed on. Content light levels are 16-bit
// in the HEVC SEI; luminance tops out at PQ's 10 000 cd/m².
var (
	ratOne       = big.NewRat(1, 1)
	ratPQPeak    = big.NewRat(10_000, 1)
	maxLightCode = 65_535
)

// The colour fields the mux passes and the HDR10 check compares, in that
// order: the four colour codes, the content light levels, the mastering
// display's chromaticities and its luminance range.
const (
	ColourMatrix = iota
	ColourRange
	ColourTransfer
	ColourPrimaries
	ColourMaxCLL
	ColourMaxFALL
	ColourRedX
	ColourRedY
	ColourGreenX
	ColourGreenY
	ColourBlueX
	ColourBlueY
	ColourWhiteX
	ColourWhiteY
	ColourMaxLuminance
	ColourMinLuminance
	NumColourFields
)

var colourFieldNames = [NumColourFields]string{
	"matrix", "range", "transfer", "primaries", "MaxCLL", "MaxFALL",
	"red x", "red y", "green x", "green y", "blue x", "blue y", "white point x", "white point y",
	"max luminance", "min luminance",
}

// ColourFieldName is field f's name in a check's detail.
func ColourFieldName(f int) string { return colourFieldNames[f] }

// Half a unit of the HEVC SEI coding: chromaticities are coded in steps of
// 0.00002, luminance in steps of 0.0001 cd/m². A container that stores them
// as floats may print a slightly different number for the same coded value;
// anything further apart is a different value. Codes and light levels are
// integers and compare exactly.
var (
	chromaTolerance = big.NewRat(1, 100_000)
	lumaTolerance   = big.NewRat(1, 20_000)
	exact           = new(big.Rat)
)

// ColourTolerance is how far apart two readings of field f may be and still
// be the same coded value.
func ColourTolerance(f int) *big.Rat {
	switch {
	case f >= ColourRedX && f <= ColourWhiteY:
		return chromaTolerance
	case f == ColourMaxLuminance || f == ColourMinLuminance:
		return lumaTolerance
	}
	return exact
}

// Within reports whether a and b are at most tol apart.
func Within(a, b, tol *big.Rat) bool {
	return new(big.Rat).Abs(new(big.Rat).Sub(a, b)).Cmp(tol) <= 0
}

// ColourValue is one field as each source gives it: Stream from ffprobe's
// view of the stream (a colour name's code, a side data entry's value),
// Header from the Matroska track header (HeaderColour). Each is the value's
// text, "" when that source does not carry it.
type ColourValue struct {
	Stream, Header string
}

// ColourValues is every colour field of one video track.
type ColourValues [NumColourFields]ColourValue

// headerUnspecified are Matroska's "unspecified" codes: they declare
// nothing, like an absent element.
var headerUnspecified = map[int]int64{ColourMatrix: 2, ColourRange: 0, ColourTransfer: 2, ColourPrimaries: 2}

// ColourValuesOf reads a video track's colour fields from ffprobe's view of
// it and from its track header. ffprobe's view misses what it cannot
// represent (a content light level without MaxFALL, a mastering block
// without chromaticities); the header holds each element on its own.
func ColourValuesOf(s Stream, h HeaderColour) ColourValues {
	var v ColourValues
	v[ColourMatrix].Stream = code(matrixCodes, s.ColorSpace)
	v[ColourRange].Stream = code(rangeCodes, s.ColorRange)
	v[ColourTransfer].Stream = code(transferCodes, s.ColorTransfer)
	v[ColourPrimaries].Stream = code(primariesCodes, s.ColorPrimaries)
	if cl, ok := s.ContentLight(); ok {
		v[ColourMaxCLL].Stream = strconv.Itoa(cl.MaxContent)
		v[ColourMaxFALL].Stream = strconv.Itoa(cl.MaxAverage)
	}
	if md, ok := s.MasteringDisplay(); ok {
		for i, x := range []string{md.RedX, md.RedY, md.GreenX, md.GreenY, md.BlueX, md.BlueY, md.WhitePointX, md.WhitePointY} {
			v[ColourRedX+i].Stream = x
		}
		v[ColourMaxLuminance].Stream = md.MaxLuminance
		v[ColourMinLuminance].Stream = md.MinLuminance
	}
	header := [NumColourFields]string{
		ColourMatrix: h.Matrix, ColourRange: h.Range, ColourTransfer: h.Transfer, ColourPrimaries: h.Primaries,
		ColourMaxCLL: h.MaxCLL, ColourMaxFALL: h.MaxFALL,
		ColourRedX: h.Chromaticity[0], ColourRedY: h.Chromaticity[1], ColourGreenX: h.Chromaticity[2],
		ColourGreenY: h.Chromaticity[3], ColourBlueX: h.Chromaticity[4], ColourBlueY: h.Chromaticity[5],
		ColourWhiteX: h.White[0], ColourWhiteY: h.White[1],
		ColourMaxLuminance: h.MaxLuminance, ColourMinLuminance: h.MinLuminance,
	}
	for f, x := range header {
		if u, ok := headerUnspecified[f]; ok {
			if r, ok := rat(x); ok && r.Cmp(big.NewRat(u, 1)) == 0 {
				x = ""
			}
		}
		v[f].Header = x
	}
	return v
}

// ColourReading is one field's single value.
type ColourReading struct {
	Value   *big.Rat // nil when the field is not carried or Problem is set
	Problem string   // why the field, though carried, has no single value
}

// Carried reports whether either source carries the field.
func (c ColourReading) Carried() bool { return c.Value != nil || c.Problem != "" }

// Text is Value as the mux options and a check's detail write it.
func (c ColourReading) Text() string {
	if c.Value == nil {
		return ""
	}
	return decimal(c.Value)
}

// Read gives field f's one value: the header's where both sources carry it
// and agree within ColourTolerance, the one source's where only one does. A
// value that does not read as a number (an integer for codes and light
// levels), or two sources that disagree, give a Problem naming the values.
func (v ColourValues) Read(f int) ColourReading {
	s, sBad := readColour(f, v[f].Stream)
	h, hBad := readColour(f, v[f].Header)
	switch {
	case sBad:
		return ColourReading{Problem: fmt.Sprintf("unreadable %q in the stream", v[f].Stream)}
	case hBad:
		return ColourReading{Problem: fmt.Sprintf("unreadable %q in the track header", v[f].Header)}
	case s != nil && h != nil:
		if !Within(s, h, ColourTolerance(f)) {
			return ColourReading{Problem: fmt.Sprintf("%s in the stream but %s in the track header", decimal(s), decimal(h))}
		}
		return ColourReading{Value: h}
	case h != nil:
		return ColourReading{Value: h}
	}
	return ColourReading{Value: s}
}

// readColour reads one source's text of field f: nil when it carries
// nothing, bad when it carries text that is not a value.
func readColour(f int, text string) (r *big.Rat, bad bool) {
	if text == "" {
		return nil, false
	}
	r, ok := rat(text)
	if !ok || (f <= ColourMaxFALL && !r.IsInt()) {
		return nil, true
	}
	return r, false
}

// The codes a value must be to be passed on: those of the names above, and
// for the range also Matroska's 3 (defined by the matrix and transfer).
var (
	matrixKnown    = known(matrixCodes)
	rangeKnown     = map[int64]bool{1: true, 2: true, 3: true}
	transferKnown  = known(transferCodes)
	primariesKnown = known(primariesCodes)
)

func known(codes map[string]int) map[int64]bool {
	out := make(map[int64]bool, len(codes))
	for _, c := range codes {
		out[int64(c)] = true
	}
	return out
}

// HDRStaticOf reads a video track's colour description and its mastering
// display and content light level values, from ffprobe's view of the stream
// (s) and from its Matroska track header (h), into the options the copy's
// mux passes. A field the two sources give differently is not passed: the
// check then refuses the copy, naming both values.
func HDRStaticOf(s Stream, h HeaderColour) HDRStatic {
	v := ColourValuesOf(s, h)
	val := func(f int) *big.Rat { return v.Read(f).Value }
	var o HDRStatic
	o.matrix = codeOption(val(ColourMatrix), matrixKnown)
	o.colourRange = codeOption(val(ColourRange), rangeKnown)
	o.transfer = codeOption(val(ColourTransfer), transferKnown)
	o.primaries = codeOption(val(ColourPrimaries), primariesKnown)
	o.maxCLL = lightLevel(val(ColourMaxCLL))
	o.maxFALL = lightLevel(val(ColourMaxFALL))
	o.chromaticity = chromaList(val(ColourRedX), val(ColourRedY), val(ColourGreenX), val(ColourGreenY),
		val(ColourBlueX), val(ColourBlueY))
	o.white = chromaList(val(ColourWhiteX), val(ColourWhiteY))
	if maxL := val(ColourMaxLuminance); maxL != nil && maxL.Sign() > 0 && maxL.Cmp(ratPQPeak) <= 0 {
		o.maxLuminance = decimal(maxL)
		// The minimum is only meaningful below a known maximum.
		if minL := val(ColourMinLuminance); minL != nil && minL.Sign() >= 0 && minL.Cmp(maxL) < 0 {
			o.minLuminance = decimal(minL)
		}
	}
	return o
}

func code(codes map[string]int, name string) string {
	if c, ok := codes[name]; ok {
		return strconv.Itoa(c)
	}
	return ""
}

// codeOption passes an integer code only when it is a known one.
func codeOption(r *big.Rat, ok map[int64]bool) string {
	if r == nil || !r.IsInt() || !r.Num().IsInt64() || !ok[r.Num().Int64()] {
		return ""
	}
	return r.Num().String()
}

func lightLevel(r *big.Rat) string {
	if r == nil || !r.IsInt() || r.Sign() < 0 || r.Cmp(big.NewRat(int64(maxLightCode), 1)) > 0 {
		return ""
	}
	return r.Num().String()
}

// chromaList joins chromaticity coordinates as decimals when every one is
// known and lies in [0, 1]; otherwise it returns "" and the option is not
// passed.
func chromaList(vals ...*big.Rat) string {
	out := make([]string, len(vals))
	for i, r := range vals {
		if r == nil || r.Sign() < 0 || r.Cmp(ratOne) > 0 {
			return ""
		}
		out[i] = decimal(r)
	}
	return strings.Join(out, ",")
}

// rat reads a rational ("34000/50000") or a decimal, as ffprobe and mkvmerge
// print them. An empty string, a zero denominator or an implausibly long
// value does not read.
func rat(s string) (*big.Rat, bool) {
	if s == "" || len(s) > 40 {
		return nil, false
	}
	return new(big.Rat).SetString(s)
}

// decimal writes r with six decimals, trailing zeros dropped. The HEVC SEI
// codes chromaticities in steps of 0.00002 and luminance in steps of 0.0001
// cd/m², so six decimals keep every coded value exactly.
func decimal(r *big.Rat) string {
	s := r.FloatString(6)
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}

// args returns the track options for track tid of the next input file, in a
// fixed order, one per known value.
func (h HDRStatic) args(tid string) []string {
	var out []string
	for _, o := range []struct{ opt, val string }{
		{"--colour-matrix-coefficients", h.matrix},
		{"--colour-range", h.colourRange},
		{"--colour-transfer-characteristics", h.transfer},
		{"--colour-primaries", h.primaries},
		{"--max-content-light", h.maxCLL},
		{"--max-frame-light", h.maxFALL},
		{"--chromaticity-coordinates", h.chromaticity},
		{"--white-colour-coordinates", h.white},
		{"--max-luminance", h.maxLuminance},
		{"--min-luminance", h.minLuminance},
	} {
		if o.val != "" {
			out = append(out, o.opt, tid+":"+o.val)
		}
	}
	return out
}
