// Package diagnose decides, for one file and one device, whether the file is
// expected to direct-play, why not, and what the least lossy remedy is.
//
// It never claims more than its evidence. Every verdict names where the
// device knowledge came from; knowledge that conflicts or is missing yields
// "unknown", and "unknown" never leads to a write.
package diagnose

import (
	"fmt"
	"strings"
	"unicode"
)

// File is the media-server-neutral description of one playable file.
type File struct {
	ItemID   string `json:"item_id"`
	SourceID string `json:"source_id"`
	Title    string `json:"title"`
	// Kind is KindMovie or KindEpisode as the media server lists the item;
	// empty when the server does not say.
	Kind string `json:"kind,omitempty"`
	// SourceOrder is this file's place in the media server's own list of
	// the item's versions, 0 for the first: the one it plays by default.
	SourceOrder int    `json:"source_order,omitempty"`
	Path        string `json:"path"`
	Container   string `json:"container"`
	Size        int64  `json:"size"`
	// MTime is the file's modification time in Unix seconds, read by the
	// service itself through the library root when a report is built with
	// forecasts on; 0 when it was not read (the file is not reachable).
	MTime int64   `json:"mtime,omitempty"`
	Video *Video  `json:"video,omitempty"`
	Audio []Audio `json:"audio,omitempty"`
	// Subtitles are the file's subtitle tracks, inside the file and beside it
	// (External), as the media server lists them. Reports made before this
	// field existed have none.
	Subtitles []Subtitle `json:"subtitles,omitempty"`
}

// Media kinds of a File.
const (
	KindMovie   = "movie"
	KindEpisode = "episode"
)

// KindOf maps a media server's item type ("Movie" and "Episode" on Jellyfin
// and Emby, "movie" and "episode" on Plex) to a File kind; any other type is
// "" (not said).
func KindOf(serverType string) string {
	switch strings.ToLower(serverType) {
	case KindMovie:
		return KindMovie
	case KindEpisode:
		return KindEpisode
	}
	return ""
}

type Video struct {
	Codec              string `json:"codec"`
	Range              string `json:"range"` // the media server's own label, kept for display
	Width              int    `json:"width"`
	Height             int    `json:"height"`
	BitDepth           int    `json:"bit_depth"`
	DVProfile          int    `json:"dv_profile,omitempty"` // 0 = not Dolby Vision
	DVEnhancementLayer bool   `json:"dv_enhancement_layer,omitempty"`
	DVCompatID         int    `json:"dv_compat_id,omitempty"` // 1 = HDR10 base, 2 = SDR, 4 = HLG, 6 = HDR10 (Blu-ray)
}

type Audio struct {
	Index    int    `json:"index"`
	Codec    string `json:"codec"`
	Profile  string `json:"profile,omitempty"`
	Channels int    `json:"channels"`
	Language string `json:"language,omitempty"`
	Default  bool   `json:"default,omitempty"`
}

// Subtitle is one subtitle track. Index is the stream's index inside the film
// file, as ffprobe counts it: the adapters convert a media server's own number
// (mediaserver.FilmIndex), which moves when a file is added beside the film.
// For an external track it is the server's number, or nothing, and names no
// track of the film. Codec is Jellyfin's name ("ass", "ssa", "subrip"; Plex
// and external files may say "srt").
type Subtitle struct {
	Index    int    `json:"index"`
	Codec    string `json:"codec"`
	Language string `json:"language,omitempty"`
	// Title is the track's own title tag ("Signs", a translator's name), when
	// the media server gives one: untrusted text, put into words only through
	// SubtitleWords.
	Title   string `json:"title,omitempty"`
	Default bool   `json:"default,omitempty"`
	Forced  bool   `json:"forced,omitempty"`
	// External: a separate file beside the film, not a track inside it.
	External bool `json:"external,omitempty"`
	// Path is where the media server lists an external track's file; "" for a
	// track inside the film, or when the server does not say (Plex). Never
	// stored or served: it only tells this service's own files from others.
	Path string `json:"-"`
	// PathGiven: the media server gave a Path. It is what a stored report
	// keeps in the path's place (the server sets it when it makes the report).
	PathGiven bool `json:"path_given,omitempty"`
	// Own: the external SRT file is one this service made from the film's
	// styled track and still keeps beside it (the server marks it, from its
	// fix records).
	Own bool `json:"own,omitempty"`
	// OwnTrack, with Own, is the film's track that file was made from, as its
	// fix was asked for; nil = the one the film's own flags choose.
	OwnTrack *SubtitleTrack `json:"own_track,omitempty"`
}

