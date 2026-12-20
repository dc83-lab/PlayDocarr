package verify

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/tools"
)

// The SRT sidecar proof: an SRT file converted from an ASS/SSA track
// (tools.ExtractSRT) shows the same words at the same times as the track. The
// track's events are read from its packets (tools.ASSEvents), the SRT is read
// as a player reads it, and both are reduced to the text a viewer sees: ASS
// override blocks and drawings gone, SRT's <font>/<i>/<b>/<u>/<s> tags and
// its {\anN} alignment gone. What the conversion is meant to lose — styling,
// positions, karaoke — is not compared; what a viewer reads and when is.
// Exit status proves nothing.

// Check names of the SRT sidecar proof, stable for the API and the journal.
const (
	// CheckSRTCues: the SRT is readable and holds one cue with words for
	// every event of the track that shows words.
	CheckSRTCues = "srt_cues"
	// CheckSRTTiming: each cue starts and ends with its event.
	CheckSRTTiming = "srt_timing"
	// CheckSRTText: each cue shows its event's words.
	CheckSRTText = "srt_text"
)

// SRTTimingTolerance is how far a cue's start or end may be from its event's.
// SRT times are whole milliseconds; ASS times are centiseconds and Matroska
// stores them in milliseconds, so a faithful conversion is exact.
const SRTTimingTolerance = time.Millisecond

// srtDetailLimit bounds how many differing cues a failed check names.
const srtDetailLimit = 3

// SRTCue is one cue of an SRT file: its times and its text as written, lines
// joined by "\n".
type SRTCue struct {
	Start, End time.Duration
	Text       string
}

var srtTimingLine = regexp.MustCompile(`^(\d{2,}):(\d{2}):(\d{2}),(\d{3}) --> (\d{2,}):(\d{2}):(\d{2}),(\d{3})$`)

// ParseSRT reads an SRT file strictly: cues separated by blank lines, each a
// sequence number (1, 2, 3, … in order), a timing line
// "HH:MM:SS,mmm --> HH:MM:SS,mmm" and its text lines. A UTF-8 byte order mark
// and CRLF line ends are accepted. Anything else — a text line where a
// number belongs (as a blank line inside a cue's text leaves it: a player
// drops the rest of that cue), an unreadable time, an end before the start —
// is an error.
func ParseSRT(b []byte) ([]SRTCue, error) {
	s := string(bytes.TrimPrefix(b, []byte(string(rune(0xFEFF)))))
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var cues []SRTCue
	for blk := range strings.SplitSeq(s, "\n\n") {
		blk = strings.Trim(blk, "\n")
		if blk == "" {
			continue
		}
		lines := strings.Split(blk, "\n")
		n, err := strconv.Atoi(strings.TrimSpace(lines[0]))
		if err != nil || n != len(cues)+1 {
			return nil, fmt.Errorf("after cue %d: %q where cue number %d belongs", len(cues), lines[0], len(cues)+1)
		}
		if len(lines) < 2 {
			return nil, fmt.Errorf("cue %d has no timing line", n)
		}
		m := srtTimingLine.FindStringSubmatch(strings.TrimSpace(lines[1]))
		if m == nil {
			return nil, fmt.Errorf("cue %d: timing line %q", n, lines[1])
		}
		start, serr := srtTime(m[1:5])
		end, eerr := srtTime(m[5:9])
		if err := errors.Join(serr, eerr); err != nil {
			return nil, fmt.Errorf("cue %d: %w", n, err)
		}
		if end < start {
			return nil, fmt.Errorf("cue %d ends (%s) before it starts (%s)", n, fmtCueTime(end), fmtCueTime(start))
		}
		cues = append(cues, SRTCue{Start: start, End: end, Text: strings.Join(lines[2:], "\n")})
	}
	return cues, nil
}

// srtTime is hours, minutes, seconds and milliseconds as matched.
func srtTime(f []string) (time.Duration, error) {
	var v [4]int64
	for i, s := range f {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("time %q", strings.Join(f, ":"))
		}
		v[i] = n
	}
	if v[1] > 59 || v[2] > 59 || v[0] > 1_000_000 {
		return 0, fmt.Errorf("time %02d:%02d:%02d,%03d", v[0], v[1], v[2], v[3])
	}
	return time.Duration(v[0])*time.Hour + time.Duration(v[1])*time.Minute +
		time.Duration(v[2])*time.Second + time.Duration(v[3])*time.Millisecond, nil
}

