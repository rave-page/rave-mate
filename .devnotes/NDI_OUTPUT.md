# NDI output (receiving side) - design + status 2026-12-15

NDI® is a registered trademark of Vizrt NDI AB.

## What
Received link route destinations (`rave-mate link <dest>`, keeper-hosted Spout senders) republished
as NDI sources of the SAME name, on the receiving PC, after the peer link. Spout sender stays (it is
the source). No peer-link wire change. Default off.

**LAN exposure:** a published NDI source is discoverable by every NDI receiver on the LAN (mDNS /
discovery server). It carries video only while a receiver is connected; with 0 connections the
child sends nothing and releases its frame buffers (idle). Observed on the set PC: some LAN receiver
(OBS NDI plugin or another tool) auto-connects to new sources, so connections often stays >= 1.

## Pieces
- `native/zigndi` -> `rave-mate-ndi.exe` (Zig, Windows). Per sender thread: Spout registry lookup ->
  open shared BGRA texture on its adapter -> D3D11 VideoProcessor BGRA->NV12 (BT.709 limited) under
  the Spout access mutex (4 ms acquire, skip on timeout) -> 2 ping-pong staging textures -> NDI
  async send (NV12, Rec.709 colour metadata so UHD is not read as Rec.2020). Bounded: 8 senders, 2
  staging frames each; newest-wins (no queue). Pacing per sender, see Frame event.
- NDI runtime: user install only, loaded by absolute path from `%NDI_RUNTIME_DIR_V6%` (V5 fallback).
  Nothing from the SDK vendored; ABI structs hand-declared + size/offset asserted (`ndi.zig`).
- `internal/ndiout`: supervisor (no child when nothing wanted; declarative `set` on change; capped
  backoff 1 s..60 s on crash; exit 3 runtime missing / 4 init fail / missing exe = parked, no restart
  until selection changes). `[ndi]` log: per-sender stats every 10 s, sender open/close/errors.
- Supervised in the media featurehost child (`feat_media.go`, event `ndiOut`, `mediaInit.NDI` on
  respawn, status in `mediaTelemetry.NDI`). Daemon `ndiPlane` (app/ndi.go) pushes the set (2 s tick
  + immediate kick on ctl change). Needs the media child; in-proc media plane = n/a.
- Config: `features.mediaLink.ndiOutput {v, enabled, fps}` (fps 0 = per route: route fps cap, else
  source fps, else 60) + per route `rememberedReceives[].ndi`.
- Exe locate: `RAVE_MATE_NDI_EXE` > embedded (tag `encembed`, staged to
  `%LOCALAPPDATA%\rave-mate\proc\rave-mate-ndi-<hash>.exe`) > install-dir sidecar > dev
  `native/zigndi/zig-out/bin`. Shipped via build-zig.sh/.ps1, nightly/release CI, NSIS `NDI_EXE`.

## Frame event (pacing, 2026-12-15)
- Writer: zigenc decode child (`dec.zig`) creates `<sender>_RaveMateFrame` at dest open (CreateEventW,
  auto-reset, non-signalled, session namespace; ERROR_ALREADY_EXISTS = same object) and `SetEvent`s it
  once per frame published (after VideoProcessorBlt + Flush + mutex release, both HW and SW decode).
  Closed with the session. Name: `d3d.frameEventName` (native/zigd3d, shared): plain when the sender
  name is printable ASCII without `\` and < 226 bytes, else `RaveMateFrame_<fnv1a64 hex>`.
- Reader (`rave-mate-ndi`), per sender:
  - **event** mode (event opens with SYNCHRONIZE): wait <= 250 ms; per signal settle 2 ms (Flush only
    submits the writer's Blt; legacy shared handle has no cross-device fence - without the settle
    10-25 % of frames read stale = dup+skip pairs, measured) then convert + send ONE frame. Auto-reset
    = newest-wins. No signal 1 s = **stalled**: NDI flushed (NULL), staging unmapped, texture kept,
    state `stalled`, ~0 CPU; first signal resumes.
  - **timer** mode (no event: ffmpeg/CPU decode, test sender without `--event`, older enc): fixed rate
    `fps` as before.
  - Event re-probed every 1 s in timer mode / while stalled and on every sender reopen (handle closed
    first: a held handle would keep a dead writer's object alive). Switch logged `[ndi] NDI sender mode`.
- NDI frame rate metadata: event mode = route nominal fps (`src_fps`, the source advert) when the
  measured signal rate agrees within 15 %, else nearest standard rate within 3 % (24..240, x/1001),
  else measured/1000; measured over the first >= 1 s, re-derived every 5 s, kept across a stall;
  provisional before that: nominal, else mean interval. The fps cap is never declared in event mode.
  Timer mode: `fps` = fixed, else min(source advert, route cap), else 60 (unchanged; the daemon has a
  measured route WireFPS but feeding a fluctuating value would restart the sender - not wired).
- Control: `{"name","fps","src_fps"}`; `src_fps` updates in place (no sender restart). Stats add
  `mode` + `declared_fps`; surfaced in `ctl ndi status` and the `[ndi] sender stats` log.

## Commands
```
# standalone
rave-mate-ndi.exe --send "rave-mate link Webcam HD Pro Webcam C920@15" [--seconds N]
rave-mate-ndi.exe --test-sender "ndi test" 3840x2160@60 120 [--event] [--pause A:B]
                  # synthetic Spout source; --event = writer protocol above; --pause = no write/signal
                  # from second A for B s (stalled source). Rows 13/16..14/16 carry a 16-bit counter.
