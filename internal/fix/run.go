package fix

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// Toolbox is what one fix needs from the media tools; *tools.Set implements
// it, tests pass a fake. It embeds what the stream-copy identity proof reads
// and the decoder the added-track proof listens with.
type Toolbox interface {
	IdentityToolbox
	AudioDecoder
	AddAudio(ctx context.Context, a tools.AddAudioSpec) (tools.AddAudioResult, error)
	ExtractSRT(ctx context.Context, in string, stream int, out string) (tools.ExtractSRTResult, error)
	ASSEvents(ctx context.Context, mediaPath string, stream int) (tools.SubtitleEvents, error)
	ConvertToP81(ctx context.Context, media, out string) error
	RemoveHDR10Plus(ctx context.Context, media, out string) error
	// VideoPacketsDigest reads a video stream's timeline and the recipe's
	// digest at once, for the original and the copy alike (readVideo).
	VideoPacketsDigest(ctx context.Context, path string, stream int, timeBase string, kind tools.DigestKind,
		fn func(tools.Packet) error) (hevc.Digest, error)
	Mux(ctx context.Context, m tools.MuxSpec) (tools.MuxResult, error)
	Remux(ctx context.Context, r tools.RemuxSpec) (tools.RemuxResult, error)
	VideoDefaultDuration(ctx context.Context, path string) (int64, error)
	VideoHeaderColour(ctx context.Context, path string) (tools.HeaderColour, error)
	FrameHash(ctx context.Context, path string, at time.Duration) (string, error)
	PrerollFrameHash(ctx context.Context, path string, at time.Duration) (string, error)
	// ToolVersions names every tool's version, for a kept conversion that
	// must not outlive a tool change.
	ToolVersions(ctx context.Context) (map[string]string, error)
}

var _ Toolbox = (*tools.Set)(nil)

// Job is one attempt to put a converted copy next to its original (keep-both)
// or in its place (Replace, only where the replace gate is open): a profile
// 8.1 copy of a profile 7 original, an HDR10 copy of an HDR10+ original, a
// Matroska copy of another container, a copy with an added E-AC-3 track, or
// an SRT subtitle file made from the original's ASS/SSA track, as Recipe
// says. The last three are keep-both only.
type Job struct {
	ID          string // names this attempt; ValidJobID
	Recipe      Recipe // what the copy changes; required
	Original    string // absolute path of the library file, only ever read
	Label       string // the copy is "<folder> - <Label>.mkv" (an episode: "<original stem> - <Label>.mkv")
	Kind        string // the original's media kind (diagnose.KindMovie, KindEpisode or ""); see SiblingPath
	ScratchRoot string // PLAYDOCARR_SCRATCH_DIR
	// Keep, when set, names the fix (not the attempt; ValidJobID): a
	// conversion stopped after its convert keeps what it made in
	// KeptDir(ScratchRoot, Keep) for the next attempt of the same fix (see
	// kept.go). Empty: nothing is kept.
	Keep    string
	Reserve float64
	Floor   int64

	// LearnedPeak and LearnedFixes are what this server's recent finished
	// fixes of the same recipe used at their peak (Space.Learned); zero
	// without enough of them. They may only raise Reserve.
	LearnedPeak  float64
	LearnedFixes int

	// ExpectSize and ExpectModTime are the original as file analysis read
	// it. A file the library manager replaced since (an upgrade under the
	// same name) is refused with ErrChanged: the analysis that found the
	// conversion lossless was about another file.
	ExpectSize    int64
	ExpectModTime time.Time

	// SubtitleTrack, for a subtitle sidecar, is the one track it may be made
	// from, by its stream index inside the film (diagnose.SubtitleTrack, as
	// ffprobe counts it — never the media server's list number); nil lets the recipe choose by the
	// file's own flags (SRTSource).
	SubtitleTrack *diagnose.SubtitleTrack

	// BeforeClaim, when set, is called with the partial's name just before
	// Run claims it, before anything is written; an error stops the attempt.
	// The queue stores it where it could not know it ahead (a subtitle
	// sidecar, whose name carries its track's language), so a restart can
	// clean up after an interrupted attempt. Required for a member job, whose
	// Member.Partial(partial) is what a restart needs (DiscardMemberLeftover).
	BeforeClaim func(partial string) error

	// BeforePublish, when set, is called with the verified copy just before
	// it gets its final name; an error stops the attempt unpublished. The
	// queue stores it so a restart can tell a published copy from a leftover.
	BeforePublish func(Candidate) error

	// Publish gives the verified copy its final name. Required: Run refuses
	// a job without one before it reads anything.
	Publish Publisher

	// Logf, when set, receives the attempt's notes for the service log (a
	// filesystem that keeps no provenance token, once per filesystem).
	Logf func(format string, args ...any)

	// Replace: the copy is published under the original's own name (the
	// publisher exchanges the two, and the original is held under a hidden
	// name); the partial is a hidden name beside the original. Without it the
	// copy is published as a sibling (SiblingPath).
	Replace bool

	// HashOriginal: the copy will wait beside its original to replace it, so the
	// original's whole content is hashed too (Candidate.OriginalHash). No other
	// job pays for that read.
	HashOriginal bool

	// Member, when set, runs the whole job on the disk of a mergerfs pool that
	// holds the file: Original, the partial and the publish are then that
	// disk's paths, for a side-by-side copy too.
	Member *MemberJob
}