// ASSShownText is the text an ASS renderer shows for an event's Text field:
// every {…} block removed (override tags, and the comments some scripts keep
// in braces), the text of a drawing ({\p1} up to {\p0}) removed with it, \N
// and \n as a line break (ffmpeg breaks the line at both; \n is a soft break
// in ASS, so only the layout differs) and \h as a no-break space. Lines are
// tidied as by tidyLines.
func ASSShownText(raw string) string {
	var b strings.Builder
	drawing := false
	for i := 0; i < len(raw); {
		switch {
		case raw[i] == '{':
			j := strings.IndexByte(raw[i:], '}')
			if j < 0 {
				// An unclosed brace is shown as written.
				if !drawing {
					b.WriteString(raw[i:])
				}
				i = len(raw)
				continue
			}
			if d, ok := drawingMode(raw[i+1 : i+j]); ok {
				drawing = d
			}
			i += j + 1
		case raw[i] == '\\' && i+1 < len(raw) && (raw[i+1] == 'N' || raw[i+1] == 'n'):
			if !drawing {
				b.WriteByte('\n')
			}
			i += 2
		case raw[i] == '\\' && i+1 < len(raw) && raw[i+1] == 'h':
			if !drawing {
				b.WriteRune(0xA0) // a no-break space
			}
			i += 2
		default:
			if !drawing {
				b.WriteByte(raw[i])
			}
			i++
		}
	}
	return tidyLines(b.String())
}

var drawingTag = regexp.MustCompile(`\\p(\d+)`)

// drawingMode reports the last \pN tag of an override block: true when it
// starts a drawing (N > 0), false when it ends one; ok is false when the
// block names none. (\pos and \pbo do not match: a digit must follow \p.)
func drawingMode(block string) (drawing, ok bool) {
	m := drawingTag.FindAllStringSubmatch(block, -1)
	if m == nil {
		return false, false
	}
	n, _ := strconv.Atoi(m[len(m)-1][1])
	return n > 0, true
}

var (
	srtTags      = regexp.MustCompile(`(?i)</?(?:i|b|u|s)>|<font(?:\s[^>]*)?>|</font>`)
	srtAlignment = regexp.MustCompile(`\{\\an[1-9]\}`)
)

// SRTShownText is the text an SRT player shows for a cue: the formatting tags
// ffmpeg's srt encoder writes (<font …>, <i>, <b>, <u>, <s> and their
// closing tags) and an {\anN} alignment removed. Any other brace or tag is
// left as written: some player would show it. Lines are tidied as by
// tidyLines.
func SRTShownText(raw string) string {
	return tidyLines(srtAlignment.ReplaceAllString(srtTags.ReplaceAllString(raw, ""), ""))
}

