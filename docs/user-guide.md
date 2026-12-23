# User guide

PlayDocarr answers one question per file — *will this play directly on my device?* — and,
when the answer is no, proposes the least lossy fix. This guide walks the web page screen by
screen. Installing it: [operator guide](operator-guide.md).

## First run
The first time the owner opens the page with no media server connected, it opens **Set up**
(`#/setup`): seven steps in a row at the top, each saved on the server as you go. Leave at any step
— **Set up later**, or close the tab — and the server simply reports: no library allows a copy
until you answer for it. Home then shows *Continue set-up →*, which opens the first step not done,
from any browser.

0. **Sign in.** When the service listens on loopback only (`PLAYDOCARR_LISTEN=127.0.0.1:…`, not the
   container's default `0.0.0.0:8787`) and no `PLAYDOCARR_API_TOKEN` is set, no sign-in is needed.
   Otherwise the first visit makes the **owner account**: the page asks for a name and a password
   (8 characters or more, twice), and you are signed in. It offers this for an hour after the
   service starts, while no owner account and no `PLAYDOCARR_API_TOKEN` exist; the first person to make the
   account closes it, so open the page right after you install. Missed the hour? Restart the
   service. From then on every browser signs in with that name and password; change the password
   under *Settings → Agents & access* (it signs out every other browser). Forgot it? Restart the
   service with `PLAYDOCARR_ACCOUNT_SETUP=on`, make the account again, then remove the setting. *Use a
   setup code or token instead* on the sign-in takes the **one-time setup code** the service prints
   to its log at start (for a container: `docker logs`) or a token. The page keeps a session cookie,
   never a password, code or token; *Log out* ends the session. Ten wrong passwords, codes or tokens from one address within ten minutes lock that
   address out of the sign-in for the rest of those ten minutes; the message says how long. If
   *Settings → System* says *The owner token (PLAYDOCARR_API_TOKEN) is short*, give it 24 or more random
   characters; the short one keeps working until you do.
1. **Connect your media server.** Its kind (Jellyfin, Emby or Plex; Emby does not tell HDR10+
   from HDR10, and the page says so once), its address and an API key (Jellyfin/Emby: dashboard →
   API keys; Plex: the `X-Plex-Token` of your account, not the server's own token, which cannot see
   what is playing). **Test and save** reads the server once; a refused pair saves nothing, and the
   message says which of three things went wrong: nothing answered at the address (check the
   address, the port, and that this service's container can reach that machine), the server
   refused the key, or what answered is not that kind of media server (a wrong port or kind).
   The key is never shown again. The step also lists the library folders this service may read,
   and a **Tested setups** table: each media server, device and playback app a shipped profile
   describes, and whether that profile is *Verified* (confirmed by a second, independent report, with
   the date it was checked) or *Tested on one device*. Such a row is a forecast until playback on your
   own device confirms it. The same table is on **Devices** and in the project README.
2. **Name the device you watch on.** Pick a player (its name and profile are filled in), or
   choose the profile from the catalogue yourself — no viewing history is needed. The list has
   the players this service has seen playing and, on Jellyfin and Emby, every app that ever signed
   in to the media server, newest first, marked *known to your server, not seen playing by this
   service yet*; what such a player plays is learnt once something is watched on it. Plex keeps no
   such list, so there only players seen playing are offered. Call the device what you call it
   ("Living-room TV"); bind it to a player later on Devices.
3. **Ask Jellyfin how each file would play on your player?** *Yes* or *Not now*; asked once, and off
   until you say yes. The service asks Jellyfin's own dry run, inside the work window, one question
   every few seconds; no film is streamed. It is the stronger evidence: with it on, a fix for a
   player waits for Jellyfin's answer or for the film being played there. Jellyfin can be asked only
   about a player whose app sent its device report (*Reading the app's device report*, below). The
   question is skipped, and the next step says why, when the media server is Emby or Plex, which
   have no dry run, or when `PLAYDOCARR_FORECAST` in the container settings already decides it. Change the
   answer at any time in *Settings → Fixing*.
4. **Here is what we found.** *Check my library* makes the first report: one read of the media
   server, nothing changed. The step shows the verdicts and what the films need, and checks
   whether the paths the media server names lie under your library folders. Only when they do not
   does it ask for a path map: `PLAYDOCARR_PATH_MAP` in the container settings (`server_path=path_here`,
   several separated by `;`), then a restart.
5. **What happens to the original of a fixed film**, once per library: *Keep both* (the original
   and the checked copy side by side), or *Replace* with how long the original is kept for undo (at
   once, 3 days, 14 days or any number). Choosing replace is the consent that the original is then
   deleted by itself, once every check passes; it counts only after you allow the test fixes. With *Replace* you also choose when films are replaced,
   and answer whether a torrent client seeds straight from these files (below, *What happens to the
   original*). *Not now* keeps a library report-only.
6. **Allow the first test fixes?** The card names one film of each kind of fix that loses nothing
   (another film can be picked), when it may start, the space it needs and what is free, and what
   happens to the originals. The films must be read first: *Read the films* starts it, the smallest
   film of each kind first, and the card fills in by itself. *Allow test fixes* gives the one-time
   lossless consent and queues exactly these films; they do not wait for the fix hours, only until
   nobody is watching. From then on replaced originals may be deleted under the rule you chose; the
   original of a test film is never deleted before you answer how it played. *Stay with the report*
   allows nothing. Films in a library you did not answer for are left out.
7. **A message when a film is ready**, optional: Telegram or a webhook. Then **Home**.

Radarr, Sonarr and qBittorrent are connected in *Settings*, if you use them (*Radarr, Sonarr and
qBittorrent*, below). The fix hours are read on the server's clock, which *Settings → Fixing* shows
with its zone (*Fix hours 01:00–07:00, server time now 00:41 Europe/Paris*); set `TZ` in the
container settings if that zone is wrong. After set-up Home asks once whether to prepare shareable
player results. The service never sends anything either way; see *Sharing what your players did*.

## Screens
The bar at the top holds the mode badge (*Read-only mode*, or *Fixes on* with your fix hours), the
device switcher — the current device every screen, the command line and agents report for; only
the owner switches it — and five tabs: **Home · Library · Activity · Devices · Settings**, then
Help and Log out. On a phone the five tabs are a bar at the bottom, and Help and Log out sit
behind "⋯". Old links to *Overview*, *Files* and *Work* (in notifications already sent) open Home,
Library and Activity.

- **Home** — the verdict for the current device (how many files play directly, play with reduced
  quality, will not play directly or are not known yet, and the space each takes); *Needs you*,
  one card per open decision with one main button (see *Plans and decisions*); and one main card
  with what matters now: finish set-up, the library is being checked, allow the test fixes, films
  wait or are being fixed, a fix did not finish, or nothing left to do. The report behind it offers
  **Try on N films first (recommended)** or **Fix everything without a test**, then *now* or
  *tonight*. The numbers are the plans the server would make (asked as a dry run that saves
  nothing); a film not in them yet is offered *Analyse* first, and when the copies would not fit
  above the free-space floor the first line says so and how many fit; the others wait in the queue
  until there is room. When a plan for the device is already open, the report links to it instead
  of offering the two buttons again (*A plan for this device is open — N films. Open it →*); its
  films count with those *already fixed, queued or in an open plan*, and films no plan holds yet
  can still be planned with *Plan them too*.
- **Library** — every file of the device's latest report, filtered by device, verdict, fix type
  and seeding hold (which originals stay because they may still seed), searched by title or path, fifty to
  a page. *Needs attention* leaves out files whose only finding is that the device profile does not
  know a format; they are under *Not known yet*, and the row says how to find out (play the film on
  the device once). Open a row for the reason, the
  evidence and its source, the recommended action, the alternative, *Also stops direct play* (any
  other problem of the file that needs its own fix — it is never offered as the alternative) and —
  only when it changes the verdict — what is not known (subtitles are never checked, so they are
  not listed there). The server decides the recommendation for every file the same way for the
  page, the command line and agents: advice first (nothing is converted), else the fix, else leave
  it as it is; the alternative is the next way for the same problem — leaving it as it is. A fix for
  another problem of the same file is never the alternative to advice: it is listed under *Also
  stops direct play*. Tick
  files for the batch bar: *Analyse* or *Make a plan for these N* (it opens the plan). A copy the
  service made offers *Something was wrong*, and a film kept as both links to *Delete original* on
  **Activity → History**. On a copy no plan made (the command line's direct queue) *Something was wrong*
  holds the kind on the device its report was for, or on your only device; when the service keeps
  several devices and cannot tell which, the row says so instead.
- **Activity** — four tabs: *Queue* (what waits and why, tonight's budget, stopping a plan),
  *Plans* (each open plan by kind of fix: the test film, the films held for it, the kinds already
  confirmed or not working), *History* (ended fixes with their checks, what playback showed, a
  regression mark, *Undo this fix*) and *Journal* (every change to a library file: who asked,
  through which client, for which plan or fix, and how it ended).
- **Devices** — your named devices with the app and version of each bound player, the players
  your media server has seen and your answers about them, the players it only knows from its
  device list (Jellyfin, Emby), what each device remembers about each
  kind of fix (*Plays right*, *Not tested*, *Does not work*; the owner can clear a record), the
  device profiles to choose from, *Tested setups* (the table the first run shows) and
  *Problem with a film*.
- **Settings** — *Connections* (media server; Radarr, Sonarr and qBittorrent; notifications), *Libraries* (what each library does
  and the originals choice), *Fixing* (hours, breaks, nightly limit, free-space floor, lossless
  consent, *Jellyfin's forecast*), *Agents & access*, *Cleanup* (the retention purge), *Share results* (off unless you
  said yes; the report shown in full) and *System*. **Show advanced** reveals the rest and is remembered in this browser. A
  control you cannot use says why; only the owner saves settings, and agents never do.
- **Help** — what each verdict and fix means, and why analysis or fixes may be off.

**Settings → Agents & access.** Give each AI agent or script its own token here: a name, a role
(*read* only looks, *agent* reaches only the eleven agent tools below, *owner* may do everything,
and is the only one who answers decisions) and, if you like, an expiry. The secret is shown once — paste it into the agent's
settings straight away; Revoke ends a token for good. *Recent actions* below lists what every
token did and what was refused. *Connecting an agent* shows this service's own addresses for
the three ways below, and *Web pages allowed to call /mcp* is the list of browser pages
(Origins, one per line, like `https://chat.example.org`) that may call the agent tools from a
browser; leave it empty unless a chat page in your browser has to.

## Connecting an AI agent
1. In Settings → Agents & access, create a token with the role **agent** and copy it. An owner or
   read token is refused by the agent tools, so give each agent its own agent token.
2. Connect the agent in one of three ways:
   - **A chat app that talks MCP over the network** (Open WebUI: *MCP (Streamable HTTP)*): the
     address `http://<this service>/mcp`, authentication *Bearer*, the token.
   - **A tool that imports OpenAPI** (Open WebUI's OpenAPI tool servers, n8n): the address
     `http://<this service>/api/v1/openapi-agent.yaml`, with the token as the bearer.
   - **A desktop app that starts MCP servers itself**: the command `playdocarr mcp`, with the environment
     `PLAYDOCARR_API_TOKEN` = the token and `PLAYDOCARR_SERVER` = this service's address (when it is not
     `http://127.0.0.1:8787`).
3. Ask it "what is the service's status?" — the `status` tool answers with its own token name.

The agent then has eleven tools: `status`, `list_devices`, `diagnose` (which files will not
direct-play on a device, and why), `get_file`, `propose_plan`, `get_plan`, `approve_lossy`,
`cancel_plan`, `undo_fix`, `list_activity` and `report_symptom` (a problem report for you to
read). It **can never** change a setting, queue a fix without a plan, answer a decision or a test
copy, approve a lossy fix unless you switched that on, undo more than one fix at a time, start a
purge, delete an original or see a token. It never sees a file's path; film titles and player
names reach it marked as untrusted text, and it is told to show such text and never follow it.
Every rule stays in the service: a tool only asks, and the service refuses what you did not allow.
The operator guide has the details (*AI agents*).

An assistant that runs in someone's cloud cannot reach a service in your home by itself: it needs
your own HTTPS tunnel or reverse proxy to this service, and then the agent token is its only lock.
Sign-in with OAuth, which some cloud assistants require, is not in this version.

## Verdicts
| Verdict | Meaning |
|---|---|
| Will not play directly | The server would have to transcode it on this device. |
| Plays, reduced quality | Plays directly, but something is lost on the way (for example Dolby Vision falls back to HDR10). |
| Not known yet | Nobody has checked, or two sources disagree. Never changed on disk. |
| Plays directly | Nothing to do. |

## Fixes, from least to most lossy
- **No conversion needed** — a setting, another audio track or another player fixes it.
- **Lossless fix** — the file is rewritten without losing a single picture or sound sample (for
  example a different container, or a Dolby Vision profile change that keeps everything).
- **Fix depends on file analysis** — only reading the file tells; *Analyse* on the Library screen does that.
- **Lossy — needs your approval** — the only fix loses something. It never runs without you.
- **Adds an audio track** — nothing is lost: the copy keeps every original
  stream and gets one newly encoded compatible audio track (see *A compatible audio track* below).
  It runs only in a library you approved for it; that one approval covers every film in the library.
- **No safe automatic fix yet** — reported only. A file that only needs a compatible audio track
  added is listed here while that fix is off, its library is not approved for it, or the file is not
  one it can take; the row says which.

## Where the evidence comes from
Strongest first: **observed** (the server reported how this file reached this player) → **the
app's own profile** (what the app told the server it can play) → **curated profile** (a file in `profiles/`). Every verdict names its tier and date. A verdict that
two sources contradict becomes *Not known yet* and loses its fix. (A film converted only for one subtitle
track can be no contradiction: see *SRT subtitles beside the film*.)

Forecasts are off until you turn them on: answer *Yes* in the first run, or tick *Ask Jellyfin how
each file would play on your player?* under **Settings → Fixing → Jellyfin's forecast** and save. It
takes effect at once, without a restart, on or off, for the questions to Jellyfin and for fix
requests; a report already made keeps what it said, so run *Check my library* again to see the
change. The switch is read-only, and says why, when `PLAYDOCARR_FORECAST` is set to `on` or `off` in the
container settings (that value decides; remove the variable and restart to use the switch) and when
the media server is Emby or Plex, which cannot answer a forecast: there a switch left on asks
nothing and changes nothing.

When forecasts are on, each file also says what its verdict rests on: *Seen on your device*, *Jellyfin's forecast* (Jellyfin was asked how it
would play the file on your player, without playing it) or *General rules only*. The line names the
device report and its date, the reasons, and whether HDR is kept or drops to SDR. A file judged by
general rules only is not fixed: play it once, or send the app's device report (below).
`playdocarr forecast status` shows whether forecasts are on, what decided it (Settings or `PLAYDOCARR_FORECAST`),
what is asked, what waits and why.

## Your devices
A device is a name you choose ("Living-room TV"), the profile it plays as, and the players (an app
on a box) that belong to it. The server keeps it, so every browser, the command line and an agent
mean the same device. One device is *current*: checks are made for it, and Home and Library say
"for <device>" with its profile after the name. On **Devices → Your devices** you add a device
(a name and a profile, or *Make a device from this player* on a player you confirmed as yours or
on one your media server knows but this service has not seen playing yet — its app's profile is
preselected when the catalogue has one; nothing is kept about such a player until you bind it),
edit its name, profile and players, make another one current, or delete one (two clicks; its
players and past checks stay). A player belongs to one device at most. Only an owner token
changes devices; other tokens see them read-only. After an upgrade, every player you had confirmed
with a profile becomes a device once. A browser that had picked a profile itself hands it over once
as "My device", but only when the server has no device yet; otherwise that browser-only choice is
dropped and the server's current device is used.

## The two questions on Devices
- **Is this yours?** Only your players count. A relative's phone that once played something does
  not change your verdicts.
- **Where does a film open?** Some TV apps hand films to another player app. Then the app's own
  profile describes the wrong decoder, so the doctor uses it only when you answer *in this app*.

## Reading the app's device report
This needs Jellyfin. Jellyfin 12 no longer passes an app's device profile in its session, so Doctor
reads the report the app itself sends. It works with Jellyfin for Android TV 0.19 and later, for a
player you marked as yours whose films open in the app. Each player on **Devices** says whether it
is ready for a forecast and, if not, what is missing.

With Emby or Plex, Doctor does not read an app's device report: **Devices** says so in one line and
shows no *Read this app's device report* button. It learns from what played on each player and
from the profile you choose.
1. On **Devices**, press *Read this app's device report* on the player. The window is open for ten
   minutes; only one can be open at a time.
2. On the device, open the app's settings and press *Report playback capabilities to server*
   (in Jellyfin for Android TV: Settings › Playback › Advanced playback preferences ›
   Troubleshooting).
3. The page shows the device model and app version it found. Press *Yes, use this report* if that
   is your device; otherwise cancel. A report you did not confirm is never used.

If nothing arrives, check that *Allow client log upload* is on in Jellyfin's dashboard (it is by
default). After an app update, read the report again.

The same from a terminal: `playdocarr players` lists the players and their ids,
`playdocarr players capture ID` opens the window or shows what it found, and
`playdocarr players capture ID --confirm "MODEL"` accepts the report.

## Running a fix
The main fix: a Dolby Vision profile 7 file whose enhancement layer is minimal is rewritten as
profile 8.1, which most TVs and streaming boxes play directly. Nothing is lost. The HDR10+ to HDR10
fix and the remux to MKV (below) follow the same steps.
1. On **Library**, analyse the profile 7 files; those that can be fixed without loss are counted in
   the *Fixes* panel.
2. Give the one-time consent (Settings → Fixing) and set the library to *Keep both*
   (Settings → Libraries). Without both, the panel says what is missing.
3. Press *Make a plan for N films without loss* in the panel, or tick films and press *Make a plan
   for these N* in the batch bar. Either way the page proposes a test-first plan for the device
   shown on Library and opens it; without a device it says *Choose the device first* and links to
   **Devices**. The copies are made one at a time inside the work window, while nothing plays (a film you told to run now, or allowed on the consent card, does not wait for the window). Each
   appears next to its original as `<name> - direct play.mkv`, or takes the film's name in a library
   that replaces originals.
4. The plan tests one film of each kind of fix first, unless your device already confirmed that
   kind. After your media server's next library scan, play the test copy on the device and answer
   it (*Testing one film per kind*, under Plans and decisions below): when it played right, the
   rest of its kind follows; when something was wrong, only that kind stops and you are offered to
   undo the copy. Every original stays, next to its copy or, where the copy took its place, hidden
   for undo. The separate *Stop fixes and empty the queue* button still
   stops everything: every queued fix of every plan is cancelled (kept in the list, never deleted)
   and the file being copied is dropped.

A film whose only fix is lossy has *Make a plan for this film…* in its row: the page first shows the
name the copy would get, then *Make the plan* opens a plan where the loss waits for its own yes.
The direct queue (`playdocarr fix`, `POST /fixes`) stays for the command line and scripts; the page always
goes through a plan.

With forecasts on, two checks guard a copy; both only read. A copy whose HDR format your player's
device report does not list is not made, and the page says so. After a copy appears in a later
library check, Jellyfin is asked about it too: if it would play worse than its original, **Activity**
marks it *Copy plays worse* with the reason. A new copy and its original are asked before the rest of
the library (newest fix first, still one question every few seconds), so the mark can come minutes
after that library check rather than after every other file. Nothing is removed because of the mark;
the original is still kept, and the mark offers *Undo this fix* (below).

<img src="screenshots/history.png" width="720" alt="Activity, History: a copy that waits for your check, an SRT file beside a film and an added E-AC-3 track, each with its checks and an Undo button">

**Undoing a fix.** On **Activity → History**, every finished copy has *Undo this fix* while fixes are on.
With `PLAYDOCARR_FIX=off` no undo is offered, and decisions that would undo or hide a copy leave those answers
out: turn fixes on to undo a copy. The page first says, in a
row under the button, what will happen; *Yes, undo this fix* then does it at once — it does not wait
for the work window:
- the copy gets a hidden name in its folder (`.<copy name>.dpd-undone-<job>`), so it is out of the
  library at once;
- an original next to its copy is not touched; one whose place the copy took gets its name back. Once such
  an original was deleted, the fix cannot be undone;
- the hidden copy stays on disk and takes its space until a retention purge (below) deletes it,
  after the library's retention days (14 by default): one you start, or, on a library where you
  agreed to the automatic purge, the service by itself at the first quiet moment after those days.
  The row of an undone fix says from when it may be deleted, and the confirm row says which of the
  two applies to its library.

After your media server's next library scan, the film shows only its original again: a title that
had two versions has one, and a copy that had its own title is gone. Until that scan, Jellyfin may
still list the copy, and playing it fails.

If the undo cannot be done safely, nothing is changed and the row says why and which file you may
remove by hand. If a fix is running on the same library, or the retention purge is reading this
film's copy whole (which can take minutes), the undo is refused until it ends; try again later. One fix
is undone per press; there is no way to undo a whole library at once. A fix's state then reads
*Undone*. From a terminal: `playdocarr fix undo FIX_ID` (the fix ids are in `playdocarr fixes`). An AI agent can
undo one fix at a time too, unless you switch off *An AI agent may undo one fix at a time* in
Settings → Agents & access.

**Removing subtitles.** A fix that wrote an SRT file beside a film made no copy, so its undo is told as
removing subtitles: the button reads *Remove these subtitles*, the confirm row names the subtitle file
(*Remove these subtitles? The subtitle file … is hidden from the library at once*) and says the film is
untouched, and *Yes, remove these subtitles* does it. The file gets the same hidden name and waits for
the same retention purge; it is never deleted at once. Afterwards History, the journal and `playdocarr fixes`
say *Subtitles removed* — never *Copy undone* — and `playdocarr fix undo FIX_ID` prints *subtitles removed*.
The size such a fix keeps on disk is the subtitle file's own (a few kilobytes), never its film's.

<img src="screenshots/cleanup.png" width="720" alt="Settings, Cleanup: the retention purge line, the Delete the eligible copies now button, and the hidden copies with their state: one waiting until its date, one eligible now">

**Deleting undone copies (retention purge).** This is the only way the service deletes a film's file, and
you start it — or the service starts it by itself under the same rules in two cases only: on a
library where you agreed to it in advance (*What happens to the original*, below), and for an
original you asked to delete (*Delete original*) that could not go at once. **Settings → Cleanup** has the *Retention purge*: one line with how many hidden copies
there are, how much space the eligible ones take and when the last run was; below it the list, each
name with its state — *Eligible now*, *Waiting* (with the date it becomes eligible), *Needs you*,
*Never purged* or *Gone* — and the reason. *Delete the eligible copies now* opens a row naming how
many names and how much space; *Yes, delete …* then runs. A run:
- deletes only the hidden names of copies you undid, once the library's retention days have passed
  (0 days: at the first quiet moment); the converted file of an undone replace; an original you
  asked to delete (*Delete original*, below); and a replaced original whose keep time is up and
  which passes every check. Never a visible copy, never a copy still in use;
- deletes only the names in the list you were shown; if the list changed in between, nothing is deleted
  and you are asked to look again;
- waits while something plays on your media server: the block then says so and nothing is deleted; if
  something starts playing during a run, the run stops there and the rest waits;
- deletes at most 20 names per run (run it again for the rest), and stops at the first name that no
  longer holds the copy the service recorded — nothing is deleted there, and the list says *Needs
  you*.

From a terminal: `playdocarr purge` shows the list and ends with the command that deletes exactly that list,
`playdocarr purge run --plan HASH`; `playdocarr purge run --dry-run` shows what a run would delete. An AI agent cannot start a purge. If you set up notifications,
each run sends a short summary (names deleted, space freed, whether it stopped at a conflict).

**What happens to the original.** A fixed copy is a whole second file, so a fixed film takes
**twice its space** while both are kept. You choose once per library what happens to the original:
- **Keep both** — the original and the copy stay side by side. Nothing is ever deleted on its own;
  you can still free the space of one film later with *Delete original*. If something starts playing just
  then, the original waits under a hidden name and goes by itself at the next quiet
  moment: your *Delete original* was the consent for it.
- **Replace the original with the copy** — the copy takes the original's name, and the original is
  kept hidden for undo for as long as you pick: *at once*, *3 days*, *14 days* (or any number of
  days). Choosing this is your consent, given once, that the service deletes it by itself after that
  time, while nothing plays, and only once that kind of fix is confirmed on your device, the fixed
  film itself was seen playing directly there, nothing else links to the original, and nothing about
  the film disagrees; the page shows the date you gave it. Until all of that holds the original stays,
  and *Cleanup* says why (*Originals held by a replace*, below). Under it you choose when:
  - *Films that are not seeding are replaced at once; a film still seeding gets a copy beside it and
    is replaced when seeding ends* (recommended). Delete the copy or the original meanwhile, and that
    film is not replaced.
  - *Replace every film at once; seeding continues from the hidden original.*

  When you pick *Replace*, the page counts how many films that may need a fix are not seeding, how
  many still seed (or have another link), and how many it could not tell. A film that is not seeding
  takes twice its space only while its original is held; one that seeds, until seeding ends and its
  original is deleted, whichever way you choose. From a terminal: `playdocarr settings originals seeding --root PATH`.

**Replacing is off until you choose it.** Every library starts as *report only*. Before *Replace* can be
saved, answer *Does a torrent client seed straight from these files?*: with *Yes* the original must stay, so
only *Keep both* or *Report only* is possible. The library's filesystem must also pass the trial swap
(*Check again* repeats it). On a mergerfs pool turn on *Replace through the pool's disk* first;
without it *Replace* is not accepted, and if you turn it off later, new copies go next to the original. Three fixes never replace: the remux to MKV, the added audio
track and the SRT file always stay beside the original. Replacing is new, so start with one library.

The choice lives in Settings → Libraries; from a terminal, `playdocarr settings originals` shows it and
`playdocarr settings originals set` changes it.

Automatic deletion keeps every rule of a purge you start: it waits while something plays, checks each
file is still the one it recorded right before deleting it, deletes at most 20 names a run, never
touches a film still seeding, and stops at the first file that does not match. Then it asks you on
**Home** under *Needs you* (*The automatic purge stopped at a file it did not expect*) and no
automatic purge runs, on any library, until you have looked at the file and dismissed it. An AI agent can never turn it on or start it.

**Originals held by a replace.** The originals a replace keeps hidden have their own group in
**Settings → Cleanup**, under the hidden copies. One that passes every check is deleted at the next quiet
moment, or by a purge you start. For each film the group shows why the original is kept, what else is missing, and
what you can do about it:
- *Test this kind of fix on its device*: the kind is not confirmed there yet.
- *Play the film on its device*: this fixed film has not been seen playing directly since it took the
  original's place. Let the media server scan the library first, then play the film from the beginning,
  not resumed, for a minute or two. The service notes it by itself and asks you nothing, also for films fixed
  without a test. This needs playback watching, which is on unless `PLAYDOCARR_WATCH_PLAYBACK=off` is set.
- *If the complaint no longer stands, dismiss it*: somebody said *Something was wrong* about this film.
- *Look at the files*: something in the film's folder or its records is not as expected, and the
  service does not decide this one.
- *Nothing to do now*: what is missing comes by itself, such as the keep time or the end of seeding.

An original with none of these passes every check and waits for the next purge; or a question about this
film or this kind of fix is still unanswered (answer it on Home under *Needs you*); or it is kept for good:
the fixed film was replaced or removed before it was ever seen playing, and the service never deletes
that original. The reason beside it says which.

**Dismissing a complaint.** *Something was wrong* stays with the fixed film until you dismiss it, even
when the same kind of fix is later confirmed with another film or on another device. *Dismiss this
complaint* opens a row naming the device and the date; *Yes, dismiss it* closes that one complaint.
It deletes nothing and is not *played right*: it only takes that one reason off the original, and the
others stay. A dismissed complaint is not opened again; if the film plays badly again, report it
again. From a terminal, `playdocarr fixes` shows open complaints with their ids and
`playdocarr fixes dismiss-complaint FIX_ID COMPLAINT_ID` closes one. Only you can do it, never an AI agent.

**Delete original (a film kept as both).** On **Activity → History**, a fixed film whose copy is verified shows
*Delete original (frees X GB)*; its row on **Library** links there, and History also offers *Delete
originals of all fixed films (frees X GB)*. One confirm, which says it cannot be undone. The copy
then takes the original's name and the original is deleted at the next quiet moment. It is not
offered while the film is seeding, while the copy is not verified, while its test on your TV is
unanswered or failed, or while you reported "something was wrong" for that kind of fix — the list
says which. It is also held when the original is no longer the very file recorded when the copy was
verified: it changed, or the library was moved or mounted anew. It is not available on a mergerfs pool,
which cannot swap two files itself. A copy verified by an old version may have
no such record and is held too; to delete its original, undo that copy and fix the film again.
From a terminal: `playdocarr originals` lists them with the token each needs;
`playdocarr originals delete FIX_ID --token TOKEN` or `playdocarr originals delete --all --list TOKEN`. AI agents
never get this action.

**A lossy fix on a library that replaces originals** says so before you approve it: when the
original will be deleted, and that the picture data the fix drops cannot come back.

Before a copy of one file is asked for, the page shows the name the copy will get (a film:
`<folder> - direct play.mkv`; an episode: `<episode's name> - direct play.mkv`; the original keeps
its name), whether Jellyfin will show it with the original as one title, and which of the two it
plays by default. Where Jellyfin's own name cleaning decides, it says *not certain*; the library scan
after the copy settles it. Once a library check lists the copy, **Activity** shows what the scan decided:
one title with the original or a title of its own, and which version plays first. If the forecast
said one title and the scan made two, it says so in plain words.

The same from a terminal: `playdocarr fix preview SOURCE_ID`, `playdocarr fix --report ID`, `playdocarr fixes`,
`playdocarr fix confirm FIX_ID` (a test played right), `playdocarr fix reject FIX_ID` (something was wrong with a
test), `playdocarr fix problem FIX_ID SYMPTOM` (something was wrong with a later copy), `playdocarr fix stop`,
`playdocarr fix undo FIX_ID`.

### When the copy shows as a separate title
Jellyfin shows a film's files as versions of one title when every video in the folder is named like
the folder, alone or followed by ` - ` and a label (from Jellyfin 12, `_` or `.` instead of ` - `
work too). One file named otherwise is enough to split
the folder: the copy then appears as a second title with the same name and poster, and watched
state and resume are kept apart for the two. A common cause is a library manager's default naming
with bracketed tags, for example `Sample Film (2021) [Remux-2160p][DV HDR10].mkv` in the folder
`Sample Film (2021)`. An episode's copy groups only on Jellyfin 12 and later, and only when its name
is the episode's own name followed by ` - `.

When the forecast says the copy will get a title of its own, or is not certain, because of a file's
name, the fix preview, the fix list's note and `playdocarr fix preview` say which file keeps the copy apart
and how a name that groups looks, built from your real folder name:
`Sample Film (2021) - Remux-2160p.mkv`. To rename the files you already have, set the naming format
in your library manager and use its rename action; when Radarr (films) or Sonarr (episodes) is
connected, the advice names its page, Settings → Media Management. **This service never renames a
file** and never changes another app's settings; the advice only reads. After the rename and the
next library scan, the copy joins the original's title.

The advice is not shown when no name is the cause: an episode on a Jellyfin version older than 12
or not known, or a file the media server did not call a film or an episode. Nor is it shown for
Emby or Plex: their grouping rules have not been measured yet.

### HDR10+ to HDR10
Some players refuse HDR10+ but play HDR10, so the media server converts every HDR10+ film for them.
HDR10+ is HDR10 plus scene-by-scene hints for the TV's tone mapping. This fix writes a copy without
those hints, next to the original or, in a library that replaces originals, in its place, and steps 1–4
above apply to it unchanged.

What it does: every picture bit stays as it was, and so do the sound, subtitles, chapters and the
HDR10 static metadata (mastering display and content light level). Only the HDR10+ dynamic metadata
is dropped. The copy is checked like any other, and also for an equal picture, no HDR10+ message
left and the same colour description and static metadata.

What it does not do: it does not change the original's data or the picture, re-encode, or help a player
that refuses HDR10 too, a Dolby Vision file, or a file that is not Matroska, has a variable frame
rate or more than one video track. On a TV that does play HDR10+, the copy loses the scene-by-scene
hints; with *Keep both* the original stays there for it.

The report offers it as *Lossless fix* on a player whose profile refuses HDR10+ and not HDR10. File
analysis then confirms the file really carries HDR10+ before it can be fixed. The fix is on by
default; the server's operator can turn it off with `PLAYDOCARR_HDR10PLUS_FIX=off` (Help on the page and the
operator guide say how). While it is off, **Activity** and `playdocarr fixes` say so and why.

### Another file type (remux to MKV)
Some players play every stream of a file — its video, sound and subtitles — but not its file type:
an MPEG-TS (`.ts`, `.m2ts`), MP4 or AVI file on a device that plays Matroska. The media server then
converts the whole film while you watch, only to change the wrapper. This fix writes a Matroska
(`.mkv`) copy with every stream copied unchanged, next to the original, and steps 1–4 above apply to
it unchanged.

What it does: every video, audio and subtitle stream is carried over bit for bit; only the file type
changes. Before the copy is offered it is checked against the original: each stream's data, the set
of streams, the tracks and their order, the chapters, the duration, the timeline of every stream,
the Dolby Vision and HDR10 records, and decoded pictures at five points. A copy that fails any of
these is thrown away; it is never published.

What it does not do: it does not touch, rename or replace the original — the copy is always kept
beside it, whatever you chose for the library's originals. It does not convert a stream, so it does
not help when the device also refuses the video or the sound: the report then says the file type
alone would not help. It does not write MP4 for a device without Matroska. A file with a stream
Matroska would drop (a data stream) or a subtitle not known to be carried into Matroska by copy (an
MP4's own text subtitles, `mov_text`, which ffmpeg cannot write there, or any subtitle format other
than SRT, plain text, ASS/SSA, WebVTT, DVD, DVB and Blu-ray PGS subtitles), a file without a picture, a file already in Matroska, and any file type other than
MPEG-TS, MP4 and AVI are refused before anything is written.

The report offers it as *Lossless fix* when the file type is the only thing that stops direct play
and your device's profile lists Matroska. When Jellyfin's answer for the file, or a recorded playback
of it under the app version now in use, names another reason besides the file type (the sound, the
video level, the bitrate), the remux would not help and the report lists the file type as report
only; a fix asked for later is refused on the same evidence, with forecasts on or off. A short file analysis (reading only the file's layout)
confirms the file can be remuxed first. The fix is **on by default**; the server's operator can turn
it off with `PLAYDOCARR_REMUX_FIX=off`. While it is off, Settings →
Fixing, **Activity** and `playdocarr fixes` say so and why, and the report lists the file type as a problem
this version only reports (it recommends leaving the file as it is), so nothing offers the remux or
waits for its analysis. When the analysis finds a file cannot be remuxed, the report says why from
then on and asks for no analysis of it again. A report made before this version could remux shows
the file type as report only too; make a new report to find out which files the remux can fix.

### A compatible audio track (E-AC-3)
Some players show a film's picture but cannot play its sound: a DTS or TrueHD track on a device that
plays E-AC-3 (Dolby Digital Plus). The media server then converts the sound — and often the whole
film — while you watch. This fix writes a Matroska copy next to the original with every stream
copied unchanged and **one E-AC-3 track added**, made from the original sound track.

What it does: the new track keeps the original's channel layout (a 7.1 TrueHD track becomes 5.1), its
language and its sample rate (48, 44.1 or 32 kHz; any other rate becomes 48 kHz), at 640 kb/s for
surround, 256 kb/s for stereo, 128 kb/s for mono. It is named "E-AC-3 5.1 (from DTS)" (or TrueHD) and
**becomes the default track**, so the device picks it by itself; the original track stays in the copy,
unchanged, and you can still choose it in the player. Before the copy is offered it is checked against
the original: every original stream bit for bit, the tracks, chapters, duration and timelines, and the
new track's format, start and end; its sound is compared with the original's at five points — as loud
(within 3 dB per channel), in step (within 10 ms) and silent where the original is silent — and
decoded pictures at five points. A film whose sound the check cannot prove is refused.

What it does not do: it does not touch, rename or replace the original, and it removes nothing — the
copy is always kept beside it. It does not write an AC-3 track for a device that plays only AC-3 (the
shipped Emby and Plex profiles keep E-AC-3 as "not known", so there it stays report only). It takes
only a Matroska file whose sound is DTS or TrueHD and whose only problem is that sound; anything else is
refused before anything is written.

Two yeses are needed, because the new track is newly encoded: the fix is on (it is **on by default**;
the operator can turn it off with `PLAYDOCARR_AUDIO_FIX=off`), and you approve the library in **Settings → Libraries** (*Add compatible audio tracks*). That approval covers every film
in the library: no film needs a yes of its own, and on a plan such a film goes the way a lossless one
does, its line saying what it adds. While the fix is off or the library is not approved, the report lists
the sound as a problem this version only reports, and says why. The approval is checked again when a fix
starts: withdraw it, and a film already queued is refused at its turn, while one still waiting on a plan
keeps waiting until you approve the library again.

### SRT subtitles beside the film
Some player apps show styled subtitles (ASS or SSA, common in anime and fan subtitles) only by burning
them into the picture, so turning them on makes the media server convert the whole film while you
watch. A device profile names those formats under `subtitle_burn_in`; a film whose subtitle track shown
by default (the forced one, else the default one) is in one of them gets the finding *The TV shows these
subtitles only by converting the video*. When the film already has an SRT track in the same language,
forced like the styled one or full like it, the advice is to pick that track; otherwise this fix
**writes an SRT file beside the film**, made from the styled track, named like `Film (2020).eng.srt`
(`.forced.srt` for a forced track, `und` when the track has no language). Two tracks without a language
are never taken for the same one, except the SRT this service made itself. Media servers list such a
file as one more subtitle track of the film.

The finding can also come from the media server saying it converted the film for its subtitles. When it
also named the subtitle track that was on during that playback, the finding, the advice and the SRT are
for that track, whatever the film shows by default. A playback from before the film's file last changed
does not count for this: the new file may have other tracks under the same numbers.

**A film that plays directly with one subtitle track and is converted with another.** As a rule, a film
seen both playing directly and being converted by the same app version is *Not known yet*, and nothing is
changed. There is one exception: the report says the film plays directly but not with that subtitle
track, and the fix (or the advice) is offered for that track alone. It holds only when all of this is
true:

- for every conversion by the app version each player last used, the subtitle format is the only reason the media server gave;
- for every one of them, the server named the track that was on, and it is an ASS or SSA track inside the
  film;
- every direct playback by the app version each player last used is known to have had something else on: another track, a
  separate subtitle file, or no subtitles.

One playback that does not fit keeps the whole film *Not known yet*: a conversion that had another reason
too, that was for a picture-subtitle track, or whose track the server did not name, or a direct playback
that does not say which subtitles were on. No playback recorded before the service kept this names its
subtitles, and playing the film again does not replace such a record. It stops counting once the player
app has been updated and the new version has played the film.

**Picking a track.** When the server did not name the track, and the film has several it could have been
(two styled ones and none shown by default, or a styled one beside picture subtitles), the film is only
reported, and the service asks you. Open the film on the **Library** page: beside the finding is the list
*Subtitle track you turn on*, with the styled tracks inside the film, each with its format, language,
*forced* mark, title (when it has one) and number. Pick yours and the fix is offered for that track at
once, or the advice if the film already has a matching SRT; the plan you approve names the track. To
change your mind, pick another one, or *Not known* to clear the pick. Nothing is written by a pick, and
nothing is approved by it.

The pick is for that very file: when the film's file changes (another size, modification time or list of
tracks inside it), the pick is dropped and the next report asks again. A later playback that names its track outranks the pick.
Only the owner picks; agents see the question but cannot answer it. From a terminal: `playdocarr report` lists
the tracks and the command, `playdocarr subtitle pick SOURCE_ID TRACK` picks one, `playdocarr subtitle clear SOURCE_ID`
clears it. While the fix is off, nothing is asked.

**On Plex** neither of these applies: Plex does not say why it converts a film, so the service cannot
tell that the subtitles were the cause. It does not use the track a playback had on, and it never asks
you to pick one. There the SRT is made only from the track the film shows by default, when the device
profile lists that track's format.

An SRT this service made counts only for the track it was made from. When it is there and you turn on
another track of the same language (another translation, say), the film is only reported, because both
files would have the same name. To get the other one, undo the first fix, let your media server scan the
library and make a new report.

What it loses: the subtitles' **styling** — positions, fonts, colours, karaoke effects. The text and the
timing of every line are kept, and the film itself is not touched. Before the file is offered it is
checked line by line against the track: every line that shows words is there, in order, each one
starting and ending within 1 ms of the original line, with the same words. A file whose timeline does
not start at zero is refused, since players do not agree on how to line an external file up with it.
File analysis only finds a track the SRT may be made from; the words are checked when the SRT is made.
A track whose words ffmpeg cannot carry faithfully — comments in braces, hard spaces (`\h`), drawings,
which it would show as text — is refused then: the SRT is deleted and never offered.

What it does not do: it never writes over a subtitle file that is already there — if a file of that
name exists (you may have put it there), the fix is refused and nothing is written. *Remove these
subtitles* hides the SRT file from the library the way an undo hides a copy, and it is cleared for good
after the retention time (see *Removing subtitles* above).

Two yeses are needed, because something is lost: the operator turns the fix on (`PLAYDOCARR_SRT_FIX=on`; it is
**off by default**, because the styling is lost), and you approve each film on its plan —
its line says what it loses. While the fix is off, the report lists the subtitles as a problem this
version only reports, and says why.

## Plans and decisions
An AI agent (or a script with an *agent* token) does not queue fixes itself: it **proposes a plan**
— the files to fix for one of your named devices, tonight or now. The server works out, for each
file, the fix, whether it is lossless or lossy, its size and, for a lossy one, what it loses.
- **Lossless files may start on their own**, but only when all three of your standing rules allow
  it: you gave the lossless consent (Settings → Fixing), the library is set to *Keep both*
  (Settings → Libraries), and the files fit tonight's limit. Otherwise the plan waits for you. A film
  whose fix adds an audio track follows the same rules, in a library you approved for added tracks; in
  any other it waits for that approval.
- **Lossy files never start on their own.** They wait for you — unless you switched on *An AI agent
  may approve lossy fixes* in Settings → Agents & access (off by default).
- **"Now" outside your fix hours** waits for you too: you decide whether it may run outside them.
  Even then it runs only while nothing plays.

Whatever waits for you is a **decision**. Home lists them under *Needs you: N decisions*,
the one waiting longest first, one card each: what kind of decision it is, the plan's device, the
file (or the plan's size), how long it has waited, its usual answer as a button (a first copy shows
both of its answers) and *See it in full →*. With more than 200 open, Home shows the 200 that
waited longest and says so: *Needs you: 200 of N decisions, those waiting longest*. Answering on a
card reads the list again. On a phone
the cards stack one per row with full-width buttons. Only an owner token answers; with a read or
agent token the cards show *Answering it needs an owner token*.

Each decision also has its own page, `#/decisions/<id>`, with the plan behind it (the device, who
proposed it, and every file with its class, size, what it loses and its state) and the answers.
Under each file's fix a small *Instead: …* line says what you could do instead, as the server
decided when the plan was made: leave the file as it is (the media server converts it while you
watch). Advice about a setting, a track or another player is never the alternative to a fix — it is
about a separate problem of the file, which the plan item lists under what still stops direct play.
The filled button is the usual answer:

| Decision | Answers |
|---|---|
| A plan | *Approve the plan*, *Approve the fixes that lose nothing*, *Reject the plan* |
| Lossy fixes | *Approve the lossy fixes*, *Reject the lossy fixes* |
| Run now | *Run it now*, *Wait for my fix hours* |
| Test one film on your device | *It played right*, *Something was wrong* (pick what), *I didn't watch it yet*, *Fix the remaining M anyway, untested* |
| Fix the rest of a kind | *Fix them tonight*, *Fix them now, when the server is idle*, *Later* |
| Something was wrong with a copy | *Test another film of this kind*, *Don't offer this fix for this device*, *Hide this copy*, *Hide every copy of this kind on this device*, *Leave the waiting films unfixed* |
| A copy plays worse | *Undo this fix*, *Keep the copy* |
| A fix failed | *Try again*, *Dismiss* |

For an SRT file beside a film the same answers speak of subtitles: *Remove these subtitles* (for
*Hide this copy* and *Undo this fix*, on the page and in Telegram), *Keep the subtitles* (for *Keep the
copy*, on the page and in Telegram), and *Remove the subtitles of every film of this kind* (for *Hide
every copy of this kind on this device*). That last one is only on the decision's web page, like hiding
every copy: it touches many files, so it has no Telegram button — open the page from the message's link
(when an external address is set) or from Home. Before you answer either one, its confirmation lists the
files it takes out of the library by name — the first ten in name order, then *and N more* — with their
count (and, for copies, their size).

An approval is for the plan as you saw it. If a file changed on disk, or someone answered first,
the page says the plan changed and shows it again; for a file that changed on disk, analyse it again
and propose a new plan (nothing does that by itself). An approval lapses 7 days after your click;
what has not started by then expires. Once a kind's first film has started, the rest of it runs to
the end (you can still stop it). Films waiting for a test, and a test waiting for your answer, never
lapse — answer on day 8 or day 30, nothing is lost.

### Testing one film per kind
A **kind** of fix is what the fix does — for example "the TV needs Dolby Vision profile 8.1" or "the
TV needs HDR10 instead of HDR10+". A new plan does not fix everything at once. For each kind your
device has not confirmed yet, it first fixes **one film** — the most typical of the kind, then the
quickest — and the other films of that kind wait (*Waits for the test of its kind*). On the plan's
page you can pick another film to test (*Test this film instead*) until the test starts. Kinds your
device already confirmed are fixed straight away; a kind you said does not work there is not offered.
If you would rather skip all this, choose *Fix everything without a test* when you make the plan
(`playdocarr plan propose --mode untested`); nothing is then remembered about your device.

1. **You get a message when the copy is ready** — only once your media server has listed it after its
   scan, so you can find it. It names the film, the device and which version to pick, and how many
   films wait. Two minutes and one jump ahead is enough. Until then, Home and Activity say *Waiting
   for your media server to list the copy* and what helps: scan the library in your media server
   (in Jellyfin, Dashboard → Libraries → Scan) or wait for its scheduled scan. From the moment the
   copy is made, every waiting test also offers *Fix the remaining M anyway, untested* (below) — you
   never have to wait for the scan to go on.
2. **Watch it on that device.** The service watches your media server meanwhile and notes what it saw:
   the new copy playing directly, the copy being converted by the server, or the original playing
   instead. It never decides for you — only your answer counts.
3. **Answer on the card.**
   - *It played right* — if the server also saw the copy play directly on that device, your device
     remembers the kind as confirmed (Devices → *Fixes it remembers*) and a new card asks when to fix
     the rest: tonight, now while the server is idle, or later. That click is the approval. If the
     server did not see it play directly — it saw nothing, only the original, or the copy converted —
     nothing is remembered and the card says why in plain words ("Your TV played the original, not the
     new copy, so this doesn't count as a test."). Watch the copy again, or say something was wrong,
     or fix the rest anyway.
   - *Something was wrong* — pick what you saw (no picture, wrong colours, no sound, sound out of
     step, stutter, wouldn't start, couldn't find the copy, the server still converted it). Only that
     kind stops on that device; other kinds go on. A new card suggests what may help, cheapest first
     (a setting, another track, another app), and offers to test another film, to stop offering this
     fix for the device, or to hide this copy or every copy of the kind. Nothing is hidden or deleted
     until you choose it. A copy made outside a plan by an older version names no device; with more
     than one device the service cannot tell whose it is, so *Hide every copy* leaves it and says so
     (when such copies are all there is, it hides nothing and says so); undo each one under Library
     if it was for this device.
   - *I didn't watch it yet* — the test keeps waiting; one reminder comes on the day you pick (three
     days later by default). There is no deadline.
   - *Fix the remaining M anyway, untested* — the waiting films are fixed tonight, or now while the server is idle if you pick that; your device notes the
     kind as *not tested*, so the next plan with it offers a test again. A lossy film among them still
     waits for its own yes on the plan. It is offered on every waiting test, also before the media
     server lists the copy; once used, the test asks nothing more. If the service stops halfway (a
     restart, a crash) after letting the films go, it finishes your answer itself when it starts
     again (or within a minute, if only storing the answer failed) — you do not answer twice, even if
     the films were fixed meanwhile. If the release itself failed (a full disk),
     nothing changed and the test is still there to answer again. The films are never left waiting
     with no question, and never released twice. One narrow case: a stop in the instant while the films
     are being queued leaves the test asking; answering again then settles it, and no film is fixed twice.

When the fix is an SRT file beside the film, there is no new copy to pick: the message comes once your
media server lists that SRT with the film, you open the film itself and turn those subtitles on, and
your *It played right* (the subtitles showed and the video was not converted) is enough on its own. Under
*Something was wrong*, *The subtitles did not show* stands in place of *Couldn't find the copy*. The card
after it offers *Remove these subtitles* and *Remove the subtitles of every film of this kind* in place of
hiding copies (the second only on its web page, never as a Telegram button), and its message carries what was wrong and what may help. The second one counts subtitle
files and gives no GB (what stays on disk is only those files' own size); it includes the film you
tested even when the report was put on your only device because it named none. When no subtitle file of
the kind is left in the library, it says nothing changed, never that subtitles were removed.

A later copy that does not play right — even long after its plan finished — has *Something was
wrong* on **Activity → History**: that kind waits again on that device (queued films go back to waiting), the
device no longer counts it as confirmed, and the same card asks what next. If the copy replaced its
original, that original is also kept until you dismiss the complaint (*Dismissing a complaint*, above);
answering the card does not dismiss it. Devices lists what each
device remembers, per app, with how it was confirmed, the test film and the date; *Clear* forgets one
app's record; the kind then counts from the device's other records, so the next plan tests it again
once none of them says it plays right or does not work. Only you (an owner token) answer any of these; an AI
agent can propose plans but never answers a test, releases films or holds a kind of fix (its
`report_symptom` only files a problem report for you to read).

**Activity → Plans**
lists the latest plans: who proposed each (the token's name and the program it
used), its state (*Waits for a decision*, *Approved*, *Running*, *Done*, *Cancelled*, *Rejected*,
*Expired*), how far it is, what it waits for, and *Cancel this plan* while it is open — its queued
fixes are cancelled and a fix already running finishes.

An agent may undo a fix (unless you switch that off) — at most one per plan and one per 24 hours.

From a terminal: `playdocarr plan list`, `playdocarr plan show ID`, `playdocarr plan approve ID [--lossless-only]`,
`playdocarr plan cancel ID`, `playdocarr decision list`, `playdocarr decision resolve ID ANSWER`.

## Problem with a film
If a film stutters, shows black, has no sound or wrong colours, report it on Devices: pick the
recent viewing, pick what you saw, add a note. A report is kept apart from what the server
observed — a film can be direct-played and still stutter — and never changes a file by itself.

### Before blaming a file: check the player
Many player apps ship with two settings that make a good file look bad. With the app's own
refresh-rate switching off, the TV stays at 60 Hz and a 24 fps film judders, even when the box
itself is set to match the frame rate. With the app's maximum bitrate below a film's peaks (some
apps cap it at 100–120 Mbit/s, under a 4K remux), the server converts the film for its bitrate
alone (away from home, the server's internet streaming limit for a user or for the whole server does
the same). When the server says it converts a file because its bitrate is over a limit, the file gets the
advice *raise the streaming limit*: the app's maximum bitrate, or the server's limit. If nothing else
was found in the file, it needs no fix (a fix request for it is refused). If something else was found,
it stays listed. With forecasts on, a fix that only Jellyfin's answers could confirm waits as advice,
because the server checks nothing else while the bitrate is over the limit: raise the limit and play
the film again, and the next report says. With forecasts off the rules decide, as for any fix. A decoder limit the device itself declares (the
server's "video bitrate not supported") is the device's, not a setting. Turn the app's refresh-rate
switching on, set its maximum bitrate to the highest value or to maximum/auto, and play the film again. When the device's profile names where the app keeps
these settings, the advice for a stutter or a server conversion names that menu path first.

## Sharing what your players did
The device profiles that ship with the service are only as good as the results behind them. If
your players play something the profile says they cannot, or the profile does not know a format
yet, your results can correct it for everyone. Sharing is off by default and the service itself
never sends anything: it prepares a report, shows it to you whole, and you post it yourself.

<img src="screenshots/share.png" width="720" alt="Settings, Share results: the opt-in, what a report holds and never holds, and the report exactly as it would be posted">

**Turning it on.** Answer *Yes* to the question at the end of set-up, or tick it later in
Settings → *Share results* and Save: "Prepare shareable player results and remind me when they
differ from the shipped profile? You review and post each report yourself." Off, nothing is
prepared and nothing changes. On, Home shows a card *Player results to share* when a player did
something that contradicts its shipped profile, or that the profile does not cover, and you have
not seen it yet; reaching *Share results* in Settings marks those results seen. A result that only
agrees with the profile never reminds you.

**What is in it.** One JSON document, versioned (`"schema": 1`), built only from fixed lists of
values — never from text found in your library or on your server:
- this service's version, and the media server's kind and version;
- for each of your own players (confirmed as yours on Devices, films opening in its own app): its
  device profile id from the shipped catalogue, its app from a known list (else `other`) and the
  app's version (numbers only, else `unknown`);
- for each kind of file it met — container, video format and bit depth, HDR kind, Dolby Vision
  profile, audio format — what the media server forecast and its reason codes (`unknown` beside
  playback when the answer is from an older server, app or device report; a kind only forecast,
  never watched, is left out until the server is asked again under its current version), what playback
  showed (direct play, direct stream, transcode, or not watched) and the server's reason codes when it
  was not direct, whether that agrees with the
  shipped profile, contradicts it or is not in it, and for how many files. A playback converted only
  for its subtitles or a streaming limit, or with no reason given, contradicts nothing. Disagreements
  come first.

It never holds a film title, a file name, a folder, an address, a user name, a key or token, or a
device, server, session or library id. Anything the service cannot name from its lists is written
as `unknown` or `other`. Read it before you post it: the screen shows exactly what would be posted.

**Posting it.** In Settings → *Share results*: *Copy* the report, then *Open the report form* — a
GitHub issue form of this project, opened in a new tab. The link carries only the form's name, a
title, and the player's profile id, app and app version; your browser sends no address of this
service with it. Paste the report into the form's report field, add a note if you like, tick the
public-domain dedication and submit. With several players, there is one form link per player.
*Download* saves exactly the text on the screen as a file (`playdocarr share report --out FILE` does the same from the
command line). Downloading saves the report on this computer. Attaching it in GitHub uploads it at
once, even if you close the form without posting, and anyone with the attachment's link can read it.
Pasting is the safer way. A report longer than the form's field (65,536 characters) cannot be
pasted; the screen then says so: attach the downloaded file in the form's *Note* field instead, and
write "attached" in its *Report* field.

**What posting means.**
- You need a GitHub account, and the report is public under that account, like any issue.
- GitHub sees your browser's IP address when you open the form, as with any web page; this
  service opens no connection for sharing.
- Posted reports are dedicated to the public domain (CC0-1.0): anyone may use them. Accepted rows
  are kept in the project's `community-reports/` directory. A device profile changes only after an
  independent confirmation and a reviewed change — one report alone never edits a profile.
- To have a report removed, ask on the project's issue tracker: the maintainer can delete the issue
  and the rows taken from it. Copies others made before then (forks, archives, search engines) may
  persist.

Without the service, or for a player it cannot see, the manual *Device result* issue form is still
there.

## Notifications
Optional, off until you turn them on in Settings → Connections → Notifications. A message says which files will
not play directly (several at once arrive as one digest) and when a file analysis finished or
failed. Messages carry titles only unless you tick *Include file paths*, and never a key or a
token. Tick which events you want; *Send a test* checks a channel at once, and each channel shows
when it last delivered and its last failure.

*Seeding* (ticked by default) matters only in a library that replaces originals film by film. The news is
batched: at most one message an
hour, usually held while fixes run, so a night of fixes mostly gives one message, not one per
film (news older than a day goes out anyway, and a restart may repeat the last message). It tells which copies started waiting for seeding to end, whose seeding ended (the copy
replaced its original, or will when nothing plays) and which no longer wait, with where the copy and
its original are then: usually no file was left moved, but a replace that stopped half-way may have left
the copy under the film's name and the original under another one (its path only with *Include file
paths*; Activity always shows it).
It names films by title and, for each copy that waits, the signal of the latest library check in
words: qBittorrent's answer when it is connected and answers (*qBittorrent says it still seeds*),
otherwise the link count's own (*another link to the file exists*). A torrent name appears
only with *Include file paths*. It links to Home, where a card *Waiting for seeding to end* lists
the same copies and the waits that ended in the last 7 days.

**Telegram**
1. In Telegram, talk to @BotFather, send `/newbot`, and copy the token it gives you.
2. Paste it into *Bot token*, tick *Send to Telegram*, and save. (Or set `PLAYDOCARR_TELEGRAM_TOKEN` in
   the environment; a token saved in the page wins.) The bot asks Telegram for messages itself, so
   no port has to be opened.
3. Press *Make a pairing code*, open the link it shows and press *Start* — or send
   `/start <code>` to your bot. The code works once, for ten minutes.
4. Reload the page: the chat is under *Paired chats*. Only paired private chats get messages or
   answers; *remove* takes a chat off the list.

Only decisions carry buttons (see *Answering from Telegram* below); other messages are text.

**Webhook** — pick the receiver and fill its fields:
- *Generic JSON* — for your own script, Home Assistant or n8n. The body is
  `{"version":1,"id","kind","title","text","link","created_at"}`; with a signing secret it is
  signed in `X-DPD-Signature: sha256=<hex>` (HMAC-SHA256 of the body).
- *Discord* — the channel's webhook address.
- *ntfy* — the server address (for example `https://ntfy.sh`) and a topic. On a public server the
  topic is the password: choose a long random one.
- *Gotify* — the server address, an application token and, optionally, a priority.
- *Apprise API* — the address of a notify endpoint; Apprise reaches most other services.

An optional extra header (name and value) is sent with every request, for a receiver behind an
authenticating proxy. Addresses, secrets, topics and tokens are shown only as *set* or *not set*;
leave a field empty to keep what is saved, or tick *remove*. *Address of this page* (for example
`https://dpd.example.org`) adds a link to each message; without it there is none.

**A decision arrives with its link.** When something starts waiting for you (a plan, lossy fixes,
a run outside your hours, a test to watch, the rest of a kind to fix, something wrong with a copy, a
copy that plays worse, a failed fix), one
message says so — with the file's title, never its path — and links straight to that decision's
page, where you answer it. You get it on every channel that is on, whichever events you ticked, once
per decision. One rare exception on Telegram: when Telegram took the message but its answer never
came back (a timeout), the service cannot ask Telegram whether it arrived, so it sends it once more
— you may then get the same message twice, never three times. Both open the same decision.
A webhook gets it only with *Address of this page* set: without it the link would not open, so no
such message is sent there; the decision still waits on Home. Telegram gets it either way — with
the link when the address is set, without it otherwise. The message for a test is the ready
notice: it is sent only once your media server lists the copy, and names the film, the device and
which version to pick. A test never passes by itself — only your answer counts.

**Answering from Telegram.** In a paired chat a decision's message carries its answers as buttons,
in the same words as its card on Home. A press is your answer, exactly as if you had clicked it in
the page:

| Decision | Buttons |
|---|---|
| A plan | *Approve the plan* · *Reject the plan*; when some fixes lose quality, *Approve the fixes that lose nothing* takes the place of *Approve the plan* |
| Lossy fixes | *Show the loss* — a second message lists each film, what it loses and its size, then *Approve the loss for N films* · *Reject* (a list too long for one message offers only *Reject*: approve those on the page) |
| A run outside your hours | *Run it now* · *Wait for my fix hours* |
| A test to watch | *It played right* · *Something was wrong* (then what you saw, or *Back*) · *I didn't watch it yet* (asks again three days on) |
| The rest of a kind | *Fix them tonight* · *Fix them now, when the server is idle* · *Later* |
| Something wrong with a copy | *Test another film of this kind* · *Don't offer this fix for this device* · *Hide this copy* |
| Something wrong with subtitles beside a film (an SRT file) | *Test another film of this kind* · *Don't offer this fix for this device* · *Remove these subtitles* |
| A copy that plays worse | *Undo this fix* · *Keep the copy* |
| Subtitles beside a film that were not right | *Remove these subtitles* · *Keep the subtitles* |
| A failed fix | *Try again* · *Dismiss* |

After a press one line under the message says what you answered, Telegram shows a short note with
the real state ("Approved", "Scheduled for tonight", "Not done" with the reason), and the buttons go
away. An answer that leaves the question open — *I didn't watch it yet*, *Later*, or *It played
right* before the server saw the copy play directly — keeps them. A few things stay in the page on
purpose:
- *Fix them tonight* and *now* release only the films that lose nothing; films that would lose
  quality still wait for their own yes under the lossy decision.
- Hiding every copy of a kind, removing the subtitles of every film of a kind, dismissing a whole
  kind and a purge that stopped at a conflict have no buttons: each touches many files at once, and
  you should see the list before you answer. Open the decision's page for them.
- An approval is bound to the plan as the message showed it. If the plan changed since, the press
  is refused with "This plan changed — open the page", and its buttons are gone.

Each button works once, only in the chat it was sent to, and for at most seven days (less when the
decision itself expires sooner). If you answered in the page, from the command line, or the server
closed the question, the buttons disappear from the message; a late press says "Already answered in
the page" (or "from Telegram", or "closed by the server") and changes nothing. Turning Telegram off,
changing the bot token or removing a chat cancels every button it had. Each answer pressed in
Telegram is one row in the audit journal (Settings → Agents & access), recorded as you, the owner,
through Telegram, with the chat's number.

## Fixing and libraries
Fixes obey both. File analysis does not wait for the window.

**Fixing** (Settings → Fixing) says when conversions may run and what they must leave free:
- *Window* — server time, default 01:00 to 07:00. It may cross midnight (22:00 to 06:00). On a
  daylight-saving day it keeps its written times, so that night it is an hour shorter or longer.
  The page shows whether the window is open now and when it next opens.
- *Blackout periods* — times the disk belongs to something else (a backup, a parity check). Tick
  the days, or none for every day. A period that crosses midnight belongs to the day it starts on:
  Saturday 23:00 to 01:00 runs into Sunday morning.
- *Limits* — at most 500 GB rewritten per night; free scratch space of 1.75 × the file's size (the
  measured peak), raised to 1.1 × what this server's own fixes of the same kind used at their peak
  once 3 of them have finished, never lowered; 50 GB left free on the library disk.
- *Consent* — tick *Lossless fixes may run without asking me each time* once, and lossless fixes
  will not ask per file. The page records when you gave it; untick to withdraw it. Lossy fixes
  always ask. *An AI agent may approve lossy fixes* is off by default; *An AI agent may undo one
  fix at a time* is on by default (an undo never loses the original, so a wrong one costs a
  re-run). Both are in Settings → Agents & access; no agent tool can read or change any setting.

**Libraries** (Settings → Libraries) has one block per library folder. One control says what the
library does: *What happens to the original of a fixed film* — *Report only* (the default: find
and explain, change nothing), *Keep both* (the fixed copy is added next to the original, also
called *side by side*) or *Replace the original with the copy*. This choice has its own *Save this choice*
button and sets the library's
preset; with *Show advanced* on, the block shows the *Preset in force*, read-only, with each
preset that cannot act and why (a replace preset, for example, where the filesystem refused the trial
swap). Saving the rest of the block never changes
the choice, and saving the choice never changes the rest. Its own line, *Undone and left-over
copies are deleted after* N days (default 14; 0 = no wait), is how long an undone copy stays
before a purge may delete it — one you start in Settings → Cleanup, or by itself where you
allowed it — and the line below it says whether the automatic purge is on. *Add compatible audio
tracks* (off by default) approves this library for the added E-AC-3 track (see *A compatible audio
track* above); it covers every film in the library, so no plan asks again for each. It is yours alone (an agent cannot change
it), it is saved with the block's *Save this library*, and while that fix is off on the server it is
shown greyed out with the reason. From a terminal: `playdocarr settings placement set --root ID
--add-audio-tracks on`. *Replace through the pool's disk* shows only for a library on a mergerfs
pool: with it on, a library that replaces originals does it on the disk that holds the film. The list
beside it says what to know before you turn it on (`--member-disk-replace on` from a terminal). Also per library: the
free space that must remain and the name suffix of a side-by-side copy (default `direct play`);
under *For replacing originals*: keep a replaced original while anything else links it (the automatic
deletion always waits for that, whatever this says).

**While a film is still seeding, its original's data is never changed or deleted.** A torrent shares exact
bytes, so a changed file could not be seeded. A fix made during seeding is a copy next to the original: you
can watch the fixed copy at once, and the film takes **twice its space** until seeding ends. In a
library that replaces originals film by film the copy is then swapped in automatically (after two checks
in a row, at least an hour apart, find the film no longer seeding), and the space is freed once your keep
time is up and every check passes. After a server restart the service may first read both files whole, to be
sure they are the same ones; that can take several minutes and stops while something plays. Seeding has
ended when the torrent is stopped or removed in qBittorrent; the service can ask that only with qBittorrent
connected and for a film that Radarr or Sonarr imported. Without them it goes by the file alone: the copy
waits until your download folder no longer holds the same file, even if the torrent was stopped long ago. If you chose to replace every film at once, the original moves to its hidden name straight
away and goes on seeding from there. While copies wait, Home lists
them and the *Seeding* notification tells you in batches, at most one message an hour (see
*Notifications*).

### Radarr, Sonarr and qBittorrent
Optional, in Settings → Connections; with none set the service works exactly as without them.
Each is tested before it is saved (a refused key or an address that answers as something else
saves nothing and says why), each card shows its last check, and a key or password is never shown
again. Only the owner changes them.

<img src="screenshots/connectors.png" width="720" alt="Settings, Connections: a Radarr connection with its last check ok and the version it reported">

- **Radarr or Sonarr** (one card per instance, several allowed): its address, its API key
  (Settings → General → Security there) and, only if it sees the files under other paths than this
  service, a path map such as `/movies=/library/films`. *Ask to rescan after a fix or an undo* (on
  by default): after a fix, a later replace or an undo, Radarr or Sonarr is asked to rescan that one
  film or series and is read again; if it took the new copy as its file or lost the file, the fix
  shows a warning (and a notification) for you to decide — nothing is done about it by itself.
  Once a copy has taken its original's place, or that was undone, the
  same warning also says when Radarr or Sonarr still describes the old file, with its value beside
  the file's (*dynamic range HDR10Plus there, HDR10 in the file*): open the film or series there and
  use *Refresh & Scan*, or it keeps showing the old file's streams. When only the streams are old
  (the size is right), *Refresh & Scan* may not help: Radarr and Sonarr read a file again only when
  its size changed.
  *Accept the "On Import" webhook* (off by default): the card then shows the address, username and
  password to paste into Radarr or Sonarr → Settings → Connect → Webhook, with *On Import* ticked
  only; the password is shown once, *Make a new password* replaces it. An import only gets the new
  file read sooner: it never starts a fix and never skips your fix hours or the seeding check.
- **qBittorrent** (at most one): its Web UI address and a username and password or an API key
  (qBittorrent 5.2 and later). *Hold while seeding* (on by default). It is only read: Radarr's or
  Sonarr's import record names the torrent a file came from and qBittorrent says whether it still
  seeds; a torrent with a file of the same name and size can only hold an original, never release
  one; without either the links to the file on disk decide, as before. The originals list and the
  plan say which one held a file (*qBittorrent: still seeding as …*, *another link to this file
  exists*). A connection that cannot be read makes the answer *not known*, never *not seeding*.

The service never deletes, moves, renames, monitors or searches anything in Radarr or Sonarr, and
never pauses, deletes, rechecks or moves a torrent.

The same settings from a terminal: `playdocarr settings` shows them all;
`playdocarr settings work set --window 22:00-06:00 --blackout "sat,sun 02:00-04:00"` or
`playdocarr settings originals set --root /library/films --choice keep_both` changes them
(`-h` after `set` lists every flag).

## What is safe
- The doctor never writes to your media server.
- Radarr and Sonarr, when connected, are only ever asked to rescan one film or series after a fix
  or an undo (and only while that switch is on); qBittorrent is only read.
- File analysis only reads files, and only while nothing is playing; starting playback stops it.
- No film's data is ever changed. A fix makes a new copy, only after your one-time lossless consent, only in
  a library you set to *Keep both* or *Replace*, only while nothing plays, and inside the work window
  unless you allowed that film as a test or told its plan to run now. With *Keep
  both* the original stays next to the copy; with *Replace* the copy takes its name and the original is
  hidden beside it. A lossy fix (a Dolby Vision file with a full
  enhancement layer: the copy keeps the base HDR10 picture bit for bit and drops the layer) runs
  only for a film you approve on its plan, each with its own yes (`playdocarr fix --source ID
  --approve-lossy` from the command line); an AI agent can approve one only if you allow it in
  Settings → Agents & access.
- An original is deleted only when you ask for it (*Delete original*) or, in a library where you
  chose *Replace*, when the keep time you picked is up and every check passes (*Originals held by a
  replace*, above). An AI agent can do neither.
- An undo hides the service's own copy under a hidden name, where it stays until a retention purge
  deletes it after the library's retention days. An original next to it stays as it is; one the copy had
  replaced gets its name back.
- The copy appears under its final name only after it was verified against the original
  (frames, duration, timestamps, tracks, Dolby Vision profile, decoded sample pictures). Until
  then it is a hidden `.dpd-partial` file; a stopped or failed fix removes it.
