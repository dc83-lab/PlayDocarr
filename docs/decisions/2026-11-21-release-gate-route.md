# How the release gate runs one real MEL film end to end, on a copy outside the live library
2026-11-21 · tier 1 · playdocarr / release gate
Options: A second media-server library on a test folder (media-server write: owner gate) ·
B local CLI command running analysis + fix on one file (bypasses API and queue) ·
C gate container against a stub media server · D gate container read-only against the real
media server, `PLAYDOCARR_PATH_MAP` remapping its library path onto a test folder holding only the copy
Council: tier 1 (Claude + codex (gpt-6.2-sol, effort high)) · headless, role decision
Votes: Claude B → D (D runs the whole API path with no code change and no gate) · codex A in
round 1 (only A covered the full path), D in round 2 (full path, no media-server write)
Decision: D. Separate container from the release image, own database, only the test folder
mounted (read-write), the live library not mounted at all. Pass = the fix finishes `done` with all
six checks and the copy is published next to the test file. Guard (codex): run it when nothing
plays; a queue held by playback is not a failure.
Reversal: remove the gate container and its test folder.
