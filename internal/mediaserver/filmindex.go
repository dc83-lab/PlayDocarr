package mediaserver

import "github.com/dc83-lab/playdocarr/internal/diagnose"

// Jellyfin and Emby number a film's streams together with the files beside it
// (subtitles, sound), one running number for all. Jellyfin puts those files
// first and the film's own streams after them (FFProbeVideoInfo.Fetch), so the
// number of a track inside the film moves each time a subtitle file is added
// or taken away, the SRT this service writes included; a server that puts them
// last leaves the film's numbers alone. The doctor counts inside the film, as
// ffprobe does (diagnose.Subtitle.Index), so both adapters convert here, by
// the numbers themselves and not by which of the two orders is expected.

// Stream is what that needs of one stream, as both servers list it.
type Stream struct {
	Type     string `json:"Type"` // Video, Audio, Subtitle, ...
	Index    int    `json:"Index"`
	External bool   `json:"IsExternal"` // a separate file beside the film
}

// FilmIndex is the number inside the film of the film's own stream the server
// lists as i: i less the separate files numbered before it.
func FilmIndex(streams []Stream, i int) int {
	n := i
	for _, s := range streams {
		if s.External && s.Index < i {
			n--
		}
	}
	return n
}

// FilmSubtitle is what a session had on for subtitles, as an observation keeps
// it: the selection and, for a track inside the film only, its number there
// (nil otherwise). on is the server's number, streams the list of the file
// being played. -1 is subtitles off. The selection is not known when the
// server gave no number, and when the list does not name exactly one subtitle
// track under it.
func FilmSubtitle(streams []Stream, on *int) (*int, diagnose.SubtitleSelection) {
	switch {
	case on == nil || *on < -1:
		return nil, diagnose.SelectionUnknown
	case *on == -1:
		return nil, diagnose.SelectionOff
	}
	var at *Stream
	for i := range streams {
		if streams[i].Index != *on {
			continue
		}
		if at != nil {
			return nil, diagnose.SelectionUnknown
		}
		at = &streams[i]
	}
	switch {
	case at == nil || at.Type != "Subtitle":
		return nil, diagnose.SelectionUnknown
	case at.External:
		return nil, diagnose.SelectionFile
	}
	n := FilmIndex(streams, *on)
	return &n, diagnose.SelectionTrack
}
