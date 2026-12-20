# v1 user flow: report → test per kind → the rest → when a copy is wrong (expert council, 2026-12-07)

Status: decided by the expert council 2026-12-07 (unanimous, 3 rounds); owner amendments 2026-12-07 22:56–23:03 below win where they differ. Owner approved 2026-12-07 23:04. Record:
`docs/decisions/2026-12-07-user-flow-test-per-kind.md`. Builds on `docs/decisions/2026-12-07-canary-confirmation-v1.md`
(only a person confirms a test). The text below is the council's text as approved.


Decision: Shape A. After the report the user chooses "Try on N films first (recommended)" or "Fix everything without a test". A test is one full film per kind of fix, made now under the idle rule. Only a person's "played right" that the server's own observations do not contradict is remembered as confirmed. A contradicted answer can release the current queue but is never remembered. All constraints in the brief bind unchanged.

Conditions:
1. Report: groups are named by what the TV needs, with format names under "details". Order: advice only ("no copy needed"), fixes that make a copy, "cannot be fixed yet". Per group and in total: films, nights, extra GB kept against free GB, and working space needed while converting, in plain words.
2. Choice: the primary button tests one film per kind that has no Confirmed record for this device and app. Kinds with a Confirmed record are listed apart and go straight to the night queue. The secondary button carries the note: "We work out what your TV plays from what your media server reports. That is sometimes wrong. If it is, the copies use about X GB and still won't play directly. Originals are never touched; copies can be undone." Choosing it records nothing as confirmed. (Changed: only a Confirmed record skips the test.)
3. A kind is one report group: the same source problem and the same fix recipe. It is not split by resolution or bitrate.
4. A test is a full film, a normal undoable copy that stays if it is right. It is picked as typical of the kind, then quickest; the user can swap it. It starts now under the idle rule, free-space floor and working-space check; "tonight instead" is offered. No clips in v1.
5. The ready notice (Home card and Telegram link) is sent only when the media server lists the copy. It names the film, the device, which version to pick and how many films wait, and says "two minutes and one jump ahead is enough". "Help me find the copy" keeps the test open.
6. The question and three answers are as decided at 20:10. The answer screen shows what the server saw since the copy was listed: which file played, on which device, directly or converted. "Played right" then has one of three outcomes. (Changed.)
   - a. Supported: at least one sighting shows the copy playing directly on this device. The result is saved as Confirmed.
   - b. Nothing seen: no sighting of this film at all (watcher off, a server's API gap). Nothing contradicts the person, so the result is saved as Confirmed, marked "by your answer; the server saw no playback".
   - c. Contradicted: the server saw this film played, and no sighting is the copy playing directly on this device. The two known cases are "only the original played" and "the copy played but the server converted it". The card says so in plain words, for example: "Your TV played the original, not the new copy, so this doesn't count as a test." It offers, in this order: "Watch the copy" (with how to pick it; the test stays open), "Something was wrong" (condition 10, for the converted case), and "Fix the remaining M anyway, untested".
   - The third choice in (c) is the separate explicit yes. It releases the current remainder only. It saves nothing as confirmed: Devices shows the kind as "Not tested (rest fixed without a test, <date>)", and the next plan with this kind offers a test.
   - Session data never confirms on its own; it can only withhold the record.
7. The hold is per kind: other kinds' tests and confirmed kinds proceed. Waiting has no deadline; the copy, the question and the held list stay. One reminder on a day the user picks (default +3 days); "I didn't watch" keeps waiting. Every waiting card keeps "fix the rest without waiting", which records nothing as confirmed. (Built as "Fix the remaining M anyway, untested", offered from the moment the test copy exists, also while the media server has not listed it; the card then says what it waits for and that a library scan helps.)
8. A "played right" accepted under 6a or 6b saves the result for good. In every case where the rest may go (6a, 6b, the explicit yes in 6c, "fix the rest without waiting"), the card shows the current remainder (films, nights, GB) with one button, "Fix the remaining M: tonight / now when idle". That click is the approval, and lossy films get their per-file yes on the same card. The 7-day lapse counts from that click and applies only until the kind's first film starts; a started kind runs to its end and stays stoppable. (Changed: saving the result and releasing the queue are two separate effects.)
9. Memory is device + player app + fix recipe + recipe revision, with the test film noted and how it was confirmed ("seen playing directly" or "by your answer"). It has three states, shown and clearable in Devices: Confirmed, Not tested, Does not work on this TV. A new test is asked when the state is not Confirmed, the app or device changes, a revision changes the output, a new kind appears, the user reports a copy not right, or the user clears it. (Changed: states made explicit.)
10. "Something was wrong" is available on a test and on any later copy in Library. That kind's unstarted films hold at once; others continue; the card shows the held count and the copies already made. It asks the symptom in plain words (no picture, wrong colours, no sound, sound out of step, stutter, wouldn't start, couldn't find the copy, the server still converted it). It then offers, by symptom and cheapest first: (a) a setting, another track or another app; (b) another recipe on the same film, with a per-file yes if lossy; (c) a test on a different film of this kind; (d) "don't offer this fix on this TV", remembered and clearable. Every path has "play the original", "hide this copy" and "hide all copies of this kind", stating the GB held until the user runs cleanup. Nothing is hidden or deleted on its own.
11. Automation and agents may hold a kind and raise a card, for example when released copies of a Confirmed kind are later seen being converted on that device. The card asks the person; only the person's answer changes a memory state. Automation never confirms, releases, consents or undoes.
12. Build order: plan logic first (per-kind hold, memory states, lapse rule, test-now, scan-gated notice, the three outcomes of condition 6, failure outcomes; estimated 1–2 days, Go standard library). Then F5 step 4 screens and the wizard (server, library, TV, report, "Try on N films first") are built on those states. The plan logic is proven by five scenarios with fixed expected results:
   - (i) An answer on day 8: the result is saved and the release is a fresh approval.
   - (ii) A bad copy reported after the plan finished: the kind holds and the memory leaves Confirmed.
   - (iii) Only the original played, "played right", explicit yes: the queue runs, Devices shows "Not tested", and a new plan for another film of the kind proposes a test.
   - (iv) The copy played converted, "played right", explicit yes: the same three results as (iii).
   - (v) No session seen, "played right": Confirmed "by your answer", and a new plan skips the test.
   - Scenarios (iii) and (iv) are Astra's check, and the step is not done until they pass.


## Rejected
- B (clips): the one measured conversion took 36 minutes [brief], against days of waiting for the person. A clip is thrown away and the film converted again. In Jellyfin a second file in the film's folder is either a version (named from the folder's base name) or an extra (a "clips" subfolder or a "-clip" suffix) [opened: https://jellyfin.org/docs/general/server/media/movies/]. An extra is not the path a real fixed film takes [inferred]. A clip is also a new file kind for the purge [brief]. Reopen if the median test takes over about 2.5 hours on users' hardware and a spike shows a clip playing cleanly on all three servers.
- C (staged rollout): approval comes before evidence and the test is invisible. Tdarr's review hold keeps the file "in the staging section on the Tdarr tab until the user clicks the 'Reviewed' button" [opened: https://docs.tdarr.io/docs/plugins/flow-plugins/index/tools/Require%20Review], and the brief reports users reading that as a failure. "Fix all" also conflicts with the per-file yes for lossy fixes.
- D (queue everything): a halt does not undo what was made: "Users who already received the app version in your staged rollout version will remain on that version" [opened: https://support.google.com/googleplay/android-developer/answer/6346149]. Hidden copies hold disk space until a user-started purge after 14 days [brief]. It contradicts the 20:10 decision.

## Owner amendments (2026-12-07 22:56–23:03)
Record: `docs/decisions/2026-12-07-originals-choice-at-setup.md`.
- Condition 6b changes: a "played right" with no playback seen is not remembered as Confirmed; the kind stays
  "Not tested (we could not see whether it played directly)", and the rest may be released by an explicit yes.
  Only 6a (the copy seen playing directly on this device) saves Confirmed.
- What happens to the original is asked at first run, per library: keep both, or replace with the original kept for
  undo for a time the user picks (at once, 3 days, 14 days); seeding films keep the original until seeding ends.
- Where fixed films are listed (Activity history, a film's page), a film kept as both offers "Delete original
  (frees X GB)" and the list offers it for all; each asks once and says it cannot be undone.