// SubtitleTrack names one subtitle track inside a film: what a fix of that
// track is asked for with. Index is Subtitle.Index. A negative one stands in a
// record stored while the media server's own number was kept there: which track
// of the film it meant is not known, so it names none (a store migration marks
// them). Title is the track's title tag as the server gave it, on one line:
// the fix checks it against the film (SameTitle). Untrusted text.
type SubtitleTrack struct {
	Index    int    `json:"index"`
	Language string `json:"language,omitempty"`
	Title    string `json:"title,omitempty"`
}

// trackOf names track t of a film.
func trackOf(t Subtitle) *SubtitleTrack {
	return &SubtitleTrack{Index: t.Index, Language: t.Language, Title: cleanTitle(t.Title)}
}

// SameTrack: both name the same track, or neither names one.
func SameTrack(a, b *SubtitleTrack) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// Evidence tiers, strongest first (architecture decision D2).
const (
	TierObservedThisFile  = 1 // the server recorded this device playing this file
	TierObservedSameClass = 2 // same class of file, or a test clip, judged by the server record
	TierCapturedProfile   = 3 // the device's own profile captured from a live session
	TierCommunityProfile  = 4 // a shared profile keyed by model + client + version
	TierQuestionnaire     = 5 // the user's answers; always shown as unverified

	// TierForecast is the media server's own answer for this file, asked with
	// the player's own device report. Stored reports carry the numbers above,
	// so it got a new one: compare tiers with EvidenceRank, never by number. A
	// profile in the catalogue cannot have it.
	TierForecast = 6
)

// EvidenceRank orders tiers, strongest (lowest) first.
func EvidenceRank(tier int) int {
	switch tier {
	case TierObservedThisFile:
		return 1
	case TierObservedSameClass:
		return 2
	case TierForecast:
		return 3
	case TierCapturedProfile:
		return 4
	case TierCommunityProfile:
		return 5
	case TierQuestionnaire:
		return 6
	}
	return 7 // unknown: the weakest
}

