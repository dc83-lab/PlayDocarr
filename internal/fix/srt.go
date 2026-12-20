package fix

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// SRTPlan is the ASS/SSA track an SRT sidecar is made from, and what its
// name carries: the track's language ("und" when it has none) and whether it
// is forced.
type SRTPlan struct {
	Stream   int    // the track's absolute stream index
	Codec    string // "ass" or "ssa"
	Language string
	Forced   bool
}

// SRTLoss is what an SRT sidecar gives up, in the words a person approves.
const SRTLoss = "the subtitles' styling (positions, fonts, colours, karaoke effects); the text and the timing of every line are kept, " +
	"and the film itself is not touched"

// srtSourceCodecs are the subtitle codecs an SRT sidecar is made from (the
// ones tools.ExtractSRT converts).
var srtSourceCodecs = map[string]bool{"ass": true, "ssa": true}

// SRTMaxBytes bounds the SRT file the proof reads back, and is what the
// space check reserves for it and the nightly limit counts: a film's dialogue
// is a few hundred kilobytes.
const SRTMaxBytes = 32 << 20

// SRTSource is the SRT sidecar recipe's source rule, the one the subtitle
// file analysis asks too (SRTRefusal). With want, the track is that one and no
// other (namedTrack). Without it, the track is the one the media server
// delivers without the viewer choosing (the first forced subtitle track, else
// the first default one) when it is ASS/SSA, else the file's one ASS/SSA
// track — the rule the diagnosis uses (diagnose.SidecarSource). Refused: no
// such track, or several and none delivered; a language tag that cannot go
// into a file name; a film whose timeline does not start at zero (ffmpeg
// shifts the cues, and players do not agree on how to line an external file
// up with such a film). Every refusal wraps ErrUnsupported.
func SRTSource(p tools.Probe, want *diagnose.SubtitleTrack) (SRTPlan, error) {
	if st := strings.TrimSpace(p.Format.StartTime); st != "" {
		v, err := strconv.ParseFloat(st, 64)
		if err != nil {
			return SRTPlan{}, fmt.Errorf("%w: unreadable start time %q", ErrUnsupported, st)
		}
		if v != 0 {
			return SRTPlan{}, fmt.Errorf("%w: the film's timeline starts at %ss, not at zero; players line an external subtitle file up "+
				"with such a film differently", ErrUnsupported, st)
		}
	}
	var subs []tools.Stream
	for _, s := range p.Streams {
		if s.CodecType == "subtitle" {
			subs = append(subs, s)
		}
	}
	if want != nil {
		s, err := namedTrack(subs, *want)
		if err != nil {
			return SRTPlan{}, err
		}
		return srtPlanOf(s)
	}
	var pick *tools.Stream
	for _, flag := range []string{"forced", "default"} {
		for i := range subs {
			if subs[i].Disposition[flag] == 1 {
				pick = &subs[i]
				break
			}
		}
		if pick != nil {
			break
		}
	}
	if pick == nil || !srtSourceCodecs[pick.CodecName] {
		pick = nil
		var found []int
		for i := range subs {
			if srtSourceCodecs[subs[i].CodecName] {
				found = append(found, i)
			}
		}
		switch len(found) {
		case 0:
			return SRTPlan{}, fmt.Errorf("%w: the file has no ASS/SSA subtitle track", ErrUnsupported)
		case 1:
			pick = &subs[found[0]]
		default:
			return SRTPlan{}, fmt.Errorf("%w: the file has %d ASS/SSA subtitle tracks and none is shown by default, so which one to convert "+
				"is not known", ErrUnsupported, len(found))
		}
	}
	return srtPlanOf(*pick)
}

// namedTrack is the subtitle stream at want's index. The index comes from the
// media server's listing, so the file must bear it out: the stream there is
// ASS/SSA, its language tag does not say another language, and its title is
// the one the server gave, if it gave one. Anything else is refused, never
// answered with another track; so is a track named before tracks were counted
// inside the film (a negative index).
func namedTrack(subs []tools.Stream, want diagnose.SubtitleTrack) (tools.Stream, error) {
	if want.Index < 0 {
		return tools.Stream{}, fmt.Errorf("%w: an earlier version named the track by the media server's number, which may be another track "+
			"of the film; make a new report and ask again", ErrUnsupported)
	}
	for _, s := range subs {
		if s.Index != want.Index {
			continue
		}
		if !srtSourceCodecs[s.CodecName] {
			return s, fmt.Errorf("%w: track %d of the file, the one asked for, is %s, not ASS/SSA", ErrUnsupported, want.Index, orUnknown(s.CodecName))
		}
		if lang := s.Tags["language"]; otherLanguage(lang, want.Language) {
			return s, fmt.Errorf("%w: track %d of the file is in language %q, and the one asked for is in %q", ErrUnsupported, want.Index, lang, want.Language)
		}
		if want.Title != "" && !diagnose.SameTitle(tagFold(s.Tags, "title"), want.Title) {
			return s, fmt.Errorf("%w: track %d of the file has another title than the one asked for, so it may be another translation; "+
				"let the media server scan the film and make a new report", ErrUnsupported, want.Index)
		}
		return s, nil
	}
	return tools.Stream{}, fmt.Errorf("%w: the file has no subtitle track %d, the one asked for", ErrUnsupported, want.Index)
}

