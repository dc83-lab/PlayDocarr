package share

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
)

// The closed vocabularies of the report. Every string the report carries is
// one of these values or matches one of the version patterns below; nothing
// read from the library or the media server reaches it as it was written.
// Extend a list by a reviewed commit, never at run time.

// Values that mark what the report cannot name.
const (
	Unknown = "unknown" // the service does not know the value
	Other   = "other"   // a value the vocabulary does not list
	None    = "none"    // the file has no such stream
)

// ShippedProfileIDs are the ids of the device profiles this source tree ships
// in profiles/ (a test keeps the two in step). A profile the user added or
// renamed is reported as "unknown": its id is the user's own text.
var ShippedProfileIDs = []string{
	"google-tv-streamer-4k.emby-androidtv",
	"google-tv-streamer-4k.jellyfin-androidtv",
	"google-tv-streamer-4k.plex-androidtv",
	"mecool-km2-plus.jellyfin-androidtv",
}

// KnownApps are player app names as the media servers report them: every
// client and match_clients name of the shipped profiles (a test checks it),
// and the official apps of the three servers. Any other name is "other".
var KnownApps = []string{
	// Jellyfin
	"Jellyfin for Android TV", "Jellyfin Android TV", "Jellyfin Android", "Jellyfin Web", "Jellyfin Media Player",
	"Jellyfin iOS", "Jellyfin Roku", "Jellyfin for webOS", "Jellyfin Kodi", "Swiftfin", "Findroid",
	// Emby
	"Emby for Android TV", "AndroidTv", "Emby for Android", "Emby Web", "Emby Theater", "Emby for iOS",
	"Emby for Apple TV", "Emby for Roku", "Emby for Samsung", "Emby for LG",
	// Plex
	"Plex for Android (TV)", "Plex for Android (Mobile)", "Plex Web", "Plex HTPC", "Plex for Windows",
	"Plex for Mac", "Plex for iOS", "Plex for Apple TV", "Plex for Roku", "Plex for Samsung", "Plex for LG",
	// Third-party players that name themselves to every server
	"Infuse", "Kodi",
}

// Format vocabularies, in the media server names diagnose uses
// (diagnose.NormalizeNames).
var (
	Containers  = []string{"mkv", "mp4", "m4v", "ts", "avi", "webm", "mov"}
	VideoCodecs = []string{"hevc", "h264", "av1", "vp9", "vp8", "mpeg2video", "mpeg4", "vc1"}
	// VideoProfiles is the video's bit depth class: the stream data the
	// service reads names no codec profile, and the bit depth is what decides
	// between them on the players the catalogue covers.
	VideoProfiles = []string{"8bit", "10bit", "12bit"}
	// Ranges are Jellyfin's VideoRangeType values.
	Ranges = []string{"SDR", "HDR10", "HDR10Plus", "HLG", "DOVI", "DOVIWithHDR10", "DOVIWithHLG", "DOVIWithSDR",
		"DOVIWithEL", "DOVIWithHDR10Plus", "DOVIWithELHDR10Plus", "DOVIInvalid"}
	// DVProfiles are the Dolby Vision profiles in use; "none" for a file
	// without Dolby Vision.
	DVProfiles  = []string{"4", "5", "7", "8", "9", "10"}
	AudioCodecs = []string{"dts", "truehd", "ac3", "eac3", "aac", "flac", "opus", "mp3", "vorbis", "alac",
		"pcm_s16le", "pcm_s24le"}
	// Subtitles is empty in schema 1: the stream data the service reads
	// carries no subtitle format, so every row says "unknown".
	Subtitles = []string{}
)

// Outcomes.
const (
	ForecastDirect    = "direct"
	ForecastTranscode = "transcode" // the media server would not play it directly (a repackage counts)

	ObservedDirectPlay   = "direct_play"
	ObservedDirectStream = "direct_stream"
	ObservedTranscode    = "transcode"

	// Matches: what the deciding evidence says of the shipped profile.
	MatchAgrees       = "agrees"
	MatchContradicts  = "contradicts"
	MatchNotInProfile = "not_in_profile" // the profile does not say, or no shipped profile is bound
	// MatchNotJudged: the evidence says nothing of the profile — only a
	// streaming limit or the subtitle track stopped direct play
	// (besideTheFile), the server gave no reason, or it named a delivery
	// method this version does not know.
	MatchNotJudged = "not_judged"
)

