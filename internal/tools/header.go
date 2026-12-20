package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// identifyLimit bounds the JSON read from mkvmerge --identify: a film with
// dozens of styled subtitle tracks carries their headers in it.
const identifyLimit = 4 << 20

// VideoDefaultDuration reads the default duration of a Matroska file's first
// video track (attachments such as cover images are not tracks), in
// nanoseconds; 0 means the track declares none. Players derive the frame
// rate they announce, and switch the display to, from this header field.
func (s *Set) VideoDefaultDuration(ctx context.Context, mediaPath string) (int64, error) {
	if s == nil || s.MKVMergePath == "" {
		return 0, fmt.Errorf("%s: %w", MKVMerge, ErrToolMissing)
	}
	if err := absRegular(mediaPath); err != nil {
		return 0, err
	}
	out, err := s.outputLimit(ctx, MKVMerge, s.MKVMergePath, mkvmergeIdentifyArgs(mediaPath), identifyLimit)
	if err != nil {
		return 0, err
	}
	return parseVideoDefaultDuration(out)
}

func parseVideoDefaultDuration(out string) (int64, error) {
	var id struct {
		Tracks []struct {
			Type       string `json:"type"`
			Properties struct {
				DefaultDuration int64 `json:"default_duration"`
			} `json:"properties"`
		} `json:"tracks"`
	}
	if err := json.Unmarshal([]byte(out), &id); err != nil {
		return 0, &ToolError{Tool: MKVMerge, Err: fmt.Errorf("unreadable identification: %w", err)}
	}
	for _, t := range id.Tracks {
		if t.Type == "video" {
			if t.Properties.DefaultDuration < 0 {
				return 0, &ToolError{Tool: MKVMerge, Err: fmt.Errorf("negative default duration %d", t.Properties.DefaultDuration)}
			}
			return t.Properties.DefaultDuration, nil
		}
	}
	return 0, &ToolError{Tool: MKVMerge, Err: fmt.Errorf("no video track")}
}

// HeaderColour is the colour description and HDR10 static metadata a
// Matroska file's first video track header holds (its Colour and
// MasteringMetadata elements), as mkvmerge --identify reports them. Each
// field is the number's text as mkvmerge printed it, "" when the header lacks
// the element. Chromaticity is red x, red y, green x, green y, blue x, blue y;
// White is the white point's x, y. mkvmerge prints a group when any one of
// its values is set and fills the rest with 0; a list that does not split
// into its count of values, or holds a 0, keeps its whole text in the first
// slot, so the field counts as carried and reads as unreadable (no mux
// option; the check refuses). Nothing here is validated:
// ColourValuesOf reads, and the mux and the check judge.
type HeaderColour struct {
	Matrix, Range, Transfer, Primaries string // ISO/IEC 23091-2 codes (Range: Matroska ColourRange)
	MaxCLL, MaxFALL                    string // cd/m²
	Chromaticity                       [6]string
	White                              [2]string
	MaxLuminance, MinLuminance         string // cd/m²
}

// VideoHeaderColour reads the colour values of a Matroska file's first
// video track header (mkvmerge --identify). A file without them returns the
// zero value.
func (s *Set) VideoHeaderColour(ctx context.Context, mediaPath string) (HeaderColour, error) {
	if s == nil || s.MKVMergePath == "" {
		return HeaderColour{}, fmt.Errorf("%s: %w", MKVMerge, ErrToolMissing)
	}
	if err := absRegular(mediaPath); err != nil {
		return HeaderColour{}, err
	}
	out, err := s.outputLimit(ctx, MKVMerge, s.MKVMergePath, mkvmergeIdentifyArgs(mediaPath), identifyLimit)
	if err != nil {
		return HeaderColour{}, err
	}
	return parseVideoHeaderColour(out)
}

// The mkvmerge identification properties of a video track's colour
// elements. mkvmerge reports a property only when the header carries it.
const (
	propMatrix       = "color_matrix_coefficients"
	propRange        = "color_range"
	propTransfer     = "color_transfer_characteristics"
	propPrimaries    = "color_primaries"
	propMaxCLL       = "max_content_light"
	propMaxFALL      = "max_frame_light"
	propChromaticity = "chromaticity_coordinates"
	propWhite        = "white_color_coordinates"
	propMaxLuminance = "max_luminance"
	propMinLuminance = "min_luminance"
)

func parseVideoHeaderColour(out string) (HeaderColour, error) {
	var id struct {
		Tracks []struct {
			Type       string                     `json:"type"`
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"tracks"`
	}
	if err := json.Unmarshal([]byte(out), &id); err != nil {
		return HeaderColour{}, &ToolError{Tool: MKVMerge, Err: fmt.Errorf("unreadable identification: %w", err)}
	}
	for _, t := range id.Tracks {
		if t.Type != "video" {
			continue
		}
		p := t.Properties
		var h HeaderColour
		h.Matrix = propText(p[propMatrix])
		h.Range = propText(p[propRange])
		h.Transfer = propText(p[propTransfer])
		h.Primaries = propText(p[propPrimaries])
		h.MaxCLL = propText(p[propMaxCLL])
		h.MaxFALL = propText(p[propMaxFALL])
		propList(h.Chromaticity[:], p[propChromaticity])
		propList(h.White[:], p[propWhite])
		h.MaxLuminance = propText(p[propMaxLuminance])
		h.MinLuminance = propText(p[propMinLuminance])
		return h, nil
	}
	return HeaderColour{}, &ToolError{Tool: MKVMerge, Err: fmt.Errorf("no video track")}
}

// propText is a property's value as text: a JSON string's content, any
// other JSON value as written (a number's digits), "" when absent or null.
func propText(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return strings.TrimSpace(str)
	}
	return s
}

// propList fills dst from a list property: a comma-separated string or a
// JSON array of numbers or strings. A list of another length keeps its whole
// text in dst[0].
func propList(dst []string, raw json.RawMessage) {
	whole := propText(raw)
	if whole == "" {
		return
	}
	var parts []string
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil {
		for _, a := range arr {
			parts = append(parts, propText(a))
		}
	} else {
		for _, v := range strings.Split(whole, ",") {
			parts = append(parts, strings.TrimSpace(v))
		}
	}
	// mkvmerge (MKVToolNix 103) prints the group when any one value is set
	// and fills the missing ones with 0: a slot that reads exactly 0 is a
	// missing value, never a real coordinate, so the group is incomplete.
	if len(parts) != len(dst) || slices.ContainsFunc(parts, func(p string) bool {
		if p == "" {
			return true
		}
		f, err := strconv.ParseFloat(p, 64)
		return err == nil && f == 0
	}) {
		dst[0] = whole
		return
	}
	copy(dst, parts)
}

// setVideoDefaultDuration rewrites the first video track's default duration
// of a file the caller owns, in place (ns 0 removes the field).
func (s *Set) setVideoDefaultDuration(ctx context.Context, mediaPath string, ns int64) error {
	if s == nil || s.MKVPropEditPath == "" {
		return fmt.Errorf("%s: %w", MKVPropEdit, ErrToolMissing)
	}
	if ns < 0 {
		return fmt.Errorf("default duration %d is negative", ns)
	}
	if err := absRegular(mediaPath); err != nil {
		return err
	}
	_, err := s.output(ctx, MKVPropEdit, s.MKVPropEditPath, mkvpropeditDefaultDurationArgs(mediaPath, ns))
	return err
}
