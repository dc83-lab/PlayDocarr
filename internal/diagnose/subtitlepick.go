package diagnose

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// SubtitleChoice is one subtitle track a person may pick as the one they turn
// on: an ASS/SSA track inside the film. Label says it in words.
type SubtitleChoice struct {
	Index    int    `json:"index"`
	Codec    string `json:"codec"`
	Language string `json:"language,omitempty"`
	Forced   bool   `json:"forced,omitempty"`
	Title    string `json:"title,omitempty"`
	Label    string `json:"label"`
}

// maxTrackTitle bounds a track's title where it is shown, in characters.
const maxTrackTitle = 60

// cleanTitle is a track's title on one line, without control or formatting
// characters. The tag is whatever the file's author wrote.
func cleanTitle(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	return strings.Join(strings.Fields(s), " ")
}

// SameTitle: two spellings of a track's title tag, as a media server and
// ffprobe give it, are one title.
func SameTitle(a, b string) bool { return cleanTitle(a) == cleanTitle(b) }

// trackTitle is a track's title as it is shown: cleanTitle, at most
// maxTrackTitle characters.
func trackTitle(s string) string {
	s = cleanTitle(s)
	if r := []rune(s); len(r) > maxTrackTitle {
		s = strings.TrimSpace(string(r[:maxTrackTitle-1])) + "…"
	}
	return s
}

// SubtitleWords names one track of a film so that two of one format and
// language are told apart: `ASS, eng, "Signs", track 3 of the file`.
func SubtitleWords(t Subtitle) string {
	s := describeSubtitle(t)
	if title := trackTitle(t.Title); title != "" {
		s += `, "` + title + `"`
	}
	return fmt.Sprintf("%s, track %d of the file", s, t.Index)
}

// subtitleChoices are the tracks of f an SRT can be made from: ASS/SSA, inside
// the film.
func subtitleChoices(f File) []SubtitleChoice {
	var out []SubtitleChoice
	for _, t := range f.Subtitles {
		if !t.External && has(srtSources, t.Codec) {
			out = append(out, SubtitleChoice{Index: t.Index, Codec: t.Codec, Language: t.Language, Forced: t.Forced,
				Title: trackTitle(t.Title), Label: SubtitleWords(t)})
		}
	}
	return out
}

// SubtitlePick is the subtitle track a person said they turn on in one file.
// It is about that very file: its size, its modification time and the streams
// inside it are kept with it, and it counts only while they are the same. The
// streams carry their index, so a pick stored while tracks had the media
// server's number counts only when that was the film's own.
type SubtitlePick struct {
	SourceID string
	ItemID   string
	Size     int64
	MTime    int64 // File.MTime when it was picked; 0 = the file was not reachable
	Streams  string
	Track    SubtitleTrack
	PickedAt time.Time
}

// NewSubtitlePick is the pick of the track at index for file f as it is now;
// ok is false when no SRT can be made from that track.
func NewSubtitlePick(f File, index int, at time.Time) (p SubtitlePick, ok bool) {
	t, ok := sidecarTrackAt(f, index)
	if !ok {
		return SubtitlePick{}, false
	}
	return SubtitlePick{SourceID: f.SourceID, ItemID: f.ItemID, Size: f.Size, MTime: f.MTime, Streams: streamsOf(f),
		Track: SubtitleTrack{Index: t.Index, Language: t.Language}, PickedAt: at}, true
}

// sameButTime: f has the ids, the size and the streams the pick was made for.
func (p SubtitlePick) sameButTime(f File) bool {
	return p.SourceID == f.SourceID && p.ItemID == f.ItemID && p.Size == f.Size && p.Streams == streamsOf(f)
}

// Fits: f is the file the pick was made for.
func (p SubtitlePick) Fits(f File) bool { return p.MTime == f.MTime && p.sameButTime(f) }

// Outdated: f, listed under the pick's source id, is another file than the one
// picked for. A file that only could not be reached now (its modification time
// is not known) is not called one: the pick waits for it.
func (p SubtitlePick) Outdated(f File) bool {
	return p.SourceID == f.SourceID && !p.Fits(f) && (f.MTime != 0 || !p.sameButTime(f))
}

// streamsOf is a fingerprint of the streams inside f. Files beside it are left
// out: the SRT this service writes there must not undo the pick it was made
// from.
func streamsOf(f File) string {
	type sub struct {
		Index           int
		Codec, Language string
		Default, Forced bool
	}
	in := struct {
		Video *Video
		Audio []Audio
		Subs  []sub
	}{Video: f.Video, Audio: f.Audio}
	for _, t := range f.Subtitles {
		if !t.External {
			in.Subs = append(in.Subs, sub{t.Index, t.Codec, t.Language, t.Default, t.Forced})
		}
	}
	b, _ := json.Marshal(in) // plain values only: it cannot fail
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// pickedReason is the reason of a subtitle_burn_in finding whose track a
// person picked.
func pickedReason(t Subtitle) string {
	return "the media server converts the video for a subtitle track whose format is not shown on this device; " +
		"the track picked for this film is " + SubtitleWords(t)
}

// ApplySubtitlePicks settles the subtitle_burn_in findings that wait for a
// person to say which track they turn on (SubtitleChoices). With a pick, the
// finding is for that track, as if the media server delivered it, and keeps
// the choices so that the pick can be changed; without one it asks for it. on
// is false when no SRT can be made here or no pick can be kept: nothing is
// asked then and no pick counts. A finding that other evidence withdrew asks
// nothing either. A finding of an older report that names its track by a number
// that cannot be trusted (SubtitleTrack) becomes report only. Call it before OfferFixes, on the results as a reader gets
// them, so that a stored report follows a pick made or cleared later.
func ApplySubtitlePicks(results []Result, on bool, pick func(File) (SubtitleTrack, bool)) {
	for i := range results {
		r := &results[i]
		for j := range r.Findings {
			f := &r.Findings[j]
			if f.SubtitleTrack != nil && f.SubtitleTrack.Index < 0 {
				if f.Action == ActionMakeSRTSidecar {
					f.Remedy, f.Action, f.Explain = RemedyReportOnly, "", explainOldTrackNumber
				}
				f.SubtitleTrack, f.SubtitleChoices = nil, nil
				continue
			}
			if len(f.SubtitleChoices) == 0 {
				continue
			}
			if !on || f.Code != FindingSubtitleBurnIn || f.Remedy != RemedyReportOnly {
				f.SubtitleChoices = nil
				continue
			}
			if t, ok := pickedTrack(r.File, pick); ok {
				fd := subtitleFinding(r.File, t, pickedReason(t))
				fd.SubtitleTrack, fd.SubtitleChoices = trackOf(t), f.SubtitleChoices
				*f = fd
				continue
			}
			if s, ok := strings.CutSuffix(f.Explain, reportsOnly); ok {
				f.Explain = s + explainPickTrack
			}
		}
	}
}

// pickedTrack is the track of f a person picked, when there is a pick and the
// file has that track.
func pickedTrack(f File, pick func(File) (SubtitleTrack, bool)) (Subtitle, bool) {
	want, ok := pick(f)
	if !ok {
		return Subtitle{}, false
	}
	return sidecarTrackAt(f, want.Index)
}