var (
	forecastValues = []string{ForecastDirect, ForecastTranscode, Unknown}
	observedValues = []string{ObservedDirectPlay, ObservedDirectStream, ObservedTranscode, None, Unknown}
	matchValues    = []string{MatchContradicts, MatchNotInProfile, MatchNotJudged, MatchAgrees}
	hdrValues      = []string{diagnose.HDRKept, diagnose.HDRSDR, diagnose.HDRUnknown, diagnose.HDRNone}
)

// reasonNames are the media server's transcode reasons the report may carry:
// the ones diagnose knows, and "other" for any it does not.
func reasonNames() []string {
	out := []string{Other}
	for k := range diagnose.ReasonNames() {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

var (
	// AppVersionPattern is the only shape an app or server version takes in
	// the report; anything else is "unknown".
	AppVersionPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,3}$`)
	// ServiceVersionPattern also admits this service's own pre-release tags.
	ServiceVersionPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,3}(-(dev|alpha|beta|rc)(\.?[0-9]+)?)?$`)
)

// AllowedValue says whether value may stand in the report's field (its JSON
// key; an array element counts as its array's key). A field it does not know
// allows nothing.
func AllowedValue(field, value string) bool {
	switch field {
	case "service":
		return value == Unknown || ServiceVersion(value)
	case "kind":
		return value == Unknown || slices.Contains(diagnose.ServerKinds, value)
	case "version", "app_version":
		return value == Unknown || Version(value)
	case "profile_id":
		return value == Unknown || slices.Contains(ShippedProfileIDs, value)
	case "app":
		return value == Other || slices.Contains(KnownApps, value)
	case "container":
		return in(value, Containers, Unknown, Other)
	case "video":
		return in(value, VideoCodecs, Unknown, Other)
	case "video_profile":
		return in(value, VideoProfiles, Unknown)
	case "range":
		return in(value, Ranges, Unknown, Other)
	case "dv_profile":
		return in(value, DVProfiles, None, Unknown, Other)
	case "audio":
		return in(value, AudioCodecs, None, Unknown, Other)
	case "subtitle":
		return in(value, Subtitles, Unknown)
	case "forecast":
		return slices.Contains(forecastValues, value)
	case "forecast_reasons", "observed_reasons":
		return slices.Contains(reasonNames(), value)
	case "hdr_outcome":
		return slices.Contains(hdrValues, value)
	case "observed":
		return slices.Contains(observedValues, value)
	case "matches":
		return slices.Contains(matchValues, value)
	}
	return false
}

func in(v string, list []string, extra ...string) bool {
	return slices.Contains(list, v) || slices.Contains(extra, v)
}

// pick is v when the vocabulary lists it, else "other"; empty is "unknown".
func pick(v string, list []string) string {
	switch {
	case v == "":
		return Unknown
	case slices.Contains(list, v):
		return v
	}
	return Other
}

// version is v in the strict version shape, or "unknown". Nothing is cut off:
// "0.20.1-beta" is not 0.20.1 and must not be reported as it.
func version(v string) string {
	v = strings.TrimSpace(v)
	if Version(v) {
		return v
	}
	return Unknown
}

// serverVersion is version for the media server's own version. A Plex server
// ends its version in "-" and a commit hash, which is dropped first.
func serverVersion(kind, v string) string {
	if pickKind(kind) == "plex" {
		v, _, _ = strings.Cut(v, "-")
	}
	return version(v)
}

// Version says whether v may stand as an app or server version: the strict
// shape, and not four numbers of 0..255 — that reads as an IPv4 address, and
// an app that put an address in its version would leak it.
func Version(v string) bool {
	return AppVersionPattern.MatchString(v) && !addressLike(v)
}

// ServiceVersion says whether v may stand as this service's version.
func ServiceVersion(v string) bool {
	base, _, _ := strings.Cut(v, "-")
	return ServiceVersionPattern.MatchString(v) && !addressLike(base)
}

func addressLike(v string) bool {
	parts := strings.Split(v, ".")
	if len(parts) != 4 {
		return false
	}
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 255 {
			return false
		}
	}
	return true
}

// reasonsOf maps the server's reasons into the vocabulary, each once, sorted:
// a reason diagnose does not know becomes "other".
func reasonsOf(reasons []string) []string {
	known := diagnose.ReasonNames()
	out := []string{}
	for _, x := range reasons {
		v := Other
		for k := range known {
			if strings.EqualFold(k, strings.TrimSpace(x)) {
				v = k
				break
			}
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}
