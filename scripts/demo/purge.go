package main

import (
	"errors"
	"time"

	"github.com/dc83-lab/playdocarr/internal/fix"
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/fsops"
	"github.com/dc83-lab/playdocarr/internal/placement"
	"github.com/dc83-lab/playdocarr/internal/store"
	"github.com/dc83-lab/playdocarr/internal/swap"
)

// The cleanup purge list (Settings → Cleanup, GET /api/v1/purge) is made from
// the placement journal: an undone copy is listed only when the journal holds
// its finished side-by-side publication and the finished undo that gave it a
// hidden name, and that hidden name is on disk. The seed stores both journal
// records for each undone copy, as the worker writes them, and a sparse
// stand-in under the hidden name. With the movies library's 14 retention days
// one copy (undone more than two weeks ago) is eligible and one (undone this
// week) waits, with its date. The purge itself still needs a person's click:
// no library has the automatic purge consent, and a run would wait anyway,
// since the fake media server always reports someone watching.

// demoUndoID is the random part of an undo's job id (the worker's NewID).
const demoUndoID = "demo1"

// undoneCopy publishes rec's copy beside its original at rec.FinishedAt and
// undoes it at rec.UndoneAt in the journal, and leaves a sparse stand-in of
// rec.CopyBytes under the copy's hidden name. rec must be an undone fix whose
// Result.Sibling is the copy's local path. The identity journaled is the
// stand-in's size and time only: the demo never runs the purge, which reads
// the identity again before any unlink.
func undoneCopy(db *store.Store, rec fixqueue.Record) error {
	pub, err := keepBoth(rec, fsops.Identity{Size: rec.CopyBytes, MTimeNanos: rec.FinishedAt.UnixNano(), Links: 1})
	if err != nil {
		return err
	}
	undo := swap.Record{JobID: pub.JobID + "-undo-" + demoUndoID, Op: swap.OpUndoKeepBoth, Undoes: pub.JobID, Path: pub.Path,
		Quarantine: swap.UndoneName(pub.Path, pub.JobID), Converted: pub.Converted, Source: rec.LocalPath, NewFile: pub.NewFile,
		State: swap.StateDone, UpdatedAt: rec.UndoneAt}
	for _, r := range []swap.Record{pub, undo} {
		if err := db.Save(r); err != nil {
			return err
		}
	}
	return writeStandIn(undo.Quarantine, rec.CopyBytes, rec.FinishedAt)
}

// keepBoth is the finished side-by-side publication the worker journals for
// rec's copy (Swapper.PublishSibling under the attempt's job id): the copy's
// name, the partial name it was made under, and id, the published file's
// identity. A sidecar SRT is published the same way.
func keepBoth(rec fixqueue.Record, id fsops.Identity) (swap.Record, error) {
	pubJob := rec.JobID()
	partial, err := fix.PartialPath(rec.Result.Sibling, pubJob)
	if err != nil {
		return swap.Record{}, err
	}
	return swap.Record{JobID: pubJob, Op: swap.OpKeepBoth, Path: rec.Result.Sibling, Converted: partial, NewFile: id,
		State: swap.StateDone, UpdatedAt: rec.FinishedAt}, nil
}

// publishedCopy journals rec's copy, whose stand-in is on disk, as published
// beside its original, so that "Undo this fix" finds the publication it takes
// out of view. The identity is read from the stand-in as the publish reads
// it; where this platform cannot read one (the doctor changes library files
// only on Linux), the stand-in's size and time are journaled and an undo there
// is refused as it would be on a real install of that platform.
func publishedCopy(db *store.Store, rec fixqueue.Record) error {
	id, err := fsops.Identify(rec.Result.Sibling)
	if errors.Is(err, fsops.ErrUnsupported) {
		id, err = fsops.Identity{Size: rec.CopyBytes, MTimeNanos: rec.FinishedAt.UnixNano(), Links: 1}, nil
	}
	if err != nil {
		return err
	}
	pub, err := keepBoth(rec, id)
	if err != nil {
		return err
	}
	return db.Save(pub)
}

// undoneLongAgo is a profile 8.1 copy of The Quiet Orchard made three weeks
// ago, before plans, confirmed on the TV and undone by the owner a few days
// later: its hidden copy has passed the 14 retention days.
func undoneLongAgo(night time.Time) (fixqueue.Record, error) {
	it := byTitle("The Quiet Orchard")
	ms := it.MediaSources[0]
	at := night.Add(-21 * 24 * time.Hour)
	r := fixqueue.Record{ID: "demo-fix-03", Batch: "demo-batch-0", SourceID: ms.ID, ItemID: it.ID, Title: it.Name,
		ServerPath: ms.Path, LocalPath: localPath(ms.Path), Remedy: fixqueue.RemedyP7MELToP81, Size: ms.Size,
		AnalysedSize: ms.Size, AnalysedModTime: fileMod(it), Attempts: 1, QueuedAt: at.Add(-3 * time.Hour),
		State: fixqueue.StateUndone, Canary: true, CanaryState: fixqueue.CanaryPassed, CanaryBy: fixqueue.CanaryByOwner}
	r.StartedAt, r.LastStart = at.Add(90*time.Minute), at.Add(90*time.Minute)
	r.FinishedAt, r.Seconds = r.StartedAt.Add(31*time.Minute), 31*60
	r.ConfirmedAt = at.Add(18 * time.Hour)
	r.UndoneAt, r.UndoneBy = night.Add(-17*24*time.Hour+11*time.Hour), fixqueue.UndoneByOwner
	r.CopyBytes = p81CopyBytes(ms.Size)
	sib, err := localSibling(r.LocalPath)
	if err != nil {
		return r, err
	}
	r.Result = &fix.Result{Sibling: sib, Report: passedChecks(summary(it).Frames)}
	return r, nil
}

// p81CopyBytes is a profile 8.1 copy's size: the original less its minimal
// enhancement layer, which carries no picture data and weighs a few hundred
// megabytes on a film.
func p81CopyBytes(original int64) int64 { return original - 212_000_000 }

// localSibling is where the worker publishes a profile 7 film's copy: beside
// the original, named by the default label (a record without a kind keeps the
// movie form).
func localSibling(local string) (string, error) {
	return fix.SiblingPath(local, "", placement.DefaultLabel, ".mkv")
}
