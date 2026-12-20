# How comparable open-source projects share usage or compatibility results (research for E8)

2026-12-11. Web research for release-plan row E8 (opt-in sharing of device/app/format results) and question G3
(receiver, hosting, privacy wording). Every claim was read on the page cited; "not verified" marks a gap.

| Project | Mechanism | Consent | Payload visible before sending | Hosting | Abuse handling |
|---|---|---|---|---|---|
| Syncthing | HTTPS POST at start and daily to its own server | off; asked once after install; asked again when the report version changes | yes, a Preview link | own server (PostgreSQL, moving to memory + daily archives) | not described |
| Home Assistant analytics | Cloudflare Worker + KV (open source) | opt-in at onboarding, per tier | example JSON in docs; exact payload in the log | free-tier stack (cost not stated) | a UUID against double counting |
| Open Home Foundation Device Database | upload to a staging store | off; opt-in under Labs | field list documented | AWS EU | integrity checks, personal-data scan, published only after ≥10 independent submissions |
| Homebrew | events to InfluxDB | on by default after a notice; opt-out | `HOMEBREW_ANALYTICS_DEBUG=1` prints the request | not stated | not stated |
| Debian popcon | weekly email | installing the package | not verified | Debian infrastructure | not stated; README says submissions cannot be fully anonymous |
| hw-probe | explicit `-upload` per send | per send | not documented | own site, a public URL per probe | not stated; warns redaction can fail |
| shadPS4 compatibility | GitHub issues (~2.4k), one per game per OS | each report is a person's click | fully (the person sees the issue) | free | required fields, labels, blocking |
| ProtonDB | own site; exports published to GitHub under ODbL | per report | yes | own site | not verified |

Media servers: Jellyfin has no usage telemetry (forum moderator); Plex collects playback statistics by default and
after the 2017 backlash restored an opt-out; OSMC users accepted only device, version and country, or an opt-in /
reviewed manual upload. No device-capability telemetry found for Kodi, Emby or the *arr apps (not verified).

GitHub limits for a prefilled issue: `issues/new?title=&body=&template=` can fill issue-form fields; an over-long URL
fails with 414 (no published limit); the suggested route for long bodies is the API or a template. Issue forms are
YAML with `required` validations (public preview). Content-creating API calls: 80 a minute, 500 an hour. The
acceptable-use policy bans automated excessive bulk activity and bulk content in issues.

Patterns that transfer whatever the channel: show the exact payload before sending (Syncthing, Homebrew); ask again
when the payload's schema changes (Syncthing); publish only after N independent reports (OHF); publish the data
openly (ProtonDB under ODbL, linuxhw under CC-BY-4.0; this project's profiles are CC0).

Sources: docs.syncthing.net/users/security.html · pkg.go.dev/github.com/syncthing/syncthing@v1.6.0/lib/ur ·
forum.syncthing.net/t/infrastructure-report-2-usage-reporting/22846 · home-assistant.io/integrations/analytics ·
github.com/home-assistant/analytics.home-assistant.io · openhomefoundation.org/device-database-data-use-statement ·
home-assistant.io/blog/2026/02/02/about-device-database · docs.brew.sh/Analytics · popcon.debian.org/README ·
github.com/linuxhw/hw-probe · forum.jellyfin.org/t-jellyfin-s-privacy-policy · techcrunch.com/?p=1528990 ·
discourse.osmc.tv/t/would-you-allow-osmc-to-gather-your-usage-statistics/77566 ·
github.com/shadps4-compatibility/shadps4-game-compatibility · github.com/bdefore/protondb-data ·
docs.github.com (creating an issue; issue-form syntax; REST rate limits; acceptable-use policies) ·
github.com/orgs/community/discussions/22946
