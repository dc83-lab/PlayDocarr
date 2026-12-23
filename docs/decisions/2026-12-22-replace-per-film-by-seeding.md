# Replace is decided film by film: at once, or after seeding
2026-12-22 · owner decision · playdocarr 1.1 / amends 2026-11-22-copy-then-replace-after-seeding.md

Question: should "Replace the original" exchange every film at once, or wait for every torrent?
Decision (owner): the person chooses how, and the usual answer goes by each film.
1. A film that is not seeding is replaced at once. Its original is held for the days chosen, then
   purged by the rules of §2.9, so the double space does not last.
2. A film still seeding, or one nothing can tell about, gets its copy beside it. The original stays
   as it is until seeding ends (two quiet scans, as decided 2026-11-22), then the copy replaces it.
3. The other choice stays available: replace every film at once, with seeding going on from the
   hidden original (`replace_keep_seeding`).
4. The screen that asks shows how many of the films waiting for a fix are in each group, and says
   "not known" where it is not known. It never promises that no double space appears.
5. Watching the copy before seeding ends changes nothing: the copy still replaces the original then
   (owner, 2026-12-23). A film a person deleted meanwhile is not brought back.

How it is told: qBittorrent through the import record, then a same-named file in a torrent (it only
holds), then the link count (2026-12-09). On a pool the higher of the pool's and the disks' count.
One quiet reading is enough for rule 1, because the original keeps its bytes and its inode under the
hidden name: a torrent that was missed goes on seeding by its own link. A library a torrent client
seeds from directly still cannot replace (2026-11-21, item 2).

On a mergerfs pool (2026-12-18): rule 1 is the exchange on the disk that holds the film. For rule 2
the copy is written on that same disk and published there by a no-replace rename, but journaled by
the pool's names, so the purge reads it as any copy beside its original. That publish leaves no
second name, so its undo hides the copy by the same rename on that disk. The later exchange runs only while both files are on that one disk, each under one identity through the
pool and on the disk; anything else stops it, and both files stay as they are.

Reversal: `PublishMode` returns side by side for every film again (the 2026-11-22 rule). Copies that
wait keep waiting by the same scans; originals already held keep their undo.
