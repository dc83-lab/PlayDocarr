# An added audio track is approved once per library, not per file
2026-12-12 · owner decision · playdocarr / release plan E3
Question: does the E-AC-3 track the doctor adds (RemedyAddEAC3Track) need a person's approval of each file, or does
the library's own approval (placement setting `add_audio_tracks`) cover every file in it?
Options: A per file (the provisional rule since 2026-12-10, held to the lossy fix's stricter rule) · B per library
Decision: B. The fix removes nothing: every original stream is copied bit for bit and the copy is always kept beside
the original (keep-both only); the new track is the only newly encoded part. A library approved for added tracks
(Settings → the library → add audio tracks) is the person's approval for every file in it; the per-file approval
stays for the lossy fix only. The switch `PLAYDOCARR_AUDIO_FIX` and the eac3-encoder check still apply.
Follow-up (owner 2026-12-12): `PLAYDOCARR_AUDIO_FIX` is on by default in the first release. Nothing
runs before a person approves a library for added tracks, and that approval is off by default; the playback check of
such a copy on a client (release plan F3) is still made.
Evidence: the whole fix on a real DTS-HD MA 7.1 film, 25 of 25 checks, original unchanged
(lab result 2026-12-11; release plan E3).
Reversal: make `NeedsApproval` include additive remedies again.
