package diagnose

import (
	"slices"
	"sort"
	"strings"
	"time"
)

// What a verdict rests on.
const (
	GroundObserved = "observed" // the server recorded how the file was delivered
	GroundForecast = "forecast" // the server's answer, asked with the app's own device report
	GroundRules    = "rules"    // the device profile alone
)

// Where the device profile behind a verdict came from.
const (
	ProfileClientReport = "client-report" // the app's own device report
	ProfileCatalogue    = "catalogue"     // a device profile of the catalogue
)

// Evidence says in one place what a verdict rests on, for every display.
type Evidence struct {
	Ground string `json:"ground"`
	// ProfileOrigin and ProfileDate describe the device profile behind a
	// forecast or a rules verdict; observed playback needs none. The date is
	// empty when the profile does not carry one.
	ProfileOrigin string `json:"profile_origin,omitempty"`
	ProfileDate   string `json:"profile_date,omitempty"`
	// Checked is the date of the playback or of the server's answer.
	Checked string `json:"checked,omitempty"`
	// Reasons are the server's reasons for not playing the file directly, in
	// plain words.
	Reasons []string `json:"reasons,omitempty"`
	// HDR is what a transcode does to the file's HDR: HDRKept, HDRSDR or
	// HDRUnknown. Empty when nothing is transcoded, there is no HDR to lose,
	// or no forecast speaks.
	HDR string `json:"hdr,omitempty"`
}

// ExplainEvidence fills in the Evidence of every result. Call it after the
// Apply steps, with the forecasts and observations they were given.
func ExplainEvidence(results []Result, prof Profile, fc []Forecast, obs []Observation) {
	byFC, byObs := forecastsByFile(fc), map[string][]Observation{}
	for _, o := range obs {
		k := o.ItemID + "/" + o.SourceID
		byObs[k] = append(byObs[k], o)
	}
	for i := range results {
		r := &results[i]
		k := r.File.ItemID + "/" + r.File.SourceID
		r.Evidence = explain(r.File, prof, byFC[fileKeyOf(r.File)], byObs[k])
	}
}

func explain(file File, prof Profile, fc []Forecast, obs []Observation) *Evidence {
	e := &Evidence{Ground: GroundRules, ProfileOrigin: ProfileCatalogue, ProfileDate: prof.CheckedOn}
	seen := newestVersion(obs)
	switch {
	case len(seen) > 0:
		on := seen[0]
		if _, bySub := SubtitleExplained(file, seen); len(bySub) > 0 {
			on = bySub[0] // the playback the verdict rests on (ApplyObservations)
		}
		e = &Evidence{Ground: GroundObserved, Checked: dateOf(on.LastSeen)}
		// Beside a direct playback every conversion is part of why the verdict
		// is what it is; without one, what the server said last is.
		direct := slices.ContainsFunc(seen, Observation.direct)
		if !direct {
			seen = NewestPerMethod(seen)
		}
		for _, o := range seen {
			if !o.direct() {
				e.addReasons(o.Reasons)
			}
		}
		if !direct {
			e.HDR = hdrOf(file, fc)
		}
	case len(fc) > 0:
		newest := fc[0]
		for _, f := range fc {
			if f.Checked.After(newest.Checked) {
				newest = f
			}
			if !f.DirectPlay {
				e.addReasons(f.Reasons)
			}
		}
		e.Ground, e.ProfileOrigin = GroundForecast, ProfileClientReport
		e.ProfileDate, e.Checked = date(newest.Reported), date(newest.Checked)
		e.HDR = hdrOf(file, fc)
	}
	return e
}

// newestVersion is every observation made with the app version seen last,
// newest first: an older app's behaviour is stale knowledge. Over several
// players it is the file-wide view a report's verdict and evidence line take;
// the single-cause rule applies it per player (newestPerPlayer).
func newestVersion(obs []Observation) []Observation {
	list := slices.Clone(obs)
	sort.SliceStable(list, func(a, b int) bool { return list[a].LastSeen.After(list[b].LastSeen) })
	var out []Observation
	for _, o := range list {
		if o.ClientVersion == list[0].ClientVersion {
			out = append(out, o)
		}
	}
	return out
}

func (e *Evidence) addReasons(codes []string) {
	for _, c := range codes {
		if w := plainReason(c); !slices.Contains(e.Reasons, w) {
			e.Reasons = append(e.Reasons, w)
		}
	}
}

// hdrOf is what the transcodes among these answers do to the file's HDR;
// players that differ make it unknown.
func hdrOf(file File, fc []Forecast) string {
	if !hasHDR(file) {
		return ""
	}
	out := ""
	for _, f := range fc {
		switch {
		case f.DirectPlay || f.DirectStream:
		case out == "":
			out = f.HDROutcome
		case out != f.HDROutcome:
			out = HDRUnknown
		}
	}
	return out
}

func hasHDR(file File) bool {
	v := file.Video
	return v != nil && (v.DVProfile != 0 || (v.Range != "" && !strings.EqualFold(v.Range, "SDR")))
}

func date(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return dateOf(t)
}

// Words is the evidence as one short line a person reads.
func (e *Evidence) Words() string {
	if e == nil {
		return ""
	}
	on := func(s, date string) string {
		if date == "" {
			return s
		}
		return s + ", " + date
	}
	var s string
	switch e.Ground {
	case GroundObserved:
		s = on("observed playback", e.Checked)
	case GroundForecast:
		s = on("forecast", e.Checked) + " (" + on("the app's own device report", e.ProfileDate) + ")"
	default:
		s = "general rules (" + on("catalogue profile", e.ProfileDate) + ")"
	}
	if len(e.Reasons) > 0 {
		s += " — " + strings.Join(e.Reasons, ", ")
	}
	switch e.HDR {
	case HDRKept:
		s += "; HDR is kept"
	case HDRSDR:
		s += "; HDR drops to SDR"
	case HDRUnknown:
		s += "; HDR outcome not known"
	}
	return s
}
