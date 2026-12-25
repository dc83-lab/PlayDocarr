// Package fixqueue runs fixes one file at a time, only while the work
// settings allow it (spec §2.9, §2.10): inside the work window and outside
// every blackout, within the nightly rewrite limit, after the one-time
// lossless consent, while nothing plays on the media server, and never at the
// same time as file analysis. The first copy of a batch is its canary: the
// rest of the batch waits until a person confirms that copy plays directly.
//
// The side-by-side preset and, with placement.ReplaceGateOpen (on since 1.1;
// shut only by this package's tests), the replace presets act: `replace, keep
// seeding` publishes by the journaled exchange, `wait for one link` does the same for a film that is not seeding, and copies one
// that is side by side and replaces it once seeding ended (laterreplace.go), and a replace is undone through
// swap.Swapper.UndoReplace while the original is held.
package fixqueue

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/dc83-lab/playdocarr/internal/analysis"
	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/grouping"
	"github.com/dc83-lab/playdocarr/internal/lane"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/seeding"
	"github.com/dc83-lab/playdocarr/internal/swap"
	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/work"
)

// State is where a fix stands.
type State string

const (
	StateQueued  State = "queued"
	StateRunning State = "running"
	StateDone    State = "done"    // a verified copy was published
	StateFailed  State = "failed"  // no published copy of it is known; see PlacementBegun for what that left in the library
	StateRefused State = "refused" // this file may not be fixed here (see Reason)
	// StateUndone: a person undid the published copy (Worker.Undo); the copy
	// is out of the library's view under a hidden name, until a retention
	// purge a person starts removes it after the library's retention days
	// (Worker.Purge).
	StateUndone State = "undone"
	// StateCancelled: a person (Stop, a cancelled plan) or a failed canary of
	// its batch took the fix out of the queue before it started. The record is
	// kept; nothing ran and nothing was written.
	StateCancelled State = "cancelled"
)

// Canary states (spec §2.9): a batch's first copy waits until a person says
// whether it played directly; passed lets the batch go on, failed ends it.
const (
	CanaryWaiting = "waiting"
	CanaryPassed  = "passed"
	CanaryFailed  = "failed"
)

// Who settled a canary: a person on a client. CanaryByPlayback (an observed
// direct playback of the copy) only reads in records an unreleased build
// stored: since decision F (docs/decisions/2026-12-07-canary-confirmation-v1.md)
// only a person passes a canary, and nothing sets it.
//
// CanaryByUntested: a person let the rest of the batch go without a test
// ("fix the rest without waiting"). The canary counts as passed for the
// queue — its batch is no longer held — but nothing was confirmed.
const (
	CanaryByOwner    = "owner"
	CanaryByPlayback = "playback"
	CanaryByUntested = "untested"
)

// The remedies this release runs. The two profile 7 remedies write the same
// copy next to the original: the base layer copied unchanged, the dynamic
// metadata converted to profile 8.1, the enhancement layer dropped. They
// differ in what that drop costs, which file analysis settled. The HDR10+
// remedy writes a copy without the HDR10+ dynamic metadata; it runs only
// while its switch is on (EnvHDR10PlusFix) and hdr10plus_tool was found.
const (
	// RemedyHDR10PlusToHDR10: every picture bit and the HDR10 static
	// metadata stay; only the HDR10+ dynamic metadata messages go. Lossless
	// in the sense of this service: nothing the device shows changes but the
	// scene-by-scene tone mapping hints it refuses anyway.
	RemedyHDR10PlusToHDR10 = "hdr10plus_to_hdr10"
	// RemedyP7MELToP81: the enhancement layer is minimal and carries no
	// picture data, so nothing is lost.
	RemedyP7MELToP81 = "dv_p7_mel_to_p81"
	// RemedyP7FELToP81: the enhancement layer is full and carries picture
	// data the copy does not keep. Lossy: it runs only with a person's
	// approval of that file (spec §3.3, decision D8). On a library that
	// replaces, the approval also accepts that the original is deleted when
	// its retention ends (docs/decisions/2026-12-07-originals-choice-at-setup.md,
	// item 3).
	RemedyP7FELToP81 = "dv_p7_fel_to_p81"
	// RemedyRemuxToMKV: every stream copied unchanged, bit for bit, into a
	// Matroska file beside the original; only the file type changes. It runs
	// only while its switch is on (EnvRemuxFix, on by default) and is always
	// kept beside the original (KeepBothOnly).
	RemedyRemuxToMKV = "remux_to_mkv"
	// RemedyAddEAC3Track: every original stream copied unchanged, bit for
	// bit, into a Matroska copy beside the original, with one E-AC-3 track
	// encoded from the original's judged audio track added and made the
	// default. Additive: it removes nothing, and only the new track is newly
	// encoded, so it runs only in a library approved for it
	// (placement.Settings.AddAudioTracks: that is the person's approval of
	// every file in it, docs/decisions/2026-12-12-added-track-approved-per-library.md),
	// only while its switch is on (EnvAudioFix, on by default) and ffmpeg has
	// the eac3 encoder, and always beside the original (KeepBothOnly).
	RemedyAddEAC3Track = "add_eac3_track"
	// RemedySRTSidecar: an SRT subtitle file made from the film's ASS/SSA
	// track and written beside it; the film is not copied or touched. Lossy:
	// the subtitles' styling (positions, fonts, colours, karaoke) is lost, so
	// it runs only with a person's approval of the file, only while its switch
	// is on (EnvSRTFix, off by default), and always beside the original
	// (KeepBothOnly).
	RemedySRTSidecar = "srt_sidecar"
)

// Lossy says whether a remedy loses something.
func Lossy(remedy string) bool { return remedy == RemedyP7FELToP81 || remedy == RemedySRTSidecar }

// Additive says whether a remedy adds a newly made track and removes nothing.
func Additive(remedy string) bool { return remedy == RemedyAddEAC3Track }

// NeedsApproval says whether a remedy runs only with a person's approval of
// the file: a lossy one. An additive one needs its library's approval instead
// (RefuseLibraryNotApproved), never the file's. Every check that asks for an
// approval asks this.
func NeedsApproval(remedy string) bool { return Lossy(remedy) }