// Publisher gives the verified copy at partial the free name sibling without
// overwriting any name, journaled under jobID, and reports whether partial
// stays a second name of the published copy (where only link(2) could
// publish). The fix queue passes a publisher over swap.Swapper.PublishSibling,
// so that every placement is in the journal before it is made. For a Replace
// job sibling is the original's own name, and the publisher is the journaled
// exchange (swap.Swapper.Replace), which never overwrites it either.
//
// verified is, for a Replace job, the identity of the copy read right after
// its verification passed: the exchange refuses a partial that is no longer
// that file. A keep-both job gets an identity that holds only FullHash (its
// publish moves the copy to a free name, displacing nothing). Either way
// verified.FullHash is the complete copy's SHA-256, which the publisher
// journals with the copy's identity.
//
// An error that is a *KeptError means the journal now holds the copy: Run
// leaves it under its partial name. Any other error means nothing was
// journaled or moved, and Run discards the copy as after any failure.
type Publisher func(jobID, partial, sibling string, verified fsops.Identity) (leftoverPartial bool, err error)

// identifyCopy reads the verified copy's identity for a Replace job
// (fsops.Identify). Tests on a platform without identities replace it.
var identifyCopy = fsops.Identify

// KeptError is a publish that did not complete after it was journaled: a
// conflict (another file took a name, or one could not be read) or a step the
// next start of the service finishes. Run never discards the verified copy.
type KeptError struct {
	Copy   string // where the verified copy was left ("" when it is not there any more)
	Reason string // for a person: what happened, that nothing was overwritten when that is known, where the files are
	Err    error  // the publisher's own error (swap.ErrConflict, …)

	// Result.OriginalAt and OriginalUnsure of a replace that ended so.
	OriginalAt     string
	OriginalUnsure bool
}

func (e *KeptError) Error() string { return e.Reason }
func (e *KeptError) Unwrap() error { return e.Err }

// Candidate is a verified copy about to be published.
type Candidate struct {
	Sibling string        `json:"sibling"`
	Partial string        `json:"partial"`
	Dev     uint64        `json:"dev"`
	Ino     uint64        `json:"ino"`
	Token   string        `json:"token,omitempty"` // the partial's provenance token (Claim.Token)
	Report  verify.Report `json:"report"`
	Media   *MediaPair    `json:"media,omitempty"` // Result.Media, for a fix whose result a crash lost
	// OriginalHash is, for a Job.HashOriginal job, the full SHA-256 of the
	// original the copy was made from; "" when the original was not still from
	// the attempt's start until it was read. It is for BeforePublish only: the
	// journal keeps it with the publication (swap.Record.MadeFrom).
	OriginalHash string `json:"-"`
}

// Result is what a finished attempt leaves behind.
type Result struct {
	Sibling     string        `json:"sibling,omitempty"`      // the published copy
	Report      verify.Report `json:"report"`                 // every check that ran
	MuxWarnings string        `json:"mux_warnings,omitempty"` // mkvmerge exit 1 text, or a remux's ffmpeg messages, accepted only because the checks passed
	// Media is the size and streams of the original and of the verified copy,
	// as a conversion read them; nil for every other recipe (its copy never
	// takes the original's name), for a copy that did not pass, and on a fix
	// stored before it was kept.
	Media *MediaPair `json:"media,omitempty"`
	// LeftoverPartial is the hidden partial name that stays on disk holding
	// the published copy's content where only link(2) could publish: a second
	// name of the copy where the link shares its inode (the retention purge
	// removes it), a separate copy-sized file where it does not.
	LeftoverPartial string `json:"leftover_partial,omitempty"`
	// KeptCopy is where a verified copy whose publish did not complete was
	// left (a hidden name beside the original); see KeptError.
	KeptCopy string `json:"kept_copy,omitempty"`
	// Replaced: the copy took the original's own name (Sibling is the
	// original's path). HeldOriginal is the hidden name beside it that holds
	// the original for undo and the retention purge, set only once the journal
	// says the original was parked there; until then OriginalAt and
	// OriginalUnsure say where it may be. The fix queue sets both from the
	// journal. A failed fix has HeldOriginal without Replaced when its original
	// was parked and the library name changed before the job ended.
	Replaced     bool   `json:"replaced,omitempty"`
	HeldOriginal string `json:"held_original,omitempty"`
	// Disk is the disk of a mergerfs pool the replace ran on, by its top folder;
	// "" for every other fix. Sibling, HeldOriginal, KeptCopy and OriginalAt are
	// then still the pool's names: the same files under the library's root. The
	// fix queue sets it from the journal.
	Disk string `json:"disk,omitempty"`
	// OriginalAt and OriginalUnsure: where the original is, or may be, in two
	// cases. A replace ended in a conflict that left it, or may have left it,
	// anywhere but under the film's name: the fix failed, or is done when the
	// copy was found under the film's name or stays under its own. Or the copy
	// took the film's name and the original still waits to be parked: the fix is
	// done, with OriginalUnsure, until a later start parks the original and
	// HeldOriginal takes their place. OriginalAt is never the film's own name: it
	// is a hidden name (the retention name, when the original was or may have
	// been parked) or the visible side-by-side name the copy had before. With
	// OriginalUnsure the original only may be there, or, when OriginalAt is
	// empty, no place is known. The fix queue sets both from the journal, and
	// never queues such a fix again.
	OriginalAt     string `json:"original_at,omitempty"`
	OriginalUnsure bool   `json:"original_unsure,omitempty"`

	// Stages are the stages the attempt passed, in order, with their
	// seconds; PeakScratchBytes and PeakLibraryBytes the most it used in its
	// scratch folder and beside the original (its partial), sampled at every
	// stage boundary and every sampleEvery while a tool ran; CopyBytes the
	// published copy's size. Set for a failed attempt too, as far as it got
	// (CopyBytes only once published). The fix queue keeps them on its record,
	// not in the stored result.
	Stages           []StageTime `json:"-"`
	PeakScratchBytes int64       `json:"-"`
	PeakLibraryBytes int64       `json:"-"`
	CopyBytes        int64       `json:"-"`
}

