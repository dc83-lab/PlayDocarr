//go:build linux

package fsops

// Test seam: the mount that holds a folder. Production uses mountOfDir.
var mountOf = mountOfDir

// probeMembers asks whether root, whose own exchange trial ended in
// exchangeErr, can replace through the member disks of its mergerfs pool
// (probeMembersWith); nil when it is not on one.
func probeMembers(root string, exchangeErr error) *MemberProbe {
	return probeMembersWith(memberDeps{mountOf: mountOf, getAttr: getxattr, probe: Probe, token: probeToken}, root, exchangeErr)
}
