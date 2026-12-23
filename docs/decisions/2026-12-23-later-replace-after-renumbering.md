# What proves both files before a replace after seeding, once a reboot renumbered them
2026-12-23 · tier 2 (expert council) · playdocarr, replace after seeding / amends 2026-12-16-file-identity-across-reboots.md for this one operation
Options: A stay strict, a person decides · B full-content proof of both files · C size, mtime and sample windows are enough · D convert again
Council: tier 2 (Fable claude (claude-fable-5-2, effort medium) + Astra codex (gpt-6.3-astra, effort medium) + Carbon Gemini Carbon (Medium)) · room, 2 rounds, unanimous
Votes: Astra B (drafter) · Fable B APPROVE · Carbon B APPROVE (lead's own vote, written first: B)
Decision: **B**. `Identity.Same` stays strict everywhere, and a strict match takes the existing path with no extra read.
1. When a copy is published to wait, the original's full SHA-256 is journaled beside the copy's own hash and token,
   bound to the file the conversion read. A change meanwhile voids it. It is never filled in later, and no xattr is
   written to an original. A record without it stays strict.
2. Only after seeding ended, and only when device/inode alone differ (size, mtime_ns, sample hash and the copy's
   token equal): both files are read whole through one descriptor each, and both hashes must match.
3. dev, ino, size, mtime_ns and ctime must hold still across both reads. An error, a change or a stop = no exchange.
4. The fresh identities and an audit note (old and new numbers) are journaled before the exchange; the first evidence
   stays apart. Seeding and the pool's disk are asked again; the member checks stay as they are.
5. Right before and right after the exchange both names are compared with the open descriptors. Anything unexpected
   goes to recovery: no automatic purge, no unconditional exchange back.
6. Recovery tells a made exchange from an unmade one, proves again before a new try and never repeats a made one.
7. One such verification at a time, cancellable; refusals say why; read time is measured under load before release.
Release gates: either or both files renumbered; one byte changed outside the samples (each file); wrong token, short
read, I/O error, legacy record; a change or a swapped name at each step; crashes on both sides of the exchange; plain
disks and real mergerfs.
Strongest case against: more code in the safety path, and the last race on a name cannot be closed by descriptors.
Reversal: drop the exception and ignore the field; renumbered waits stop for a person again.
