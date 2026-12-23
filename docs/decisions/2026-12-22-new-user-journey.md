# The new-user journey: install to the first fixed film, and the morning after
2026-12-22 · tier 2 · playdocarr 1.1 (backlog user-journey-onboarding-council)
Options: A short wizard + Home checklist · B long wizard asks everything · C short wizard, then a guided first fix · D safe defaults, no questions
Research: subagent + codex; the lead re-opened optimisarr #519 and its set-up guide, and janitorr #234.
Decision: **C**. Screens, one decision each:
1. Account. 2. Media server, with a clear result beside the button and a Connected state. 3. Device: active in the last 30 days first, older ones behind a toggle. 4. Forecast question, unchanged.
5. Report: Continue only; needed and free GB in the body.
6. Originals, per library, on every first run: keep both, or replace with undo 14 / 3 days / at once. Neither is preselected. The pool-disk opt-in is here. The answer allows nothing yet.
7. Consent card: "Allow test fixes" or "Stay with the report". Shows the test films (one per kind, changeable), size against free space, start time, the originals policy, how many films wait, and the deletion rule in plain words.
8. Ready alert (Telegram or webhook), optional, only after "allow". 9. The built answer card on Home.
- Home shows one main card: scanning · before consent · tonight · morning after · steady. The "optional" checklist and "You're all set" go.
- Space: the test batch runs if it fits; else a smaller film; else the button is disabled with the shortfall. The rest goes in waves that fit. Future purges are never counted as free space.
- Radarr and Sonarr get separate blocks in Settings and a non-blocking Home prompt once replace is on.
- A test film's held original is not purged before its kind is answered "played right" or released untested.
- The originals choice counts as consent to purge only once the consent card is accepted. A "replace" stored before 1.1 is confirmed once before it acts.
- Measure first page to report on a real library before release.
Amendment by the lead (adopts Astra's objection, checked): choosing replace on screen 6 also asks "Does a torrent client seed straight from these files?". No answer blocks replace; "yes" leaves keep both or report only. `internal/placement/placement.go` already refuses both cases, so without the question a fresh library would hit a refusal.
Cut from 1.1: a "please check" collection in the media server, per-film space picking, release by playback telemetry, new channels.
Strongest case against: no data compares these flows, and the person may not return after the overnight wait.
Reversal: screens and wording change in any release; stored choices keep their meaning; a purged original cannot be restored.
Council: tier 2 (Fable claude (claude-fable-5-2, effort medium) + Astra codex (gpt-6.3-astra, effort medium) + Carbon Gemini Carbon (Medium)) · room, 3 rounds, majority 2 of 3
Votes: Fable C (drafter) · Carbon C, APPROVE · Astra C, OBJECT in round 3 (the torrent question was missing; adopted above)