// Profile is what is known about one device + player combination. Profiles
// are data (CC0); they hold no logic.
type Profile struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Device        string `json:"device"`
	Client        string `json:"client"`
	ClientVersion string `json:"client_version,omitempty"`
	// MatchClients are the app names the media server reports for this player
	// ("Jellyfin Android TV"). A report for a device with players bound hears
	// only those players; otherwise observed playback of these apps counts,
	// except a player bound to another device.
	MatchClients []string `json:"match_clients,omitempty"`
	// Server is the kind of media server the player's app talks to
	// ("jellyfin", "emby", "plex"); the catalogue offers the profile only
	// while that kind is connected. Empty: any server.
	Server      string   `json:"server,omitempty"`
	Tier        int      `json:"tier"`
	Verified    bool     `json:"verified"`
	CheckedOn   string   `json:"checked_on,omitempty"` // date; knowledge expires when client or firmware changes
	Source      string   `json:"source"`
	Containers  []string `json:"containers"`
	VideoCodecs []string `json:"video_codecs"`
	DVProfiles  []int    `json:"dolby_vision_profiles"`
	// DVBaseLayerFallback: the player shows the HDR10/SDR base layer of a
	// Dolby Vision file it cannot decode as Dolby Vision, without transcoding.
	DVBaseLayerFallback bool `json:"dolby_vision_base_layer_fallback"`
	// DVRangeTypes says what happens to a Dolby Vision file of any profile by
	// the range type Jellyfin gives it ("DOVIWithELHDR10Plus", "DOVIInvalid"):
	// DVDirect, DVTranscodeHDR or DVTranscodeSDR. It wins over DVProfiles; a
	// type it does not list follows DVProfiles. A transcode on profile 7 gives
	// the dv_profile_7 finding; on any other profile, dv_range_type.
	DVRangeTypes map[string]string `json:"dolby_vision_range_types,omitempty"`
	// RefusedRangeTypes are the range types without Dolby Vision ("HDR10Plus")
	// that the player does not direct-play; a file of such a type is
	// transcoded. Only HDR10, HDR10Plus and HLG may be listed.
	RefusedRangeTypes []string `json:"refused_range_types,omitempty"`
	AudioCodecs       []string `json:"audio_codecs"`
	// SubtitleBurnIn are the subtitle formats, by Jellyfin's codec name, the
	// player shows only by burning them into the video (a full transcode).
	// Only ass and ssa may be listed in this version.
	SubtitleBurnIn []string `json:"subtitle_burn_in,omitempty"`
	// NotKnown lists formats nobody has checked on this device. A file that
	// depends on one gets the verdict "unknown" instead of a guess either way.
	NotKnown struct {
		Containers  []string `json:"containers,omitempty"`
		VideoCodecs []string `json:"video_codecs,omitempty"`
		AudioCodecs []string `json:"audio_codecs,omitempty"`
	} `json:"not_known,omitempty"`
	// PlayerSettings names the player app's own settings that stop direct or
	// smooth play without any fault in the file. Optional.
	PlayerSettings *PlayerSettings `json:"player_settings,omitempty"`
	Notes          string          `json:"notes,omitempty"`
}

// PlayerSettings are where the player app keeps the settings to check before
// a file is blamed: each a path through the app's menus as a person reads it
// ("Settings → Playback → Refresh rate switching"). Names only, never a
// command; fill them from the app itself, never by guess.
type PlayerSettings struct {
	// RefreshRateSwitching: the app's own switch that changes the display's
	// refresh rate to the film's; off, 24p plays at 60 Hz and judders.
	RefreshRateSwitching string `json:"refresh_rate_switching,omitempty"`
	// MaxBitrate: the app's maximum streaming bitrate; a file above it is
	// transcoded for its bitrate alone.
	MaxBitrate string `json:"max_bitrate,omitempty"`
	// DefaultMaxBitrateMbps: that maximum as the app ships, in Mbit/s, when
	// measured; 0 when not.
	DefaultMaxBitrateMbps int `json:"default_max_bitrate_mbps,omitempty"`
}

// maxSettingLen bounds a setting's menu path: a path, not a paragraph.
const maxSettingLen = 120

// MaxBitrateSetting is where the app keeps its maximum bitrate, "" when the
// profile does not say.
func (p Profile) MaxBitrateSetting() string {
	if p.PlayerSettings == nil {
		return ""
	}
	return p.PlayerSettings.MaxBitrate
}

// RefreshRateSetting is where the app keeps its refresh-rate switching, ""
// when the profile does not say.
func (p Profile) RefreshRateSetting() string {
	if p.PlayerSettings == nil {
		return ""
	}
	return p.PlayerSettings.RefreshRateSwitching
}

func validPlayerSettings(s *PlayerSettings) error {
	if s == nil {
		return nil
	}
	for _, f := range []struct{ name, v string }{
		{"refresh_rate_switching", s.RefreshRateSwitching}, {"max_bitrate", s.MaxBitrate},
	} {
		if len([]rune(f.v)) > maxSettingLen {
			return fmt.Errorf("player_settings.%s: longer than %d characters", f.name, maxSettingLen)
		}
		if strings.IndexFunc(f.v, unicode.IsControl) >= 0 {
			return fmt.Errorf("player_settings.%s: control characters are not allowed", f.name)
		}
		if f.v != "" && strings.TrimSpace(f.v) == "" {
			return fmt.Errorf("player_settings.%s: blank", f.name)
		}
	}
	if s.DefaultMaxBitrateMbps != 0 && (s.DefaultMaxBitrateMbps < 1 || s.DefaultMaxBitrateMbps > 1000) {
		return fmt.Errorf("player_settings.default_max_bitrate_mbps: must be 1..1000")
	}
	if *s == (PlayerSettings{}) {
		return fmt.Errorf("player_settings: empty — leave it out when no setting is known")
	}
	return nil
}

