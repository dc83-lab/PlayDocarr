// Package work holds the settings that bound conversion work (spec §3.3):
// the time window, blackout periods, the nightly rewrite limit, the space
// reserves and the consents. It is pure logic: Open says whether conversion
// work may run at a given moment and when it next may. File analysis is not
// bound to the window; it follows only the idle rule.
//
// Times are wall-clock "HH:MM" in the location of the time passed to Open
// (the server's local time in production), so a window keeps its meaning
// across daylight-saving changes: 01:00–07:00 is from one o'clock to seven
// o'clock on the clock on the wall, however many hours that is that night.
package work

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Defaults of the decided design (spec §3.3).
const (
	DefaultWindowStart       = "01:00"
	DefaultWindowEnd         = "07:00"
	DefaultNightlyLimitBytes = 500_000_000_000 // 500 GB: about 12 films of 40 GB
	DefaultScratchReserve    = 1.75            // measured peak: 79 GB of scratch for a 46 GB film
	DefaultLibraryFloorBytes = 50_000_000_000  // 50 GB left on the library disk
	MaxBlackouts             = 32
	MaxConsentNoteBytes      = 200
	maxScratchReserve        = 10.0
	minutesPerDay            = 24 * 60
	searchDays               = 8 // a week plus the day a crossing period started on
	searchMinutes            = searchDays * minutesPerDay
	dayList                  = "mon, tue, wed, thu, fri, sat, sun"
)

// Weekdays are the names a blackout period may list, Monday first.
var Weekdays = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

var dayOf = map[string]time.Weekday{
	"mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday, "thu": time.Thursday,
	"fri": time.Friday, "sat": time.Saturday, "sun": time.Sunday,
}

// Blackout is a period in which no conversion runs, for example a backup or
// a parity check. Days empty = every day. A period that crosses midnight
// belongs to the day it starts on: {sat, 23:00, 02:00} is Saturday night
// into Sunday morning.
type Blackout struct {
	Days  []string `json:"days"`
	Start string   `json:"start"`
	End   string   `json:"end"`
}

// Consent is the one-time consent to lossless fixes (spec §3.3). At is when
// it was granted; zero while it is not.
type Consent struct {
	Granted bool       `json:"granted"`
	At      *time.Time `json:"at"`
	Note    string     `json:"note"`
}

// Settings bound conversion work.
type Settings struct {
	WindowStart string     `json:"window_start"`
	WindowEnd   string     `json:"window_end"`
	Blackouts   []Blackout `json:"blackouts"`
	// NightlyLimitBytes bounds the bytes rewritten in one window.
	NightlyLimitBytes int64 `json:"nightly_rewrite_limit_bytes"`
	// ScratchReserve: free scratch space needed, as a multiple of the file size.
	ScratchReserve float64 `json:"scratch_reserve_factor"`
	// LibraryFloorBytes: free space that must remain on the library disk.
	LibraryFloorBytes int64   `json:"library_free_floor_bytes"`
	LosslessConsent   Consent `json:"lossless_consent"`
	// AgentMayApproveLossy: an AI agent may approve a lossy fix. Off by
	// design (§2.12); only a person can turn it on.
	AgentMayApproveLossy bool `json:"agent_may_approve_lossy"`
	// AgentMayUndo: an AI agent may undo one fix at a time
	// (docs/decisions/2026-11-22-agent-undo.md). On by default: an undo costs
	// a re-run, not data. Only a person can change it; no agent may ever undo
	// a whole library.
	AgentMayUndo bool `json:"agent_may_undo"`
}

// Defaults: the night window, no blackout, no consent given, an agent may
// undo one fix.
func Defaults() Settings {
	return Settings{
		WindowStart: DefaultWindowStart, WindowEnd: DefaultWindowEnd, Blackouts: []Blackout{},
		NightlyLimitBytes: DefaultNightlyLimitBytes, ScratchReserve: DefaultScratchReserve,
		LibraryFloorBytes: DefaultLibraryFloorBytes, AgentMayUndo: true,
	}
}

// FieldError names the setting that is wrong.
type FieldError struct {
	Field string
	Msg   string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Msg }

func bad(field, f string, a ...any) error {
	return &FieldError{Field: field, Msg: fmt.Sprintf(f, a...)}
}

