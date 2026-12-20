//go:build linux

package fsops

import (
	"fmt"
	"syscall"
)

// fsMagic maps statfs f_type values (linux/magic.h) to names. The name is
// shown to the user and in bug reports; it never decides anything.
var fsMagic = map[uint32]string{
	0xEF53:     "ext4", // also ext2 and ext3
	0x58465342: "xfs",
	0x9123683E: "btrfs",
	0x2FC12FC1: "zfs",
	0xF2F52010: "f2fs",
	0x01021994: "tmpfs",
	0x794C7630: "overlayfs",
	0x65735546: "fuse", // mergerfs, sshfs, ntfs-3g and other FUSE filesystems
	0x6969:     "nfs",
	0xFF534D42: "cifs",
	0xFE534D42: "smb2",
	0x01021997: "9p",
	0x5346544E: "ntfs",
	0x2011BAB0: "exfat",
	0x4D44:     "vfat",
	0x00C36400: "ceph",
	0x73717368: "squashfs",
	0xCA451A4E: "bcachefs",
	0x24051905: "ubifs",
	0x47504653: "gpfs",
}

func fsType(dir string) string {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return ""
	}
	t := uint32(st.Type)
	if n, ok := fsMagic[t]; ok {
		return n
	}
	return fmt.Sprintf("unknown (0x%X)", t)
}