// FindingHDRRangeType: the file's HDR type (without Dolby Vision) is one the
// profile lists in RefusedRangeTypes.
const FindingHDRRangeType = "hdr_range_type"

// FindingDVRangeType: a Dolby Vision file of a profile other than 7 whose
// range type the profile lists in DVRangeTypes as transcoded. Report only.
const FindingDVRangeType = "dv_range_type"

// ActionHDR10PlusToHDR10 is the action of an hdr_range_type finding for a
// plain HDR10+ file on a player that plays HDR10: a copy without the HDR10+
// dynamic metadata.
const ActionHDR10PlusToHDR10 = "hdr10plus_to_hdr10"

// ExplainHDR10PlusToHDR10 is what that fix does and does not do.
const ExplainHDR10PlusToHDR10 = "Removing the HDR10+ dynamic metadata leaves HDR10, which this device plays directly. " +
	"A new copy is written with the picture unchanged, bit for bit: only the HDR10+ dynamic metadata is dropped, and " +
	"the HDR10 static metadata stays. The original stays beside the copy or, in a library where you chose to replace originals, " +
	"is kept hidden for undo and may be deleted later. File analysis first confirms the file carries HDR10+ metadata."

// FindingContainer: the file's container is one the profile does not list.
const FindingContainer = "container"

// ActionRemuxContainer is the action of a container finding the remux fix
// removes: every stream copied unchanged into a Matroska file beside the
// original.
const ActionRemuxContainer = "remux_container"

// remuxTarget is the only container a remux writes (fix.SiblingPath names
// every copy .mkv); a profile that does not list it gains nothing from one.
const remuxTarget = "mkv"

// Explanations of the container finding.
const (
	// ExplainRemuxContainer is what the remux does and does not do.
	ExplainRemuxContainer = "Every stream this device plays can be copied unchanged, bit for bit, into a Matroska (.mkv) file, " +
		"which this device plays: only the file type changes. A copy is written beside the original and the original is not " +
		"touched. File analysis first confirms that every stream of the file can be carried."
	// explainRemuxNoMKV: the profile does not list Matroska.
	explainRemuxNoMKV = "This device's profile does not list Matroska, the only file type a copy is written in, " +
		"so moving the streams into another container would not help; this version reports it and changes nothing."
)

// explainRemuxAlso: another finding stops direct play too.
func explainRemuxAlso(reason string) string {
	return "This file has another problem too (" + reason + ") that also stops direct play, " +
		"so moving the streams into another container alone would not help; this version reports it and changes nothing."
}

// explainRemuxOtherCause: the media server, in its answer or when the file
// was played (who), named another reason too.
func explainRemuxOtherCause(who string, reasons []string) string {
	words := make([]string, len(reasons))
	for i, x := range reasons {
		words[i] = plainReason(x)
	}
	return who + " names another reason this file does not play directly (" + strings.Join(words, ", ") +
		"), so moving the streams into another container alone would not help; this version reports it and changes nothing."
}

// explainRemuxNotNamed: the media server's answer does not name the file type.
const explainRemuxNotNamed = "Jellyfin's answer does not name the file type as the reason this file does not play directly, " +
	"so moving the streams into another container may not help; this version reports it and changes nothing."

// What a player does with a Dolby Vision range type (Profile.DVRangeTypes).
const (
	DVDirect       = "direct"
	DVTranscodeHDR = "transcode_hdr"
	DVTranscodeSDR = "transcode_sdr"
)

// dvRangeTypes are the Dolby Vision values of Jellyfin's VideoRangeType.
var dvRangeTypes = []string{"DOVI", "DOVIWithHDR10", "DOVIWithHLG", "DOVIWithSDR", "DOVIWithEL",
	"DOVIWithHDR10Plus", "DOVIWithELHDR10Plus", "DOVIInvalid"}