// approvalRefusal is why a fix that needs an approval is refused without one.
func approvalRefusal(remedy string) string {
	if remedy == RemedySRTSidecar {
		return "this fix loses the subtitles' styling; it runs only with a person's approval of this file"
	}
	return "this fix loses picture data; it runs only with a person's approval of this file"
}

// KeepBothOnly says whether a remedy's copy is always published beside the
// original, whatever the library's originals choice: a remux's copy has
// another file type, so it can never take the original's name, and the
// roadmap allows it side by side only (decision 2026-11-21, stage 3 (a)); an
// added track is added "beside the original" (stage 3 (b)), whose original
// track is the only lossless audio; a subtitle sidecar is a new file beside
// the film, never the film.
func KeepBothOnly(remedy string) bool {
	return remedy == RemedyRemuxToMKV || remedy == RemedyAddEAC3Track || remedy == RemedySRTSidecar
}

// RemedyTitle is a remedy's name for people, and what its copy keeps and
// drops, for the clients that list remedies; an unknown remedy keeps its code
// and has no explanation.
func RemedyTitle(remedy string) (name, explain string) {
	switch remedy {
	case RemedyHDR10PlusToHDR10:
		return "HDR10+ to HDR10", "the picture is unchanged, bit for bit; only the HDR10+ dynamic metadata is dropped and the HDR10 static metadata stays"
	case RemedyP7MELToP81:
		return "Dolby Vision profile 7 to 8.1", "the base picture is unchanged, bit for bit; the minimal enhancement layer carries no picture data"
	case RemedyP7FELToP81:
		return "Dolby Vision profile 7 to 8.1 (lossy)", "the base picture is unchanged, bit for bit; the full enhancement layer and its picture data are dropped"
	case RemedyRemuxToMKV:
		return "Another file type (remux to MKV)", "every stream is copied unchanged, bit for bit, into a Matroska file; the original stays"
	case RemedyAddEAC3Track:
		return "A compatible audio track (E-AC-3)", "every original stream is copied unchanged, bit for bit; one E-AC-3 track " +
			"encoded from the original track is added and made the default; the original stays"
	case RemedySRTSidecar:
		return "SRT subtitles beside the film (lossy)", "an SRT file made from the ASS/SSA subtitle track is written beside the film; " +
			"the text and timing of every line stay, the styling (positions, fonts, colours, karaoke) is lost; the film is not touched"
	}
	return remedy, ""
}

// recipeFor names the conversion a remedy runs. Both profile 7 remedies run
// the same conversion; they differ in what it loses, not in what it does.
// A remedy without a conversion maps to "", which fix.Run refuses.
func recipeFor(remedy string) fix.Recipe {
	switch remedy {
	case RemedyP7MELToP81, RemedyP7FELToP81:
		return fix.RecipeP7ToP81
	case RemedyHDR10PlusToHDR10:
		return fix.RecipeHDR10PlusToHDR10
	case RemedyRemuxToMKV:
		return fix.RecipeRemuxToMKV
	case RemedyAddEAC3Track:
		return fix.RecipeAddEAC3
	case RemedySRTSidecar:
		return fix.RecipeSRTSidecar
	}
	return ""
}

// RecipeOf is the fix recipe a remedy runs ("" for an unknown remedy): the
// kind of fix, as a device remembers it.
func RecipeOf(remedy string) fix.Recipe { return recipeFor(remedy) }

// known says whether this version has a remedy at all (on or off).
func known(remedy string) bool { return recipeFor(remedy) != "" }

// HDR10PlusEnv reads EnvHDR10PlusFix: "" and "on" leave the HDR10+ → HDR10
// fix on (the default since it direct-played on a real device); "off" turns
// it off; anything else is an error.
func HDR10PlusEnv(getenv func(string) string) (bool, error) {
	switch v := getenv(EnvHDR10PlusFix); v {
	case "off":
		return false, nil
	case "", "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s=%s: must be on or off", EnvHDR10PlusFix, v)
	}
}

// RemuxEnv reads EnvRemuxFix: "" and "on" leave the remux fix on (the
// default since its copy direct-played on a real device where the original
// did not, release gate F3); "off" turns it off; anything else is an error.
func RemuxEnv(getenv func(string) string) (bool, error) {
	switch v := getenv(EnvRemuxFix); v {
	case "off":
		return false, nil
	case "", "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s=%s: must be on or off", EnvRemuxFix, v)
	}
}

// AudioEnv reads EnvAudioFix: "" and "on" leave the added audio track on
// (the default since owner 2026-12-12: the library approval it also needs is
// off by default, so nothing runs before a person turns that on); "off" turns
// it off; anything else is an error.
func AudioEnv(getenv func(string) string) (bool, error) {
	switch v := getenv(EnvAudioFix); v {
	case "off":
		return false, nil
	case "", "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s=%s: must be on or off", EnvAudioFix, v)
	}
}

// SRTEnv reads EnvSRTFix: "on" turns the SRT subtitle sidecar on; "" and
// "off" leave it off (the default: it loses the subtitles' styling, so an
// operator turns it on); anything else is an error.
func SRTEnv(getenv func(string) string) (bool, error) {
	switch v := getenv(EnvSRTFix); v {
	case "on":
		return true, nil
	case "", "off":
		return false, nil
	default:
		return false, fmt.Errorf("%s=%s: must be on or off", EnvSRTFix, v)
	}
}