// Errors a caller tells apart.
var (
	ErrUnsupported = errors.New("fix: this file cannot be converted by this version")
	ErrNotVerified = errors.New("fix: the copy failed verification and was discarded")
	ErrTaken       = errors.New("fix: the copy's name is already taken")
	ErrChanged     = errors.New("fix: the file changed since file analysis read it; analyse it again")
)

// timelineTolerance is how far a copy's picture may move: 1 ms, the
// measured worst case of a correct conversion.
const timelineTolerance = 1_000_000

// Run writes, verifies and publishes one copy: a conversion (the recipe's
// primitive rewrites the video stream, mkvmerge muxes it with the rest), a
// remux (ffmpeg carries every stream unchanged into another container) or an
// added track (ffmpeg carries every stream unchanged and encodes one more
// audio track beside them). The
// original is only ever read. Every file Run writes is in its own
// scratch directory (removed at the end), the fix's kept folder (KeptDir:
// left only when an attempt stopped after its convert, for the next attempt
// of the same fix) or the partial it claimed with O_EXCL; a partial is discarded only while it is still that claimed
// single-link file, and a copy reaches its final name only through the job's
// Publisher (the journaled swap.Swapper.PublishSibling, or for a Replace job
// the journaled exchange swap.Swapper.Replace), after every check passed.
func Run(ctx context.Context, tb Toolbox, j Job) (res Result, err error) {
	if !ValidJobID(j.ID) {
		return res, fmt.Errorf("fix: bad job id %q", j.ID)
	}
	rc, err := recipeOf(j.Recipe)
	if err != nil {
		return res, err
	}
	if rc.remux != "" && j.Replace {
		// A copy with another extension can never take the original's name.
		return res, fmt.Errorf("%w: a remux is written beside the original only", ErrUnsupported)
	}
	if rc.audio != nil && j.Replace {
		// The original track is the only lossless audio: it stays beside the
		// copy, never replaced by it.
		return res, fmt.Errorf("%w: an added track is written beside the original only", ErrUnsupported)
	}
	if rc.srt != nil && j.Replace {
		// A subtitle file is a new file beside the film, never the film.
		return res, fmt.Errorf("%w: a subtitle file is written beside the original only", ErrUnsupported)
	}
	if j.Publish == nil {
		return res, fmt.Errorf("fix: no publisher is attached to this job; a copy is never published unjournaled")
	}
	if !filepath.IsAbs(j.Original) || filepath.Clean(j.Original) != j.Original {
		return res, fmt.Errorf("fix: original must be a clean absolute path")
	}
	if j.Member != nil {
		if err := j.Member.check(j); err != nil {
			return res, err
		}
	}
	fi, err := os.Lstat(j.Original)
	if err != nil {
		return res, err
	}
	if !fi.Mode().IsRegular() {
		return res, fmt.Errorf("%w: not a regular file", ErrUnsupported)
	}
	if err := j.unchanged(); err != nil {
		return res, err
	}
	src := j.watchSource()
	// sibling is the copy's final name: the original's own name for a
	// replace, a free name beside it otherwise. A subtitle sidecar's name
	// carries its track's language, known once the original is probed, and
	// so does its partial's (PartialPath of the sidecar, as for every copy:
	// the retention purge derives it the same way).
	sibling := j.Original
	var partial string
	if rc.srt == nil {
		if !j.Replace {
			if j.Member != nil {
				sibling, err = j.Member.siblingPath(j, ".mkv")
			} else {
				sibling, err = SiblingPath(j.Original, j.Kind, j.Label, ".mkv")
			}
			if err != nil {
				return res, err
			}
			if _, err := os.Lstat(sibling); err == nil {
				return res, fmt.Errorf("%w: %s", ErrTaken, filepath.Base(sibling))
			} else if !os.IsNotExist(err) {
				return res, err
			}
		}
		if partial, err = PartialPath(sibling, j.ID); err != nil {
			return res, err
		}
	}

	orig, err := tb.ProbeFile(ctx, j.Original)
	if err != nil {
		return res, err
	}
	var video tools.Stream
	var frame int64
	var plan AudioPlan
	var srtPlan SRTPlan
	switch {
	case rc.remux != "":
		err = rc.source(orig)
	case rc.audio != nil:
		plan, err = rc.audio(orig)
	case rc.srt != nil:
		srtPlan, err = rc.srt(orig, j.SubtitleTrack)
	default:
		video, frame, err = convertible(orig, rc.video)
	}
	if err != nil {
		return res, err
	}
	if rc.srt != nil {
		if sibling, err = SRTSidecarPath(j.Original, srtPlan); err != nil {
			return res, err
		}
		if _, err := os.Lstat(sibling); err == nil {
			// Never written over: a person may have put that file there.
			return res, fmt.Errorf("%w: %s already exists beside the film (a person may have put it there); nothing is written over it",
				ErrTaken, filepath.Base(sibling))
		} else if !os.IsNotExist(err) {
			return res, err
		}
		if partial, err = PartialPath(sibling, j.ID); err != nil {
			return res, err
		}
	}
	size := fi.Size()
	origSize := size
	if rc.srt != nil {
		// Only the subtitle file is written: its bound is the room it needs.
		size, origSize = SRTMaxBytes, SRTMaxBytes
	}
	if rc.audio != nil {
		// The copy is the original plus the new track: never smaller.
		extra, err := addedTrackBytes(orig.Format.Duration, plan.Bitrate)
		if err != nil {
			return res, err
		}
		size += extra
	}
	m := startMeter()
	defer m.finish(&res)
	// A conversion an earlier attempt of this fix kept is checked (and used,
	// or discarded) before the space check: what it reuses is counted as the
	// job's own, what it discards is freed.
	var kp *keeper
	var scratch string
	if rc.convert != nil && j.Keep != "" {
		if kp, err = openKeeper(ctx, tb, m, j); err != nil {
			return res, err
		}
	}
	defer func() {
		kp.end(ctx, err) // before the scratch folder goes: a stop keeps its stream
		if scratch != "" {
			os.RemoveAll(scratch) // the job's own directory, never a library path
		}
	}()
	if err := checkSpace(size, origSize, kp.keptBytes(), j, filepath.Dir(sibling)); err != nil {
		return res, err
	}

	// The recipe's own reads of the original, before anything is claimed.
	var w copyWriter
	switch {
	case rc.remux != "":
		// A stream copy: no scratch directory.
		m.begin(StageRead)
		if w, err = remuxWriter(ctx, tb, rc, j.Original, orig); err != nil {
			return res, err
		}
	case rc.audio != nil:
		// A stream copy plus one encoded track: no scratch directory.
		m.begin(StageRead)
		if w, err = addedTrackWriter(ctx, tb, j.Original, orig, plan); err != nil {
			return res, err
		}
	case rc.srt != nil:
		// One subtitle track read and converted: no scratch directory.
		m.begin(StageRead)
		if w, err = srtWriter(ctx, tb, j.Original, srtPlan); err != nil {
			return res, err
		}
	default:
		dir, err := ScratchDir(j.ScratchRoot, j.ID)
		if err != nil {
			return res, err
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			return res, fmt.Errorf("fix: scratch: %w", err)
		}
		scratch = dir // removed when Run returns
		m.watch(scratch, "")
		if w, err = conversionWriter(ctx, tb, m, kp, rc, j.Original, orig, video, frame, scratch); err != nil {
			return res, err
		}
	}
	origFrames, err := frameHashes(ctx, w.frame, j.Original, w.positions)
	if err != nil {
		return res, err
	}

	if err := j.unchanged(); err != nil { // the reads above were of the analysed file
		return res, err
	}
	if j.BeforeClaim != nil {
		if err := j.BeforeClaim(partial); err != nil {
			return res, fmt.Errorf("fix: before claiming the partial: %w", err)
		}
	}
	var claim Claim
	if perm := fi.Mode().Perm() & 0o666; j.Member != nil {
		claim, err = claimMember(j.Member, partial, perm)
	} else {
		claim, err = ClaimPartial(partial, perm)
	}
	if err != nil {
		return res, fmt.Errorf("fix: claim: %w", err)
	}
	claim.warnNoToken(j.Logf)
	m.watch("", partial)
	keep := false // the copy was published, or the journal holds it
	defer func() {
		if !keep {
			if derr := claim.Discard(); derr != nil && !os.IsNotExist(derr) {
				err = errors.Join(err, &PartialLeftError{Path: partial, Err: derr})
			}
		}
	}()

	if err := claim.confirmMember(); err != nil {
		return res, err
	}

	m.begin(w.stage)
	messages, err := w.write(ctx, partial)
	m.sample() // what the tool left, before a failure discards it
	if err != nil {
		return res, err
	}
	if !w.messagesOnlyIfVerified {
		res.MuxWarnings = messages
	}
	if err := claim.Check(); err != nil {
		return res, err
	}

	m.begin(StageVerify)
	res.Report, err = w.check(ctx, partial)
	if err == nil && w.matroska {
		err = matroskaLayout(tb, &res.Report, partial)
	}
	if err == nil && w.frame != nil {
		var convFrames []string
		if convFrames, err = frameHashes(ctx, w.frame, partial, w.positions); err == nil {
			verify.Frames(&res.Report, origFrames, convFrames)
		}
	}
	if err != nil {
		return res, err
	}
	if !res.Report.OK() {
		var names []string
		for _, c := range res.Report.Failed() {
			names = append(names, c.Name+": "+c.Detail)
		}
		return res, fmt.Errorf("%w: %s", ErrNotVerified, strings.Join(names, "; "))
	}
	if w.messagesOnlyIfVerified {
		res.MuxWarnings = messages
	}
	if w.media != nil {
		cfi, err := os.Lstat(partial) // the claimed file: checked again just below
		if err != nil {
			return res, fmt.Errorf("fix: reading the verified copy: %w", err)
		}
		media := w.media(fi.Size(), cfi.Size())
		res.Media = &media
	}

	// The complete, verified copy's SHA-256, read whole once (no check above
	// reads its bytes as they are on disk), is journaled with its identity
	// (fsops.Identity.FullHash): beside the provenance token it is what lets a
	// purge after a reboot that renumbered the copy remove it. A read error
	// fails the fix as a failed check does.
	m.begin(StageHash)
	fullHash, err := claim.fullHash(ctx)
	if err != nil {
		return res, err
	}

	originalHash, err := src.fullHash(ctx)
	if err != nil {
		return res, err
	}

	// A copy that takes the original's name is recognised at the exchange
	// by what it was when it passed: its identity is read now, and must be
	// the claimed file (checked again just below).
	var verified fsops.Identity
	if j.Replace {
		if verified, err = identifyCopy(claim.at); err != nil {
			return res, fmt.Errorf("fix: reading the verified copy: %w", err)
		}
		if verified.Device != claim.dev || verified.Inode != claim.ino {
			return res, fmt.Errorf("%s: %w", partial, ErrClaimChanged)
		}
	}
	verified.FullHash = fullHash
	if err := claim.Check(); err != nil {
		return res, err
	}
	if err := j.unchanged(); err != nil {
		return res, err
	}
	// A stop that came first wins; once the publish starts, the caller must
	// record its outcome whatever stopped meanwhile.
	if err := ctx.Err(); err != nil {
		return res, err
	}
	m.begin(StagePublish)
	if j.BeforePublish != nil {
		cand := Candidate{Sibling: sibling, Partial: partial, Dev: claim.dev, Ino: claim.ino, Token: claim.Token, Report: res.Report, Media: res.Media,
			OriginalHash: originalHash}
		if err := j.BeforePublish(cand); err != nil {
			return res, fmt.Errorf("fix: before publishing: %w", err)
		}
	}
	leftover, err := j.Publish(j.ID, partial, sibling, verified)
	if err != nil {
		var kept *KeptError
		if errors.As(err, &kept) {
			keep = true
			res.KeptCopy = kept.Copy
		}
		return res, err
	}
	keep = true
	res.Sibling, res.Replaced, res.CopyBytes = sibling, j.Replace, m.copyBytes()
	if leftover {
		res.LeftoverPartial = partial
	}
	return res, nil
}

