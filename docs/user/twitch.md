# Twitch

## Sign-in

Settings → Twitch → Sign in: a device code opens twitch.tv/activate - no password typed into
rave-mate, no client secret. Tokens are sealed at rest. Scopes: title control, chat read/write,
follows, subs, bits, moderation.

## Twitch tab

- **Chat**: live chat with send box.
- **Alerts**: follows / subs / cheers stream in over one EventSub socket; alerts also publish
  on the internal event bus - VR overlays and paired instances render them.
- **Title presets** can fill in Setcue bookings, your own saved values and an optional category.
- **Moderation**: timeout/ban + message delete from the chat list.

## Stream titles

1. For booking titles, enable [Setcue export](recording-and-tracklists.md#booking-names-from-setcue)
   locally or on a paired PC. Leave Rave-Mate running on both PCs for Peer Link.
2. In **Twitch → Stream title → Title preset** or **Settings → Twitch**, add a preset such as
   `{genre} at {event} | {start}–{end} {zone}`. Enter a default for `{genre}` and save.
   The picker previews the active slot or the next one, even offline. Selecting a preset
   only previews it. **Review & apply…** lets you change values for a single manual update.
3. For automatic updates, enable Twitch and sign in locally on the PC handling titles.
   Check the preview and turn on **Use this preset automatically when live**. This publishes
   the rendered title and optional category to your Twitch channel. Leave private details
   out of templates and booking names. No Discord, OBS, recording or open chat window is required.

| Variables | Value |
| --- | --- |
| `{event}`, `{title}`, `{booking}` | Setcue event title |
| `{date}`, `{start}`, `{time}`, `{end}`, `{zone}` | Local slot date, start (`time` is an alias), end and start-zone abbreviation on this PC |
| `{date_utc}`, `{start_utc}`, `{time_utc}`, `{end_utc}` | UTC date and times |
| `{status}`, `{source}` | `accepted` or `listed`, and `local` or `peer` |
| Other names such as `{genre}` and `{club}` | Values you supply in the preset |

Dates use YYYY-MM-DD and times use a 24-hour clock. A slot without an end matches
for four hours. Omit `{end}` for such slots. Missing variables, blank titles, braces
left in the result and titles over [140 characters](https://dev.twitch.tv/docs/api/reference/channels)
block publication.

Automatic titles default to off and are tied to the local Twitch account. Rave-Mate
checks live status about every 15 seconds and allows one poll for paired PCs to agree
which one handles the stream. Enable it on one PC if your machines may lose contact.
A preset without booking fields applies once per stream, including when you start
Rave-Mate mid-stream. Booking fields wait for an active slot and update once per slot.
Manual title changes then stick until the next slot or stream. Rave-Mate remembers
the latest stream ID and slot start locally across restarts. Editing or deleting the
active preset turns automation off. To change accounts, sign in and enable it again
for the new channel.

## Speech-to-text → chat

Local Whisper dictation (nothing leaves your machine until you send): push a keybind (desktop
or VR controller), speak, preview, send to chat - or auto-submit on silence. Configure model +
device in Settings → STT; drive it via Keybinds.

## Multi-PC

The instance holding the Twitch connection serves chat/alerts to paired instances - your VR PC
shows chat in-headset while the stream PC owns the connection (see multi-pc.md).

## Caveats

- Device-code sign-in expires after ~15 min - restart it if you waited too long.
- STT needs a Whisper model download on first use (size selectable).
