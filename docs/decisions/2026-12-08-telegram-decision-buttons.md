# Telegram decision buttons (F5 step 6)

Date: 2026-12-08. Status: decided by the lead within the owner-approved design; owner ordered the step the same day.

## Context
`docs/design/product-surface-v1.md` (owner-approved 2026-12-07) makes every decision answerable "in the UI or on
Telegram, bound to authorised users and chats", lossy approval included (§6 auto-approval, §7 approval). The older
connectors decision (`2026-11-21-connectors.md`, rule 3) allowed buttons only for consented lossless fixes and no
chat approval of lossy fixes in v1; its own reversal clause names chat approval of lossy fixes as an additive change.
The bot, pairing, allowlist and the `v1:<verb>:<id>` callback format exist; no button is sent today.

## Decision
- Every decision notice that goes to Telegram carries the buttons of its kind; the page link stays under them.
  A notice is sent even when no external base URL is set (then without the link).
- Buttons per kind: plan — Approve (only when no lossy item waits) · Lossless only (when lossy items exist) ·
  Reject; lossy — Show the loss (a second message lists each film and what it loses, then Approve the loss for
  N films · Reject; a list too long for one message offers only Reject — revmux round 01 at harvest); when_now — Start
  when idle · Wait for the window; canary — Played right · Something was wrong (then a symptom keyboard) ·
  I didn't watch; release — Tonight · Now when idle · Later (lossy held films are not approved by this button);
  wrong — Test another film · Don't offer on this device · Hide this copy; regression — Undo this copy · Dismiss;
  error — Retry · Dismiss. Bulk actions (hide every copy of a kind, a whole-kind dismiss) and purge conflicts stay
  link-only.
- A press runs the same resolve code as `POST /decisions/{id}/resolve`, as the owner, client `telegram`, audited
  with the chat's numeric id. Approvals bind to the plan hash shown in the message; a changed plan refuses the press
  and says so.
- Each button is a stored single-use opaque id bound to one decision, resolution, chat and message, with an expiry
  (the decision's own, at most 7 days). One SQLite transaction checks allowlist, chat, button state and decision
  state, resolves, and marks every button of that decision used; then the keyboard is removed, the message notes
  the outcome, and `answerCallbackQuery` says the real state. A decision resolved anywhere else, Telegram switched
  off or a chat removed revokes its buttons.

Supersedes rule 3 of `2026-11-21-connectors.md`. Rules 4 (callback shape, single transaction, offset after the
transaction) and 5 (private chats, pairing, allowlist) stand.

## Undo
Switching Telegram off revokes every pending button at once; removing the button set from a kind is a one-line
change in the kind table.