// copyWriter is the part of Run that differs between a conversion and a
// remux once the original is read: write fills the claimed partial and
// returns the tool's messages; check reads the partial back and runs every
// check but the sample pictures, which Run compares for both: frame hashes
// the picture at each of positions, the same on the original and the copy.
// A writer with no frame (the subtitle sidecar: no picture is written)
// samples nothing.
type copyWriter struct {
	stage     string // the stage write is: StageMux, StageRemux or StageAddAudio
	write     func(ctx context.Context, partial string) (messages string, err error)
	check     func(ctx context.Context, partial string) (verify.Report, error)
	positions []time.Duration
	frame     func(ctx context.Context, path string, at time.Duration) (string, error)
	// messagesOnlyIfVerified keeps the tool's messages out of the result
	// unless every check passed.
	messagesOnlyIfVerified bool
	// media, when set, is asked once every check passed: the streams of both
	// files as write and check read them, with the sizes given.
	media func(original, partial int64) MediaPair
	// matroska: the copy is a Matroska file, and its layout is checked
	// beside check's report (matroskaLayout).
	matroska bool
}

// layoutReader is what a test toolbox whose writes are placeholder bytes,
// not Matroska files, implements to say what their layout check reports.
// The method is unexported, so only a type of this package can have it:
// with a real tool set the copy itself is always read.
type layoutReader interface {
	matroskaLayout(r *verify.Report, partial string) error
}

