# Replace on a mergerfs pool, through the member disk — design note

Status: decided 2026-12-18 (expert council, unanimous): option B, per-library opt-in, with conditions that
supersede this note where they differ — `docs/decisions/2026-12-18-replace-via-member-disk.md`. Built, gate shut (replace is off in every release); the acceptance leg on a real pool (`mergerfs-member`) is green locally 2026-12-18 on mergerfs 2.33.5, 2.40.2 and 2.42.0 (`scripts/acceptance-local.sh`), 2.41.1 not run; the pinned versions are still off in CI.
Background: `docs/measurements/2026-11-20-rename-probe-on-a-union-filesystem.md`.

## Why
Through a mergerfs mount `RENAME_EXCHANGE` and `RENAME_NOREPLACE` to a free name are refused (EINVAL); on the
member disks (XFS, ext4) both work. Today the probe sees the refusal and such a library stays keep-both, so the
"replace" presets (`docs/decisions/2026-12-07-originals-choice-at-setup.md`) never apply on a pooled server — a
common home setup. The same operations done on the member disk that holds the file are the plain, already-tested
primitives; what is new is choosing that disk and keeping pool and member paths apart.

Test-bed evidence that the visible effects are right when the exchange happens on the member disk and everything
else reads through the pool (measured 2026-12-17, release plan C1/D3/M1/M2): Jellyfin, Emby and Plex re-read the
exchanged file at the same path on their next scan; Radarr and Sonarr keep the file id, quality and score, no
search, no rename; Cleanuparr and qbit_manage see linked → linked → unlinked; a forced torrent recheck during the
exchange stays complete; through the pool, stat shows the old attributes for about one second after the exchange.

## Proposal
1. **When.** A library root qualifies when its mount is `fuse.mergerfs` (from `/proc/self/mountinfo`), the probe
   through the pool refuses the exchange, and for the file in question `user.mergerfs.allpaths` lists exactly one
   member path that the service can open and that is the same file (below). Anything else keeps keep-both, as today.
   The probe reports a third state, "replace via member disk", so the setup screen and `playdocarr probe` say it.
2. **Paths.** The service needs the member disks mounted at the same paths mergerfs reports (`-v /disks/1:/disks/1`
   …); no mapping setting. A reported path the service cannot see means "not qualified", said once per root with the
   mount line to add.
3. **Same file.** Before any write: the member path's size and modification time equal the pool's (after the pool's
   attribute cache has expired: re-read until two reads one cache period apart agree), and the journaled identity of
   the original (`docs/decisions/2026-12-16-file-identity-across-reboots.md`) matches the member file.
4. **Where the copy is built.** The partial is claimed with `O_CREAT|O_EXCL` in the original's folder **on the same
   member disk**, so the exchange is on one filesystem; free space is checked on that member disk, not the pool.
   Writing through the pool would let the create policy put it on another disk (EXDEV at exchange time).
5. **One kind of path per operation.** Every rename, link, exchange and unlink of a job runs on member paths; reads
   that check what users see (published name, size, streams) run through the pool after the cache period. No
   `renameat2` ever mixes a pool path and a member path. The journal records both paths and the member disk.
6. **Re-check right before the exchange** that `allpaths` still lists exactly that one member path for both names;
   a file moved by a balancer or mover in between makes the job re-plan, nothing touched.
7. **Undo and purge** use the same rule: on the member disk that holds both names, after the branch guard
   (`docs/product-spec.md` 2.11). If the two names end up on different member disks (a mover moved one), undo is a
   conflict with nothing touched (`untouched`), and the person is told which disk holds which name.
8. **Tests.** The A/A′/B acceptance test gains a mergerfs variant on a real Linux filesystem in CI (mergerfs over two
   loop-mounted XFS images; a runner with FUSE). Replace stays shut until that variant and the original A/A′/B pass.
   Feasibility measured 2026-12-17 in a throwaway privileged Debian 13 container (mergerfs from Debian, two 300 MB
   loop XFS disks, `minfreespace=0`): the exchange through the pool is refused (EINVAL), `allpaths` names the
   member, the exchange on the member works and the pool then reads the new content — the server's behaviour,
   reproduced. A GitHub-hosted runner running that container privileged is inferred, not yet run.

## Open points for the council
- P1: same-path rule (2) vs a mapping setting for containers that mount member disks elsewhere.
- P2: the "same file" check (3): is size + mtime + journaled identity enough, or a content sample too?
- P3: Unraid's `shfs` reports no member paths: keep-both there (proposed), or a second backend later.
- P4: a mover that moves a held original after the exchange: is a conflict (7) the right answer, or should the
  service follow the name to its new disk using `allpaths`?

## Not changed
The no-overwrite invariant (only `RENAME_EXCHANGE`, `RENAME_NOREPLACE`, `link` on library names), the two written
exceptions, retention, keep-both through the pool, and every gate on replace.