// clock parses "HH:MM" (00:00–23:59) into minutes after midnight.
func clock(s string) (int, bool) {
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	for _, i := range []int{0, 1, 3, 4} {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	h, m := int(s[0]-'0')*10+int(s[1]-'0'), int(s[3]-'0')*10+int(s[4]-'0')
	if h > 23 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// span is a validated period in minutes after midnight; end < start crosses
// midnight.
type span struct{ start, end int }

func parseSpan(field, start, end string) (span, error) {
	a, ok := clock(start)
	if !ok {
		return span{}, bad(field+".start", "must be a time as HH:MM, 00:00 to 23:59")
	}
	b, ok := clock(end)
	if !ok {
		return span{}, bad(field+".end", "must be a time as HH:MM, 00:00 to 23:59")
	}
	if a == b {
		return span{}, bad(field, "start and end are the same time, so the period is empty")
	}
	return span{a, b}, nil
}

func (sp span) crosses() bool { return sp.end < sp.start }

// evening says whether minute m of a day lies in the part of the period
// that starts on that day; morning, in the part of a crossing period that
// started the day before.
func (sp span) evening(m int) bool {
	if sp.crosses() {
		return m >= sp.start
	}
	return m >= sp.start && m < sp.end
}

func (sp span) morning(m int) bool { return sp.crosses() && m < sp.end }

func (sp span) String() string {
	f := func(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }
	return f(sp.start) + "–" + f(sp.end)
}

// Validate checks every field; the error is a *FieldError.
func (s Settings) Validate() error {
	if _, err := parseSpan("window", s.WindowStart, s.WindowEnd); err != nil {
		return err
	}
	if len(s.Blackouts) > MaxBlackouts {
		return bad("blackouts", "at most %d periods", MaxBlackouts)
	}
	for i, b := range s.Blackouts {
		f := fmt.Sprintf("blackouts[%d]", i)
		if _, err := parseSpan(f, b.Start, b.End); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, d := range b.Days {
			if _, ok := dayOf[d]; !ok {
				return bad(f+".days", "each day must be one of: %s", dayList)
			}
			if seen[d] {
				return bad(f+".days", "%s is listed twice", d)
			}
			seen[d] = true
		}
	}
	switch {
	case s.NightlyLimitBytes <= 0:
		return bad("nightly_rewrite_limit_bytes", "must be more than 0")
	case s.ScratchReserve < 1 || s.ScratchReserve > maxScratchReserve:
		// Below 1× the result itself does not fit on scratch.
		return bad("scratch_reserve_factor", "must be from 1 to %g", maxScratchReserve)
	case s.LibraryFloorBytes < 0:
		return bad("library_free_floor_bytes", "must not be negative")
	case s.LosslessConsent.Granted && (s.LosslessConsent.At == nil || s.LosslessConsent.At.IsZero()):
		return bad("lossless_consent.at", "a granted consent records when it was given")
	case !s.LosslessConsent.Granted && s.LosslessConsent.At != nil:
		return bad("lossless_consent.at", "is set only while the consent is granted")
	case len(s.LosslessConsent.Note) > MaxConsentNoteBytes:
		return bad("lossless_consent.note", "at most %d bytes", MaxConsentNoteBytes)
	}
	return nil
}

// Normalize gives a value that compares and stores the same however it was
// written: no nil slices, days in week order. A name that is not a day is
// kept (at the end), so that Validate still refuses it: dropping it would
// turn a misspelt day into "every day".
func (s Settings) Normalize() Settings {
	out := s
	out.Blackouts = make([]Blackout, 0, len(s.Blackouts))
	for _, b := range s.Blackouts {
		days := []string{}
		for _, d := range Weekdays {
			if slices.Contains(b.Days, d) {
				days = append(days, d)
			}
		}
		for _, d := range b.Days {
			if _, ok := dayOf[d]; !ok {
				days = append(days, d)
			}
		}
		out.Blackouts = append(out.Blackouts, Blackout{Days: days, Start: b.Start, End: b.End})
	}
	return out
}

// compiled is Settings parsed once for Open.
type compiled struct {
	window    span
	blackouts []blackout
}

type blackout struct {
	span
	days  [7]bool // indexed by time.Weekday; all true = daily
	label string
}

func compile(s Settings) (compiled, error) {
	if err := s.Validate(); err != nil {
		return compiled{}, err
	}
	w, _ := parseSpan("window", s.WindowStart, s.WindowEnd)
	c := compiled{window: w}
	for _, b := range s.Blackouts {
		sp, _ := parseSpan("", b.Start, b.End)
		bo := blackout{span: sp}
		if len(b.Days) == 0 {
			for i := range bo.days {
				bo.days[i] = true
			}
			bo.label = "daily " + sp.String()
		} else {
			var names []string
			for _, d := range Weekdays {
				if slices.Contains(b.Days, d) {
					bo.days[dayOf[d]] = true
					names = append(names, strings.ToUpper(d[:1])+d[1:])
				}
			}
			bo.label = strings.Join(names, ", ") + " " + sp.String()
		}
		c.blackouts = append(c.blackouts, bo)
	}
	return c, nil
}

// minute is the wall-clock minute of the day and the weekday of t in its
// own location.
func minute(t time.Time) (int, time.Weekday) { return t.Hour()*60 + t.Minute(), t.Weekday() }

func (c compiled) inWindow(t time.Time) bool {
	m, _ := minute(t)
	return c.window.evening(m) || c.window.morning(m)
}

// inBlackout returns the blackout that holds t, if any.
func (c compiled) inBlackout(t time.Time) (blackout, bool) {
	m, d := minute(t)
	yesterday := (d + 6) % 7
	for _, b := range c.blackouts {
		if (b.days[d] && b.evening(m)) || (b.days[yesterday] && b.morning(m)) {
			return b, true
		}
	}
	return blackout{}, false
}

func (c compiled) open(t time.Time) bool {
	if !c.inWindow(t) {
		return false
	}
	_, black := c.inBlackout(t)
	return !black
}

// Open says whether conversion work may run at now: inside the window and
// in no blackout period. next is when work may run: now itself when open,
// otherwise the first wall-clock minute after now that opens, or the zero
// time when the blackouts cover the whole window every day of the week.
// reason says why it is closed ("" when open). Settings that do not
// validate never open.
//
// The wall clock of now's location is what counts: on the night the clock
// skips an hour, a window starting in the skipped hour opens at the first
// minute that exists; on the night it repeats an hour, the window opens at
// the first of the two.
func Open(now time.Time, s Settings) (open bool, reason string, next time.Time) {
	c, err := compile(s)
	if err != nil {
		return false, "the work settings are invalid: " + err.Error(), time.Time{}
	}
	if c.open(now) {
		return true, "", now
	}
	if b, ok := c.inBlackout(now); ok && c.inWindow(now) {
		reason = "inside the blackout period " + b.label
	} else {
		reason = "outside the work window " + c.window.String()
	}
	// Walk forward one real minute at a time from the next whole minute and
	// read the wall clock: this follows daylight-saving jumps without any
	// arithmetic on clock times. A week and a day of minutes is ~11 500 steps.
	t := now.Truncate(time.Minute)
	for i := 0; i < searchMinutes; i++ {
		t = t.Add(time.Minute)
		if c.open(t) {
			return false, reason, t
		}
	}
	return false, reason + "; the blackout periods cover the whole window on every day", time.Time{}
}

// InBlackout says whether now falls in a blackout period, inside the work
// window or not: a fix a person let run outside the window still never runs
// through a backup or parity check. next is the first minute after it (zero
// when the blackouts never end); reason names the period. Settings that do
// not validate count as a blackout.
func InBlackout(now time.Time, s Settings) (in bool, reason string, next time.Time) {
	c, err := compile(s)
	if err != nil {
		return true, "the work settings are invalid: " + err.Error(), time.Time{}
	}
	b, ok := c.inBlackout(now)
	if !ok {
		return false, "", now
	}
	reason = "inside the blackout period " + b.label
	t := now.Truncate(time.Minute)
	for i := 0; i < searchMinutes; i++ {
		t = t.Add(time.Minute)
		if _, black := c.inBlackout(t); !black {
			return true, reason, t
		}
	}
	return true, reason, time.Time{}
}

// OpenedAt is when the window containing now opened, blackouts ignored: the
// first minute of the unbroken run of window minutes that reaches now. The
// nightly rewrite limit counts the bytes of files started since then. It is
// the zero time when now is outside the window or the settings are invalid.
func OpenedAt(now time.Time, s Settings) time.Time {
	c, err := compile(s)
	if err != nil || !c.inWindow(now) {
		return time.Time{}
	}
	t := now.Truncate(time.Minute)
	for i := 0; i < searchMinutes; i++ {
		p := t.Add(-time.Minute)
		if !c.inWindow(p) {
			return t
		}
		t = p
	}
	return t
}
