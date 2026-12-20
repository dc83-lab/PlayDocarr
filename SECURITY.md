# Security policy

## Reporting a problem privately
Please do not open a public issue for a security problem. Use GitHub's private reporting
instead: the repository's **Security** tab → **Report a vulnerability**. Only the maintainers
see the report. Say which version (`playdocarr version`, or the image tag), how the service was run
(container or binary, listening on loopback or beyond, behind a reverse proxy or not) and the
steps that show the problem. Leave out your media-server key, tokens and setup codes; a
reproduction on a test install is best.

This is a small volunteer project; we aim to answer within a week. A confirmed problem is fixed in a release, and the release notes
credit you unless you ask not to be named. Please give us 90 days, or until the fix is released,
before you publish details.

## What is in scope
- **Library safety**: any way to make the service overwrite, delete, truncate or rename over a
  library file it should not touch — the no-overwrite rule in
  [CONTRIBUTING.md](CONTRIBUTING.md#what-a-change-must-keep) — or to turn on replacing originals in
  a release where it is switched off.
- **Access**: getting past the sign-in, the one-time setup code, a token's role (owner, agent,
  read) or the sign-in rate limit; a request from another web site that changes something
  (cross-site writes, CSRF, DNS rebinding of the loopback owner).
- **Agents**: an agent token reaching anything beyond its eleven tools, seeing a file path, or
  approving what only a person may approve.
- **Secrets**: the media-server key, a token, the Telegram token or a webhook secret appearing in
  an API answer, a log, an error or a notification.
- **Paths**: reading or writing outside the configured library roots, the data folder and the
  scratch folder; a crafted media server answer or file name that makes the service do so.
- **Commands**: a recipe, profile, file name or media-server answer that changes the arguments
  given to ffmpeg, mkvmerge, dovi_tool or hdr10plus_tool beyond what the code allows.

## Out of scope
- Problems in FFmpeg, MKVToolNix, dovi_tool, hdr10plus_tool, Debian packages or Go itself:
  report them upstream. Tell us too if the image needs a newer version.
- What an owner can do by design: an owner token changes every setting and may start a
  retention purge.
- Running the service reachable from the internet without TLS: put it behind a reverse proxy
  with HTTPS (see the [operator guide](docs/operator-guide.md#security)).
- The data folder's contents for someone who already has access to it: it holds the media-server
  key unencrypted, and the operator guide says to protect it like a secret.

## Supported versions
Only the latest release gets security fixes.