// matroskaLayout adds the copy's layout check (verify.MatroskaLayout: its
// Tracks before its first Cluster) to r, read from the claimed partial. A
// file that cannot be opened fails the fix as a failed read does.
func matroskaLayout(tb Toolbox, r *verify.Report, partial string) error {
	if lr, ok := tb.(layoutReader); ok {
		return lr.matroskaLayout(r, partial)
	}
	f, err := os.Open(partial)
	if err != nil {
		return fmt.Errorf("fix: reading the copy's layout: %w", err)
	}
	defer f.Close()
	verify.MatroskaLayout(r, f)
	return nil
}

// conversionWriter converts the original's video stream into scratch and
// reads what the checks compare the copy with: the picture timeline (written
// as a timestamps file for the mux) and the recipe's digest, both from one
// read (readVideo), and the declared frame duration. Its write muxes the
// converted stream with the rest of the original; its check is verifyCopy.
//
// The conversion reads the original once more: its ffmpeg pipes the Annex B
// stream straight into the recipe's tool (an OS pipe between the two
// processes), so the service never sees those bytes and cannot hash them on
// the way.
//
// kp (nil: nothing is kept) supplies what an earlier attempt of the fix kept:
// the converted stream is then muxed from the kept folder, and the original's
// timeline and digest are taken from it when that read had finished. A stream
// this attempt converts is handed to kp, and so is a finished read.
func conversionWriter(ctx context.Context, tb Toolbox, m *meter, kp *keeper, rc recipe, original string, orig tools.Probe,
	video tools.Stream, frame int64, scratch string) (copyWriter, error) {
	hevcPath := kp.stream()
	if hevcPath == "" {
		hevcPath = filepath.Join(scratch, "video.hevc")
		m.begin(StageConvert)
		err := rc.convert(tb, ctx, original, hevcPath)
		m.sample() // what the tool left, before a failure removes the scratch folder
		if err != nil {
			return copyWriter{}, err
		}
		kp.convertedTo(ctx, hevcPath)
	}
	origTL, origDigest, read := kp.read()
	if !read {
		m.begin(StageRead)
		var err error
		if origTL, origDigest, err = readVideo(ctx, tb, rc, original, video); err != nil {
			return copyWriter{}, err
		}
		kp.readDone(origTL, origDigest)
	}
	tsPath := filepath.Join(scratch, "timestamps.txt")
	if err := writeTimestamps(tsPath, origTL); err != nil {
		return copyWriter{}, err
	}
	if rc.original != nil {
		if err := rc.original(origDigest); err != nil {
			return copyWriter{}, err
		}
	}
	origDD, err := tb.VideoDefaultDuration(ctx, original)
	if err != nil {
		return copyWriter{}, err
	}
	positions, err := samplePositions(orig.Format.Duration)
	if err != nil {
		return copyWriter{}, err
	}
	var colour tools.HDRStatic
	var origHeader tools.HeaderColour
	if rc.headerColour {
		if origHeader, err = tb.VideoHeaderColour(ctx, original); err != nil {
			return copyWriter{}, err
		}
		colour = tools.HDRStaticOf(video, origHeader)
	}
	var conv tools.Probe // the copy, as check read it
	return copyWriter{
		stage:     StageMux,
		matroska:  true, // mkvmerge writes Matroska
		positions: positions,
		frame:     tb.FrameHash,
		write: func(ctx context.Context, partial string) (string, error) {
			mux, err := tb.Mux(ctx, tools.MuxSpec{
				Video: hevcPath, Timestamps: tsPath, Original: original, Out: partial,
				Language: video.Tags["language"], Name: video.Tags["title"], Default: video.Disposition["default"] == 1,
				DefaultDuration: origDD, Colour: colour,
			})
			if err != nil || !mux.Warnings {
				return "", err
			}
			return mux.Messages, nil
		},
		check: func(ctx context.Context, partial string) (verify.Report, error) {
			r, probed, err := verifyCopy(ctx, tb, rc, orig, video, origHeader, origTL, origDigest, origDD, partial, frame)
			conv = probed
			return r, err
		},
		media: func(original, partial int64) MediaPair {
			var had, has *bool // HDR10+ metadata: in the original, in the copy
			if rc.removesHDR10Plus {
				yes, no := true, false
				had, has = &yes, &no
			}
			// A copy that passed its checks has its picture track first.
			return MediaPair{Original: mediaFacts(orig, video, original, had), Copy: mediaFacts(conv, conv.Streams[0], partial, has)}
		},
	}, nil
}

