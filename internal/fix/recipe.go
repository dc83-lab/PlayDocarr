package fix

import (
	"context"
	"fmt"
	"strings"

	"github.com/dc83-lab/playdocarr/internal/diagnose"
	"github.com/dc83-lab/playdocarr/internal/hevc"
	"github.com/dc83-lab/playdocarr/internal/tools"
	"github.com/dc83-lab/playdocarr/internal/verify"
)

// Recipe names what a fix does to the original. Every recipe writes its copy
// through the same pipeline (claim, write, the shared checks, publish). A
// conversion recipe rewrites the video stream and chooses only which video
// streams it accepts, the conversion primitive, the digest pair and the checks
// on the converted video; a remux recipe carries every stream unchanged into
// another container and chooses only the target container and which sources
// it accepts.
type Recipe string

const (
	// RecipeP7ToP81 rewrites Dolby Vision profile 7 as profile 8.1: the
	// enhancement layer goes, the base layer stays bit for bit.
	RecipeP7ToP81 Recipe = "dv_p7_to_p81"
	// RecipeHDR10PlusToHDR10 removes the HDR10+ dynamic metadata messages
	// and nothing else: every picture bit and the HDR10 static metadata stay.
	RecipeHDR10PlusToHDR10 Recipe = "hdr10plus_to_hdr10"
	// RecipeRemuxToMKV carries every stream of the original, none re-encoded,
	// into a Matroska file beside it (keep-both only).
	RecipeRemuxToMKV Recipe = "remux_to_mkv"
	// RecipeAddEAC3 writes a Matroska copy beside the original that carries
	// every original stream unchanged plus one E-AC-3 track encoded from the
	// default audio track, which becomes the default (keep-both only).
	RecipeAddEAC3 Recipe = "add_eac3_track"
	// RecipeSRTSidecar writes an SRT subtitle file beside the original, made
	// from its ASS/SSA track; the original is not copied or touched
	// (keep-both only).
	RecipeSRTSidecar Recipe = "srt_sidecar"
)

// Recipes lists every recipe this build runs, in a fixed order.
func Recipes() []Recipe {
	return []Recipe{RecipeP7ToP81, RecipeHDR10PlusToHDR10, RecipeRemuxToMKV, RecipeAddEAC3, RecipeSRTSidecar}
}

// recipeKinds is what the doctor remembers per recipe for a device: the
// recipe's revision (raised whenever what the recipe writes changes, so a
// device's verdict on an older revision no longer counts) and the kind of
// fix in plain words, as cards and the devices page say it.
var recipeKinds = map[Recipe]struct {
	revision int
	name     string
}{
	RecipeP7ToP81:          {1, "the TV needs Dolby Vision profile 8.1"},
	RecipeHDR10PlusToHDR10: {1, "the TV needs HDR10 instead of HDR10+"},
	RecipeRemuxToMKV:       {1, "the TV needs another file type"},
	RecipeAddEAC3:          {1, "the TV needs a compatible audio track"},
	RecipeSRTSidecar:       {1, "the TV needs SRT subtitles"},
}

// RecipeRevision is the recipe's current revision; 0 for a recipe this build
// does not know.
func RecipeRevision(r Recipe) int { return recipeKinds[r].revision }

// KindName is the kind of fix a recipe makes, in plain words for a card; ""
// for a recipe this build does not know.
func KindName(r Recipe) string { return recipeKinds[r].name }

