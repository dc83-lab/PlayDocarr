package purge

import (
	"fmt"
	"time"

	"github.com/dc83-lab/playdocarr/internal/swap"
)

// judgeUndoneReplace decides the converted file of an undone replace: the copy
// a person sent back. It goes after the library's retention period, as an
// undone side-by-side copy does, and only while the film is whole without it:
// the library name holds the original the undo u put back, or the copy of a
// later replace of the same film. On a pool's disk the period starts when the
// pool was seen to serve what is under the film's name. Anything not known keeps it.
func (p *planner) judgeUndoneReplace(c Candidate, pub, u swap.Record) Candidate {
	if u.Quarantine != swap.UndoneName(pub.Path, pub.JobID) {
		return p.present(c, Kept, fmt.Sprintf("the journal's hidden name %q is not the one the service derives; never purged", u.Quarantine))
	}
	if f, ok := p.fixes[c.FixID]; !ok {
		return p.present(c, NeedsPerson, "no fix record holds this undone replace; a person decides")
	} else if f.State != FixUndone && (f.JobID == pub.JobID || swap.LaterReplaceJob(f.JobID) == pub.JobID) {
		return p.present(c, Waiting, "the undo is finished in the journal but the fix is not recorded as undone yet; the next start records it")
	}
	// The names as the undo left them, in the shape the disk read knows: what
	// the film's name must hold, and the hidden file that may go.
	now := u
	// An undo journals no exchange time; its own time is when it finished.
	now.ExchangedAt, now.Retention, now.Original, now.NewFile = u.UpdatedAt, u.Quarantine, u.NewFile, u.Original
	film := now // the job whose file is under the film's name
	back := now // the undo itself: the purge takes its place on the disk only once the pool showed it
	if later, ok := p.laterReplace(pub.Path, u); ok {
		now.NewFile, film = later.NewFile, later
	}
	c.Visible, c.VisibleIdentity = u.Path, now.NewFile
	if st, why := p.heldChain(now); st != "" {
		return p.present(c, st, why)
	}
	read := HeldRead{Why: "this version cannot read the film's library name"}
	if p.in.ReadHeld != nil {
		read = p.in.ReadHeld(now)
	}
	switch {
	case read.OtherDisk:
		return hold(c, NeedsPerson, read.HeldMoved+"; a person decides")
	case read.Visible == VisibleNotCopy:
		return p.present(c, NeedsPerson, "the film's library name does not hold the original this undo put back; a person decides")
	case read.Visible == VisibleRenumbered || read.HeldMoved != "":
		return p.present(c, Kept, "a restart gave the files of this film new numbers, so they are not proven to be the ones recorded; kept")
	case read.Visible != VisibleCopy:
		return p.present(c, Waiting, unreadWhy(read)+"; the next run reads it again")
	case read.Links == 0:
		return p.present(c, Waiting, "its link count could not be read; the next run reads it again")
	case read.Links > 1:
		return p.present(c, Kept, "it still has another name, so removing this one frees nothing; kept")
	}
	if u.UpdatedAt.IsZero() {
		return p.present(c, NeedsPerson, "the journal holds no time of this undo, so the retention period cannot be counted; a person decides")
	}
	since := swap.ServedSince(film)
	if since.IsZero() || swap.ServedSince(back).IsZero() {
		superseded := func(r swap.Record) bool { return r.Member != nil && r.Member.Visibility == swap.VisibilitySuperseded }
		if superseded(film) || superseded(back) {
			return p.present(c, NeedsPerson, "the film's name held another file before the pool was seen to serve the film again; a person decides")
		}
		return p.present(c, Waiting, "the pool was not seen to serve the film again yet; the retention period starts then")
	}
	c.Since = since
	if days, ok := p.in.RetentionDays[c.Root]; ok && days >= 0 && days <= maxRetentionDays {
		c.EligibleAt = since.Add(time.Duration(days) * 24 * time.Hour)
	}
	st, why := p.ageState(c, c.Root)
	return p.present(c, st, why)
}

// laterReplace is the last finished replace of the film at path after the undo
// u that was not itself undone.
func (p *planner) laterReplace(path string, u swap.Record) (swap.Record, bool) {
	var out swap.Record
	found := false
	for _, id := range p.order {
		r := p.jobs[id]
		if (r.Op != "" && r.Op != swap.OpReplace) || r.State != swap.StateDone || r.Path != path || !r.ExchangedAt.After(u.UpdatedAt) {
			continue
		}
		undone := false
		for _, x := range p.undoReplaces(r.JobID) {
			undone = undone || x.State == swap.StateDone
		}
		if !undone && (!found || r.ExchangedAt.After(out.ExchangedAt)) {
			out, found = r, true
		}
	}
	return out, found
}
