# v1 product surface: screens, settings, first run, agent connectors
2026-12-06 · tier 2 (expert council; room failed in round 2, finished headless by the majority rule) · release plan F5
Options: Q1 screens A keep six · B task-centred with a "needs you" inbox · C minimal + agent; Q4 connectors A stdio
only · B Streamable HTTP `/mcp` · C agent OpenAPI · D desktop bundle; Q5 direct tools vs server-side plans; Q6 where
limits are enforced and the token model.
Council: tier 2 (Fable (claude-expert.out) + Astra (codex.out) + Neon (gemini-expert.out)) · headless expert, files in /private/tmp/claude-501/s/523718614341/scratchpad/council/vote2
Votes: round 1 (room) — Fable B, Astra B, Carbon B on Q1; Q4 Fable B+C(+A), Carbon B+C+A, Astra A+C (HTTP MCP deferred).
Joint text by the moderator from the three answers. Vote 1 — Fable APPROVE, Carbon APPROVE, Astra OBJECT (lossy
auto-approval at proposal). Vote 2 on the amended text — Fable APPROVE, Carbon APPROVE, Astra OBJECT (secrets in the
settings audit), adopted after the vote as a tightening.
Decision: `docs/design/product-surface-v1.md` — five screens (Home with a "needs you" inbox, Library, Activity,
Devices, Settings); env for bootstrap only, everything else in the database and the UI; a 3-step first run then a
checklist; a stateless stdlib `POST /mcp` (bearer always, inert until an agent token exists) + an agent OpenAPI +
the stdio bridge; agents work only through server-side plans with 11 tools; lossy items need `approve_lossy` under the
owner's switch; all limits enforced in the HTTP API with owner / agent / read tokens; no OAuth or cloud connectors in v1.
Minority: Astra (round 1) would defer `/mcp` until pilots show stdio + OpenAPI is not enough.
Owner-line: a design, not built — the owner approves it before any of it is implemented.
Reversal: UI and tool list change by release; the `/mcp` path, tool names and role names are frozen at v1, so this
must be settled before publication.