// recipe is the part of a fix that differs between recipes. A conversion
// recipe sets video, convert, digestKind, streamChecks and digestChecks (and
// optionally original); a remux recipe sets remux and source and nothing
// else; an added-track recipe sets audio and nothing else; a subtitle
// sidecar recipe sets srt and nothing else. None holds an argument: each only
// names primitives.
type recipe struct {
	// srt, when set, makes this a subtitle sidecar recipe: it picks the
	// original's ASS/SSA track (and so the sidecar's name), or refuses the
	// original with ErrUnsupported and the reason. Toolbox.ExtractSRT writes
	// the SRT; verify.SRTSidecar proves it against Toolbox.ASSEvents.
	// want, when set, is the one track it may pick (Job.SubtitleTrack).
	srt func(p tools.Probe, want *diagnose.SubtitleTrack) (SRTPlan, error)

	// audio, when set, makes this an added-track recipe: it accepts the
	// original and decides what Toolbox.AddAudio encodes (from enumerated
	// constants only), or refuses it with ErrUnsupported and the reason.
	// StreamIdentityAdded, the decoded sound and the sample pictures prove
	// the copy.
	audio func(p tools.Probe) (AudioPlan, error)

	// remux, when set, makes this a stream-copy recipe: Toolbox.Remux writes
	// the copy as this container, StreamIdentity proves it and FrameHash
	// compares sample pictures.
	remux tools.Container
	// source accepts the original's container and streams for a remux, or
	// refuses them with ErrUnsupported and the reason.
	source func(p tools.Probe) error

	// video accepts the one video stream of an otherwise convertible file,
	// or refuses it with ErrUnsupported and the reason.
	video func(v tools.Stream) error
	// convert writes the converted raw HEVC stream to out (claimed with
	// O_EXCL by the primitive itself).
	convert func(tb Toolbox, ctx context.Context, media, out string) error
	// digestKind is the digest the recipe compares, taken by
	// Toolbox.VideoPacketsDigest in the same pass as the timeline; original
	// and copy go through the same read (readVideo).
	digestKind tools.DigestKind
	// original refuses, before anything is claimed, an original whose
	// digest shows there is nothing to convert. Nil accepts every original.
	original func(d hevc.Digest) error
	// streamChecks run first on the copy's video stream (the original's
	// beside it, and both track headers' colour values when headerColour is
	// set, zero otherwise); digestChecks compare the digests. pictures is the
	// original's picture count.
	streamChecks func(r *verify.Report, orig, conv tools.Stream, origHeader, convHeader tools.HeaderColour)
	digestChecks func(r *verify.Report, orig, conv hevc.Digest, pictures int)
	// removesHDR10Plus: original and digestChecks prove that the original
	// holds HDR10+ metadata and the copy none.
	removesHDR10Plus bool
	// headerColour: the mux writes the original video track's colour
	// description and HDR10 static metadata (tools.HDRStaticOf, from its
	// probe and its track header) into the copy's track header. The
	// converted raw stream holds only what its VUI and SEI hold, while
	// streamChecks compares these values with the original's wherever the
	// original kept them, reading both track headers (Toolbox.VideoHeaderColour).
	headerColour bool
}

var recipes = map[Recipe]recipe{
	RecipeP7ToP81: {
		video: func(v tools.Stream) error {
			if dv, ok := v.DoviConfig(); !ok || dv.DVProfile != 7 {
				return fmt.Errorf("%w: not Dolby Vision profile 7", ErrUnsupported)
			}
			return nil
		},
		convert:      Toolbox.ConvertToP81,
		digestKind:   tools.DigestBaseLayer,
		streamChecks: func(r *verify.Report, _, conv tools.Stream, _, _ tools.HeaderColour) { verify.DoviP81(r, conv) },
		digestChecks: verify.BaseLayer,
	},
	RecipeHDR10PlusToHDR10: {
		video: func(v tools.Stream) error {
			if v.CodecName != "hevc" {
				return fmt.Errorf("%w: video codec %q (HDR10+ removal needs HEVC)", ErrUnsupported, v.CodecName)
			}
			if _, ok := v.DoviConfig(); ok {
				return fmt.Errorf("%w: the file carries Dolby Vision; removing HDR10+ alone would not make it HDR10", ErrUnsupported)
			}
			if v.ColorTransfer != "smpte2084" {
				return fmt.Errorf("%w: transfer %q is not PQ (smpte2084), so the file is not HDR10+", ErrUnsupported, v.ColorTransfer)
			}
			return nil
		},
		convert:    Toolbox.RemoveHDR10Plus,
		digestKind: tools.DigestPictureStream,
		original: func(d hevc.Digest) error {
			if d.HDR10Plus == 0 {
				return fmt.Errorf("%w: no HDR10+ metadata in the video stream, nothing to remove", ErrUnsupported)
			}
			return nil
		},
		streamChecks: verify.HDR10Static,
		digestChecks: func(r *verify.Report, orig, conv hevc.Digest, _ int) {
			verify.PictureStream(r, orig, conv)
			verify.NoHDR10Plus(r, conv.HDR10Plus)
		},
		removesHDR10Plus: true,
		headerColour:     true,
	},
	RecipeRemuxToMKV: {
		remux:  tools.ContainerMatroska,
		source: RemuxSource,
	},
	RecipeAddEAC3: {
		audio: AudioSource,
	},
	RecipeSRTSidecar: {
		srt: SRTSource,
	},
}

// remuxSources are the containers (ffprobe format names) a remux to Matroska
// starts from. Each entry is proved end to end — Toolbox.Remux, then
// StreamIdentity and the sample pictures — by a case of
// TestRealRemuxPublishesAVerifiedCopy in remux_real_test.go:
//
//	mpegts                    "h264 aac mpegts", "hevc ac3 mpegts"
//	mov,mp4,m4a,3gp,3g2,mj2   "h264 aac mp4"
//	avi                       "mpeg4 ac3 avi"
//
// Anything else is refused: unknown is never proved.
var remuxSources = map[string]bool{
	"mpegts":                  true,
	"mov,mp4,m4a,3gp,3g2,mj2": true,
	"avi":                     true,
}

