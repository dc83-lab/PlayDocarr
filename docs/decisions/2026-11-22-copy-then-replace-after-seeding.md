# Copy while seeding, replace after seeding ends
2026-11-22 · owner decision · playdocarr / amends 2026-11-21-seeding-presets.md

Question: how a library with active torrents should get a fixed file without breaking seeding.
Decision (owner, 2026-11-22): a fifth per-library preset, `copy now, replace after seeding`.
1. While the original is seeding, the service adds the fixed copy side by side (preset A rules,
   NOREPLACE, original never touched). The user can watch the fixed copy at once.
2. Once seeding has ended, the service replaces the original with the fixed copy (preset B rules:
   exchange, held original, undo while held, purge after the retention rules in §2.9). The second
   item in the media server disappears and the doubled space comes back.
3. "Seeding ended" must be known reliably. The link count reaching 1 on two consecutive scans
   (preset C's test) is the baseline; it is not proof (cross-seed, a client seeding from the
   library itself). A torrent-client connector that answers directly is a later decision.
4. Replace stays off by default for every library and every release until the hard gate of the
   seeding-presets decision (C1) passes; the user turns a replace preset on per library.
5. When the gate opens, this preset is the recommended one where a replace preset is allowed.
   Reason: the exchange happens only after the torrent is gone, which removes most of the seeding
   and cleaner risks the council could only model.

Why the original must stay while seeding: a torrent shares exact bytes; a changed file fails its
piece hashes and cannot be seeded. Seeding continues only because the torrent's own name keeps
pointing at the unchanged original.

User documentation must say, in plain words: while a film is seeding the original is not touched
and the film takes twice its space; the fixed copy plays directly in the meantime.

Reversal: the preset is data; dropping it is a release note. Until it is built nothing changes.
