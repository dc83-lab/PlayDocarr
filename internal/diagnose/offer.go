package diagnose

// explainRemuxBefore is the container finding's explanation in every report
// made before the remux existed. Such a finding carries the same remedy and
// action as a remux this version offers, but no rule ever checked that the
// container was the file's only stop, so it is never one (OfferFixes). The
// text is history: it must not change.
const explainRemuxBefore = "The streams can be moved into another container without re-encoding."

// Explanations of a container finding the remux will not act on now.
const (
	// ExplainRemuxOldReport: the report was made before this version.
	ExplainRemuxOldReport = "This report was made before this version could remux a file, so it does not say whether " +
		"moving the streams into another container alone would help; make a new report to find out. Nothing will be changed."
	// ExplainRemuxOff: the remux is switched off on this server.
	ExplainRemuxOff = "Moving every stream unchanged into a Matroska (.mkv) file may let this device play it directly, " +
		"but the remux to MKV is switched off on this server (PLAYDOCARR_REMUX_FIX=off); this version reports it and changes nothing."
)

// ExplainHDR10PlusOff is an HDR10+ finding whose fix cannot run on this
// server now. Why (switched off, or hdr10plus_tool missing) is the fix
// queue's reason for the remedy being off, given with every refusal.
const ExplainHDR10PlusOff = "Removing the HDR10+ dynamic metadata would leave HDR10, which this device plays directly, " +
	"but that fix cannot run on this server now; this version reports it and changes nothing."

// ExplainRemuxRefused is a container finding whose file analysis found the
// file cannot be remuxed provably, and why.
func ExplainRemuxRefused(why string) string {
	return "File analysis found that this file cannot be remuxed provably: " + why +
		". This version reports it and changes nothing."
}

// Gate is one fix a report may offer, as it holds on this server now, not
// when the report was made. A finding offers the fix when its Code, Action
// and Remedy match; OfferFixes makes it report only when its explanation is
// Before (a report made before this version, whose rules never settled it;
// "" when there is no such history), when On is false (the fix cannot run
// here: switched off, or a tool only it needs is missing), or when Refusal
// or RefusalOf answers (a current analysis of the file refused it). RefusalOf
// is Refusal for a fix whose answer depends on the finding too. Either may be
// nil.
type Gate struct {
	Code, Action, Remedy string
	On                   bool
	Before               string
	// ExplainBefore and ExplainOff are the report-only explanations of the
	// first two reasons; ExplainRefused words a refusal.
	ExplainBefore, ExplainOff string
	Refusal                   func(File) string
	RefusalOf                 func(File, Finding) string
	ExplainRefused            func(string) string
}

// refusal is what a current analysis says against the fix of f; "" nothing.
func (g Gate) refusal(file File, f Finding) string {
	if g.RefusalOf != nil {
		return g.RefusalOf(file, f)
	}
	if g.Refusal != nil {
		return g.Refusal(file)
	}
	return ""
}

// RemuxGate is the remux's entry: a container finding that offers the remux
// (remedy lossless, action ActionRemuxContainer) stays only while the remux
// is on, the finding was made by this version's rules (settleRemux: the
// container is the file's only stop and the profile lists Matroska) and no
// current analysis refused the file.
func RemuxGate(on bool, refusal func(File) string) Gate {
	return Gate{Code: FindingContainer, Action: ActionRemuxContainer, Remedy: RemedyLossless, On: on,
		Before: explainRemuxBefore, ExplainBefore: ExplainRemuxOldReport, ExplainOff: ExplainRemuxOff,
		Refusal: refusal, ExplainRefused: ExplainRemuxRefused}
}

// HDR10PlusGate is the HDR10+ to HDR10 fix's entry: offered only while it
// can run. Only the switch and its tool are gated here; an analysis that
// found no HDR10+ messages is refused when a fix is asked for, as before.
func HDR10PlusGate(on bool) Gate {
	return Gate{Code: FindingHDRRangeType, Action: ActionHDR10PlusToHDR10, Remedy: RemedyLossless, On: on,
		ExplainOff: ExplainHDR10PlusOff}
}

// RemuxNow is what holds for the remux on this server now: On is its
// switch, Refusal what a current remux analysis of the file refused.
type RemuxNow struct {
	On      bool
	Refusal func(File) string
}

// OfferRemux is OfferFixes with the remux's gate alone.
func OfferRemux(results []Result, now RemuxNow) {
	OfferFixes(results, []Gate{RemuxGate(now.On, now.Refusal)})
}

// OfferFixes settles every finding that offers one of the gates' fixes
// against what holds now: a finding of a gate becomes report only and says
// why — first reason wins: made before this version, the fix is off, a
// current analysis refused it — so nothing that reads the result
// (AnalysisKind, FixFinding's remedy, Choose, plans, the web page, the
// command line and agents) offers or waits for a fix it will not run. A
// finding no gate names is never touched. The one gate every reader of a
// stored report goes through; call Summarize after it.
func OfferFixes(results []Result, gates []Gate) {
	for i := range results {
		r := &results[i]
		for j := range r.Findings {
			f := &r.Findings[j]
			for _, g := range gates {
				if f.Code != g.Code || f.Action != g.Action || f.Remedy != g.Remedy {
					continue
				}
				why := ""
				switch {
				case g.Before != "" && f.Explain == g.Before:
					why = g.ExplainBefore
				case !g.On:
					why = g.ExplainOff
				default:
					if x := g.refusal(r.File, *f); x != "" {
						why = x
						if g.ExplainRefused != nil {
							why = g.ExplainRefused(x)
						}
					}
				}
				if why != "" {
					f.Remedy, f.Action, f.Explain = RemedyReportOnly, "", why
				}
				break
			}
		}
	}
}
