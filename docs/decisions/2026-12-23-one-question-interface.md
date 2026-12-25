# What should the whole interface become, so that a person sets it up without instructions?
2026-12-23 · tier 2 · playdocarr 1.2 · replaces the screens of `2026-12-22-new-user-journey.md`; its safety rules stay
Requirement (first real user, 1.1.0): concise, tidy, minimalist, modern; one question, "replace the files or not?", a short note, yes or no.
Options: A trim the text · B few questions, detect the rest, Advanced for everything else · C connections only, the rest in a file · D presets
Research: subagent + codex, 10 comparable projects read at source; the lead re-opened 4 sources.
Decision: **B**.
- First run, 4 screens: account · media server · device · "Replace the files your TV can't play?" with *Yes, replace files* / *No, list only*, nothing preselected, deletion and undo said in the same place. One save.
- Yes is also the consent to lossless fixes: the separate consent card goes. One test film still has to play right before any other is replaced, and lossy fixes ask on their own.
- Detected, not asked: libraries, seeding, the pool's disk, Radarr/Sonarr path maps (used only after at least 3 files match on disk by path and size; one field appears when that fails). Unknown blocks the write, never the scan.
- Settings: two cards, Connections and Replace files, plus *Show Advanced* with every other setting. Home: at most 3 cards, one action.
- Budgets checked in CI: 4 first-run screens; 3 inputs and 1 main button a screen; 6 clicks to the answer; heading 7 words, label 5, button 3, helper one sentence of 14 words; 8 controls in Settings by default; no sideways scroll at 360 px; no internal names in text.
- Look: one column, 8 px grid, 3 text sizes, one accent colour, no card inside a card.
- Stored 1.1.0 choices keep their meaning; mixed libraries show "Custom — per library".
- No (or keep both) stops every pending deletion at once (`TestGateLeavingReplaceStopsAPendingDeletion`).
Amendments by the lead: (1) Astra's last objection is adopted: when held originals are past their undo time, a renewed Yes first says how many may be deleted at once. (2) Undo stays 14 days, the default in force, not 30: until then a film takes twice its space, and nothing measured favours 30. (3) The proof of 12 testers is out of reach before a release: the owner and two people of the owner's choice must reach the answer without help; path maps are measured on a real library. (4) A test that no other cleanup path deletes a held original after No.
Strongest case against: detection may only move the friction from the wizard to Home. A blocker that people keep meeting becomes a question again.
Reversal: screens and wording change in any release; a purged original cannot be restored.
Council: tier 2 (Fable claude (claude-fable-5-2, effort medium) + Astra codex (gpt-6.3-astra, effort medium) + Carbon Gemini Carbon (Medium)) · room, 3 rounds, majority 2 of 3
Votes: Carbon B (drafter) · Fable B, APPROVE · Astra B, OBJECT in round 3 (a renewed Yes must say what goes at once; adopted, amendment 1). Lead B, written before the room.
Amended 2026-12-25 (review before 1.2): once the test film played right, the held films of its kind follow in the fix hours by the same yes; no second question. Stop, a no, or a device other than the default one brings the question back.
