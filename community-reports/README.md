# Community reports

What people's players did with each kind of file, as they posted it through the *Player results*
issue form. Licence: CC0-1.0 ([LICENSE](LICENSE)) — every sender ticks the public-domain
dedication on the form; anyone may use these files for anything.

## What is here
One file per issue and device profile: `<profile id>/<issue number>.json` (a player whose profile
the sender's service could not name is under `unknown/`). Each holds the licence, the issue number,
the report's schema version, the sender's service version, the media server's kind and version,
and the accepted rows: for each player (profile id, app, app version) and each kind of file
(container, video format and bit depth, HDR kind, Dolby Vision profile, audio), what the server
forecast, what playback showed, how the sender's service judged it against its shipped profile
(`agrees`, `contradicts`, `not_in_profile`, `not_judged`) and for how many files.

Every value comes from a fixed list or a strict pattern: no title, file name, path, address, user
name, account or id of any kind. The GitHub account that posted a report is not written here; the
maintainer keeps it only in a private ledger, to drop rows the same account sent before.

## How the files get here
A maintainer runs `playdocarr share triage` on the report pasted into the issue (see *Shared player
results* in [docs/operator-guide.md](../docs/operator-guide.md)). It checks the size, the schema
and every value, refuses the whole report on any doubt, drops repeats, re-judges each row against
the current profiles, and writes new files only — an existing one is never replaced. Files are
added by commit; nobody edits them by hand.

## How the rows are used
A report is evidence, not a change. **A device profile changes only after an independent
confirmation and a reviewed commit**: a second sender, or the maintainer's own test, showing the
same result for the same player and format. One report alone never edits a profile, and triage
never touches `profiles/`. When a profile is changed, its `source` names the reports it rests on.

## Removal
Ask on the project's issue tracker. The maintainer deletes the issue and, by commit, the files
taken from it. Copies made before then — forks, archives, search engines — may persist.
