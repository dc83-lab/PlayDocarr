# How a user shares what their players did (release plan E8)
2026-12-11 · tier 2 (two seats: the Gemini seat out of quota, owner approved 23:11) · playdocarr / E8
Options: A person-sent report (the service builds and shows it, the person posts it as a GitHub issue) · B automatic
opt-in upload to a project-run receiver on free Cloudflare Workers · C both
Council: tier 2 (codex (gpt-6.2-astra, effort high) + claude (claude-fable-5-2, effort high)) · headless, role expert · degraded · NO ANSWER from gemini
Votes: Fable A (no operated service or privacy liability before any user exists; GitHub forms give validation and
dedupe) · Astra A (one good report plus independent confirmation is what a profile needs; B adds quota and abuse
upkeep) · Claude A (written before). Round 2 merged both texts; Astra objected once (attachments upload at once,
before posting, readable by link) — accepted as worded; final: both APPROVE.
Decision: A, in v1. The instance opens no outbound connection for this and never calls the GitHub API.
1. First setup asks once, default off: "Prepare shareable player results and remind me when they differ from the
   shipped profile? You review and post each report yourself." Changeable in Settings.
2. The UI shows the full versioned JSON; Copy + a short static link to an issue form (only template, title, profile
   id, app, app version in the URL; no Referer); Download, with: "Downloading saves the report on this computer.
   Attaching it in GitHub uploads it at once, even if you close the form without posting, and anyone with the
   attachment's link can read it."
3. Built by allow-list from closed vocabularies (schema version, shipped profile id, known app, strict app version,
   format enums, forecast + reason code, observed method; unknowns marked); no free text, titles, paths, hosts, IPs,
   users, device/server/instance ids, nor the diagnostics bundle. Sessions collapse to one row per combination.
4. Disagreements with the shipped profile first, confirmations too.
5. Issue form: required fields, required CC0 checkbox, optional note.
6. Maintainer-side stdlib triage command: validate, dedupe by account, diff against profiles, write accepted rows to
   CC0 `community-reports/`; a profile changes only by a reviewed commit after independent confirmation.
7. Privacy text: contents; public under the sender's GitHub account; the platform sees the browser's IP; a contact
   for removal; the maintainer can delete an issue; CC0; third-party copies may persist. 8. A GitHub account is needed.
Reopen B when, six months after publication, fewer than ~20 usable reports arrive despite clear adoption with users
naming the manual step, and a receiver design holds without self-issued ids or stored IPs on free quotas.
Reversal: remove the screen, the question and the form; community-reports/ stays static CC0 or is removed by commit.
