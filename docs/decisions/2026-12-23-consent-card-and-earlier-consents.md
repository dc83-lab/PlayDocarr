# The consent card: what it allows, and what consents from before it still cover
2026-12-23 · playdocarr 1.1 · builds `2026-12-22-new-user-journey.md` (screen 7)

**The card.** `POST /api/v1/first-fix` is the owner's one click: it gives the lossless consent, marks the
card accepted and queues exactly the named test films, one per kind of fix. The films are queued first and
the consent is recorded after, in one write with the acceptance; when that write fails the films are
cancelled, so a failed click allows nothing. It never allows loss: those films are counted and left out.
Fixes themselves still ask only for the lossless consent, so every other way to give it works as before.

**Deleting asks for more.** A library's purge consent (`auto_purge`, given with the originals choice) acts
only while the lossless consent it goes with stands and the card is accepted. The first start of a
version with the card records, once, whether the lossless consent was there already. Such a consent counts
as accepted for what it covered then. Before 1.1 no version could replace an original, so the only thing
an automatic purge could delete was the hidden copy of an undone fix.

| Lossless consent | Purge consent | Undone copies deleted by itself | Held originals deleted by itself |
|---|---|---|---|
| before 1.1 | none | no | no |
| before 1.1 | before 1.1 | yes, as before | no, until the card is accepted |
| before 1.1 | given in 1.1 | no, until the card is accepted | no, until the card is accepted |
| none | before 1.1 | **no: this stops** until the card is accepted | no, until the card is accepted |
| in 1.1, in Settings or the CLI | any | no, until the card is accepted | no, until the card is accepted |
| with the card | any, also given later | yes | yes, once every purge rule passes |
| withdrawn, or given again outside the card | any | no, until the card is accepted again | no, until the card is accepted again |

`delete_waits` (`GET /api/v1/first-fix`, `GET /api/v1/settings/originals`) says that a library waits like
this. When the record cannot be read or saved, nothing is deleted by itself. A person's own purge run and
*Delete original* are a person's act each time and do not ask for the card. The journal's "consent given"
date is the later of the purge consent and the acceptance.

**A test film's original.** While a film is the test of its kind and nobody answered, its held original
stays, though the kind may be confirmed from another film: part of rule `kinds` of the purge list, for the automatic
purge and for a person's run. "Played right" or letting the waiting films go untested ends this hold.

**Where two decisions meet.** `2026-12-18-held-original-purge-evidence.md` keeps a held original until its
kind is confirmed on the device. Letting the films go untested does not confirm the kind, so the original
of an untested release still waits for that. The safer rule stays.

**Space.** The card counts, per filesystem, every copy that stays plus the largest working space of one
film (fixes run one after another), above the largest floor of its libraries. Libraries with one device
number, or with the same free space to the byte (datasets of one pool), are one filesystem. An original
that a purge would delete is never counted as free. The queue then runs in waves: a fix without room waits
(`no_space`) while a smaller one that fits runs. Before, it failed.

Known limits: on a pool the free space is the pool's own total, so a film can still be refused by the check
on the one disk that holds it; a folder mounted inside a library root is judged by the root's filesystem.
