// Package dovi reads what dovi_tool reports about a Dolby Vision stream.
// It runs nothing itself: the text comes from the tool, the meaning from here.
package dovi

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Layer says what the second (enhancement) video layer of a profile 7 file carries.
type Layer string

const (
	LayerNone Layer = ""    // not profile 7, or the tool did not say
	LayerMEL  Layer = "MEL" // minimal: carries no picture data; dropping it loses nothing
	LayerFEL  Layer = "FEL" // full: carries picture data; dropping it changes the picture
)

// Summary is the part of `dovi_tool info --summary` the doctor reasons from.
type Summary struct {
	Frames    int    `json:"frames"`
	Profile   int    `json:"profile"`
	Layer     Layer  `json:"layer,omitempty"`
	DMVersion string `json:"dm_version,omitempty"`
	Scenes    int    `json:"scenes,omitempty"`
}

var (
	reFrames  = regexp.MustCompile(`(?m)^\s*Frames:\s*(\d+)\s*$`)
	reProfile = regexp.MustCompile(`(?m)^\s*Profile:\s*(\d+)(?:\s*\((MEL|FEL)\))?\s*$`)
	reDM      = regexp.MustCompile(`(?m)^\s*DM version:\s*(.+?)\s*$`)
	reScenes  = regexp.MustCompile(`(?m)^\s*Scene/shot count:\s*(\d+)\s*$`)
)

// ParseSummary reads the tool's summary. A summary without a frame count or a
// profile is an error: a half-read answer must not become a verdict.
func ParseSummary(text string) (Summary, error) {
	var s Summary
	m := reFrames.FindStringSubmatch(text)
	p := reProfile.FindStringSubmatch(text)
	if m == nil || p == nil {
		return s, fmt.Errorf("dovi: summary has no frame count or profile")
	}
	s.Frames, _ = strconv.Atoi(m[1])
	s.Profile, _ = strconv.Atoi(p[1])
	s.Layer = Layer(p[2])
	if d := reDM.FindStringSubmatch(text); d != nil {
		s.DMVersion = strings.TrimSpace(d[1])
	}
	if c := reScenes.FindStringSubmatch(text); c != nil {
		s.Scenes, _ = strconv.Atoi(c[1])
	}
	if s.Frames <= 0 {
		return s, fmt.Errorf("dovi: summary reports no frames")
	}
	return s, nil
}

// Loss classes for turning profile 7 into profile 8.1 (keep the base layer and
// the dynamic metadata, drop the enhancement layer).
const (
	LossNone    = "lossless"       // nothing the picture depends on is removed
	LossPicture = "lossy"          // picture data is removed; needs the owner's explicit approval
	LossUnknown = "needs_analysis" // cannot be told from what is known
)

// P7ToP81Loss says what converting this stream to profile 8.1 would cost.
// A full enhancement layer is always reported as lossy: telling a "simple"
// one (identical picture after the drop) from a complex one needs a deeper
// analysis that this version does not have, and guessing is not allowed.
func (s Summary) P7ToP81Loss() (class, why string) {
	switch {
	case s.Profile != 7:
		return LossUnknown, fmt.Sprintf("the stream is profile %d, not 7", s.Profile)
	case s.Layer == LayerMEL:
		return LossNone, "the enhancement layer is minimal (MEL): it carries no picture data"
	case s.Layer == LayerFEL:
		return LossPicture, "the enhancement layer is full (FEL): it carries picture data that profile 8.1 cannot keep"
	}
	return LossUnknown, "the tool did not say whether the enhancement layer is minimal or full"
}
