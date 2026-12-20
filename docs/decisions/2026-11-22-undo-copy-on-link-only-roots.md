# Undoing a side-by-side copy on roots without RENAME_NOREPLACE
2026-11-22 · owner decision · playdocarr / amends the no-overwrite invariant

Problem: on roots where `renameat2(RENAME_NOREPLACE)` is refused (mergerfs pools, common on home
servers), a side-by-side copy is published by link(2) and has two names: the visible one and the
service's hidden partial name. Hiding the visible name by rename is impossible there, so undo had to
refuse and the user deleted the copy by hand.
Decision (owner, 2026-11-22, on Claude's recommendation): undo may unlink the visible name of the
service's own copy, and nothing else, only when all of these hold:
1. The journal records the copy as made by this service for this fix.
2. The visible name and the hidden name are the same file (dev, inode) and match the journal's
   identity (size, mtime); checked immediately before the unlink.
3. The hidden name still exists, so the data survives until the retention purge deletes it.
4. Never an original, never a held original, never a file the journal does not own.
Any check failing or unknown → refuse as before, and tell the user which file to remove by hand.
The retention purge is the service's own built-in step (not an external cleaner) and stays the
only place that frees data.
Tests: each condition gets a negative test on a real Linux filesystem in CI (link-only root
simulated as in the acceptance suite), like the replace tests.
Reversal: remove the exception; undo on such roots refuses again.