// otherLanguage: two tags certainly name different languages. Only two ISO
// 639-2 codes are compared: a media server may list "eng" for a file's "en".
func otherLanguage(a, b string) bool {
	a, b = strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	if len(a) != 3 || len(b) != 3 || a == diagnose.LanguageUnknown || b == diagnose.LanguageUnknown {
		return false
	}
	return !diagnose.SameLanguage(a, b)
}

// srtPlanOf is the plan for one ASS/SSA stream; a language tag that cannot go
// into a file name is refused.
func srtPlanOf(pick tools.Stream) (SRTPlan, error) {
	lang := strings.ToLower(strings.TrimSpace(pick.Tags["language"]))
	if lang == "" {
		lang = "und"
	}
	if !validLanguage(lang) {
		return SRTPlan{}, fmt.Errorf("%w: the subtitle track's language tag %q cannot go into a file name", ErrUnsupported, lang)
	}
	return SRTPlan{Stream: pick.Index, Codec: pick.CodecName, Language: lang, Forced: pick.Disposition["forced"] == 1}, nil
}

// validLanguage: 1 to 16 characters of a-z, 0-9 and '-', starting with a
// letter (ISO 639 codes and BCP 47 tags such as "pt-br").
func validLanguage(s string) bool {
	if s == "" || len(s) > 16 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// SRTRefusal is SRTSource as a sentence for a person: "" when an SRT sidecar
// may be made from p (from its track want, when one is named), otherwise why
// not, without ErrUnsupported's generic prefix.
func SRTRefusal(p tools.Probe, want *diagnose.SubtitleTrack) string {
	_, err := SRTSource(p, want)
	if err == nil {
		return ""
	}
	return strings.TrimPrefix(err.Error(), ErrUnsupported.Error()+": ")
}

// SRTSidecarPath is where an SRT sidecar of original is published:
// `<folder>/<original's name without extension>.<language>[.forced].srt`, the
// external subtitle naming Jellyfin, Emby and Plex all pick up for that film.
func SRTSidecarPath(original string, plan SRTPlan) (string, error) {
	if !validLanguage(plan.Language) {
		return "", fmt.Errorf("language %q: %w", plan.Language, ErrBadName)
	}
	dir, base := filepath.Split(filepath.Clean(original))
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if err := safePart(stem); err != nil {
		return "", fmt.Errorf("the film's file name: %w", err)
	}
	name := stem + "." + plan.Language
	if plan.Forced {
		name += ".forced"
	}
	name += ".srt"
	if len(name) > maxName {
		return "", fmt.Errorf("the subtitle file's name would be %d bytes, more than %d: %w", len(name), maxName, ErrBadName)
	}
	if name == base {
		return "", fmt.Errorf("the subtitle file would take the original's name: %w", ErrBadName)
	}
	return filepath.Join(dir, name), nil
}

// SRTSidecarTrack reads back what a sidecar's name (SRTSidecarPath) carries:
// its language and whether it is forced; ok is false for a name that is not
// `<stem>.<language>[.forced].srt`.
func SRTSidecarTrack(path string) (lang string, forced, ok bool) {
	base := path[strings.LastIndexAny(path, `/\`)+1:]
	stem, found := strings.CutSuffix(base, ".srt")
	if !found {
		return "", false, false
	}
	stem, forced = strings.CutSuffix(stem, ".forced")
	i := strings.LastIndexByte(stem, '.')
	if i <= 0 || !validLanguage(stem[i+1:]) {
		return "", false, false
	}
	return stem[i+1:], forced, true
}

// srtWriter reads the source track's events from the original before
// anything is claimed (Toolbox.ASSEvents), writes the SRT into the claimed
// partial (Toolbox.ExtractSRT) and proves it with verify.SRTSidecar: every
// shown event a cue, within 1 ms at both ends, with the same words. No
// picture is sampled: the film is not copied. ffmpeg's messages are kept
// only for a verified file.
func srtWriter(ctx context.Context, tb Toolbox, original string, plan SRTPlan) (copyWriter, error) {
	events, err := tb.ASSEvents(ctx, original, plan.Stream)
	if err != nil {
		if errors.Is(err, tools.ErrExtractSRTRefused) {
			return copyWriter{}, fmt.Errorf("%w: %v", ErrUnsupported, err)
		}
		return copyWriter{}, err
	}
	return copyWriter{
		stage: StageSRT,
		write: func(ctx context.Context, partial string) (string, error) {
			r, err := tb.ExtractSRT(ctx, original, plan.Stream, partial)
			return r.Messages, err
		},
		check: func(_ context.Context, partial string) (verify.Report, error) {
			var r verify.Report
			b, err := readBounded(partial, SRTMaxBytes)
			if err != nil {
				return r, err
			}
			verify.SRTSidecar(&r, events, b)
			return r, nil
		},
		messagesOnlyIfVerified: true,
	}, nil
}

// readBounded reads at most limit bytes of path; a longer file is an error.
func readBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("fix: %s is larger than %d bytes; not a subtitle file", filepath.Base(path), limit)
	}
	return b, nil
}

// tagFold is the stream tag key named, whatever its letter case: ffprobe gives
// a Matroska track-level TITLE tag as "TITLE", and a track name as "title".
func tagFold(tags map[string]string, key string) string {
	if v, ok := tags[key]; ok {
		return v
	}
	for k, v := range tags {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}
