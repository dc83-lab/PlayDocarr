# Council 2026-11-20: architecture of the open-source service

Status: active
Date: 2026-11-20
Evidence: inferred
## Context
2026-11-20 · tier 2 · homelab-infra / owner's overnight order: research and decide with the council how a universal, community-first service that fixes files a given playback device cannot direct-play should be built; deliverable is a description, nothing is built or published.
Options: D1 shape A standalone doctor · B general engine · C plugin on Tdarr/Unmanic · D CLI-first — D2 device knowledge A curated DB · B from the media server · C questionnaire/clips · D hybrid — D3 core A recipes as data · B as code · C wrap a converter — D4 A Go · B Python · C Rust · D workers — D5 idle A window · B sessions+window+priority · C plus load probes — D6 original A replace · B keep both · C per library default replace · D default keep-both — D7 A HTTP API first · B CLI first · C MCP first — D8 A lossless auto, lossy by approval · B all by approval · C all auto — D9 scope A P7→P8.1 · B plus audio track and remux · C plus re-encode
Council: tier 2 (Fable claude (claude-fable-5-2, effort high) + Astra codex (gpt-6.2-astra, effort high) + Argon Gemini 4 Argon (High)) · room, 4 rounds, unanimous
Votes: Fable drafter, A/D/A/A/B/C/A/A/B + GPL-3.0 (moved D3 B→A in round 2 on Argon's "fixed set of verified primitives") · Astra APPROVE round 4 (round 1 D6-B and MIT; round 3 OBJECT, evidentiary: link-then-rename swap overwrites a release imported in between) · Argon APPROVE (moved D3 A→B→accepts primitives-as-code under data recipes)
## Decision
Decision: D1-A, D2-D, D3-A, D4-A, D5-B, D6-C (replace only where an atomic exchange is proven, otherwise keep-both), D7-A, D8-A, D9-B staged (report-only → DV P7→P8.1 → remux + audio track); code GPL-3.0-or-later, profiles and recipes CC0-1.0.
Evidence check: Astra's three-file sequence run by the lead 2026-11-20 01:54 — the concurrently imported file B was lost, job would report success; the round-3 swap was removed and the no-overwrite invariant (renameat2 EXCHANGE/NOREPLACE only, displaced file checked against the plan, replace disabled until the acceptance test passes in CI) was written in.
Rejected: D1-C Tdarr proprietary, Unmanic #645 loses originals · D2 single sources: no open dataset, self-reports wrong both ways, `/Devices` returned no profile on 61 rows · D4-D one HDD-bound job needs no workers · D5-C no reliable probes found · D6-B as a fixed rule: ordinary Play opens the first version · D9-C hardware encoders cannot carry DV · MIT: blocks porting the GPL FEL classifier.
Minority: none. Strongest case against, kept in the verdict: mergerfs may not support the exchange, making keep-both the practical default; only 2 of 28 files were ever observed failing.
What was built from it: `docs/product-spec.md`.
## Consequences
Nothing is built until the owner approves; creating a repo, writing code and publishing are his gates. Seven measurements precede code (description §9).
Reversal: until code exists, a document rewrite; afterwards D1 and D4 are rewrites, the rest is additive or a per-library flag; preset triggers move D6 to keep-both everywhere and D3 back to code modules.
