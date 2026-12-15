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
  async send (NV12, Rec.709 colour metadata so UHD is not read as Rec.2020). Timer paced (high-res
  waitable timer). Bounded: 8 senders, 2 staging frames each; newest-wins (no queue).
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

## Commands
```
# standalone
rave-mate-ndi.exe --send "rave-mate link Webcam HD Pro Webcam C920@15" [--seconds N]
rave-mate-ndi.exe --test-sender "ndi test" 3840x2160@60 120     # synthetic Spout source
rave-mate-ndi.exe --recv-check "ndi test" 300                   # NDI receive + pixel probes
# app
rave-mate ctl route-ndi <peer> <source> on
rave-mate ctl ndi on | off | fps <1..240|auto> | status
```

## Measured (2026-12-15, set PC, NDI runtime 6.3.2.0)
- Pixel check 720p60 test sender: 60.19 fps, 0 strip repeats, quadrant colours exact
  (TL 255,1,1 / TR 0,255,2 / BL 1,0,255 / BR 255,255,255 / C 129,128,129).
- Live webcam route 720p15, 125 s: 15.0 fps, skipped 0, CPU 10.6 % of one core, private bytes
  141.5->142 MB, threads 88->86, VRAM 14.6->14.6 MB; decode route dropped 0 / ringDrops 0.
- 4K60 test sender: 59.9-61 fps, skipped 0, CPU 60 % of one core (SpeedHQ), private bytes
  308.5->309.9 MB, VRAM 53.3 MB flat; recv 60.04/60.20 fps, 0 repeats, Rec.709 meta honoured.

## Open
- Timer pacing vs source clock: 0 dup/drop over 240-300 frame windows; long-run beat not measured.
  Optional dec.zig publish event (frame-exact pacing) not built.
- decMtxTimeouts not in log/ctl output; contention inferred from skipped_mutex 0 + dropped 0.
- Real VR 4K source, Arena path, live app ctl path not exercised (installed app not redeployed).
- No UI toggle: route panel is still Go-rendered (no Zig side); ctl only.
