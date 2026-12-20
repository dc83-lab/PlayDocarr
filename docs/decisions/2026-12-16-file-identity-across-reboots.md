# What proves "the same file" after a reboot changes device or inode numbers
2026-12-16 · tier 2 (expert council) · playdocarr, undo/purge/recovery identity
Options: A content proof with device+inode as hints · B reboot-stable place key · C link-route undo only · D keep refusing + confirm screen
Council: tier 2 (Fable claude (claude-fable-5-2, effort high) + Astra codex (gpt-6.2-astra, effort high) + Carbon Gemini 4 Carbon (High)) · room, 4 rounds, majority 2 of 3
Votes: Fable A (strict Same everywhere, rebind only at three entries) · Carbon A (drafter) · Astra C (provenance is not proven by content; keep the last unlink strict)
Decision: A, narrowed. `Identity.Same()` stays strict at every call site and for replace. An explicit `Rebind(journaled, path)`
runs only at the entry of keep-both undo, the purge of a name carrying the service's fix id, and crash recovery; only Device
and Inode may differ. Link-route undo also needs the hidden and visible names to be one current file (links >= 2). A new
copy gets a full SHA-256 (built: one read of the finished, verified copy, fix stage `hash`) and a random provenance token in the `user.dpd.token` xattr, both
journaled once and never overwritten; a single-name purge or recovery unlink after a drift needs both to match on one open
fd, else it stays a conflict (older copies and xattr-less roots: strict). Before every unlink on a fuse.mergerfs root,
`user.mergerfs.allpaths` must name exactly one member path (backlog pool-unlink-reaches-every-disk). Uncountable unions
(unRAID shfs) keep the strict rule. Every rebind is audited; no audit record authorises a later step. Docs name mergerfs
2.41.0's reboot-stable inodes and the path-hash trap. Release-blocking tests listed in the verdict, condition 10.
Evidence: lab results/2026-12-16-gate-undo-refused-inode (sdX swap; two-branch unlink removes both); test bed checks: a
16 MiB file with one changed byte outside the sample windows passes the sample-hash predicate (strict code refuses it);
an `rsync -aX` restore keeps size, mtime_ns, token and full hash on a new inode.
Minority: Astra (C) — a byte-exact restore placed at the fix-id name would be purged after a reboot; keep strict for the
last unlink in purge and recovery. Owner-gate: irreversible + evidence (the check needs the implemented condition 4).
Owner approved 2026-12-16: the gate is answered — adopt the decision as voted, including the single-name purge and
recovery after a drift when token and full hash match (conditions 4-5).
Built: part 1 merged 2026-12-16; conditions 4-5 (single-name purge by token + full hash) merged 2026-12-17.
Reversal: remove the Rebind entry calls and token stamping (~0.5 day); journal fields are optional; the branch guard stays.
Full text: the room's verdict.md (council archive), conditions 1-10.
