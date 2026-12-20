# What an AI agent connected over MCP may undo
2026-11-22 · owner decision · playdocarr

Context: the MCP server is a thin client of the HTTP API; a user may connect their own AI assistant.
The service never calls an AI itself. Undo returns a fix to its before-state (original untouched,
copy hidden until the retention purge), so an agent's mistake costs a re-run, not data.
Decision (owner, 2026-11-22, on Claude's recommendation):
1. Undo of a single fix: allowed for an agent, behind the work setting
   `agent_may_undo` (on by default; the user can switch it off).
2. Undo-all for a library root: never available to an agent. The MCP server does not expose it,
   and the API refuses it for an agent-scoped token once tokens carry a scope.
3. Existing guardrail unchanged: `agent_may_approve_lossy` stays off by default.
Why the split: one wrong undo costs one night of re-work; a mass undo by a confused or
prompt-injected agent (for example a file name carrying an instruction) costs weeks.
Reversal: the setting's default is data; exposing undo-all to agents would need a new decision.
