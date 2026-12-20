// Package placement holds the rules for where a fixed file goes and when a
// kept original may be purged: the four per-library presets of the seeding
// decision (docs/decisions/2026-11-21-seeding-presets.md, spec §2.13 and
// §3.4). It is pure logic: it reads facts the caller measured and returns
// what may be done and why. It touches no file.
package placement

import (
	"errors"
	"fmt"
	"time"

	"github.com/dc83-lab/playdocarr/internal/words"
)

// Preset is what a library does with a file that needs a fix.
type Preset string

const (
	ReportOnly   Preset = "report_only"
	SideBySide   Preset = "side_by_side"
	ReplaceKeep  Preset = "replace_keep_seeding"
	WaitOneLink  Preset = "wait_for_one_link"
	DefaultLabel        = "direct play"
)

// ReplaceGateOpen: the replace acceptance test (A/A′/B on a real Linux
// filesystem in CI) and the live gate runs have passed and the owner opened
// replace for a release. False in every release so far; while it is false no
// replace preset acts, whatever a probe says (CONTRIBUTING.md). It is the one value
// a release flips: every package that acts on replace reads it, and each has
// only an unexported test hook beside it (never an env var, flag or setting).
const ReplaceGateOpen = false

// Presets in the order the UI lists them.
var Presets = []Preset{ReportOnly, SideBySide, ReplaceKeep, WaitOneLink}

// MaxRetentionDays bounds RetentionDays: a hundred years, far inside what a
// time.Duration holds, so a retention date can never overflow into the past.
const MaxRetentionDays = 36500

func (p Preset) Valid() bool {
	for _, q := range Presets {
		if p == q {
			return true
		}
	}
	return false
}

// Settings are one library's placement settings (spec §3.4).
type Settings struct {
	Preset Preset `json:"preset"`
	// SharedPath: a torrent client seeds directly from this library's files.
	// nil = not answered yet; replace and wait need an answer.
	SharedPath *bool `json:"shared_path"`
	// HoldWhileLinked: no purge while the held original still has another link.
	HoldWhileLinked bool `json:"hold_while_linked"`
	// FloorBytes is the free space that must remain after a fix.
	FloorBytes int64  `json:"floor_bytes"`
	Label      string `json:"label"`
	// RetentionDays is how long a replaced original (and an undone fix's
	// hidden copy) is kept at least, 0 to MaxRetentionDays. 0 means no wait:
	// eligible at the first idle moment after the copy is verified and
	// published (or the undo is done).
	RetentionDays int `json:"retention_days"`
	// AutoPurge is the person's consent, given in advance, that the retention
	// purge runs on this library by itself once a name is eligible
	// (docs/decisions/2026-12-07-originals-choice-at-setup.md). Off = only a
	// person starts a run. Only the owner sets it; agents never do.
	AutoPurge bool `json:"auto_purge"`
	// AutoPurgeSince is when that consent was given. Set by the server when
	// AutoPurge turns on, cleared when it turns off; never taken from a client.
	AutoPurgeSince *time.Time `json:"auto_purge_since"`
	// AddAudioTracks is the owner's approval of this library for the added
	// compatible audio track (roadmap stage 3 (b), "approved per library"):
	// off, that fix is neither offered for its files nor queued, whatever
	// else is approved; on, it is the owner's approval of every file in the
	// library, and no file needs one of its own. It is in addition to the
	// one-time fix consent, never instead. Only the owner sets it; agents
	// never do.
	AddAudioTracks bool `json:"add_audio_tracks"`
	// AddAudioTracksSince is when that approval was given. Set by the server
	// when AddAudioTracks turns on, cleared when it turns off; never taken
	// from a client.
	AddAudioTracksSince *time.Time `json:"add_audio_tracks_since"`
	// MemberDiskReplace is the owner's opt-in to replace this library's files
	// through the disk of a mergerfs pool that holds them
	// (docs/decisions/2026-12-18-replace-via-member-disk.md). It matters only
	// on a root that cannot replace any other way (MemberRootAction), and turns
	// on only where the probe qualifies the pool. Only the owner sets it;
	// agents never do.
	MemberDiskReplace bool `json:"member_disk_replace"`
	// MemberDiskReplaceSince is when that opt-in was given. Set by the server
	// when MemberDiskReplace turns on, cleared when it turns off; never taken
	// from a client.
	MemberDiskReplaceSince *time.Time `json:"member_disk_replace_since"`
}

// Defaults: report only, nothing pre-selected beyond it.
func Defaults() Settings {
	return Settings{Preset: ReportOnly, HoldWhileLinked: true, Label: DefaultLabel, RetentionDays: 14}
}

