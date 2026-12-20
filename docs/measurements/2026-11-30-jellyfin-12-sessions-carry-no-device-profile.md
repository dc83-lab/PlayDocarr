# Measurement: Jellyfin 12.4 sessions carry no device profile

Date: 2026-11-30 · Evidence: measured on one server (Jellyfin 12.4.0), read-only `GET /Sessions`
with an admin API key, and the doctor's own store on a test instance that had watched playback for
two days.

What was asked: the onboarding decision (`docs/decisions/2026-11-21-onboarding.md`, rule 6) takes a
player's device profile from its live session (`SessionInfo.Capabilities.DeviceProfile`), stores it,
and later sends it back in `POST /Items/{id}/PlaybackInfo` to forecast direct play. Does a session
carry that profile?

| Client (version) | Keys in `Capabilities` | `DeviceProfile` |
|---|---|---|
| Jellyfin for Android TV (0.20.1) | PlayableMediaTypes, SupportedCommands, SupportsMediaControl, SupportsPersistentIdentifier | absent |
| JellyWatch TV (1.0) | same four | absent |
| a web dashboard client (12.4.0) | same four | absent |

The doctor's store on the test instance: 36 observed playbacks from four clients (Jellyfin for
Android TV, JellyWatch TV, Moonfin for Android TV, Streamyfin), **0 captured client profiles**.

Conclusion: on Jellyfin 12.4 the session-capture route of rule 6 yields nothing for any client
seen. The forecast primitive (`internal/jellyfin/forecast.go`) is sound but has no profile to send,
and the Players screen's "the app has not reported its device profile yet; it does when it next
connects" is false on this server version. A profile has to come from somewhere else; that is a new
decision (amendment to the onboarding record).

Why (read in the source the same day): the server never dropped the field —
`ClientCapabilities.DeviceProfile` is still there in 10.10.0 through 12.4, and
`POST /Sessions/Capabilities/Full` still accepts it. The clients stopped sending it there and send
their profile in the body of each `PlaybackInfo` request instead (jellyfin-androidtv posts the
query-parameter `POST /Sessions/Capabilities`; jellyfin-web sends four fields). When a
`PlaybackInfo` arrives without a profile, the server falls back to the session's stored one
(`MediaInfoController`), so a forecast sent without a profile must be read as "profile unknown",
never as direct play.

Not measured: Jellyfin 10.x servers; whether any other client still sends a profile in its
capabilities.
