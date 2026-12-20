# v1 product surface: screens, settings, first run, agent connectors (expert council, 2026-12-06)

Status: approved by the owner 2026-12-07 (content), with the visual direction in `visual-direction-v1.md`.
Record: `docs/decisions/2026-12-06-product-surface-v1.md`.

All three chose B for Q1, a hybrid first run, server-side plans, and server-enforced fixed roles. On Q4, Fable and
Carbon chose B+C plus the existing stdio bridge; Astra chose stdio plus an agent OpenAPI and deferred HTTP MCP.
The text follows the plurality. The "Answer to Astra" line at the end responds to that objection.

## 1. Core object
A server-side **decision** (lossy approval, canary check, undo offer, error), at `/#/decisions/<id>`. The Home inbox,
Telegram buttons and agent plans are all views of it. A **plan** is a saved batch of proposed actions for one library,
one named device and one deadline. UI, CLI and agents all submit plans through the one HTTP API.

## 2. Screens (Q1 = B)
- **Shell:** mode badge, server-saved device switcher, nav Home · Library · Activity · Devices · Settings, Help in the
  header/footer, Log out. Old routes `#/files` and `#/work` redirect, because sent notifications link to them.
- **Home:** a "Needs you" inbox where each card has one primary action:
  - plan or lossy approval: Approve / Lossless only / Reject;
  - canary: "It played directly — continue" (human fallback) / "Did not play — stop and offer undo of this fix"
    (fixes today's bug: the button only empties the queue);
  - regression: Undo this fix;
  - error or connector warning: Retry / Dismiss.
  Also verdict tiles, tonight's capacity (from `/forecast/status`), "Check my library", the checklist until done, and an
  "Agent-ready" line (device named, consent given, preset allows copies, agent token created).
- **Library** (was Files): filters for device, verdict, fix type and seeding hold; search; pagination instead of the
  300-row cut. Expanded row: reason, evidence and its source, recommended action, alternative, unknowns.
  Batch bar: "Analyse" and "Make a plan for these N". Lossy preview stays per file inside the plan view.
  Untrusted metadata is rendered with textContent only.
- **Activity** (was Work): Queue (waiting reason, budget used, stop plan), Plans (who proposed, state, cancel),
  History (checks, observed playback, regression mark, Undo this fix), Journal (actor token name, client, plan or fix
  id, outcome). This wires the orphan `/journal` route.
- **Devices:** named devices (the name is what an agent says), app and version, verified combinations badge (F1),
  player-to-profile binding, manual profile choice before any viewing, 10-minute device-report capture, "Problem with
  a film".
- **Settings:** Connections, Libraries, Fixing, Agents & access, Cleanup, Sharing, System. One "Show advanced" toggle,
  remembered. A disabled control always says why. No setting silently disables another.

## 3. Settings model (Q2)
- **Env is bootstrap only:** listen, data/profiles/scratch dirs, library roots (they mirror mounts), tool paths
  (including the missing PLAYDOCARR_FFPROBE in the UI table), bootstrap owner token; PLAYDOCARR_SERVER for clients.
- **Everything else lives in SQLite and is editable in the UI and CLI by the owner role:** media server; path map
  (with a probe); watch-playback, analyse, fix and forecast switches; Telegram token. A saved value wins over env.
  Env-set values show a lock and a "differs from env" note.
- **Device choice moves from localStorage to the server.**
- **Per library** (wins over global): preset (report-only default; replace locked), copy label, floor override,
  retention days (14), linked *arr instance, path map.
- **Global:** window 01:00–07:00, GB/night 500, scratch 1.75×, floor 50 GB, breaks, lossless consent + note (off),
  fix types including HDR10+→HDR10 (off), canary timeout.
- **Connections:** Radarr/Sonarr per instance (URL, key, root mapping, rescan after fix/undo on, unmonitor after a
  lossy fix off, import-webhook secret); qBittorrent (URL, credentials, hold while seeding on, read-only).
- **Agents & access:** named tokens (role, libraries, expiry, last used, revoke), agent may approve lossy (off),
  agent may undo one (on), allowed Origins for `/mcp`.
- **Cleanup:** the retention purge as decided in `docs/decisions/2026-12-06-retention-purge-open-questions.md`
  (a person starts each run after seeing the list).
- **Sharing:** share device results (off) with an exact payload preview. v1 has no central collector: the user
  submits the anonymised JSON as a prefilled GitHub issue.
- **Agents never write settings.**

## 4. First run (Q3 = hybrid)
0. Off loopback, the first visit needs `PLAYDOCARR_API_TOKEN` or a one-time setup code printed to the container log. There is
   no "first visitor becomes admin". The owner gets an HttpOnly session cookie with CSRF protection and a Log out.
1. Connect the server: kind, URL, key, "Test and save". The service probes the libraries and asks for a path map only
   if paths do not match.
2. Pick the device: from discovered players or from the profile catalogue, so a server with no viewing history still
   works. Name it ("Living-room TV") and bind it to a real player later.
3. First report, read-only, shown as "here is what we found". Setup can end here in report-only.
4. Afterwards, on Home: the sharing card (unticked) and a checklist: allow copies (shows library, space, hours and what
   consent means), connect *arr/qBittorrent, pair Telegram, create an agent token.

## 5. Agent connectors (Q4 = B + C + A)
- **`POST /mcp` on the same listener**, written with the standard library:
  - stateless JSON-RPC, `application/json` responses, no SSE, no sessions;
  - answers the older `initialize` handshake too;
  - always requires a bearer token, even on loopback; validates Origin and Host; refuses owner tokens;
  - returns 401 until the owner creates an agent token, so it is inert by default.
- **`/api/v1/openapi-agent.yaml`:** a filtered projection of the same agent operations, for Open WebUI and n8n.
- **The stdio `playdocarr mcp` bridge is kept** for desktop clients reaching a NAS through `PLAYDOCARR_SERVER`. It always acts as
  agent and warns when given an owner token.
- **Not in v1:** OAuth, public-443 cloud connectors (the docs say plainly they need the user's own HTTPS tunnel),
  .mcpb bundles, MCP Apps, elicitation.

## 6. How an agent does the whole job (Q5)
The agent proposes; the service checks policy, executes, runs the canary and reports. There are no direct write tools.

| Tool | One line |
|---|---|
| `status` | Mode, window, what needs the owner, this token's permissions |
| `list_devices` | Named devices with profile and verification state |
| `diagnose` | Device plus filter or server-side title search → counts and paged file ids with reason codes |
| `get_file` | One file's findings and evidence (ids and codes; title in a capped untrusted field) |
| `propose_plan` | Device plus selection plus `when` → plan with per-item action class, size, and `auto_approved` or `needs_owner` with a decision link |
| `get_plan` | Progress, canary state, per-item result, waiting reason |
| `approve_lossy` | Approve the listed lossy items of one plan revision (`plan_id`, `plan_hash`); only while the owner's switch is on |
| `cancel_plan` | Stop the rest of one plan at the next safe point |
| `undo_fix` | One fix id; needs the owner switch; at most one autonomous undo per plan or 24 h |
| `list_activity` | Journal and history, read-only |
| `report_symptom` | File a "problem with a film" report; changes no file |

- **Auto-approval:** the server approves the lossless items of a plan only when consent is given, the library
  preset allows copies, and they fit the nightly cap. `propose_plan` never approves a lossy item: it returns lossy
  items as pending approval, listed per file with the loss. The owner approves them in the UI or on Telegram; an
  agent may call `approve_lossy(plan_id, plan_hash)` only while agent-may-approve-lossy is on. Changed items need a
  fresh approval. Anything else becomes one decision in the inbox and on Telegram.
- **Binding:** an approval binds to a hash of file id, source fingerprint, action and parameters. It goes stale on any
  change and expires after 7 days. `propose_plan` takes an idempotency key.
- **`when: now`** outside the window becomes a decision, unless the owner allowed it. The idle rule always applies.
- **The canary** passes only on observed direct play of that copy on the target device, or an owner confirmation.
  Plans and the inbox ship even if canary-from-playback is not reliable by release; then "end to end" is not
  advertised.
- **An agent may never:** grant consent; touch tokens or `agent_*` switches; approve lossy without the owner's switch;
  confirm a canary; undo in bulk; touch the purge, replace, connections, notifications or sharing; loosen the window,
  limits or presets. Today `set_work_settings` and `set_placement_settings` let an agent do the last of these; both
  leave the agent surface.

## 7. Permissions and safety (Q6)
- **All checks move into one HTTP API middleware.** MCP and CLI become thin. `X-DPD-Client` stays a label only.
- **Tokens** are named, stored hashed, shown once and revocable. Three fixed roles:
  - `owner`: everything;
  - `agent`: the agent operations, within the owner's switches;
  - `read`: read-only.
  There are no free-form scopes in v1; roles can become scope bundles later. `PLAYDOCARR_API_TOKEN` remains the owner token.
- **Audit:** every write and every refused attempt goes into the journal with token name, role, client, target,
  plan hash and outcome. Settings changes record before-and-after values only for allowlisted non-sensitive
  fields; for credentials and every other field, only the field name and whether it was set, changed or cleared
  (Astra's round-2 objection, adopted).
- **Untrusted metadata:** tool descriptions and errors are static; agent responses carry ids and enumerated codes; a
  title appears only in a capped, control-stripped `untrusted_title` field; paths, track tags and subtitle text never
  reach an agent. The real control is server policy: with agent-may-approve-lossy off (the default), the worst an
  injected agent can do is propose lossless, undoable copies inside the nightly cap.
- **Approval** happens in the UI or Telegram, bound to authorised users and chats. Client elicitation is never the
  authority.

## 8. Build order
1. Roles, tokens, middleware enforcement, journal attribution, migration of the shared token.
2. Server-held devices.
3. Decisions and plans, with canary-from-playback and the canary-stop fix.
4. UI restructure and first run.
5. MCP tool cut to 11, `/mcp`, agent OpenAPI.
6. Telegram decision buttons.
7. Radarr/Sonarr (rescan and read; unmonitor-after-lossy option) and qBittorrent (read-only).
8. HDR10+→HDR10, purge, sharing.

**Waits:** OAuth and cloud connectors, .mcpb, MCP Apps, elicitation, free-form scopes, replace.
**Frozen at v1:** the `/mcp` path, the tool names and the role names. The 22-tool surface is broken now, before
strangers depend on it.

## Answer to Astra
Astra's objection is the upkeep of a second network protocol. The stateless 2026-07-28 shape of Streamable HTTP is
one POST handler that reuses the existing JSON-RPC dispatcher: no sessions, no SSE, no new dependency.
Astra's own named risk is a NAS owner whose agent takes only network MCP. Open WebUI's native MCP is HTTP-only with
Bearer auth, so that user is served from day one, not after a pilot. (Home Assistant's MCP client has no stdio but
signs in with OAuth only, so it waits with OAuth.) `/mcp` stays inert
until the owner creates an agent token, so it adds no attack surface for anyone who does not opt in.

## Changes after the first vote (round 2)
- Astra's objection adopted: `propose_plan` never approves a lossy item; new tool `approve_lossy(plan_id, plan_hash)`
  only while the owner's switch is on; §7's "worst case" sentence now holds only with that switch off. 11 tools.
- Fable's erratum adopted: Home Assistant's client needs OAuth, so it waits with OAuth; the Answer to Astra now
  rests on Open WebUI alone.
- Astra's round-2 objection adopted after the vote (a tightening only): secrets never enter the journal; only
  allowlisted settings record values.