func (s Settings) Validate() error {
	switch {
	case !s.Preset.Valid():
		return fmt.Errorf("preset must be one of: %s, %s, %s, %s", ReportOnly, SideBySide, ReplaceKeep, WaitOneLink)
	case (s.Preset == ReplaceKeep || s.Preset == WaitOneLink) && s.SharedPath == nil:
		return errors.New("shared_path must be answered before a replace preset is chosen")
	case (s.Preset == ReplaceKeep || s.Preset == WaitOneLink) && *s.SharedPath:
		// Seeding decision item 2: a library a torrent client seeds from
		// directly takes only side by side or report only.
		return errors.New("shared_path: a library a torrent client seeds from directly can only be report only or side by side")
	case s.FloorBytes < 0:
		return errors.New("floor_bytes must not be negative")
	case s.RetentionDays < 0 || s.RetentionDays > MaxRetentionDays:
		return fmt.Errorf("retention_days must be 0 to %d", MaxRetentionDays)
	case s.Label == "" || len(s.Label) > 40:
		return errors.New("label must be 1 to 40 bytes")
	}
	return nil
}

// Facts are what the caller measured about one file just before acting.
type Facts struct {
	// GateOpen: the replace gate passed (spec §2.13). Off in every release so far.
	GateOpen bool
	// ExchangeSupported: the library's trial exchange passed (refused on
	// pooled filesystems such as mergerfs).
	ExchangeSupported bool
	// ExtensionChanges: the fix changes the file's extension, so it cannot
	// take the same name.
	ExtensionChanges bool
	// Links is the original's link count; 0 = unknown.
	Links int
	// SingleLinkScans counts consecutive quiet scans: scans that found the
	// original not seeding (Seeding.Quiet; with no seeding answer, one link).
	SingleLinkScans int
	// Seeding is the seeding answer for the original (internal/seeding);
	// the zero value = not asked, and the link count decides as before.
	Seeding Seeding
	// FreeBytes and NeedBytes: free space on the target and what the fix
	// needs (conversion peak plus the kept copy), before the floor.
	FreeBytes, NeedBytes int64
}

// Seeding answers: whether the original of a fix is still seeding
// (docs/decisions/2026-12-09-seeding-signal-from-arr-history.md).
const (
	SeedingYes     = "seeding"
	SeedingNo      = "not_seeding"
	SeedingUnknown = "not_known"
)

// Seeding sources: which signal gave the answer.
const (
	// SourceQBittorrent: the *arr's import record names the torrent and
	// qBittorrent's state of it decided.
	SourceQBittorrent = "qbittorrent"
	// SourceQBittorrentHint: no import record, but a qBittorrent torrent holds
	// a file of the same name and size. It only ever holds.
	SourceQBittorrentHint = "qbittorrent_hint"
	// SourceLinks: the original's link count, as without connectors.
	SourceLinks = "links"
)

// Seeding is the answer to "is the original still seeding?" as the decisions
// read it: State is SeedingYes, SeedingNo or SeedingUnknown ("" = not asked),
// Source the signal that gave it, Reason the words a person reads.
type Seeding struct {
	State  string
	Source string
	Reason string
}

// Quiet says whether one scan found the original not seeding: a definite
// "not seeding" from qBittorrent, whatever the link count, or otherwise
// exactly one link. Any "seeding" is never quiet. With no answer (the zero
// Seeding) it is the link rule alone: links == 1.
func (s Seeding) Quiet(links int) bool {
	switch {
	case s.State == SeedingYes:
		return false
	case s.State == SeedingNo && s.Source == SourceQBittorrent:
		return true
	}
	return links == 1
}

// Action is what may be done with a file.
type Action string

const (
	None     Action = "none"
	PlaceBy  Action = "side_by_side"
	Exchange Action = "exchange"
)

// Verdict is the action and the reason, shown to the user as is.
type Verdict struct {
	Action Action `json:"action"`
	Reason string `json:"reason,omitempty"`
	// OfferSideBySide: the preset cannot act here, and the report offers
	// `side by side` instead. Never applied silently.
	OfferSideBySide bool `json:"offer_side_by_side,omitempty"`
}