// remuxWriter carries every stream of the original into the recipe's
// container (Toolbox.Remux) and proves the copy with StreamIdentity: each
// stream pair, the stream set, tracks, chapters, duration and every
// timeline. ffmpeg's messages are kept only for a verified copy. The sample
// pictures are read with PrerollFrameHash (a source without a seek index
// lands past the requested point) at remuxSamplePositions of the original's
// first video stream, which RemuxSource made the picture track.
func remuxWriter(ctx context.Context, tb Toolbox, rc recipe, original string, orig tools.Probe) (copyWriter, error) {
	positions, err := streamCopySamples(ctx, tb, original, orig)
	if err != nil {
		return copyWriter{}, err
	}
	return copyWriter{
		stage:     StageRemux,
		matroska:  rc.remux == tools.ContainerMatroska,
		positions: positions,
		frame:     tb.PrerollFrameHash,
		write: func(ctx context.Context, partial string) (string, error) {
			r, err := tb.Remux(ctx, tools.RemuxSpec{In: original, Out: partial, Container: rc.remux})
			return r.Messages, err
		},
		check: func(ctx context.Context, partial string) (verify.Report, error) {
			return StreamIdentity(ctx, tb, original, partial)
		},
		messagesOnlyIfVerified: true,
	}, nil
}

// addedTrackWriter writes the plan's copy (Toolbox.AddAudio: every original
// stream copied, one E-AC-3 track encoded beside them) and proves it with
// verifyAddedTrack. Like a remux it compares the sample pictures with
// PrerollFrameHash at remuxSamplePositions of the first video stream, which
// AudioSource made the picture track, and keeps ffmpeg's messages only for a
// verified copy. The sound windows are placed before anything is claimed: a
// film too short to sample is refused first.
func addedTrackWriter(ctx context.Context, tb Toolbox, original string, orig tools.Probe, plan AudioPlan) (copyWriter, error) {
	positions, err := streamCopySamples(ctx, tb, original, orig)
	if err != nil {
		return copyWriter{}, err
	}
	windows, err := addedWindowStarts(orig.Format.Duration)
	if err != nil {
		return copyWriter{}, err
	}
	track := plan.Track()
	return copyWriter{
		stage:     StageAddAudio,
		matroska:  true, // AudioSource accepts only a Matroska original, and the copy keeps its container
		positions: positions,
		frame:     tb.PrerollFrameHash,
		write: func(ctx context.Context, partial string) (string, error) {
			r, err := tb.AddAudio(ctx, plan.Spec(original, partial))
			return r.Messages, err
		},
		check: func(ctx context.Context, partial string) (verify.Report, error) {
			return verifyAddedTrack(ctx, tb, original, partial, track, windows)
		},
		messagesOnlyIfVerified: true,
	}, nil
}

