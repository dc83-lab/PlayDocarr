# How the service tells that a library file is still seeding
2026-12-09 · tier 1 · playdocarr / Radarr, Sonarr, qBittorrent connectors (owner order 2026-12-09)
Options: A *arr import history → torrent hash → qBittorrent state · B qBittorrent alone, match files by path map and inode or size+name · C A first, size+name only as a hint that holds, link count stays the last fallback
Council: tier 1 (Claude + codex (gpt-6.2-sol, effort high)) · headless, role decision
Votes: Claude C (no download-folder mount needed; never releases on a guess) · codex C (hash check without the downloads mount; size+name only a hint; link count when nothing is known)
Decision: C. Order of signals for one library file:
1. The Radarr/Sonarr import record of this file names a download id, and qBittorrent knows that torrent: its state decides (uploading, stalledUP, queuedUP, forcedUP, checkingUP, moving = seeding; pausedUP/stoppedUP or no such torrent = not seeding).
2. No import record (manual import, pruned history): a qBittorrent torrent holding a file of the same name and size may only hold the replace ("may still be seeding"), never release it.
3. Nothing known (no connector, connector down): today's rule — the original's link count, one link on two consecutive scans.
Any source that says "seeding" holds; a connector error is "not known", never "not seeding".
Risk kept (codex): with no import record, a link left after seeding ended keeps the replace held until the link goes; the report says why it waits.
Reversal: the connectors are optional packages behind settings; changing the order is a release note.