// Decide applies a library's preset to one file.
func Decide(s Settings, f Facts) Verdict {
	if s.Preset == ReportOnly || !s.Preset.Valid() {
		return Verdict{Action: None, Reason: "the library is set to report only"}
	}
	if f.NeedBytes <= 0 {
		return Verdict{Action: None, Reason: "the space this fix needs is unknown"}
	}
	if f.FreeBytes-f.NeedBytes < s.FloorBytes {
		return Verdict{Action: None, Reason: "not enough free space above the floor"}
	}
	if s.Preset == SideBySide {
		return Verdict{Action: PlaceBy}
	}
	offer := func(why string) Verdict { return Verdict{Action: None, Reason: why, OfferSideBySide: true} }
	switch {
	case !f.GateOpen:
		return offer("replacing is not enabled in this release")
	case s.SharedPath == nil:
		return Verdict{Action: None, Reason: "answer whether a torrent client seeds from this library's files"}
	case *s.SharedPath:
		return offer("a torrent client seeds from this library's files, so the file itself must stay")
	case !f.ExchangeSupported:
		return offer("this filesystem refused the trial exchange")
	case f.ExtensionChanges:
		return offer("the fix changes the file's extension")
	case f.Links <= 0:
		return Verdict{Action: None, Reason: "the link count is unknown"}
	}
	if s.Preset == WaitOneLink && (!f.Seeding.Quiet(f.Links) || f.SingleLinkScans < 2) {
		if f.Seeding.State == SeedingYes && f.Seeding.Source != SourceLinks && f.Seeding.Reason != "" {
			return Verdict{Action: None, Reason: "waiting: " + f.Seeding.Reason}
		}
		return Verdict{Action: None, Reason: fmt.Sprintf("waiting: the original has %d links", f.Links)}
	}
	return Verdict{Action: Exchange}
}

// Recommended is the preset that carries the recommended mark. Before the
// gate opens only `side by side` can act; after it, `wait for one link` until
// a live cleanup-tool measurement passed, `replace, keep while seeding` after.
// (A `.dpd`-ignored setting used to keep `wait for one link`; there is no
// `.dpd` folder since decision 2026-12-18, O8.)
func Recommended(gateOpen, cleanerMeasurementPassed bool) Preset {
	switch {
	case !gateOpen:
		return SideBySide
	case !cleanerMeasurementPassed:
		return WaitOneLink
	}
	return ReplaceKeep
}

// ReplacePreset is the replace preset the seeding decision recommends for a
// library whose person chose "replace the original": `wait for one link` until
// a live cleanup-tool measurement passed; `replace, keep while seeding`
// after. Unlike Recommended it does not fall back to side by side while the
// gate is shut: it names what the choice means once replacing can act.
func ReplacePreset(cleanerMeasurementPassed bool) Preset {
	if !cleanerMeasurementPassed {
		return WaitOneLink
	}
	return ReplaceKeep
}

// IsReplace reports whether p replaces the original once the gate is open.
func (p Preset) IsReplace() bool { return p == ReplaceKeep || p == WaitOneLink }

// SingleLinkScansToReplace is how many scans in a row must see the original at
// one link before a copy published side by side takes its place: the baseline
// test that seeding has ended (docs/decisions/2026-11-22-copy-then-replace-after-seeding.md,
// item 3). It is not proof; a torrent-client connector is a later decision.
const SingleLinkScansToReplace = 2

// LinkScanEvery is the least time between two scans of one waiting original,
// so that "two scans in a row" spans more than a moment.
const LinkScanEvery = time.Hour

// PublishMode is how a fix on a library with replace preset p publishes once
// the gate is open: `replace, keep seeding` exchanges at once (the original is
// held under a hidden name, so a torrent linked to it keeps seeding);
// `wait for one link` is the 2026-11-22 rule, copy now and replace after
// seeding: the copy goes side by side, and replaces the original only after
// SingleLinkScansToReplace scans in a row saw the original at one link
// (LaterReplaceDue). Any other preset is not a replace preset: None.
func PublishMode(p Preset) (Action, string) {
	switch p {
	case ReplaceKeep:
		return Exchange, ""
	case WaitOneLink:
		return PlaceBy, fmt.Sprintf("the copy goes side by side now; it replaces the original once %d scans in a row, at least %s apart, see the original with no other link (seeding ended)",
			SingleLinkScansToReplace, LinkScanEvery)
	}
	return None, "not a replace preset"
}

// LaterReplaceDue says whether a copy published side by side under `wait for
// one link` may now take the original's place: the latest scan saw the
// original at exactly one link and so did the scans before it, scans in a row.
// An unknown link count (0) never allows it.
func LaterReplaceDue(links, singleLinkScans int) bool {
	return LaterReplaceDueWith(Seeding{}, links, singleLinkScans)
}