rave-mate-ndi.exe --recv-check "ndi test" 300   # NDI receive + pixel probes; seq_dups/seq_dropped
                                                # from the counter (exact duplicates AND drops)
# app
rave-mate ctl route-ndi <peer> <source> on
rave-mate ctl ndi on | off | fps <1..240|auto> | status
```

`<peer>` = full node id, id prefix or the name of a SAS-paired peer: stored nickname, else (stored
"") the nickname its authenticated trusted connection reports; never a discovered/unpaired advert.
Case-insensitive; exact id wins, an id-prefix hit on one peer + a name hit on another is ambiguous.
Name ties narrow to the peers owning a matching remembered `<source>` (non-superseded first); still
ambiguous = error listing id prefix + name + state. A hit superseded by a paired successor resolves
to the successor's entry for the same source (none there = error); `route-forget` does not follow.

## UI (2026-12-15)
- Peers tab › Receive video: every active receive gets an NDI line under its cap selects: state
  text + `.rp-chip` NDI control (`--active` + `aria-pressed=true` when selected). Act
  `media-ndi:<peer>/<source>` -> `rememberingReceives.SetReceiveNDI` (save + ndiPlane.Kick).
  Go `peerNDISt` (render_peers.go) == Zig `RecvNdi` (peers.zig), wire field 7 `PeerNDI` (golden +
  three-way wire tests).
- State text: NDI output off / on but global switch off / runtime not installed / error / starting /
  waiting / `NDI live · {fps} fps · receivers {n}` / stalled. Source: media child `NDIStatus()` via
  `rememberingReceives.ndiStatus`, sender matched by Spout sender name.
- Settings › Media link, receiver group: switch `set:ml-ndi` (NDIOutput.Enabled, through the
  receive control = saved + kicked) + note with the trademark line.
- Reachable: mouse, keyboard (native button), `ctl click` on the data-act.
- Not visually verified: installed app not redeployed, no screenshot.

## Measured (2026-12-15, set PC, NDI runtime 6.3.2.0)
- Pixel check 720p60 test sender: 60.19 fps, 0 strip repeats, quadrant colours exact
  (TL 255,1,1 / TR 0,255,2 / BL 1,0,255 / BR 255,255,255 / C 129,128,129).
- Live webcam route 720p15, 125 s: 15.0 fps, skipped 0, CPU 10.6 % of one core, private bytes
  141.5->142 MB, threads 88->86, VRAM 14.6->14.6 MB; decode route dropped 0 / ringDrops 0.
- 4K60 test sender: 59.9-61 fps, skipped 0, CPU 60 % of one core (SpeedHQ), private bytes
  308.5->309.9 MB, VRAM 53.3 MB flat; recv 60.04/60.20 fps, 0 repeats, Rec.709 meta honoured.

## Measured frame event (2026-12-15, set PC, same runtime; counter-checked)
- 720p15 `--event`, child cap 30: child 15.0 fps (event, declared 15), recv 300: 0 dup / 0 dropped.
  Same in timer mode (no `--event`): 30.0 fps, 150/300 duplicates (the old defect, kept as fallback).
- 1080p60 and 4K60 `--event`: 60.0 fps, recv 600: 0 dup / 0 dropped each.
- 4K60 stall (`--pause 10:10`): sent frozen at 409, state stalled, child CPU 0.0 % of a core (live
  45-85 %), resumed on the first signal (counter continuous across the pause); recv 1200: 1 dup, 0
  dropped.
- Mode switch: timer -> event when the writer appears later; event -> timer when a non-signalling
  writer replaces it (sender reopen).
- Not measured: the real decode child -> NDI chain (installed app not redeployed).

## Open
- Timer mode (fallback writers) still beats against the source clock.
- decMtxTimeouts not in log/ctl output; contention inferred from skipped_mutex 0 + dropped 0.
- Real VR 4K source, Arena path, live app ctl path not exercised (installed app not redeployed).
