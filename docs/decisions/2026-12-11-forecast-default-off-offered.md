# Forecast default for the first release (release plan B1)
2026-12-11 · tier 1 · playdocarr / B1
Options: A on by default · B off by default, offered in the first-run wizard and Settings · C on only for the
Jellyfin version it was measured on (12.4), off elsewhere
Council: tier 1 (Claude + codex (gpt-6.2-sol, effort high)) · headless, role decision
Votes: Claude C → B (changed: C still turns the dry-run questions on without asking; B gives every Jellyfin user the
same offer with an explicit yes, which fits a stranger's server better than a version list) · codex B (a version
number says little about how an unknown install bears requests through the work window; the trials justify
offering it, not imposing it)
Decision: B. `PLAYDOCARR_FORECAST` stays off by default; the first-run wizard asks once, with one line on what it does
(Jellyfin's dry run, inside the work window, one question every few seconds, no stream opened, and that fixes for
a player then need its answer or its playback), and Settings carries the same switch. The env var still wins.
Risk accepted: with the forecast off, a profile rule can name the wrong cause where a current answer would have
held the fix back (A4); the wizard text says the forecast is the stronger evidence.
Evidence: 1073-file trial, 0 metadata refreshes, 10/10 rig controls (docs/measurements/2026-11-30-client-report-
forecast-matches-observed-playback.md); Google TV Streamer gate 5, 10/10 (docs/measurements/2026-12-06-streamer-gate-5.md).
Reversal: flip the default in a later release, or per install with `PLAYDOCARR_FORECAST=on`.