// LaterReplaceDueWith is LaterReplaceDue with the seeding answer of the latest
// scan: that scan was quiet (Seeding.Quiet: a definite "not seeding" from
// qBittorrent counts even while another link exists) and so were the scans
// before it. The two-scans rule stays whatever the source.
func LaterReplaceDueWith(s Seeding, links, quietScans int) bool {
	return s.Quiet(links) && quietScans >= SingleLinkScansToReplace
}

// Originals choices: what a person chose to happen to the original of a fixed
// file in one library. A simple view over the placement settings.
const (
	// KeepBoth: the original stays, the copy sits beside it (side by side).
	KeepBoth = "keep_both"
	// Replace: the copy takes the original's name; the original is held for
	// RetentionDays, then purged by the person's consent (AutoPurge).
	Replace = "replace"
	// NotFixing: the library is report only, so no original is ever touched.
	NotFixing = "report_only"
)

// Originals is the originals view of one library's settings.
type Originals struct {
	Choice string `json:"choice"`
	// KeepOriginalDays is RetentionDays: how long a replaced original is held
	// for undo (and an undone copy's hidden name is kept).
	KeepOriginalDays int        `json:"keep_original_days"`
	AutoPurge        bool       `json:"auto_purge"`
	AutoPurgeSince   *time.Time `json:"auto_purge_since"`
}

// OriginalsOf reads the originals choice out of the settings.
func OriginalsOf(s Settings) Originals {
	o := Originals{KeepOriginalDays: s.RetentionDays, AutoPurge: s.AutoPurge, AutoPurgeSince: s.AutoPurgeSince}
	switch {
	case s.Preset == SideBySide:
		o.Choice = KeepBoth
	case s.Preset.IsReplace():
		o.Choice = Replace
	default:
		o.Choice = NotFixing
	}
	return o
}

// Why a library with a replace preset, on a pool that can replace only through
// its member disks, gets a side-by-side copy instead (MemberRootAction).
const (
	MemberOptInOff = "this library's pool can replace a file only through the disk that holds it, and that is turned off for this library, " +
		"so the copy goes side by side and the original stays; the owner turns it on in Settings → Libraries (replace through the pool's disk)"
	MemberNoLaterReplace = "this library's pool can replace a file only through the disk that holds it, and replacing after seeding has ended " +
		"is not available that way yet, so the copy goes side by side and the original stays"
)

// MemberRootAction is how a fix publishes in a library with a replace preset
// whose root can replace only through the pool's member disks: the exchange on
// the disk with the owner's opt-in, side by side with the reason otherwise.
func MemberRootAction(s Settings) (Action, string) {
	switch {
	case !s.Preset.IsReplace():
		return None, "not a replace preset"
	case !s.MemberDiskReplace:
		return PlaceBy, MemberOptInOff
	case s.Preset != ReplaceKeep:
		return PlaceBy, MemberNoLaterReplace
	}
	return Exchange, ""
}

// LossyOriginalNote is what a person reads before approving a lossy fix of a
// file in a library with these settings: on a library that replaces
// originals (with the gate open), when the original is deleted and that the
// dropped picture data cannot come back
// (docs/decisions/2026-12-07-originals-choice-at-setup.md, item 3). "" when
// the original stays next to the copy (keep both, or replace not acting).
func LossyOriginalNote(s Settings, gateOpen bool) string {
	if !gateOpen || !s.Preset.IsReplace() {
		return ""
	}
	var when string
	switch {
	case !s.AutoPurge && s.RetentionDays == 0:
		when = "when you delete it (a purge you start), as soon as the copy is verified"
	case !s.AutoPurge:
		when = "when you delete it (a purge you start), " + words.Count(s.RetentionDays, "day", "") + " after the copy is verified at the earliest"
	case s.RetentionDays == 0:
		when = "at the first quiet moment after the copy is verified"
	default:
		when = words.Count(s.RetentionDays, "day", "") + " after the copy is verified, at a quiet moment"
	}
	return "The original will be deleted " + when + " (a film still seeding keeps it until seeding ends); " +
		"the picture data this fix drops cannot come back."
}

// WithOriginals applies a person's originals choice to the settings in force
// and returns the new settings, not yet validated. Report only stops fixing in
// the library, with no consent to purge; keep both is side by side with no
// consent to purge; replace is ReplacePreset with the days as the retention
// period and the consent on. now stamps a consent newly given. Other fields
// (shared path, floor, label, hold while linked, and the retention days unless
// replace sets them) stay as saved.
func WithOriginals(cur Settings, choice string, days int, cleanerMeasurementPassed bool, now time.Time) (Settings, error) {
	s := cur
	switch choice {
	case NotFixing:
		s.Preset, s.AutoPurge = ReportOnly, false
	case KeepBoth:
		s.Preset, s.AutoPurge = SideBySide, false
	case Replace:
		if days < 0 || days > MaxRetentionDays {
			return cur, fmt.Errorf("keep_original_days must be 0 to %d", MaxRetentionDays)
		}
		s.Preset, s.RetentionDays, s.AutoPurge = ReplacePreset(cleanerMeasurementPassed), days, true
	default:
		return cur, fmt.Errorf("choice must be %s, %s or %s", NotFixing, KeepBoth, Replace)
	}
	return s.StampConsent(cur, now), nil
}

