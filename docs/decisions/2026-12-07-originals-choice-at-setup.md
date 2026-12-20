# What happens to the original: the user chooses at setup; "delete original" stays available later
2026-12-07 · owner decisions 22:56–23:03 · playdocarr, F5 · amends 2026-12-06-retention-purge-open-questions.md (O3) and docs/design/user-flow-v1.md

Owner, in his words (summarised): a converted copy doubles the space; the user may not watch every fixed film soon;
the service must not make him wait 14 days or hunt for how to free the space. Decided:
1. First run asks once, per library (changeable in Settings): **keep both** (original and copy side by side, twice
   the space) or **replace the original with the copy** — with how long the original is kept for undo, chosen by the
   user: delete at once, 3 days or 14 days. Films still seeding keep the original until seeding ends, then are
   replaced (2026-11-22 decision, unchanged).
2. That choice is the person's consent given in advance: when the chosen time is up, the held original is purged
   without a further run by a person. This replaces O3 of the 2026-12-06 purge council ("v1 purges only when a person
   starts a run") for libraries where the user chose it; every other purge rule stands (idle rule, identity re-check,
   stop at first conflict, no agent may purge, nothing seeding is purged).
3. A lossy fix's per-file yes says in plain words that the original will be deleted and the lost picture data cannot
   come back (when the library replaces).
4. **Delete original, later:** where fixed films are listed (Activity history and the film's page in Library), a film
   kept as both shows "Delete original (frees X GB)", plus one "Delete originals of all fixed films (frees X GB)" for
   the list. Each asks once, says it cannot be undone, is refused while the film is seeding, and only appears when
   the copy is verified and is not under "something was wrong". Agents never get this action.
5. Session evidence (amends user-flow-v1 condition 6b): a "played right" with no playback seen at all is NOT
   remembered as confirmed — the user may not know whether it played directly; the rest may still be released by an
   explicit yes, the kind stays "Not tested" ("we could not see whether it played directly").
Release consequence: replace (and so items 1–4's deletion) stays off until the A/A′/B acceptance test passes in CI on
a real Linux filesystem; that test becomes a release blocker, not an option.
Reversal: defaults and wording; a purge already run is not reversible, which is why the user chooses it explicitly.