// verifyAddedTrack runs every check of an added-track copy but the sample
// pictures: StreamIdentityAdded (every original stream unchanged, the new
// track's declared facts and its place in time), then the decoded sound at
// each window — the source track decoded to the new track's layout beside
// the new track (verify.AddedLevels). A copy whose streams already failed is
// not listened to: the report names what failed, and the new track's index
// may not be what the plan says.
func verifyAddedTrack(ctx context.Context, tb Toolbox, original, partial string, track verify.AddedTrack,
	windows []time.Duration) (verify.Report, error) {
	r, err := StreamIdentityAdded(ctx, tb, original, partial, track)
	if err != nil || !r.OK() {
		return r, err
	}
	ws, err := addedSoundWindows(ctx, tb, original, partial, track, windows)
	if err != nil {
		return r, err
	}
	verify.AddedLevels(&r, ws)
	return r, nil
}

// streamCopySamples reads the timeline of the original's first video stream
// and places the sample pictures of a stream copy on it
// (remuxSamplePositions).
func streamCopySamples(ctx context.Context, tb Toolbox, original string, orig tools.Probe) ([]time.Duration, error) {
	var video *tools.Stream
	for i := range orig.Streams {
		if orig.Streams[i].CodecType == "video" {
			video = &orig.Streams[i]
			break
		}
	}
	if video == nil {
		return nil, fmt.Errorf("%w: no video track", ErrUnsupported)
	}
	var tl verify.Timeline
	collect, err := tl.Collect(video.TimeBase)
	if err != nil {
		return nil, fmt.Errorf("%w: stream %d: %v", ErrUnsupported, video.Index, err)
	}
	if err := tb.Packets(ctx, original, video.Index, collect); err != nil {
		return nil, err
	}
	rel, err := tl.Since(orig.Format.StartTime)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	return remuxSamplePositions(rel.PTS)
}

// remuxSamplePositions are where a remux's sample pictures are compared:
// near each of sampleFractions of the video's span, a quarter frame before
// the start of the nearest picture. Not the start itself, nor a point inside
// a picture: a copy in another container stores the same moments in another
// time base (90 kHz in MPEG-TS, 1/25 s in AVI, 1 ms in Matroska), and ffmpeg
// rounds the requested point into each, so a point near a picture boundary
// can select neighbouring pictures in the two files (seen with ffmpeg 9.1,
// AVI → Matroska, 2026-12-10). A quarter frame is far from both boundaries in
// every such time base. pts are the pictures' presentation times from the
// file's own start, in nanoseconds, in any order.
func remuxSamplePositions(pts []int64) ([]time.Duration, error) {
	starts := slices.Clone(pts)
	slices.Sort(starts)
	starts = slices.Compact(starts)
	if len(starts) < 2 || starts[0] < 0 {
		return nil, fmt.Errorf("%w: %d distinct picture times from the file's start: nothing to sample", ErrUnsupported, len(starts))
	}
	first, span := starts[0], starts[len(starts)-1]-starts[0]
	var out []time.Duration
	for _, f := range sampleFractions {
		target := first + int64(f*float64(span))
		k, _ := slices.BinarySearch(starts, target)
		if k == len(starts) || (k > 0 && target-starts[k-1] < starts[k]-target) {
			k--
		}
		k = max(k, 1)
		out = append(out, time.Duration(starts[k]-(starts[k]-starts[k-1])/4))
	}
	return out, nil
}

// unchanged compares the original with what file analysis read. A job
// without an expectation is refused: only analysed files are converted.
func (j Job) unchanged() error {
	if j.ExpectSize <= 0 || j.ExpectModTime.IsZero() {
		return fmt.Errorf("%w (no analysis is attached to this job)", ErrChanged)
	}
	fi, err := os.Stat(j.Original)
	if err != nil {
		return err
	}
	if fi.Size() != j.ExpectSize || !fi.ModTime().Equal(j.ExpectModTime) {
		return ErrChanged
	}
	return nil
}

// convertible accepts only what this version converts: a Matroska file with
// exactly one video stream, first, that the recipe accepts (accept), at a
// constant frame rate. Anything else is refused with the reason.
func convertible(p tools.Probe, accept func(tools.Stream) error) (tools.Stream, int64, error) {
	if !strings.Contains(p.Format.FormatName, "matroska") {
		return tools.Stream{}, 0, fmt.Errorf("%w: container %q (only Matroska in this version)", ErrUnsupported, p.Format.FormatName)
	}
	var videos []tools.Stream
	for _, s := range p.Streams {
		// A cover image is carried across as an attachment, not converted.
		if s.CodecType == "video" && !s.AttachedPicture() {
			videos = append(videos, s)
		}
	}
	if len(videos) != 1 || len(p.Streams) == 0 || p.Streams[0].CodecType != "video" || p.Streams[0].AttachedPicture() {
		return tools.Stream{}, 0, fmt.Errorf("%w: needs exactly one video track, first (cover images aside); found %d", ErrUnsupported, len(videos))
	}
	v := videos[0]
	if err := accept(v); err != nil {
		return tools.Stream{}, 0, err
	}
	if v.RFrameRate != v.AvgFrameRate {
		return tools.Stream{}, 0, fmt.Errorf("%w: variable frame rate (%s vs %s)", ErrUnsupported, v.RFrameRate, v.AvgFrameRate)
	}
	frame, ok := verify.FrameNanos(v.RFrameRate)
	if !ok {
		return tools.Stream{}, 0, fmt.Errorf("%w: unreadable frame rate %q", ErrUnsupported, v.RFrameRate)
	}
	return v, frame, nil
}

