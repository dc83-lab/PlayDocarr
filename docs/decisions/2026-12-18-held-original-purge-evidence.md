# When a held original of a replace may be purged (O5–O8)
2026-12-18 · tier 2 · playdocarr, backlog held-originals-purge-meanings-open, replace-keep-seeding-dpd-folder
Options: O5 evidence A time only · B the fix kind confirmed on the device (Decision F) · C this copy seen direct-playing · D B or C; O6 conflict a/b/c alone · d any of them; O7 clock x exchange · y side-by-side publish; O8 P held name in the film folder · Q `<folder>/.dpd/`
Research: subagent (practice) + codex (failures); jellyfin-androidtv #5732 and Radarr DiskScanService opened by the session.
Decision: **B, d, x, P.**
1. O5 = B: a held original is purged automatically only when its chosen time is up, the copy passed per-file
   verification, the copy at the library name still matches its full SHA-256 recorded at publish, and every fix kind
   the job applied is `confirmed` (Decision F: direct play seen there and a person answered "played right") for the
   target device and bound app. A sighting alone or an answer alone never counts.
2. O6 = d: any open conflict holds it — (a) a "something was wrong" answer for that copy, device and app (closes only by
   a new confirmation of that exact copy there, or the person dismissing it; it also holds other originals of that
   kind on that device until the kind is confirmed again); (b) a failed, refused or conflict job on the file after the
   exchange (the purge's own "still seeding"/"not idle" refusals are retries, not conflicts); (c) the library name
   missing or holding anything but our copy.
3. **Amended by the lead for Astra's minority:** an *arr upgrade recorded before this copy's first observed direct play
   holds the original permanently (spec §2.13): restoring the identical copy clears other identity conflicts, never
   this one. The majority text called its rule stricter than §2.13; it was not, so the stricter one stands.
4. O7 = x: the clock starts at the exchange, journaled (`exchanged_at`), never file mtime; undo cancels it; a missing
   time blocks. "Delete at once" is never stored or shown as 0 (in the *arrs 0 means "never").
5. O8 = P: the held original stays under its dot-name in the film's folder; the spec drops `.dpd/`.
6. New code before any automatic purge: the playback watcher also watches every replaced copy whose original is held
   and whose kind is not confirmed (including "fix everything without a test"); a sighting counts only if the session
   started after the exchange and the listing describes the copy. MKV verification checks Tracks precede the first
   Cluster (#5732). Until this is built, held originals stay list-only. Replace stays off until its gate passes; the gate
   adds: an untested run purges nothing before a sighting; a complaint on device 1 survives a confirmation on device 2;
   an upgrade-then-restore keeps the original (item 3).
Minority: Astra — condition 7 let a hash restore release an original §2.13 protects; met by item 3.
Reversal: code, defaults and docs until a release purges; automatic purge off = list-only. A purged original is gone.
Council: tier 2 (Fable claude (claude-fable-5-2, effort high) + Astra codex (gpt-6.3-astra, effort high) + Carbon Gemini 4 Carbon (High)) · room, 3 rounds, majority 2 of 3
Votes: Fable B,d,x,P (drafter; per-copy sighting is spoofable, #5732) · Carbon APPROVE · Astra OBJECT (evidentiary, irreversible: restore after an upgrade must not release; met by item 3)
Amended 2026-12-18 by the lead, not yet seen by the council (its other seats were out of quota; for the review of
branch `pre-review-tails`):
- Item 4, "never stored or shown as 0": `retention_days` stays a number and 0 is stored. A person reads it in words on
  the web page and in the CLI, the API documents it, and an absent value loads as 14 days, so a missing field never
  means "at once". A second representation would add a migration and a way for the two to disagree.
- Known limit of item 6: a playback paused in its first ~45 s before the exchange and resumed after it can pass for
  one that began on the copy, when no watcher pass saw it before. So can one seen further in before the exchange and
  taken back to its start after it (review 2026-12-20). Settle both before the purge switch goes on.
- The kind's confirmation (item 1) on a copy tested in its original's place accepts a direct play that may have begun
  before the exchange, next to the person's "played right". Accepted: the film's own sighting (item 6) is strict and
  is needed as well, so this alone deletes nothing.
- Item 2a, "a new confirmation of that exact copy": the dismissal is the only way built. Both would be the same person
  saying the copy is fine now, with the same effect on this one hold; one button cannot be confused with the other.
