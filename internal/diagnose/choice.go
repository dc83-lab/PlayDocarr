package diagnose

// Classes of a Route: what taking it does to the file.
const (
	RouteAdvice        = "advice"         // nothing is converted: a setting, another track, another player
	RouteLossless      = "lossless"       // a copy that keeps every sample
	RouteNeedsAnalysis = "needs_analysis" // lossless or lossy is known only after file analysis
	RouteLossy         = "lossy"          // a copy that loses what Loss says; only with approval
	RouteAdditive      = "additive"       // adds a compatible track, removes nothing
	RouteKeep          = "keep"           // leave the file as it is
	RouteNone          = "none"           // the file plays directly: nothing to do
)

// WordsKeep is what leaving a file that does not play directly as it is means.
const WordsKeep = "leave it as it is: the media server converts it while you watch, and nothing changes on disk"

// Words of the routes that rest on no finding.
const (
	wordsNone        = "nothing to do"
	wordsDegraded    = "nothing to do: it plays without conversion, and no conversion would add back what this device does not show"
	wordsKeepUnknown = "leave it as it is: nothing changes on disk until it is known whether it plays directly"
)

// Route is one way of dealing with a file: its class, the action and the
// finding it rests on (none for keep and none), what it does in plain words,
// and for a lossy route what exactly is lost.
type Route struct {
	Class   string `json:"class"`
	Action  string `json:"action,omitempty"`
	Finding string `json:"finding,omitempty"`
	Words   string `json:"words"`
	Loss    string `json:"loss,omitempty"`
}

// Choice is the route the server recommends for one file, the alternative
// for the same problem when there is one, and the codes of the findings that
// still stop direct play after the recommended route (each needs its own
// route; none is an alternative to another).
type Choice struct {
	Recommended Route    `json:"recommended"`
	Alternative *Route   `json:"alternative,omitempty"`
	Also        []string `json:"also,omitempty"`
}

// blocking are the finding codes that stop direct play on their own (the
// rules give them the verdict "will not direct play").
var blocking = map[string]bool{"container": true, "video_codec": true, FindingHDRRangeType: true,
	FindingDVRangeType: true, FindingDVProfile7: true, "dv_profile_5": true, "audio_default_track": true,
	"audio_codec": true, FindingSubtitleBurnIn: true}

// fixRoute is the route of a finding a fix of this file removes (FixFinding)
// whose remedy the doctor can carry out; ok false for any other finding.
func fixRoute(f Finding, file File) (Route, bool) {
	if !FixFinding(f, file) {
		return Route{}, false
	}
	rt := Route{Action: f.Action, Finding: f.Code, Words: f.Explain}
	switch f.Remedy {
	case RemedyLossless:
		rt.Class = RouteLossless
	case RemedyNeedsCheck:
		rt.Class = RouteNeedsAnalysis
	case RemedyLossy:
		rt.Class, rt.Loss = RouteLossy, f.Explain
	case RemedyAdditive:
		rt.Class = RouteAdditive
	default: // none, advice, report only: not a fix
		return Route{}, false
	}
	return rt, true
}

// keepRoute is leaving the file as it is, in words that fit its verdict.
func keepRoute(r Result) Route {
	if r.Verdict == Unknown {
		return Route{Class: RouteKeep, Words: wordsKeepUnknown}
	}
	return Route{Class: RouteKeep, Words: WordsKeep}
}

// Choose decides a file's recommended route and its alternative (decision in
// the E7 plan, docs/product-spec.md §2.5–§2.6):
//   - the file plays directly (or with reduced quality, without conversion):
//     nothing to do, no alternative;
//   - it has an advice finding: the advice, since nothing is converted; the
//     alternative is keep;
//   - it has a finding a fix removes (FixFinding) with a remedy the doctor can
//     carry out: that fix, classed by its remedy; the alternative is keep;
//   - otherwise keep, with no alternative.
//
// A finding has one remedy, so advice and a fix always rest on two different
// findings: two problems, never alternatives to each other. The fix's
// finding then stays in Also, with every other blocking finding the
// recommended route does not remove. A finding whose remedy is none or report
// only is never a route.
func Choose(r Result) Choice {
	switch r.Verdict {
	case DirectPlay:
		return Choice{Recommended: Route{Class: RouteNone, Words: wordsNone}}
	case Degraded:
		return Choice{Recommended: Route{Class: RouteNone, Words: wordsDegraded}}
	}
	var advice, fix *Route
	for _, f := range r.Findings {
		if advice == nil && f.Remedy == RemedyAdvice {
			advice = &Route{Class: RouteAdvice, Finding: f.Code, Words: f.Explain}
		}
		if fix == nil {
			if rt, ok := fixRoute(f, r.File); ok {
				fix = &rt
			}
		}
	}
	keep := keepRoute(r)
	switch {
	case advice != nil:
		return Choice{Recommended: *advice, Alternative: &keep, Also: also(r, advice.Finding)}
	case fix != nil:
		return Choice{Recommended: *fix, Alternative: &keep, Also: also(r, fix.Finding)}
	}
	return Choice{Recommended: keep}
}

// ChooseFix is the choice for a file whose fix a plan runs: that fix, keep as
// its alternative (the next route for the same problem), and in Also every
// other blocking finding — an advice finding among them, which is another
// problem, not an alternative to the fix. Choose(r) when the file has no
// finding a fix of this version removes.
func ChooseFix(r Result) Choice {
	if r.Verdict == DirectPlay || r.Verdict == Degraded {
		return Choose(r)
	}
	for _, f := range r.Findings {
		if rt, ok := fixRoute(f, r.File); ok {
			keep := keepRoute(r)
			return Choice{Recommended: rt, Alternative: &keep, Also: also(r, rt.Finding)}
		}
	}
	return Choose(r)
}

// also lists the codes of r's blocking findings other than the one the route
// taken (on finding code) removes, each once, in report order.
func also(r Result, code string) []string {
	var out []string
	seen := map[string]bool{code: true}
	for _, f := range r.Findings {
		if (blocking[f.Code] || f.Code == FindingPlayerBitrateCap) && f.Remedy != RemedyNone && !seen[f.Code] {
			seen[f.Code] = true
			out = append(out, f.Code)
		}
	}
	return out
}
