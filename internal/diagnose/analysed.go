package diagnose

import (
	"strings"

	"github.com/dc83-lab/playdocarr/internal/dovi"
)

// FindingDVProfile7 is the finding whose remedy depends on file analysis.
const FindingDVProfile7 = "dv_profile_7"

// Kinds of file analysis: which question reading the file answers.
const (
	// AnalysisDVProfile7: whether the profile 7 enhancement layer is minimal
	// or full (dovi.Summary.P7ToP81Loss). A record stored before kinds were
	// kept is of this kind.
	AnalysisDVProfile7 = "dv_profile_7"
	// AnalysisHDR10Plus: whether the video stream carries HDR10+ dynamic
	// metadata messages at all, and how many.
	AnalysisHDR10Plus = "hdr10plus"
	// AnalysisRemux: whether the file's container and every stream can be
	// carried into Matroska by copy, as the remux fix's source rule decides
	// (ffprobe only; the file is not decoded).
	AnalysisRemux = "remux"
	// AnalysisAudio: whether a compatible audio track can be added beside the
	// file's streams and proved, as the added-track fix's source rule decides
	// (ffprobe only; the file is not decoded).
	AnalysisAudio = "audio"
	// AnalysisSubtitle: whether the file has an ASS/SSA track an SRT sidecar
	// may be made from, and under which name, as the sidecar fix's source rule
	// decides (ffprobe only; the file is not decoded, so the track's words are
	// checked only when the SRT is made).
	AnalysisSubtitle = "subtitle"
)

// Analysed is what a profile 7 analysis of one file found: a loss class from
// dovi.Summary.P7ToP81Loss and the sentence that explains it. The lookup
// given to ApplyAnalyses returns profile 7 analyses only.
type Analysed struct {
	Loss   string
	Reason string
}

// AnalysisKind is the kind of file analysis a result's fix depends on: a
// profile 7 finding, an HDR10+ finding whose fix is a copy without the
// HDR10+ metadata, a container finding whose fix is a remux to Matroska, an
// audio_codec finding whose fix is an added track, or a subtitle_burn_in
// finding whose fix is an SRT sidecar, whose remedy was not withdrawn or
// turned into advice by other evidence. "" when the result has no such
// finding.
func AnalysisKind(r Result) string {
	for _, f := range r.Findings {
		switch {
		case f.Code == FindingDVProfile7:
			switch f.Remedy {
			case RemedyNeedsCheck, RemedyLossless, RemedyLossy:
				return AnalysisDVProfile7
			}
		case f.Code == FindingHDRRangeType && f.Action == ActionHDR10PlusToHDR10 && f.Remedy == RemedyLossless:
			return AnalysisHDR10Plus
		case f.Code == FindingContainer && f.Action == ActionRemuxContainer && f.Remedy == RemedyLossless:
			return AnalysisRemux
		case f.Code == FindingAudioCodec && f.Action == ActionAddAudioTrack && f.Remedy == RemedyAdditive:
			return AnalysisAudio
		case f.Code == FindingSubtitleBurnIn && f.Action == ActionMakeSRTSidecar && f.Remedy == RemedyLossy:
			return AnalysisSubtitle
		}
	}
	return ""
}

// NeedsAnalysis reports whether a result has a finding that file analysis
// can settle (or has settled) before a fix: see AnalysisKind.
func NeedsAnalysis(r Result) bool { return AnalysisKind(r) != "" }

// FixFinding reports whether f is the finding a fix of this file removes: a
// profile 7 finding, an hdr_range_type finding for a plain HDR10+ file, or a
// container finding (the remux), an audio_codec finding (the added track) or
// a subtitle_burn_in finding (the SRT sidecar), whatever its remedy is now.
func FixFinding(f Finding, file File) bool {
	switch f.Code {
	case FindingDVProfile7, FindingContainer, FindingAudioCodec, FindingSubtitleBurnIn:
		return true
	case FindingHDRRangeType:
		return file.Video != nil && strings.EqualFold(file.Video.Range, "HDR10Plus")
	}
	return false
}

// ApplyAnalyses settles "fix depends on file analysis" with what file
// analysis found. lookup returns a file's valid analysis, if it has one. A
// minimal enhancement layer makes the fix lossless; a full one makes it lossy,
// which waits for approval; anything the analysis could not tell keeps the
// remedy and says that the analysis ran without an answer. Only findings still waiting for analysis change — a
// remedy withdrawn by observed playback stays withdrawn. Call Summarize after.
func ApplyAnalyses(results []Result, lookup func(File) (Analysed, bool)) {
	for i := range results {
		r := &results[i]
		for j := range r.Findings {
			f := &r.Findings[j]
			if f.Code != FindingDVProfile7 || f.Remedy != RemedyNeedsCheck {
				continue
			}
			a, ok := lookup(r.File)
			if !ok {
				continue
			}
			switch a.Loss {
			case dovi.LossNone:
				f.Remedy = RemedyLossless
				f.Explain = "File analysis: " + a.Reason + ". Converting to profile 8.1 keeps the picture and the dynamic metadata; nothing visible is lost."
			case dovi.LossPicture:
				f.Remedy = RemedyLossy
				f.Explain = "File analysis: " + a.Reason + ". Converting to profile 8.1 would drop that data, so it is done only with your approval."
			default:
				// The file was read and the question is still open: say so, or
				// the report keeps promising an analysis that already ran.
				f.Explain = "File analysis ran but could not decide: " + a.Reason + ". The fix stays unknown until the file changes or a later version can tell."
			}
		}
	}
}