// StampConsent sets AutoPurgeSince from the settings saved before (prev): kept
// while the consent stays on, now when it turns on, cleared when it is off.
// Whatever a client sent for it is overwritten.
func (s Settings) StampConsent(prev Settings, now time.Time) Settings {
	switch {
	case !s.AutoPurge:
		s.AutoPurgeSince = nil
	case prev.AutoPurge && prev.AutoPurgeSince != nil:
		t := *prev.AutoPurgeSince
		s.AutoPurgeSince = &t
	default:
		t := now.UTC().Truncate(time.Second)
		s.AutoPurgeSince = &t
	}
	return s
}

// StampAudioApproval sets AddAudioTracksSince from the settings saved before
// (prev), as StampConsent does for the purge consent: kept while the approval
// stays on, now when it turns on, cleared when it is off. Whatever a client
// sent for it is overwritten.
func (s Settings) StampAudioApproval(prev Settings, now time.Time) Settings {
	switch {
	case !s.AddAudioTracks:
		s.AddAudioTracksSince = nil
	case prev.AddAudioTracks && prev.AddAudioTracksSince != nil:
		t := *prev.AddAudioTracksSince
		s.AddAudioTracksSince = &t
	default:
		t := now.UTC().Truncate(time.Second)
		s.AddAudioTracksSince = &t
	}
	return s
}

// StampMemberDisk sets MemberDiskReplaceSince from the settings saved before
// (prev), as StampConsent does for the purge consent. Whatever a client sent
// for it is overwritten.
func (s Settings) StampMemberDisk(prev Settings, now time.Time) Settings {
	switch {
	case !s.MemberDiskReplace:
		s.MemberDiskReplaceSince = nil
	case prev.MemberDiskReplace && prev.MemberDiskReplaceSince != nil:
		t := *prev.MemberDiskReplaceSince
		s.MemberDiskReplaceSince = &t
	default:
		t := now.UTC().Truncate(time.Second)
		s.MemberDiskReplaceSince = &t
	}
	return s
}

// Held is a kept original, as the journal and the last scan know it.
type Held struct {
	Since time.Time
	// KindsConfirmed: every fix kind the job applied is confirmed for the
	// target device and its bound player app (Decision F: direct play seen
	// there and a person answered "played right";
	// docs/decisions/2026-12-18-held-original-purge-evidence.md, O5 = B).
	// KindsWhy, when set, is why not, in plain words.
	KindsConfirmed bool
	KindsWhy       string
	OpenConflict   bool // any evidence disagreeing with the fix
	// FixedHasLibraryName: the fixed file still holds the library path (false
	// after an *arr deleted or replaced it).
	FixedHasLibraryName bool
	// Links is the held original's link count; 0 = unknown.
	Links int
	// Seeding is the seeding answer for the held original; the zero value =
	// not asked, and the link count decides as before.
	Seeding Seeding
}

// PurgeAllowed says whether a held original may be removed by the retention
// purge. All of: retention passed, every fix kind the job applied confirmed
// on the device, no open conflict (§2.9); with hold on, no other link while
// the fixed file holds its name (link parity). An unknown link count never
// allows a purge.
func PurgeAllowed(s Settings, h Held, now time.Time) (bool, string) {
	switch {
	case h.Links <= 0:
		return false, "the link count is unknown"
	case now.Sub(h.Since) < time.Duration(s.RetentionDays)*24*time.Hour:
		return false, "the retention period has not passed"
	case !h.KindsConfirmed:
		if h.KindsWhy != "" {
			return false, h.KindsWhy
		}
		return false, "the fix kind is not confirmed on the device"
	case h.OpenConflict:
		return false, "evidence about this file disagrees"
	case s.HoldWhileLinked && h.FixedHasLibraryName && !h.Seeding.Quiet(h.Links):
		if h.Seeding.State == SeedingYes && h.Seeding.Source != SourceLinks && h.Seeding.Reason != "" {
			return false, h.Seeding.Reason
		}
		return false, "the original is still linked, probably seeding"
	}
	return true, ""
}