// tidyLines trims spaces and tabs at both ends of every line and drops empty
// lines at the start and end: where a line breaks is kept, blank space a
// viewer cannot see is not compared.
func tidyLines(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.Trim(l, " \t")
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

// shownCue is a cue or event reduced to what a viewer gets: when, and the
// words.
type shownCue struct {
	start, end time.Duration
	text       string
}

// sortEvents puts a track's events in time order, by start; events that start
// together keep the track's own order, whatever their ends: that is the order
// ffmpeg writes their cues in (a long sign stored before a short line stays
// before it), so ordering them by end too would refuse a faithful SRT.
func sortEvents(c []shownCue) {
	slices.SortStableFunc(c, func(a, b shownCue) int { return cmp.Compare(a.start, b.start) })
}

// SRTSidecar proves an SRT converted from an ASS/SSA track. Events and cues
// that show no words (an empty event, a drawing, a cue left with only its
// <font> tags) are set aside. The cues keep the file's own order, in which a
// player reads them: one that starts before the cue ahead of it fails
// CheckSRTCues. The rest must pair one to one, by position, with the events
// in time order (CheckSRTCues), each cue within SRTTimingTolerance of its event
// at both ends (CheckSRTTiming) and showing the same words, line for line
// (CheckSRTText). Event times are the track's own timestamps, not measured
// from the file's start: a file whose timeline does not start at zero gets
// shifted cues from ffmpeg and is refused, since players do not agree on how
// to line an external file up with such a film.
func SRTSidecar(r *Report, src tools.SubtitleEvents, srt []byte) {
	var events []shownCue
	for i, ev := range src.Events {
		if !ev.HasPTS {
			r.add(CheckSRTCues, false, "event %d of the track has no timestamp", i+1)
			return
		}
		start, serr := toNanos(ev.PTS, src.TimeBase)
		end, eerr := toNanos(ev.PTS+ev.Duration, src.TimeBase)
		if err := errors.Join(serr, eerr); err != nil {
			r.add(CheckSRTCues, false, "event %d of the track: %v", i+1, err)
			return
		}
		if t := ASSShownText(ev.Text); t != "" {
			events = append(events, shownCue{time.Duration(start), time.Duration(end), t})
		}
	}
	parsed, err := ParseSRT(srt)
	if err != nil {
		r.add(CheckSRTCues, false, "the SRT cannot be read as a player reads it: %v", err)
		return
	}
	var cues []shownCue
	for i, c := range parsed {
		if i > 0 && c.Start < parsed[i-1].Start {
			r.add(CheckSRTCues, false, "cue %d starts at %s, before cue %d (%s): the cues are not in time order",
				i+1, fmtCueTime(c.Start), i, fmtCueTime(parsed[i-1].Start))
			return
		}
		if t := SRTShownText(c.Text); t != "" {
			cues = append(cues, shownCue{c.Start, c.End, t})
		}
	}
	if len(events) == 0 {
		r.add(CheckSRTCues, false, "the track shows no words in any of its %d events; there is nothing to convert", len(src.Events))
		return
	}
	sortEvents(events)
	if len(events) != len(cues) {
		detail := fmt.Sprintf("%d events of the track show words, %d cues of the SRT do", len(events), len(cues))
		for i := range min(len(events), len(cues)) {
			e, c := events[i], cues[i]
			if !closeTo(e.start, c.start) || !closeTo(e.end, c.end) || e.text != c.text {
				detail += fmt.Sprintf("; the first difference is at event %s %q, cue %s %q",
					fmtCueTime(e.start), e.text, fmtCueTime(c.start), c.text)
				break
			}
		}
		r.add(CheckSRTCues, false, "%s", detail)
		return
	}
	r.add(CheckSRTCues, true, "%d cues for the %d events that show words (%d events in the track, %d cues in the SRT)",
		len(cues), len(events), len(src.Events), len(parsed))

	var timing, text []string
	timingBad, textBad := 0, 0
	for i := range events {
		e, c := events[i], cues[i]
		if !closeTo(e.start, c.start) || !closeTo(e.end, c.end) {
			timingBad++
			if len(timing) < srtDetailLimit {
				timing = append(timing, fmt.Sprintf("cue %s → %s, its event %s → %s",
					fmtCueTime(c.start), fmtCueTime(c.end), fmtCueTime(e.start), fmtCueTime(e.end)))
			}
		}
		if e.text != c.text {
			textBad++
			if len(text) < srtDetailLimit {
				text = append(text, fmt.Sprintf("at %s the cue shows %q, its event %q", fmtCueTime(e.start), c.text, e.text))
			}
		}
	}
	if timingBad > 0 {
		r.add(CheckSRTTiming, false, "%d of %d cues are more than %v from their events: %s",
			timingBad, len(cues), SRTTimingTolerance, strings.Join(timing, "; "))
	} else {
		r.add(CheckSRTTiming, true, "every cue starts and ends within %v of its event", SRTTimingTolerance)
	}
	if textBad > 0 {
		r.add(CheckSRTText, false, "%d of %d cues show other words than their events: %s",
			textBad, len(cues), strings.Join(text, "; "))
	} else {
		r.add(CheckSRTText, true, "every cue shows its event's words")
	}
}

func closeTo(a, b time.Duration) bool {
	d := a - b
	return d <= SRTTimingTolerance && d >= -SRTTimingTolerance
}

// fmtCueTime writes d as SRT does, HH:MM:SS,mmm (with a sign when negative).
func fmtCueTime(d time.Duration) string {
	sign := ""
	if d < 0 {
		sign, d = "-", -d
	}
	ms := d.Milliseconds()
	return fmt.Sprintf("%s%02d:%02d:%02d,%03d", sign, ms/3_600_000, ms/60_000%60, ms/1000%60, ms%1000)
}
