package server

import (
	"github.com/dc83-lab/playdocarr/internal/fixqueue"
	"github.com/dc83-lab/playdocarr/internal/placement"
)

// Replacing through the disk of a mergerfs pool that holds the file, as the
// owner is asked about it: a per-library opt-in, off by default, offered only
// where the stored probe qualifies the pool
// (docs/decisions/2026-12-18-replace-via-member-disk.md).

// memberDiskCaveats is what the service cannot see from where it runs, which a
// person reads before turning the opt-in on (condition 2 of the decision). The
// web page and the CLI show this list; neither has words of its own.
var memberDiskCaveats = []string{
	"The pool sends no change notice for a file replaced on its disk, so a media server that watches the folders does not notice it: keep its periodic library scan on.",
	"If the pool is exported over NFS, set mergerfs to inodecalc=path-hash; otherwise NFS clients may fail to read a replaced file.",
	"With SnapRAID, a replaced file is changed data: run a sync after fixes, and do not let one run while files are being replaced.",
	"Do not let a mover or a balancer move files that are being fixed or held for undo: a file found on another disk is left alone for you to settle.",
	"While any program keeps the old file open through the pool, programs that open the film anew still read the old file. The original is held until the pool is seen to serve the new one.",
}

// memberDiskRefusal is why the opt-in cannot be turned on with a root's stored
// probe (nil = not probed yet), or "".
func memberDiskRefusal(p *RootProbe) string {
	switch {
	case p == nil:
		return "the filesystem probe has not run yet; check the filesystem first"
	case p.Error != "":
		return "the filesystem probe could not run: " + p.Error
	case p.Capabilities.ReplaceViaMember():
		return ""
	case p.Capabilities.ReplaceAllowed():
		return "it is not needed here: this filesystem replaces files directly"
	case p.Capabilities.Member != nil && p.Capabilities.Member.Reason != "":
		return p.Capabilities.Member.Reason
	}
	return "only a mergerfs pool whose disks the service also sees at their own paths can be used this way"
}

// memberDiskView is the opt-in as the library view shows it: whether it can be
// turned on now, why not, and what to know before. Nil where the probe found no
// pool to look into and the opt-in is off: there is nothing to ask.
func memberDiskView(p *RootProbe, ps placement.Settings) map[string]any {
	if !ps.MemberDiskReplace && (p == nil || p.Capabilities.Member == nil) {
		return nil
	}
	why := memberDiskRefusal(p)
	v := map[string]any{"available": why == "", "caveats": memberDiskCaveats}
	if why != "" {
		v["reason"] = why
	}
	return v
}

// sideBySideNote is why, with the gate open, a library set to replace gets
// side-by-side copies on a pool that can replace only through its disks, or "".
func sideBySideNote(p *RootProbe, ps placement.Settings) string {
	if !replaceEnabled() || !ps.Preset.IsReplace() || p == nil || p.Error != "" || !fixqueue.ByMemberDisk(ps, p.Capabilities) {
		return ""
	}
	_, why := placement.MemberRootAction(ps)
	return why
}