// FreeBytes and SameFilesystem; test seams.
var (
	freeBytes      = FreeBytes
	sameFilesystem = SameFilesystem
)

// checkSpace: target is the folder the copy is written in (for a member job
// the folder on the pool's disk, never the pool's). kept is what the job
// reuses from the fix's kept folder on the scratch disk; it is already part of
// what the job needs there, so it counts as free for this job (on the target
// too when both are one filesystem).
func checkSpace(size, original, kept int64, j Job, target string) error {
	same, err := sameFilesystem(j.ScratchRoot, target)
	if err != nil {
		return err
	}
	sf, err := freeBytes(j.ScratchRoot)
	if err != nil {
		return err
	}
	tf, err := freeBytes(target)
	if err != nil {
		return err
	}
	sf += kept
	if same {
		tf += kept
	}
	return Space{FileSize: size, SameFS: same, ScratchFree: sf, TargetFree: tf, Reserve: j.Reserve, Floor: j.Floor,
		Learned: j.LearnedPeak, LearnedFixes: j.LearnedFixes, Original: original}.Check()
}

func writeTimestamps(path string, tl verify.Timeline) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := WriteTimestampsV2(f, tl.PTS, tl.Missing); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// verifyCopy reads the partial back and runs every check on it: the
// recipe's checks on the video stream and the digests, the rest shared.
// origVideo is the original's video stream (convertible's choice), origHeader
// its track header's colour values (read only for a headerColour recipe). It
// returns the copy's probe beside the report.
func verifyCopy(ctx context.Context, tb Toolbox, rc recipe, orig tools.Probe, origVideo tools.Stream, origHeader tools.HeaderColour,
	origTL verify.Timeline, origDigest hevc.Digest, origDD int64, partial string, frame int64) (r verify.Report, conv tools.Probe, err error) {
	if conv, err = tb.ProbeFile(ctx, partial); err != nil {
		return r, conv, err
	}
	if len(conv.Streams) == 0 || conv.Streams[0].CodecType != "video" {
		verify.Tracks(&r, orig, conv)
		return r, conv, nil
	}
	cv := conv.Streams[0]
	var convHeader tools.HeaderColour
	if rc.headerColour {
		if convHeader, err = tb.VideoHeaderColour(ctx, partial); err != nil {
			return r, conv, err
		}
	}
	rc.streamChecks(&r, origVideo, cv, origHeader, convHeader)
	verify.Tracks(&r, orig, conv)
	verify.Chapters(&r, orig.Chapters, conv.Chapters)
	verify.Duration(&r, orig.Format.Duration, conv.Format.Duration, frame)
	// One read of the copy gives both its timeline and its digest.
	convTL, convDigest, err := readVideo(ctx, tb, rc, partial, cv)
	if err != nil {
		return r, conv, err
	}
	verify.VideoTimeline(&r, origTL, convTL, timelineTolerance)
	rc.digestChecks(&r, origDigest, convDigest, len(origTL.PTS)+origTL.Missing)
	convDD, err := tb.VideoDefaultDuration(ctx, partial)
	if err != nil {
		return r, conv, err
	}
	verify.FrameDuration(&r, origDD, convDD)
	return r, conv, nil
}

// readVideo reads the picture timeline and the recipe's digest of one video
// stream of path in a single pass (Toolbox.VideoPacketsDigest), the same way
// for the original and the copy. v is that stream as ffprobe read it: its
// index and time base. For an original convertible accepted, v is the first
// stream of the file and its only picture track, the stream the separate
// digest read took as "first video stream" (equal results on real files:
// TestRealOriginalReadMatchesTheSeparateReads). Nothing is returned from a
// read that failed.
func readVideo(ctx context.Context, tb Toolbox, rc recipe, path string, v tools.Stream) (verify.Timeline, hevc.Digest, error) {
	var tl verify.Timeline
	collect, err := tl.Collect(v.TimeBase)
	if err != nil {
		return verify.Timeline{}, hevc.Digest{}, err
	}
	d, err := tb.VideoPacketsDigest(ctx, path, v.Index, v.TimeBase, rc.digestKind, collect)
	if err != nil {
		return verify.Timeline{}, hevc.Digest{}, err
	}
	return tl, d, nil
}

// sampleFractions are where check 6 decodes pictures, as fractions of the
// film: spread over the whole film, away from the black at both ends.
var sampleFractions = []float64{0.05, 0.25, 0.5, 0.75, 0.95}

func samplePositions(duration string) ([]time.Duration, error) {
	secs, err := strconv.ParseFloat(duration, 64)
	if err != nil || secs <= 0 || secs > 7*24*3600 {
		return nil, fmt.Errorf("%w: unreadable duration %q", ErrUnsupported, duration)
	}
	var out []time.Duration
	for _, f := range sampleFractions {
		out = append(out, time.Duration(secs*f*float64(time.Second)))
	}
	return out, nil
}

func frameHashes(ctx context.Context, frame func(context.Context, string, time.Duration) (string, error), path string,
	at []time.Duration) ([]string, error) {
	var out []string
	for _, p := range at {
		h, err := frame(ctx, path, p)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, nil
}