func validRangeTypes(m map[string]string) error {
	for k, v := range m {
		known := false
		for _, t := range dvRangeTypes {
			known = known || k == t
		}
		if !known {
			return fmt.Errorf("dolby_vision_range_types: %q is not a Dolby Vision range type of Jellyfin", k)
		}
		if v != DVDirect && v != DVTranscodeHDR && v != DVTranscodeSDR {
			return fmt.Errorf("dolby_vision_range_types: %s must be direct, transcode_hdr or transcode_sdr", k)
		}
	}
	return nil
}

// refusableRangeTypes are the values of Jellyfin's VideoRangeType without
// Dolby Vision that a profile may list as refused. SDR is not one: a player
// that refuses SDR plays nothing.
var refusableRangeTypes = []string{"HDR10", "HDR10Plus", "HLG"}

func validRefusedRangeTypes(list []string) error {
	for _, k := range list {
		known := false
		for _, t := range refusableRangeTypes {
			known = known || k == t
		}
		if !known {
			return fmt.Errorf("refused_range_types: %q is not one of HDR10, HDR10Plus, HLG (Dolby Vision types belong in dolby_vision_range_types)", k)
		}
	}
	return nil
}

// ServerKinds are the values a profile's server field may take: the media
// server kinds this build knows, as their adapters name them.
var ServerKinds = []string{"emby", "jellyfin", "plex"}

