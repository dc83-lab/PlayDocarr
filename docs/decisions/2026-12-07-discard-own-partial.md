# May a fix delete its own unfinished partial file in the library?
2026-12-07 · owner decision (contract wording; his no-overwrite invariant) · repo playdocarr
Question: the contract said the only deletion is the retention purge (plus the 2026-11-22 undo exception), while
`fix.Claim.Discard` and `fix.DiscardLeftover` already unlink a partial a failed or interrupted attempt left behind.
Options: A — write the existing behaviour into the contract as a second exception · B — leave partials for the
retention purge (10–40 GB files sitting next to films until it runs).
Decision: A (owner approved). A fix may unlink only its own partial: the file it created with
O_EXCL this attempt, a regular file with exactly one name (never a published copy's second name), checked by device and
inode for `Discard`, by single name and type for `DiscardLeftover`. Originals, published copies and foreign files are
never touched by this path; a partial that changed identity stops the job instead of being removed.
Reversal: drop the rule and route leftovers to the retention purge.
