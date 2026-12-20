# Measurement: atomic rename flags through a mergerfs pool vs. its member disks

Date: 2026-11-20 · Evidence: measured on one server (Debian 13, kernel 6.12, three XFS data disks
pooled by mergerfs over FUSE), scratch files only, inside the movie library directory.

What was asked: can the doctor replace a library file in place (design decision D6-C needs
`renameat2` with `RENAME_EXCHANGE`), and if not, what still works.

| Operation | Through the pool mount | On a member disk (XFS) |
|---|---|---|
| `renameat2(RENAME_EXCHANGE)` | **refused, EINVAL** | works, inode follows content |
| `renameat2(RENAME_NOREPLACE)` onto an existing name | refused, EEXIST, both files intact | same |
| `renameat2(RENAME_NOREPLACE)` to a free name | **refused, EINVAL** | works |
| `link(2)` onto an existing name | refused, EEXIST, target intact | same |
| `link(2)` to a free name | works (same inode, 2 links) | works |
| `open(O_CREAT\|O_EXCL)` onto an existing name | refused, EEXIST | same |

Consequences, already in the code:

1. **Replace is not available through a mergerfs mount.** The probe (`fsops.Probe`) reports it and
   the library falls back to keep-both or report-only. This is the preset trigger the architecture
   decision named; it fired on the first real server.
2. **Even keep-both cannot rely on `RENAME_NOREPLACE` there** — it is refused for a free name too.
   The portable no-overwrite publish is `link(2)`; `swap.KeepBoth` falls back to it.
3. **A way to keep replace on pooled setups exists and is not built:** when the member disks are
   also visible to the service, the exchange can be done on the member disk that holds the file.
   It needs its own design (finding the branch reliably, never mixing pool and branch paths in one
   operation, the pool's caches) and its own acceptance test. Until then: keep-both.

Not measured here: NFS, SMB/CIFS, ZFS, Btrfs, unionfs variants, Unraid's shfs. Each is one probe run
on a user's machine; the probe output is designed to be pasted into an issue.