// RemedyOff is one remedy this worker refuses although fixes are on, and why.
type RemedyOff struct {
	Remedy string `json:"remedy"`
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

// Why a remedy is off.
const (
	RemedyOffSwitch = "switched_off"  // its switch is off
	RemedyOffTool   = "tools_missing" // a tool only it needs was not found
)

// remediesOff lists the remedies a configuration keeps off.
func remediesOff(cfg Config) []RemedyOff {
	var out []RemedyOff
	switch {
	case !cfg.HDR10PlusOn:
		out = append(out, RemedyOff{Remedy: RemedyHDR10PlusToHDR10, Code: RemedyOffSwitch,
			Reason: "the HDR10+ to HDR10 fix is switched off by " + EnvHDR10PlusFix + "=off; removing it or setting on turns it back on"})
	case !cfg.HDR10PlusToolReady:
		out = append(out, RemedyOff{Remedy: RemedyHDR10PlusToHDR10, Code: RemedyOffTool,
			Reason: "the HDR10+ to HDR10 fix needs hdr10plus_tool, which was not found (" + tools.EnvHDR10PlusTool + ")"})
	}
	if !cfg.RemuxOn {
		out = append(out, RemedyOff{Remedy: RemedyRemuxToMKV, Code: RemedyOffSwitch,
			Reason: "the remux to Matroska is switched off by " + EnvRemuxFix + "=off; removing it or setting on turns it back on"})
	}
	switch {
	case !cfg.AudioOn:
		out = append(out, RemedyOff{Remedy: RemedyAddEAC3Track, Code: RemedyOffSwitch,
			Reason: "adding a compatible audio track is switched off by " + EnvAudioFix + "=off; removing it or setting on turns it back on"})
	case !cfg.AudioEncoderReady:
		out = append(out, RemedyOff{Remedy: RemedyAddEAC3Track, Code: RemedyOffTool,
			Reason: "adding a compatible audio track needs ffmpeg's eac3 encoder, which the ffmpeg in use does not have"})
	}
	if !cfg.SRTOn {
		out = append(out, RemedyOff{Remedy: RemedySRTSidecar, Code: RemedyOffSwitch,
			Reason: "SRT subtitles beside the film are off by default (they lose the subtitles' styling); " +
				"set " + EnvSRTFix + "=on in the container settings to turn them on"})
	}
	return out
}

// Approval is a person's approval of one fix that needs a yes: a lossy one.
// (An added audio track queued by an older build may carry one too.)
type Approval struct {
	At time.Time `json:"at"`
	// Loss is what the approval accepted: what a lossy fix loses, as file
	// analysis described it.
	Loss string `json:"loss"`
	// Client is the client that sent the approval as it named itself (web,
	// cli, mcp); informational, not a security boundary — the agent tools
	// refuse to approve unless a person allowed it (spec §2.12).
	Client string `json:"client,omitempty"`
	Note   string `json:"note,omitempty"`
}

// Record is one file's fix.
type Record struct {
	ID       string `json:"id"`
	Batch    string `json:"batch"`
	SourceID string `json:"source_id"`
	ItemID   string `json:"item_id,omitempty"`
	Title    string `json:"title,omitempty"`
	// Kind is the file's media kind from the report (diagnose.KindMovie or
	// KindEpisode); it decides the copy's name. A record stored before kinds
	// were kept has none and keeps the movie form of the name.
	Kind       string `json:"kind,omitempty"`
	ServerPath string `json:"server_path,omitempty"`
	LocalPath  string `json:"local_path,omitempty"`
	Remedy     string `json:"remedy"`
	Size       int64  `json:"size,omitempty"`
	// AnalysedSize and AnalysedModTime are the file as file analysis read
	// it; a file that differs at its turn was replaced and is refused.
	AnalysedSize    int64     `json:"analysed_size,omitempty"`
	AnalysedModTime time.Time `json:"analysed_mod_time,omitzero"`
	// SubtitleTrack is the one track an SRT sidecar is made from, as analysis
	// was asked about it; nil = the one the file's own flags choose.
	SubtitleTrack *diagnose.SubtitleTrack `json:"subtitle_track,omitempty"`
	State         State                   `json:"state"`
	// Attempts counts starts; each start writes under its own job id, so a
	// retry never meets a name an interrupted attempt left behind.
	Attempts int `json:"attempts"`
	// Crashes counts the attempts the service died during (found running at
	// a start, requeueInterrupted); Stops counts the attempts a designed stop
	// ended and queued again (playback, the window, a blackout, a shutdown by
	// signal the worker finished within its grace; one that outlasted it is
	// found running at the next start, a crash). MaxCrashes or MaxStops of them fail the fix for a person to
	// look at; a person's retry (Requeue) sets both back to zero. Unlike
	// Attempts, which names each attempt's job, they may go back to zero.
	Crashes int `json:"crashes,omitempty"`
	Stops   int `json:"stops,omitempty"`
	// Canary: this copy is the first of its batch; the batch waits until its
	// canary passed (ConfirmedAt is set when a person said it played right;
	// a release of the rest without a test passes it with no ConfirmedAt).
	Canary      bool      `json:"canary,omitempty"`
	ConfirmedAt time.Time `json:"confirmed_at,omitzero"`
	// CanaryState is waiting, passed or failed for a canary, "" otherwise; a
	// record stored before it was kept has none, and CanaryStatus reads it from
	// Canary and ConfirmedAt. CanaryBy says who settled it.
	CanaryState string `json:"canary_state,omitempty"`
	CanaryBy    string `json:"canary_by,omitempty"`
	// PlanID is the plan that queued this fix ("" for a fix queued directly);
	// the plan's id is also its batch.
	PlanID string `json:"plan_id,omitempty"`
	// DeviceID is the device of the report a fix queued directly was asked
	// from ("" for a plan's fix, whose plan names its device, and for a fix
	// stored before it was kept); "Something was wrong" on its copy holds the
	// kind there.
	DeviceID string `json:"device_id,omitempty"`
	// OutsideWindow: a person let this fix's plan run now, so the work
	// window does not hold it; blackouts, consent, the nightly limit, the
	// preset and the idle rule still do.
	OutsideWindow bool `json:"outside_window,omitempty"`
	// CancelRequested is set when this fix's plan was cancelled while it ran
	// (a plan cancel, a failed canary; never the global Stop, which ends the
	// attempt itself): the attempt finishes (the safe point), but an interrupted attempt
	// is cancelled, never queued again, here or after a restart.
	CancelRequested string `json:"cancel_requested,omitempty"`
	// ExpiresAt is when the approval that queued this fix lapses; a fix still
	// queued then is cancelled at its turn. Zero for a fix queued directly.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	// NoCanary and LapseUntilStart are the Target's: no first-copy check in
	// this batch; ExpiresAt holds only until a fix of the batch started.
	NoCanary        bool `json:"no_canary,omitempty"`
	LapseUntilStart bool `json:"lapse_until_start,omitempty"`
	// Approval is set for a lossy remedy, and required by it.
	Approval *Approval   `json:"approval,omitempty"`
	Result   *fix.Result `json:"result,omitempty"`
	Reason   string      `json:"reason,omitempty"` // why refused or cancelled
	Error    string      `json:"error,omitempty"`  // why failed
	// PlacementBegun, on a failed fix: it failed once putting its copy in the
	// library had begun (the journal holds that placement), or its published copy
	// was lost later. Only a failed fix without it may be told as "the original is
	// unchanged and no copy was published"; Error says what was found and where
	// the files are.
	PlacementBegun bool `json:"placement_begun,omitempty"`
	// PlacementNote is why the latest attempt, in a library set to replace, made
	// a side-by-side copy instead: its pool can replace only through the disk
	// that holds the file, and the library does not allow that
	// (placement.MemberRootAction). "" otherwise.
	PlacementNote string    `json:"placement_note,omitempty"`
	QueuedAt      time.Time `json:"queued_at,omitzero"`
	StartedAt     time.Time `json:"started_at,omitzero"`
	FinishedAt    time.Time `json:"finished_at,omitzero"`
	Seconds       float64   `json:"seconds,omitempty"`
	// Stages, PeakScratchBytes, PeakLibraryBytes and CopyBytes are the latest
	// ended attempt's measurements (fix.Result): its stages in order with
	// their seconds, the most it used in its scratch folder and beside the
	// original, and the published copy's size. A record stored before they
	// were kept, or one whose attempt was stopped and queued again, has none.
	Stages           []fix.StageTime `json:"stages,omitempty"`
	PeakScratchBytes int64           `json:"peak_scratch_bytes,omitempty"`
	PeakLibraryBytes int64           `json:"peak_library_bytes,omitempty"`
	CopyBytes        int64           `json:"copy_bytes,omitempty"`
	// LastStart is when the latest attempt started; unlike StartedAt it
	// survives a pause, so the nightly limit counts an interrupted attempt.
	LastStart time.Time `json:"last_start,omitzero"`
	// Partial is the hidden file the current attempt writes; Candidate is
	// set just before a verified copy is published. A restart uses both to
	// tell a published copy from a leftover.
	Partial   string         `json:"partial,omitempty"`
	Candidate *fix.Candidate `json:"candidate,omitempty"`
	// MemberPartial, beside Partial, is set when the attempt writes on the disk
	// of a mergerfs pool that holds the file: what a restart needs to discard
	// the partial through that disk's own folder (fix.DiscardMemberLeftover).
	MemberPartial *fix.MemberPartial `json:"member_partial,omitempty"`
	// LeftPartials are unfinished partials of attempts that could not be
	// discarded, when the attempt ended (settle: failed, refused, stopped,
	// cancelled) or at a start (requeueInterrupted): the mergerfs branch guard
	// refused, the name was no longer a single-name partial, or the removal
	// failed. Each stays on disk for a person, named here with why. Only ever
	// appended. Partial is cleared when the attempt is interrupted or queued
	// again; a failed, refused or stopped record may still name the same path
	// in Partial until a retry clears it.
	LeftPartials []LeftPartial `json:"left_partials,omitempty"`
	// Grouping is the tile and default-version forecast made when the fix
	// was asked for; the fix list compares it with what the scan decided.
	Grouping *grouping.Forecast `json:"grouping_forecast,omitempty"`
	// UndoneAt and UndoJournalID are set when the copy was undone: when, and
	// the placement journal's record of the undo.
	UndoneAt      time.Time `json:"undone_at,omitzero"`
	UndoJournalID string    `json:"undo_journal_id,omitempty"`
	// UndoneBy is who undid the copy: UndoneByOwner or UndoneByAgent; ""
	// for an undo recorded before it was kept, or one a replay finished.
	UndoneBy string `json:"undone_by,omitempty"`
	// LaterReplace is set on a fix of a `wait for one link` library whose copy
	// was published side by side: the copy takes the original's place once
	// seeding has ended (laterreplace.go). Nil once that is done or dropped; one
	// that stopped stays, with its reason, also once the copy is undone.
	LaterReplace *LaterReplace `json:"later_replace,omitempty"`
	// SeedingWait is what the batched seeding notice knows of the wait of
	// this fix's copy (seedingnotice.go): set by the later-replace scans once
	// one found the original still seeding. It lives beside LaterReplace, not
	// in it, because LaterReplace is cleared when the copy takes the
	// original's place — the very end the notice still has to tell.
	SeedingWait *SeedingWait `json:"seeding_wait,omitempty"`
	// VerifiedOriginal is, for a copy published side by side, the original as
	// it was both before the copy was made and once the copy was verified: the
	// only file "delete original" may list or displace. The zero identity: it
	// could not be read, or was another file, at one of the two. Nil: a fix
	// verified before it was kept, or one that never has its original deleted
	// (a replace, a keep-both-only remedy). Neither is ever taken for a match.
	VerifiedOriginal *fsops.Identity `json:"verified_original,omitempty"`
	// DeleteOriginal is set when a person asked to delete the original of a
	// copy kept side by side (deleteoriginal.go): the copy takes the
	// original's name by the journaled exchange and the original, held under
	// its hidden name, is due for the purge at once.
	DeleteOriginal *DeleteOriginal `json:"delete_original,omitempty"`
	// ArrRescan is the latest rescan by the Radarr or Sonarr that manages the
	// file, after the fix, a later replace or an undo (rescan.go); nil when
	// none was asked.
	ArrRescan *ArrRescan `json:"arr_rescan,omitempty"`
	// CopySourceID is the source id the media server lists the published
	// copy under, learnt from the first library scan that listed it ("" until
	// then). PastIDs are the ids a rescan replaced, oldest first (ids.go).
	CopySourceID string    `json:"copy_source_id,omitempty"`
	PastIDs      []PastIDs `json:"past_ids,omitempty"`
	// SupersededUnseenAt is when a purge plan first found the film's library
	// name missing or holding another file than this fix's copy after a
	// replace, while the copy had no direct play of its own on record (an
	// *arr upgrade before the copy was ever seen playing). Its held original
	// is then never deleted by the service, even once the exact copy is back
	// (docs/decisions/2026-12-18-held-original-purge-evidence.md, item 3).
	// Set once; no code clears it.
	SupersededUnseenAt time.Time `json:"superseded_unseen_at,omitzero"`
	// SeenDirect is the media server's first recorded direct play of this
	// fix's own copy after it replaced its original (RecordCopySeen). It says
	// the copy was seen playing directly, never that it played right. Nil:
	// none is recorded here; a test's sighting is on its decision. Set once;
	// no code clears it.
	SeenDirect *CopySighting `json:"seen_direct,omitempty"`
	// Complaints is every "something was wrong" a person said of this fix's
	// published copy (complaints.go). Entries are only added, and each is
	// closed only by a person's dismissal; an open one keeps the copy's held
	// original. AllComplaints also reads a failed test stored without one.
	Complaints []Complaint `json:"complaints,omitempty"`
}

// LeftPartial is an attempt's unfinished partial left on disk.
type LeftPartial struct {
	Path   string    `json:"path"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

// DeleteOriginal is a person's request to delete the original of a fix kept
// as both.
type DeleteOriginal struct {
	At time.Time `json:"at"`
	// By says who asked (the token's name, or "owner").
	By string `json:"by,omitempty"`
	// Stopped is set, with the reason, when the exchange was not made or did
	// not end cleanly: nothing is due. The copy stays side by side, or holds
	// the film's name (Result.Replaced), or, when the exchange lost it, the fix
	// is failed.
	Stopped string `json:"stopped,omitempty"`
	// Note says, while the exchange has not finished, what waits.
	Note string `json:"note,omitempty"`
}

// LaterReplace is a copy published side by side that waits to replace its
// original once seeding has ended
// (docs/decisions/2026-11-22-copy-then-replace-after-seeding.md).
type LaterReplace struct {
	// Original is the original's identity read when the attempt started; the
	// exchange displaces only that file.
	Original fsops.Identity `json:"original"`
	// Links is the original's link count at the latest scan (0 = not read).
	Links int `json:"links"`
	// SingleLinkScans counts the quiet scans in a row: scans that found the
	// original not seeding (one link, or qBittorrent's definite "not
	// seeding" whatever the link count).
	SingleLinkScans int       `json:"single_link_scans"`
	LastScan        time.Time `json:"last_scan,omitzero"`
	// Seeding is the latest scan's seeding answer: its state, the signal
	// that gave it (qbittorrent, qbittorrent_hint, links), the reason and
	// any connector that could not answer. Without connectors it is the link
	// count's own answer. Before the first scan it is the answer read when the
	// attempt started.
	Seeding *seeding.Answer `json:"seeding,omitempty"`
	// Note says, for a person, what the latest scan found or why the replace
	// is waiting.
	Note string `json:"note,omitempty"`
	// Stopped is set, with the reason, when the replace will not happen: the
	// exchange met a conflict or was refused, or a file changed. The copy
	// stays side by side, or holds the film's name (Result.Replaced), or, when
	// the exchange lost it, the fix is failed; a person decides.
	Stopped string `json:"stopped,omitempty"`
	// StoppedAt is when Stopped was set (zero on a record stopped before it
	// was kept).
	StoppedAt time.Time `json:"stopped_at,omitzero"`
	// FailedProofs counts the whole reads of a renumbered original and copy that
	// ended without an answer (maxFailedProofs); one that playback or a stop
	// ended is not counted.
	FailedProofs int `json:"failed_proofs,omitempty"`
}

// SeedingWait marks a copy's wait for seeding to end as the batched seeding
// notice tells it
// (docs/decisions/2026-12-09-batched-seeding-notice.md). A copy whose scans
// were quiet from the first one never has one and is never announced.
type SeedingWait struct {
	// WaitSince is the first scan that found the original still seeding.
	WaitSince time.Time `json:"wait_since,omitzero"`
	// WaitNoticed is when a notice told that the copy waits.
	WaitNoticed time.Time `json:"wait_noticed,omitzero"`
	// EndedAt is the scan, after the wait, that made the replace due:
	// seeding has ended.
	EndedAt time.Time `json:"ended_at,omitzero"`
	// EndNoticed is when a notice told that the wait ended or no longer
	// holds; the wait is then told completely. A wait nobody needs to hear of
	// (it ended before it was announced, or its fix was undone) is marked
	// noticed without a notice.
	EndNoticed time.Time `json:"end_noticed,omitzero"`
}

// Who undid a copy. An agent undoes at most one fix per batch (plan) and
// one per 24 hours (ErrAgentUndoLimit).
const (
	UndoneByOwner = "owner"
	UndoneByAgent = "agent"
)

// SourceChanged: the fix was refused at its turn because the file differs
// from what file analysis read (size or modification time).
func (r Record) SourceChanged() bool {
	return r.State == StateRefused && r.Reason == fix.ErrChanged.Error()
}

// JobID names the current attempt for internal/fix.
func (r Record) JobID() string { return r.ID + "-" + strconv.Itoa(r.Attempts) }

// CanaryStatus is the record's canary state: "" when it is not a canary.
// A record stored before canary states were kept reads as it did then: a
// confirmed canary passed, an unconfirmed one waits.
func (r Record) CanaryStatus() string {
	switch {
	case !r.Canary:
		return ""
	case r.CanaryState != "":
		return r.CanaryState
	case !r.ConfirmedAt.IsZero():
		return CanaryPassed
	}
	return CanaryWaiting
}

// AwaitsCanaryAnswer: a published canary nobody has answered for yet.
func (r Record) AwaitsCanaryAnswer() bool {
	return r.State == StateDone && r.CanaryStatus() == CanaryWaiting
}

// Store keeps the records (*store.Store in production). Records are never
// deleted: a fix taken out of the queue is cancelled.
type Store interface {
	SaveFix(Record) error
	Fix(id string) (Record, bool, error)
	Fixes() ([]Record, error) // queue order: oldest queued first
}

// Journal is the placement journal as the worker needs it.
type Journal interface {
	swap.Journal
	Unfinished() ([]swap.Record, error)
	Job(jobID string) (swap.Record, bool, error) // the latest record of one job
	// UndoneBy returns the finished undo of job jobID, if the journal holds one.
	UndoneBy(jobID string) (swap.Record, bool, error)
	// Jobs returns the latest records, newest change first: at most limit,
	// only those in state unless state is empty. The purge plan reads them all.
	Jobs(limit int, state swap.State) ([]swap.Record, error)
}

// Swapper performs journaled placements (*swap.Swapper in production).
type Swapper interface {
	PublishSibling(jobID, converted, sibling, fullHash string) (swap.Record, error)
	// PublishSiblingOnDisk is PublishSibling for a copy built in the folder on, on
	// the disk of a mergerfs pool that holds the original: the names are the
	// pool's, and so is what is journaled.
	PublishSiblingOnDisk(jobID, converted, sibling, fullHash string, on swap.DiskFolder) (swap.Record, error)
	// PublishWaiting is either of them for a copy that is to replace its original
	// later: it journals the original's full SHA-256 too.
	PublishWaiting(swap.Waiting) (swap.Record, error)
	// ProveRenumbered reads a waiting copy and its original whole, when a reboot
	// gave either another number, and answers with the proof to replace on
	// (swap/renumbered.go). It takes minutes and is called without the worker's
	// lock; the proof's Replace is called under it.
	ProveRenumbered(ctx context.Context, q swap.Renumbered) (swap.Proven, error)
	Resume(swap.Record) (swap.Record, error)
	// ResumeSettled is Resume that calls settle with the job's end before the
	// journal closes it; when settle fails the job stays open.
	ResumeSettled(r swap.Record, settle func(swap.Record) error) (swap.Record, error)
	UndoKeepBoth(undoID string, done swap.Record, source string) (swap.Record, error)
	// Replace publishes a verified copy under the original's own name by the
	// journaled exchange; original is the identity of the file the copy was
	// made from, verified the identity of the copy when its verification
	// passed (for a later exchange, the identity its publication journaled).
	// Both names are read again right before anything moves. Only a replace
	// preset behind an open gate, or a person's delete of an original, calls it.
	Replace(jobID, path, converted string, original, verified fsops.Identity) (swap.Record, error)
	// ReplaceOnMember is Replace on the disk of a mergerfs pool that holds the
	// file: names and identities are the disk's, route is the pool's side.
	ReplaceOnMember(jobID, path, converted string, original, verified fsops.Identity, route swap.MemberRoute) (swap.Record, error)
	// UndoReplace puts a held original back under its name.
	UndoReplace(undoID string, done swap.Record) (swap.Record, error)
	// ConfirmVisible asks once whether a mergerfs pool serves what the finished
	// job r put under the library name on one of its disks, and journals the
	// answer (swap/visible.go). It changes nothing in the library.
	ConfirmVisible(ctx context.Context, r swap.Record) (swap.Record, error)
	// Purge removes one hidden name the purge plan found eligible, under a
	// job id of its own (the retention purge's only deletion).
	Purge(jobID string, c swap.PurgeCandidate) (swap.Record, error)
}

var _ Swapper = (*swap.Swapper)(nil)

// Runner performs one attempt; production passes fix.Run over the tool set.
type Runner func(ctx context.Context, j fix.Job) (fix.Result, error)

// Config wires a worker.
type Config struct {
	Store   Store
	Run     Runner
	Playing analysis.Playing
	// Locate maps a media-server path to a local file under Roots.
	Locate    func(serverPath string) (string, error)
	Roots     []string
	Scratch   string
	Work      func() (work.Settings, error)
	Placement func(root string) (placement.Settings, error)
	Lane      *lane.Lane

	// Writable says whether a copy may be created in a folder; nil asks the
	// kernel (a read-only mount or missing permission answers no).
	Writable func(dir string) bool

	// Probe answers which no-overwrite operations a library root performs:
	// the probe of this run, or one run (or awaited) now — never a guess.
	// Production passes server.RootCapabilities; nil probes the root itself.
	Probe func(root string) (fsops.Capabilities, error)

	// Disk reads the filesystem that holds a path (fix.DiskOf in production):
	// a queued fix that has no room above the floor waits (WaitSpace) while one
	// that fits runs. nil: only the job's own check, which fails the fix.
	Disk func(path string) (fix.Disk, error)

	// Identify reads a file's identity and link count; nil = fsops.Identify.
	// A replace reads the original with it before the copy is made, and the
	// seeding scan reads the original's link count.
	Identify func(path string) (fsops.Identity, error)
	// MemberLinks reads a file's link count on the member disks of a mergerfs
	// pool (nil = fsops.MemberLinks); an error means no such reading. The
	// seeding scan takes the higher of it and Identify's count, because a stat
	// through the pool can return a stale count.
	MemberLinks func(path string) (uint64, error)

	// Seeding answers whether a library file is still seeding
	// (internal/seeding: the *arr import record and qBittorrent first, the
	// link count last). It is asked without the worker's lock and with the
	// link count unknown (Links 0); the scan completes it with the count it
	// reads (seeding.WithLinks). nil = the link count alone, as without
	// connectors.
	Seeding func(ctx context.Context, f seeding.File) seeding.Answer

	// Rescan asks the Radarr or Sonarr that manages a library file to rescan
	// its item after a fix, a later replace or an undo, and answers which
	// file it manages then (rescan.go). It is called off the worker's path,
	// without its lock. A nil answer, or a nil Rescan, records nothing: no
	// *arr manages the file, or its rescan switch is off.
	Rescan func(ctx context.Context, ask RescanAsk) *ArrRescan
	// OnRescan is told of a recorded rescan whose answer is a warning (the
	// *arr took the copy, lost the file, names another one, or still
	// describes the file that was there before), with the fix as stored.
	OnRescan func(Record)

	// Journal records every placement before it is made and holds the ones
	// an earlier run left unfinished (*store.Store in production). Without
	// one a fix publishes nothing.
	Journal Journal
	// Swapper performs the journaled placements; nil = a swap.Swapper over
	// Journal. Tests pass a fake.
	Swapper Swapper

	ToolsReady bool // ffmpeg, dovi_tool, mkvmerge and mkvpropedit were all found
	Disabled   bool // PLAYDOCARR_FIX=off

	// HDR10PlusOn: PLAYDOCARR_HDR10PLUS_FIX unset or on. HDR10PlusToolReady: hdr10plus_tool
	// was found. Both are needed for the HDR10+ remedy; neither touches the
	// profile 7 remedies.
	HDR10PlusOn        bool
	HDR10PlusToolReady bool
	// RemuxOn: PLAYDOCARR_REMUX_FIX unset or on. The remux runs ffmpeg and ffprobe only, but
	// like every fix it runs only while ToolsReady (ffmpeg, dovi_tool,
	// mkvmerge, mkvpropedit) holds; ToolsReady does not cover ffprobe, without
	// which no remux analysis can run (the server wires no remux reader), so
	// no remux is ever queued.
	RemuxOn bool
	// AudioOn: PLAYDOCARR_AUDIO_FIX=on. AudioEncoderReady: the ffmpeg in use lists
	// the eac3 encoder. Both are needed for the added audio track; like the
	// remux it also runs only while ToolsReady holds, and only after an audio
	// analysis, which needs ffprobe.
	AudioOn           bool
	AudioEncoderReady bool
	// SRTOn: PLAYDOCARR_SRT_FIX=on. Like the remux it runs ffmpeg and ffprobe only,
	// only while ToolsReady holds, and only after a subtitle analysis, which
	// needs ffprobe.
	SRTOn bool

	Clock      analysis.Clock
	CheckEvery time.Duration
	QuietTurns int
	Logf       func(format string, args ...any)
	OnFinish   func(Record) // a stored done or failed outcome
	NewID      func() string

	// OnAutoPurge is told about every automatic purge run that removed a
	// name, stopped at a conflict, or was refused or failed (RunAutoPurge):
	// the run summary, the notification and, on a conflict, the decision
	// that asks a person. It is called without the worker's lock.
	OnAutoPurge func(PurgeRun)
	// PurgeConsent is what a library's purge consent covers now (the consent
	// card, server/consentcard.go). nil: the consent in its settings covers
	// everything the purge may remove.
	PurgeConsent func(ps placement.Settings) PurgeConsent
	// OriginalsPaused reports that the owner said no to replacing and a library
	// with these settings follows it: no purge, a person's included, deletes
	// an original held there. nil pauses none.
	OriginalsPaused func(ps placement.Settings) bool
	// AutoPurgeHold, when it returns a reason, holds every automatic purge:
	// an earlier automatic run stopped at a conflict and a person has not
	// answered it yet. nil holds nothing.
	AutoPurgeHold func() string
	// PurgeConflictsJournaled is told, when the automatic purge starts and
	// before every automatic run, of every purge conflict an automatic run
	// left in the journal (JournaledConflicts). It makes sure each one has
	// the decision OnAutoPurge would have opened — a crash between the
	// journal's write and the decision's leaves none — and returns an error
	// when it cannot tell or cannot open one: every automatic run then waits.
	// nil checks nothing.
	PurgeConflictsJournaled func([]JournaledConflict) error
	// ProblemOpen says which of recs a person reported "something was wrong"
	// for and has not answered yet (the copy itself, or its kind on its
	// device): their originals stay. It is read again right before a
	// delete-original exchange and before each purge unlink of an original,
	// never under the worker's lock; an error holds every original. nil: no
	// such report can exist here (no plans service), nothing is held.
	ProblemOpen func(recs []Record) (map[string]bool, error)
	// KindsConfirmed says, for a replaced fix, whether every fix kind its job
	// applied is confirmed now for its plan's device and that device's bound
	// player app at the recipe's current revision, and why not in plain words
	// (docs/decisions/2026-12-18-held-original-purge-evidence.md, O5 = B). A
	// held original is purged only while it says yes. It is read outside the
	// worker's lock. nil: nothing is confirmed, every held original stays.
	KindsConfirmed func(rec Record) (bool, string)
	// CopySeenDirect says which of recs have a recorded sighting by the
	// media server of their own copy playing directly (Record.SeenDirect, or
	// a test's stored direct sighting): "this copy was seen playing" for the
	// held-original rules (decision 2026-12-18 item 3). A person's "played right" alone is
	// not one. It is read outside the worker's lock. nil, an error or a fix
	// absent from the answer: not seen, so the held original waits, and an
	// upgrade of the film before the copy is seen playing holds it for good.
	CopySeenDirect func(recs []Record) (map[string]bool, error)
	// FixDevice is the device a fix was made for (its plan's, else the one
	// its record names; "" = not known), for a complaint that names none;
	// DeviceName is a device's name ("" = not known). Both only word what a
	// person reads and hold nothing by themselves. They are read outside the
	// worker's lock. nil: the record's own device, and its id for a name.
	FixDevice  func(rec Record) string
	DeviceName func(deviceID string) string

	// OnSeedingNotice is told, at most once per placement.LinkScanEvery and
	// batched (seedingnotice.go), which copies started waiting for seeding to
	// end, which waits ended and which no longer hold. It is called without
	// the worker's lock. nil sends nothing; the waits are marked told either
	// way.
	OnSeedingNotice func(SeedingNotice)

	// VersionGate is asked at the start of every attempt, right before the
	// file would start: an error holds the queue (WaitServerVersion, its text
	// the detail) — the media server's version is not one this release was
	// tested with, for example after an upgrade while fixes were queued.
	// Nothing queued is dropped; the next turn asks again. nil holds nothing.
	VersionGate func(ctx context.Context) error
}

// Off reasons.
const (
	OffDisabled = "disabled"
	OffNoTools  = "tools_missing"
	OffNoRoots  = "no_library_roots"
	OffScratch  = "scratch_unusable"
	OffReadOnly = "library_read_only"
	EnvFix      = "PLAYDOCARR_FIX"
	// EnvHDR10PlusFix switches the HDR10+ → HDR10 remedy off ("off"); it is
	// on by default.
	EnvHDR10PlusFix = "PLAYDOCARR_HDR10PLUS_FIX"
	// EnvRemuxFix switches the remux to Matroska off ("off"); it is on by
	// default.
	EnvRemuxFix = "PLAYDOCARR_REMUX_FIX"
	// EnvAudioFix switches the added compatible audio track off ("off"); it is
	// on by default (owner 2026-12-12). It still runs only in a library a
	// person approved for added tracks, which is off by default.
	EnvAudioFix = "PLAYDOCARR_AUDIO_FIX"
	// EnvSRTFix switches the SRT subtitle sidecar on ("on"); it is off by
	// default.
	EnvSRTFix = "PLAYDOCARR_SRT_FIX"
)

// Wait reasons, beyond analysis.WaitPlayback, WaitUnreachable and WaitQuiet.
const (
	WaitWindow    = "outside_window"   // outside the window or inside a blackout
	WaitConsent   = "no_consent"       // the one-time lossless consent is not given
	WaitLimit     = "nightly_limit"    // the next file would pass tonight's rewrite limit
	WaitSpace     = "no_space"         // no queued file fits above the free-space floor now
	WaitCanary    = "canary"           // every queued file waits on its batch's canary
	WaitOtherWork = "other_work"       // file analysis, or the look at the film replaced last, has the disk
	WaitSettings  = "settings_invalid" // the work settings cannot be read
	WaitStore     = "store_error"      // a finished fix could not be saved yet
	WaitReplay    = "journal_replay"   // placements an earlier run left unfinished are being finished
	// WaitStartRecovery: the start-up recovery (journal replay, requeue of
	// attempts a dead process left running) failed on a database error; it is
	// retried with back-off and no fix starts until it passes.
	WaitStartRecovery = "start_recovery"
	// WaitPurgeReading: the retention purge reads a file whole (an undone
	// copy, or a held original's copy) on the next fix's library root
	// (purge.go, readsWhole).
	WaitPurgeReading = "purge_reading"
	// WaitWhenNow: a plan asked to run now, outside the work window, and
	// waits for a person to allow that (a when_now decision). Its fixes are
	// queued but wait for the work window until a person allows the plan to
	// run now (AllowOutsideWindow).
	WaitWhenNow = "when_now"
	// WaitServerVersion: the media server's version is untested
	// (Config.VersionGate); the queue holds until it is tested or allowed.
	WaitServerVersion = "server_version_untested"
)

// LaneName is how the worker appears as the lane's holder.
const LaneName = "fix"

// Target is a file the API asks to fix; the API checked that its analysis
// allows the remedy and that the consent is given.
type Target struct {
	SourceID   string
	ItemID     string
	Title      string
	Kind       string // the report's media kind (diagnose.File.Kind)
	ServerPath string
	// DeviceID: the device of the report a direct request named (Record.DeviceID).
	DeviceID string
	Remedy   string
	// The file as file analysis read it (analysis.Record Size and ModTime).
	AnalysedSize    int64
	AnalysedModTime time.Time
	// SubtitleTrack: the track an SRT sidecar is made from (Record.SubtitleTrack).
	SubtitleTrack *diagnose.SubtitleTrack
	// Approval: a person approved this lossy fix; required by a lossy remedy.
	Approval *Approval
	// Grouping is the tile and default-version forecast for the copy, nil
	// when none could be made.
	Grouping *grouping.Forecast
	// ExpiresAt: when the approval behind this fix lapses (plans); zero = never.
	ExpiresAt time.Time
	// NoCanary: the batch needs no first-copy check (a kind the device
	// confirmed already, or fixes a person let run without a test); its first
	// published copy does not hold the rest.
	NoCanary bool
	// LapseUntilStart: ExpiresAt holds only until a fix of the same batch has
	// started; from then on the batch runs to its end (it stays stoppable).
	LapseUntilStart bool
}

// Refused is a target not queued, with the reason.
type Refused struct {
	SourceID string `json:"source_id"`
	Title    string `json:"title,omitempty"`
	Code     string `json:"code"`
	Reason   string `json:"reason"`
}

// EnqueueResult counts what one request did.
type EnqueueResult struct {
	Batch         string    `json:"batch,omitempty"`
	Queued        int       `json:"queued"`
	AlreadyQueued int       `json:"already_queued"`
	AlreadyFixed  int       `json:"already_fixed"`
	Refused       []Refused `json:"refused"`
	// FixIDs maps the source id of each fix queued by this call to its id;
	// Skipped maps a target not queued because its file is already queued or
	// fixed to AlreadyQueuedCode or AlreadyFixedCode. Neither is sent.
	FixIDs  map[string]string `json:"-"`
	Skipped map[string]string `json:"-"`
}

// Why a target was skipped rather than queued (EnqueueResult.Skipped).
const (
	AlreadyQueuedCode = "already_queued"
	AlreadyFixedCode  = "already_fixed"
)

// OffReason says why the worker does not run.
type OffReason = analysis.OffReason

// Running is the file being fixed now.
type Running struct {
	ID    string    `json:"id"`
	Title string    `json:"title,omitempty"`
	Since time.Time `json:"since"`
}

// Waiting says why nothing runs although files are queued.
type Waiting struct {
	Reason string    `json:"reason"`
	Detail string    `json:"detail,omitempty"`
	Since  time.Time `json:"since"`
	Next   time.Time `json:"next,omitzero"` // when the window opens, if known
}

// Status is the worker as the API shows it.
type Status struct {
	On      bool        `json:"on"`
	Off     []OffReason `json:"off_reasons,omitempty"`
	Running *Running    `json:"running,omitempty"`
	Waiting *Waiting    `json:"waiting,omitempty"`
	// RemediesOff are the remedies refused even while fixes are on, with
	// the reason each one is off.
	RemediesOff []RemedyOff `json:"remedies_off,omitempty"`
	// TonightBytes is what files started in the current window add up to.
	TonightBytes int64 `json:"tonight_bytes"`
	// PoolVisibility counts the files changed on a pool's disk that the pool
	// was not seen to serve yet; nil when there are none.
	PoolVisibility *PoolVisibility `json:"pool_visibility,omitempty"`
}

// PoolVisibility is the replaces (and undos of one) on a mergerfs pool's disk
// whose result the pool was not seen to serve yet, as of the watcher's last
// look (poolvisible.go).
type PoolVisibility struct {
	Pending       int       `json:"pending"`
	OldestSince   time.Time `json:"oldest_since"`
	OldestSeconds float64   `json:"oldest_seconds"`
}
