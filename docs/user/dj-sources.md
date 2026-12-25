# DJ sources & the session hub

rave-mate fuses every enabled source into ONE live "what's playing" state (the Live tab). Each
source is a Settings card; enable only what you run.

## Sources

| Source | How it works | Caveats |
|---|---|---|
| **Traktor Pro 4** | Traktor's broadcast/metadata hits a local HTTP listener (port 8080). One-click controller-mapping manager included. | Needs the Traktor-side mapping active; see the card's setup help |
| **Traktor NML** | Reads collection/history files for metadata + post-set history reconcile | File-based: history lands when Traktor writes it (on close) |
| **Pioneer Pro DJ Link** | Listens on the CDJ/XDJ LAN protocol for live deck state | Same L2 network as the players required |
| **Serato** | Watches the `_Serato_` History sessions | Now-playing granularity = Serato's session writes |
| **VirtualDJ** | NetCtl/OS2L + tracklist file | OS2L advertised via mDNS; VDJ connects automatically |
| **Rekordbox** | DB-poll + memory-read for live now-playing | Memory-read is version-sensitive; DB-poll is the safe default |
| **MIDI-in** | A MIDI source (Denon stock map or custom CC map) drives deck/fader state | Needs a (virtual) MIDI port; use MIDI learn in Keybinds for customs |

## The merger

Sources emit normalized observations; the hub fuses them **per-field by priority + freshness
(TTL)** - e.g. Pro DJ Link fader + Serato track title can coexist. The Session settings page
shows source priorities and lets you reorder them. "Now playing" = the audible deck (playing +
highest fader, stale data ignored after 2 min).

## Feeding things

The unified state feeds: overlays, the now-playing file sink (OBS text source), the recorder,
the rave.page stream publisher, Twitch title variables, and World Sync's now-playing card.

## Push-to-talk with a sustain pedal (OBS)

Any MIDI pedal/pad/key can mute or unmute an OBS source - no VR needed. Example: sustain pedal
on a Komplete Kontrol keyboard (CC 64) as push-to-talk for the mic input in OBS.

1. **Settings → DJ sources → MIDI input**: on.
2. **Settings → Recording → OBS control**: on, obs-websocket host/port/password set (status: connected).
3. **MIDI tab → Controllers → + Add controller**, pick the keyboard's MIDI port (e.g.
   `Komplete Kontrol A61 MIDI`). Status must read "Reading". Windows lets one app read a MIDI
   input at a time: if the port shows "in use", close the app holding it (NI's Komplete Kontrol
   software) or use the ravemidi driver / a loopMIDI THRU (see the card's hint).
4. **MIDI tab → Control rave-mate → Add a mapping**: pick **Push-to-talk (hold = unmuted)**
   under *OBS sources*, then press the pedal once. The mapping lands under the keyboard's profile.
5. On the new row: pick the OBS source (lists OBS's inputs while connected; type a name to use it
   while OBS is closed). Mode **momentary** = held talks; **toggle** = each press flips.
   **Invert** if the pedal works backwards (inverted-polarity pedals send 0 when pressed).
6. Push-to-talk only mutes the source on the first pedal release: mute it once in OBS (or tap
   the pedal) before going live.

Also available: **Push-to-mute** (held = muted), **Mute source**, **Unmute source**. Every edge
sends an explicit mute state to OBS (never a toggle), so a missed message can't flip the mic the
wrong way; a mute that can't reach OBS (closed / reconnecting) is applied as soon as OBS
reconnects; a missed unmute is dropped, never applied late. Mappings follow the card's "MIDI mappings active" toggle and the device's pause button;
pausing or deleting a mapping while the pedal is held re-mutes within a second, and quitting
rave-mate (or turning OBS off in rave-mate) re-mutes a held push-to-talk source. If rave-mate
crashes mid-hold the source stays as it was.