func hasExact(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// OfferedFor says whether the catalogue offers the profile while a media
// server of the given kind is connected. A profile that names no server is
// offered for every kind.
func (p Profile) OfferedFor(kind string) bool {
	return p.Server == "" || p.Server == kind
}

// Validate rejects a profile the engine cannot reason from.
func (p Profile) Validate() error {
	switch {
	case p.ID == "" || p.Name == "":
		return fmt.Errorf("profile: id and name are required")
	case p.Tier < TierObservedThisFile || p.Tier > TierQuestionnaire:
		return fmt.Errorf("profile %s: tier must be 1..5", p.ID)
	case p.Source == "":
		return fmt.Errorf("profile %s: source is required — a verdict must say where its knowledge came from", p.ID)
	case len(p.Containers) == 0 || len(p.VideoCodecs) == 0 || len(p.AudioCodecs) == 0:
		return fmt.Errorf("profile %s: containers, video_codecs and audio_codecs must be listed", p.ID)
	case p.Verified && p.CheckedOn == "":
		return fmt.Errorf("profile %s: a verified profile needs checked_on", p.ID)
	case p.Server != "" && !hasExact(ServerKinds, p.Server):
		return fmt.Errorf("profile %s: server must be one of %s", p.ID, strings.Join(ServerKinds, ", "))
	}
	if err := validRangeTypes(p.DVRangeTypes); err != nil {
		return fmt.Errorf("profile %s: %w", p.ID, err)
	}
	if err := validRefusedRangeTypes(p.RefusedRangeTypes); err != nil {
		return fmt.Errorf("profile %s: %w", p.ID, err)
	}
	if err := validPlayerSettings(p.PlayerSettings); err != nil {
		return fmt.Errorf("profile %s: %w", p.ID, err)
	}
	if err := validSubtitleBurnIn(p.SubtitleBurnIn); err != nil {
		return fmt.Errorf("profile %s: %w", p.ID, err)
	}
	return nil
}

type Verdict string

const (
	DirectPlay   Verdict = "direct_play_expected"
	NoDirectPlay Verdict = "will_not_direct_play"
	Degraded     Verdict = "plays_with_reduced_quality" // plays without transcoding, but not as authored
	Unknown      Verdict = "unknown"
)

// Remedy classes, least intrusive first.
const (
	RemedyNone       = "none"
	RemedyAdvice     = "advice"               // zero conversion: a setting, another track, another player
	RemedyLossless   = "lossless"             // rewrite that keeps every sample
	RemedyNeedsCheck = "needs_analysis"       // lossless or lossy depends on what the file analysis finds
	RemedyLossy      = "lossy_needs_approval" // file analysis found the fix loses picture data; only by approval
	RemedyAdditive   = "additive"             // adds a compatible track, removes nothing
	RemedyReportOnly = "report_only"          // no safe automatic remedy in this version
)

type Finding struct {
	Code    string `json:"code"`
	Reason  string `json:"reason"`
	Remedy  string `json:"remedy"`
	Action  string `json:"action,omitempty"` // name of a primitive recipe, when one exists
	Explain string `json:"explain"`
	// SubtitleTrack is the track a subtitle_burn_in finding is about when
	// something beyond the file's own flags named it (the playback that had it
	// on, or a person's pick); nil otherwise: the track is then SidecarSource's.
	SubtitleTrack *SubtitleTrack `json:"subtitle_track,omitempty"`
	// SubtitleChoices are the tracks a person may pick from, on a
	// subtitle_burn_in finding the evidence could not pin to one
	// (ApplySubtitlePicks). With SubtitleTrack beside them, that one is the
	// person's pick. Absent when there is nothing to pick.
	SubtitleChoices []SubtitleChoice `json:"subtitle_choices,omitempty"`
}

type Provenance struct {
	Tier          int    `json:"tier"`
	ProfileID     string `json:"profile_id"`
	Source        string `json:"source"`
	Verified      bool   `json:"verified"`
	ClientVersion string `json:"client_version,omitempty"`
	CheckedOn     string `json:"checked_on,omitempty"`
}

type Result struct {
	File       File       `json:"file"`
	Verdict    Verdict    `json:"verdict"`
	Findings   []Finding  `json:"findings"`
	Provenance Provenance `json:"provenance"`
	// Evidence is set by ExplainEvidence, in a report made with forecasts on.
	Evidence *Evidence `json:"evidence,omitempty"`

	// rulesVerdict is the verdict of the rules when only the media server's
	// answer turned it into "will not direct play"; observed direct playback
	// gives it back (ApplyObservations).
	rulesVerdict Verdict
}

func has(list []string, v string) bool {
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

func hasInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Diagnose applies one profile to one file.
func Diagnose(f File, p Profile) Result {
	r := Result{File: f, Verdict: DirectPlay, Findings: []Finding{},
		Provenance: Provenance{Tier: p.Tier, ProfileID: p.ID, Source: p.Source, Verified: p.Verified,
			ClientVersion: p.ClientVersion, CheckedOn: p.CheckedOn}}
	worst := func(v Verdict) {
		// One definite blocker settles the verdict even if something else is unknown.
		rank := map[Verdict]int{DirectPlay: 0, Degraded: 1, Unknown: 2, NoDirectPlay: 3}
		if rank[v] > rank[r.Verdict] {
			r.Verdict = v
		}
	}
	verdicts := []Verdict{} // each finding's own verdict, by index
	add := func(v Verdict, fd Finding) {
		r.Findings = append(r.Findings, fd)
		verdicts = append(verdicts, v)
		worst(v)
	}

	if f.Video == nil {
		add(Unknown, Finding{Code: "no_video_info", Reason: "the media server reported no video stream",
			Remedy: RemedyNone, Explain: "Nothing can be said about this file until the server has scanned it."})
		return r
	}
	// "Not known" is about the profile, not the file: the reason names the
	// thing in plain words and says how to find out. The page puts the
	// device's own name in place of "this device".
	notKnown := func(kind, value string) {
		add(Unknown, Finding{Code: "not_known_" + kind,
			Reason:  NotKnownReason(kind, value),
			Remedy:  RemedyNone,
			Explain: "The device profile does not say yet; nothing is wrong with the file."})
	}
	if has(p.NotKnown.Containers, f.Container) {
		notKnown("container", f.Container)
	} else if f.Container != "" && !has(p.Containers, f.Container) {
		add(NoDirectPlay, Finding{Code: FindingContainer, Reason: "container " + f.Container + " is not played by this device",
			Remedy: RemedyLossless, Action: ActionRemuxContainer, Explain: ExplainRemuxContainer})
	}
	v := f.Video
	if has(p.NotKnown.VideoCodecs, v.Codec) {
		notKnown("video_codec", v.Codec)
	} else if !has(p.VideoCodecs, v.Codec) {
		add(NoDirectPlay, Finding{Code: "video_codec", Reason: "video codec " + v.Codec + " is not decoded by this device",
			Remedy:  RemedyReportOnly,
			Explain: "Only a re-encode would help; this version reports it and changes nothing."})
	}
	// A range type the player refuses, for a file without Dolby Vision; the
	// Dolby Vision rules below judge every file that has it. The match is
	// exact: DOVIWithHDR10Plus is not HDR10Plus.
	if v.DVProfile == 0 && v.Range != "" && has(p.RefusedRangeTypes, v.Range) {
		fd := Finding{Code: FindingHDRRangeType, Reason: "HDR type " + v.Range + " is not played by this device",
			Remedy: RemedyReportOnly, Explain: "Only a re-encode would change the HDR type; this version reports it and changes nothing."}
		if strings.EqualFold(v.Range, "HDR10Plus") && !has(p.RefusedRangeTypes, "HDR10") {
			fd.Remedy, fd.Action, fd.Explain = RemedyLossless, ActionHDR10PlusToHDR10, ExplainHDR10PlusToHDR10
		}
		add(NoDirectPlay, fd)
	}
	byRange := "" // what the profile says of this Dolby Vision file's range type
	if v.DVProfile != 0 {
		byRange = p.DVRangeTypes[v.Range]
	}
	if byRange != DVDirect && (byRange != "" || (v.DVProfile != 0 && !hasInt(p.DVProfiles, v.DVProfile))) {
		switch {
		case v.DVProfile != 7 && (byRange == DVTranscodeHDR || byRange == DVTranscodeSDR):
			reason := fmt.Sprintf("Dolby Vision profile %d (range type %s) is not played by this device", v.DVProfile, v.Range)
			if byRange == DVTranscodeHDR {
				reason += "; the transcode keeps HDR"
			} else {
				reason += "; the transcode drops to SDR"
			}
			add(NoDirectPlay, Finding{Code: FindingDVRangeType, Reason: reason, Remedy: RemedyReportOnly,
				Explain: "There is no lossless conversion for this; this version reports it and changes nothing."})
		case v.DVProfile == 7:
			reason := "Dolby Vision profile 7 (dual layer) is not played by this device"
			switch byRange {
			case DVTranscodeHDR:
				reason += "; the transcode keeps HDR"
			case DVTranscodeSDR:
				reason += "; the transcode drops to SDR"
			}
			add(NoDirectPlay, Finding{Code: FindingDVProfile7,
				Reason: reason,
				Remedy: RemedyNeedsCheck, Action: "dv_p7_to_p81",
				Explain: "Converting to profile 8.1 keeps the picture and the dynamic metadata. If the second layer is a minimal one (MEL) nothing visible is lost; if it is a full one (FEL) its extra picture data is dropped, so that case waits for approval. Which one this file has is known only after analysing the file itself."})
		case v.DVProfile == 5:
			add(NoDirectPlay, Finding{Code: "dv_profile_5",
				Reason:  "Dolby Vision profile 5 has no HDR10 fallback layer and is not played by this device",
				Remedy:  RemedyReportOnly,
				Explain: "There is no lossless conversion for profile 5; this version reports it and changes nothing."})
		case p.DVBaseLayerFallback && (v.DVCompatID == 1 || v.DVCompatID == 6 || v.DVCompatID == 2 || v.DVCompatID == 4):
			add(Degraded, Finding{Code: "dv_fallback",
				Reason:  fmt.Sprintf("Dolby Vision profile %d is shown as its base layer on this device", v.DVProfile),
				Remedy:  RemedyNone,
				Explain: "The file plays without transcoding, without Dolby Vision. No conversion would add it back."})
		default:
			add(Unknown, Finding{Code: "dv_profile_unlisted",
				Reason: fmt.Sprintf("the profile does not say what this device does with Dolby Vision profile %d", v.DVProfile),
				Remedy: RemedyNone, Explain: "Play a file of this kind once and the doctor will read the result from the server."})
		}
	}
	if len(f.Audio) > 0 {
		sel := f.Audio[0]
		for _, a := range f.Audio {
			if a.Default {
				sel = a
				break
			}
		}
		if has(p.NotKnown.AudioCodecs, sel.Codec) {
			notKnown("audio_codec", sel.Codec)
		} else if !has(p.AudioCodecs, sel.Codec) {
			var alt *Audio
			for i := range f.Audio {
				if has(p.AudioCodecs, f.Audio[i].Codec) {
					alt = &f.Audio[i]
					break
				}
			}
			if alt != nil {
				add(NoDirectPlay, Finding{Code: "audio_default_track",
					Reason:  "the default audio track (" + sel.Codec + ") is not played by this device, but the file already has a compatible one (" + alt.Codec + ")",
					Remedy:  RemedyAdvice,
					Explain: "Choose the compatible track in the player, or let the doctor make it the default one — no conversion needed."})
			} else {
				// settleAudio decides below whether the added track is offered.
				add(NoDirectPlay, Finding{Code: FindingAudioCodec,
					Reason: "no audio track in a format this device plays (default is " + sel.Codec + ")",
					Remedy: RemedyAdditive, Action: ActionAddAudioTrack, Explain: explainAudioBefore})
			}
		}
	}
	if t, ok := DeliveredSubtitle(f); ok && has(p.SubtitleBurnIn, t.Codec) {
		add(NoDirectPlay, subtitleFinding(f, t, burnInReason(t)))
	}
	settleRemux(&r, verdicts, p)
	settleAudio(&r, verdicts, p)
	return r
}

// settleRemux decides, once every finding of r is known, whether its
// container finding is a remux the doctor can carry out: only when it is the
// one finding that stops direct play (no other with the verdict "will not
// direct play" or "unknown") and the profile lists Matroska, the file type of
// every copy. Otherwise it is report only and says why (E2 plan, design
// choice). verdicts holds each finding's own verdict.
func settleRemux(r *Result, verdicts []Verdict, p Profile) {
	at := -1
	for i, f := range r.Findings {
		if f.Code == FindingContainer && f.Action == ActionRemuxContainer {
			at = i
		}
	}
	if at < 0 {
		return
	}
	other := ""
	for i, f := range r.Findings {
		if i != at && (verdicts[i] == NoDirectPlay || verdicts[i] == Unknown) {
			other = f.Reason
			break
		}
	}
	f := &r.Findings[at]
	switch {
	case other != "":
		f.Remedy, f.Action, f.Explain = RemedyReportOnly, "", explainRemuxAlso(other)
	case !has(p.Containers, remuxTarget):
		f.Remedy, f.Action, f.Explain = RemedyReportOnly, "", explainRemuxNoMKV
	}
}

// Summary is the top of a report.
type Summary struct {
	Files     int              `json:"files"`
	ByVerdict map[string]int   `json:"by_verdict"`
	ByFinding map[string]int   `json:"by_finding"`
	ByRemedy  map[string]int   `json:"by_remedy"`
	Bytes     map[string]int64 `json:"bytes_by_verdict"`
}

// Report diagnoses a whole library for a profile; observed playback, when
// there is any, overrides the forecast (see ApplyObservations).
func Report(files []File, p Profile, obs ...Observation) ([]Result, Summary) {
	out := DiagnoseAll(files, p)
	ApplyObservations(out, obs)
	ApplyPlayerSettings(out, nil, obs, p.MaxBitrateSetting())
	return out, Summarize(out)
}

// DiagnoseAll applies one profile to every file, before any evidence.
func DiagnoseAll(files []File, p Profile) []Result {
	out := make([]Result, 0, len(files))
	for _, f := range files {
		out = append(out, Diagnose(f, p))
	}
	return out
}
