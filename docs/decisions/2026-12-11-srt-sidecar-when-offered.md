# When the SRT sidecar from ASS/SSA (E4) is offered — release-plan question G2
2026-12-11 · tier 1 · playdocarr / release plan E4, G2
Options: A every ASS/SSA track when the profile declares ASS/SSA only as burn-in · B as A, only for the track the
server delivers by default (default or forced flag) or one a person picks on the page · C only after a playback of
the file was transcoded for its subtitles · D not in v1 (advice only; ruled out: the owner keeps the whole scope in v1)
Council: tier 1 (Claude + codex (gpt-6.2-sol, effort high)) · headless, role decision
Votes: Claude B (offer before the first bad viewing, without a sidecar for every unused track) · codex B (the app's
own report marks ASS/SSA Encode-only and SRT External/Embed; B keeps E4 in v1 with explicit approval of the
styling loss)
Decision: B. E4 is built for v1. Evidence: the official Jellyfin Android TV app 0.20.1's device report (lab box,
2026-11-30) declares `ass` and `ssa` only with Method `Encode` (burned into the video, a full transcode), `srt` and
`subrip` as `Embed`/`External`. The sidecar is an additive file next to the film, undone by the product's undo; the
loss of styling (positions, fonts, karaoke) needs a person's approval like any lossy fix. A track a viewer turns on
only inside the player is not offered ahead (kept risk: codex would move to A if observations show that is common;
an observed `SubtitleCodecNotSupported` transcode on a file also offers it).
Built 2026-12-12: the track a playback had on, when the media server names it, and the track a person picks (page,
`PUT /api/v1/settings/subtitle-tracks/{id}`, `playdocarr subtitle pick`) when nothing says which one was on. The pick is the
owner's, for one file (its size, modification time and streams), and a playback that names its track outranks it.
Without either, such a file stays report only. The live check on a real film was still open then.
Follow-up (2026-12-12): the test of one film per kind has its own route for a sidecar. It opens once the original's
listing shows this very SRT (by its path; on Plex, which gives none, by one more SRT of its language and forced flag
than before the publish), what plays is the original with those subtitles on, and the person's yes alone passes it: the
media server cannot show whether the subtitles were on, so a direct play it saw only supports the answer.
Reversal: the remedy sits behind its own fix switch; sidecars made are removed by undo.