// matroskaSubtitles are the subtitle codecs (ffprobe codec names) ffmpeg's
// Matroska muxer writes by copy, each under its own Matroska codec id:
// S_TEXT/UTF8 (subrip, text), S_TEXT/ASS and S_TEXT/SSA, D_WEBVTT, S_VOBSUB,
// S_DVBSUB and S_HDMV/PGS. Anything else is refused before anything is
// written: MP4's mov_text, for one, makes the muxer fail ("Could not write
// header"), and a codec not listed is not known to be carried.
var matroskaSubtitles = map[string]bool{
	"subrip": true, "text": true, "ass": true, "ssa": true, "webvtt": true,
	"dvd_subtitle": true, "dvb_subtitle": true, "hdmv_pgs_subtitle": true,
}

// RemuxSource is the remux recipe's source rule: a container in
// remuxSources (Matroska itself has nothing to remux); only streams Matroska
// carries by copy — video, audio, subtitles in a codec it holds
// (matroskaSubtitles) and attachments (a data stream, such as teletext or
// timed metadata, is refused: the copy would drop it); and a first video
// stream that is a picture track, not a cover image (the sample pictures are
// read from it). The file analysis of kind remux asks the same rule
// (RemuxRefusal), so it never accepts what the fix refuses. Every refusal
// wraps ErrUnsupported.
func RemuxSource(p tools.Probe) error {
	f := p.Format.FormatName
	switch {
	case strings.Contains(f, "matroska") || strings.Contains(f, "webm"):
		return fmt.Errorf("%w: already Matroska: nothing to remux", ErrUnsupported)
	case !remuxSources[f]:
		return fmt.Errorf("%w: container %s: a remux from it is not proved in this version", ErrUnsupported, orUnknown(f))
	}
	firstVideo := -1
	for i, s := range p.Streams {
		switch s.CodecType {
		case "video":
			if firstVideo < 0 {
				firstVideo = i
			}
		case "subtitle":
			if !matroskaSubtitles[s.CodecName] {
				return fmt.Errorf("%w: stream %d is a %s subtitle, not known to be carried into Matroska by copy", ErrUnsupported,
					s.Index, orUnknown(s.CodecName))
			}
		case "audio", "attachment":
		default:
			return fmt.Errorf("%w: stream %d is of type %s; the copy would drop it", ErrUnsupported, s.Index, orUnknown(s.CodecType))
		}
	}
	switch {
	case firstVideo < 0:
		return fmt.Errorf("%w: no video track", ErrUnsupported)
	case p.Streams[firstVideo].AttachedPicture():
		return fmt.Errorf("%w: the first video stream is a cover image, not the picture track", ErrUnsupported)
	}
	return pictureDecodable(p.Streams[firstVideo])
}

// noPictureDecoder is the picture codecs the image's ffmpeg reads but cannot
// decode: FFmpeg decodes AVS2, AVS3 and EVC only through external libraries
// (libdavs2, libuavs3d, libxevd) the image does not build in
// (docs/decisions/2026-12-15-own-ffmpeg-build.md).
var noPictureDecoder = map[string]bool{"avs2": true, "avs3": true, "evc": true}

// pictureDecodable refuses a picture track the image's ffmpeg cannot decode:
// every recipe that keeps the picture compares sample pictures of it.
func pictureDecodable(s tools.Stream) error {
	if noPictureDecoder[s.CodecName] {
		return fmt.Errorf("%w: the picture track is %s, which the image's ffmpeg cannot decode, so its sample pictures cannot be compared",
			ErrUnsupported, s.CodecName)
	}
	return nil
}

// RemuxRefusal is RemuxSource as a sentence for a person: "" when a remux to
// Matroska may start from p, otherwise why not, without ErrUnsupported's
// generic prefix.
func RemuxRefusal(p tools.Probe) string {
	err := RemuxSource(p)
	if err == nil {
		return ""
	}
	return strings.TrimPrefix(err.Error(), ErrUnsupported.Error()+": ")
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// recipeOf looks a job's recipe up; a job without one is refused.
func recipeOf(name Recipe) (recipe, error) {
	if name == "" {
		return recipe{}, fmt.Errorf("fix: the job names no recipe")
	}
	rc, ok := recipes[name]
	if !ok {
		return recipe{}, fmt.Errorf("fix: unknown recipe %q", name)
	}
	return rc, nil
}
