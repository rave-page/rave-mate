# Peer-link / media redundancy audit - 2026-12-04

Trigger: owner after failed live set 2026-12-03: "multiple redundant systems … settings confusing … multiple
sources in Resolume". Read-only audit of origin/development @ 30075518. Evidence = `file:line` at that sha.
Scope priority (per brief): Spout senders + routes reaching Resolume/OBS > settings > rest. Not covered at
depth: see §7.

## 1. Inventory

Process: D = daemon, M = media child (`rave-mate feature media`, default), K = `rave-mate-keeper.exe`,
E = encoder/decoder child exes. Media child is DEMAND-gated: runs only while a peer is connected (+2 min
linger) or `webcam.enabled` (app.go:1781-1786, 2486-2489).

| Subsystem | Purpose | Owner pkg | Proc | Config | UI | ctl |
|---|---|---|---|---|---|---|
| discovery | mDNS `_ravemate._tcp` find peers | internal/discovery | D | `peers.enabled` | Peers ▸ On the network | `peers` |
| peerlink | Paired, authed peer link (WS 47631-35), channels | internal/peerlink | D | `peers.enabled`, env `RAVE_MATE_PEER_{PORTS,BIND,SEED}` (manager.go:219-256) | Peers ▸ Connections | `pair`, `unpair`, `list-peers` |
| peers | Remembered (SAS-paired) peers, per-plane enc pref | internal/peers (bbolt) | D | bbolt `BucketPeers` | Peers ▸ Remembered | `unpair` |
| peerbridge | now-playing / MIDI mirror over link | internal/peerbridge | D | `peers.enabled` (app.go:1878) | Peers ▸ Connections rows | - |
| eventbus | mesh pub/sub over ChanBus; carries media negotiation | internal/eventbus | D (+M local bus bridged, feat_media.go:30-34) | - | - | - |
| remotectl | RPC over ChanControl (automations/library/fs) | internal/remotectl | D | - | Library remote, etc. | `remote-*` |
| medialink RouteManager | route negotiation, transport (UDP+TCP fallback), Go send pump, Go jitterbuf/recv, governors | internal/medialink | M (also an idle copy constructed in D, app.go:767) | `mediaLink.*` | Peers ▸ Media plane (routes) | `routes`, `media-sources`, `media-perf` |
| native TX | Zig rm_tx sender | medialink native_tx.go + pwcapture | M | none (auto) | route line | - |
| native RX | socket→playout→decode in decoder child | medialink native_rx.go + mediapipe mf_dec_netrx.go | M/E | `mediaLink.recvImpl`, env `RAVE_MATE_NATIVE_RX` | route line | - |
| mediapipe | encode/decode factories: native MF / VAAPI-native vs ffmpeg substitute | internal/mediapipe, mfenc, native/zigenc | M/E | `mediaLink.encoder`, `preferCodec`, `swOnly`, `zigCapture`, `zigDecode`, `zigAffinity`, `devicePolicy`/`encoderDevice` | Settings ▸ Streaming & remote ▸ Media link | `encoder-scan` |
| mediaroute | Spout share scanner (ShareVideo), receive sinks `rave-mate link <name>`, park/claim, VRAM holds | internal/mediaroute | M (idle copy built in D, app.go:870) | `mediaLink.shareVideo`, `rememberedReceives`, `vram*`, `senderKeeper`, `senderMaxHeight` | Peers ▸ Receive video | `route-start/stop/cap`, `frame-shot` |
| rememberingReceives | persists + auto-reactivates receives | internal/app/mediaresume.go | D | `mediaLink.rememberedReceives` | (implicit) | - |
| senderkeeper / zigkeeper | out-of-process SpoutDX destinations surviving restarts | internal/senderkeeper, native/zigkeeper | K (started by D, adopted by M) | `mediaLink.senderKeeper`, env `RAVE_MATE_SENDER_KEEPER` | none | none |
| videoshare (decks) | `RaveMate Deck A..D` card senders | internal/videoshare | D (app.go:597) | `videoShare.enabled`, `renderScale` | Overlays tab ▸ video share | - |
| videoshare SharedSender/FrameSender | in-proc GPU / CPU Spout senders used by receives + webcam | internal/videoshare | M | - | - | - |
| webcam | dshow capture → local `rave-mate cam <dev>` + routable source `webcam` + UVC/PTZ | internal/webcam | M (in-proc module if subprocess=false) | `webcam.*` | Settings card (autostart only) + Peers ▸ Webcam | via bus `media.cam.*` |
| pwcapture | Linux PipeWire nodes → routable sources `pw:<node>` | internal/pwcapture | M | **none** (`pwcapture.Config{}`, feat_media.go:208) | none (ctl only) | `pw-nodes` |
| testcard | diagnostic Spout source `rave-mate testcard` | internal/testcard | D | - | - | `testcard`, `remote-testcard` |
| TC plane + timecode | master election (media.tc) + LTC/MTC/Art-Net out | medialink/timecode.go + internal/timecode | D | `timecode.*` | Settings ▸ Timecode | `tc-*` |
| abletonlink | tempo/phrase to Link (+Resolume REST/OSC) | internal/abletonlink | D | `abletonLink.*` | Settings | `ablelink-*` |
| filexfer | AEAD TCP file transfer 47651-55 | internal/filexfer | D | `fileXfer.*` | Peers ▸ File transfer | - |
| assetsync / libsync / remotecache | peer asset/library replication, remote cue cache | resp. pkgs | D | `peers.remoteCacheMaxMB` | Library / Settings | various |
| accountBridge / bridge | off-LAN reach via rave.page blind relay | internal/bridge | D | `accountBridge.*` | Settings | - |
| crewlink | mocap capture-crew relay via backend | internal/crewlink | D | `crew.*` | Settings | `crew-status` |
| rtspServe | ffmpeg → RTSP for VRChat AVPro | internal/rtspserve | D/worker | `rtspServe.*` | Settings ▸ Integrations | - |
| stream / streamBridge | DJ metadata → rave.page ingest (no video) | internal/stream | D | `streamBridge.*` | Settings | `stream-status` |
| vrslstream | DMX grid video → RTMP/WHIP | internal/vrslstream | D | `vrslStream.*` | Settings | `stream-status` |
| overlayObs / overlayServer / filesink | deck overlay into OBS (ws inputs `RaveMate Deck X`) / browser source / PNG | internal/overlayobs, overlayserver | D / obs child | `overlay*` | Overlays tab, Settings ▸ OBS | - |
| surfacepub | shared-texture frames into the UI shell (not Spout) | internal/surfacepub | worker→shell | - | - | `surface-test` |
| NDI | **none**. medialink is the NDI replacement; no NDI sender/receiver in tree (medialink.go:2,34) | - | - | - | - | - |

`OverlayRaveMateSpout`: zero hits in the whole repo (`grep -rI OverlayRaveMate .`). Not produced by rave-mate;
origin unknown (another app/tool on the receiver PC).

## 2. Spout names rave-mate can publish (receiver PC)

| Name | Code path | Condition |
|---|---|---|
| `rave-mate link <advert Name>` | mediaroute.go:538 (`linkPrefix + desc.Name`); claim at start mediaroute.go:1068 | per active receive; ALSO per remembered receive with known W/H at every media-child start, peer online or not (mediaroute.go:1055-1104), kept for session (reap exemption mediaroute.go:1012-1013) |
| same name, hosted by keeper | mediaroute.go:1285-1296 | `zigDecode` && `senderKeeper` (both default on); survives daemon/child restart until explicit Stop (keepersink.go:78) or keeper idle-exit with 0 senders (zigkeeper main.zig:23) |
| same name, in-process GPU | mediaroute.go:1302-1306 | keeper Ensure failed (incl. ErrBusy → ErrUnavailable, supervisor.go:57-58) |
| same name, in-process CPU frame sender | mediaroute.go:1318 | GPU destination failed and not VRAM-shaped |
| `rave-mate cam <device>` | webcam/manager.go:389, ctl.go:93 | local camera running on THIS PC (best-effort) |
| `RaveMate Deck A..D` | videoshare/videoshare.go:48 | `videoShare.enabled` |
| `rave-mate testcard` | testcard/gen.go:13 | ctl testcard start |

Advert names (what becomes `<advert Name>`) by source kind on the SENDER PC:
- Windows Spout sender `X` → id `spout:X`, name `X` (mediaroute.go:314), only if `shareVideo` (mediaroute.go:272).
- Linux PipeWire node → id `pw:<node.name>`, name = node description, e.g. `Spout2PW (VRChat): VRCSender1`
  (pwcapture/manager.go:160-163, pwcapture.go:52-57, :67). **Not gated by any setting.**
- Webcam → id `webcam` (constant, webcam/manager.go:52), name `Webcam <device>` (manager.go:210). Gated only by
  the camera running, not by `shareVideo`.

**How ONE physical source shows under TWO names in Resolume:**
1. `rave-mate link VRCSender1` vs `rave-mate link Spout2PW (VRChat): VRCSender1`: same VRChat output captured by
   two different source kinds (Windows Spout share vs Linux pwcapture) → different `(peer, sourceID)` → two
   `rememberedReceives` entries → both claimed at every start (mediaroute.go:1064-1101). Nothing ever expires a
   remembered receive whose source is gone; no UI/ctl can remove it (finding F1).
2. Webcam device switch: sourceID stays `webcam`, name changes → `SetRememberedGeometry` renames the remembered
   entry (mediaresume.go:209 → config.go:602-616); old keeper destination `rave-mate link Webcam <old>` is never
   released (only `keeperSink.Destroy` releases, keepersink.go:78; no keeper reconciliation exists - `List()` is
   called only inside supervisor.go:100,145).
3. `rave-mate cam X` vs `rave-mate link Webcam X`: by design on DIFFERENT PCs (cam = sender PC, link = receiver
   PC). Same PC both visible only if the receiver also runs that camera locally. But Peers ▸ Webcam shows the
   remote instance's `Spout sender: rave-mate cam X` on the receiver (render_peers.go:718-720) - a name that does
   not exist on the receiver. Misleads which name to pick in Resolume.
4. Kept-alive/parked: a stopped-but-not-forgotten route keeps its name visible (black/transparent) up to
   `parkTTL` 10 min (mediaroute.go:47) - intended; remembered ones forever (see 1).
5. Keeper vs in-process same name: keeper busy (daemon KeepAlive dial every 1 min, keeperalive.go:14,28) or
   `ErrRecreateSpent` → in-process sender opened under a name the keeper may still hold (mediaroute.go:1298-1306).
   Spout behaviour on a duplicate registration from two processes: **unknown** (not verified; zigkeeper
   `nameListInsert` is idempotent, main.zig:74, so both may share one slot + fight over the `<name>` info map).
6. Two peers advertising the same source name (e.g. two VRChat PCs, both `VRCSender1`) → both map to ONE
   destination name `rave-mate link VRCSender1` (mediaroute.go:538; parked/kSinks keyed by name,
   mediaroute.go:171,185). Not peer-qualified.

## 3. Legacy Go vs native paths (same route)

| Stage | Native | Legacy/fallback | Selected by | Both shipped? |
|---|---|---|---|---|
| Media plane host | media child (M) | in-proc daemon | `mediaLink.subprocess` (config.go:781, default on) + **UI toggle** (settings_medialink.go:65) | yes; D always constructs router/mediaroute/webcam (app.go:767,870,1073) even in child mode, started only if in-proc (app.go:1883-1888). In-proc mode has NO pwcapture (only feat_media.go:208). Two VRAM budgets wired (app.go:753, feat_media.go:132) |
| Capture (sender) | zero-copy shared handle | host readback | `zigCapture`, env `RAVE_MATE_ZIGMEDIA_CAPTURE` (config.go:627-636) | yes |
| Encode | native MF child / VAAPI-native | ffmpeg child (`h264_mf`, nvenc, x264, `*_vaapi`) | negotiation + `encoder` pin; auto fallback (mediapipe.go:55-102) | yes |
| Send pump | Zig rm_tx | Go `runSend` | automatic: only a `NativeTXSource` (Linux pwcapture, capture_pipewire.go:410) on UDP/TCP with per-route keys (router.go:1146,1184,1230) | yes; Windows Spout + webcam = Go pump always |
| Transport | UDP datagrams | TCP | `mediaLink.transport` (`tcp` = TCP only, config.go:815-818) + ctl per-route override (mediaroute.go:479) | yes |
| Receive | native RX in decoder child | Go udpConn + jitterbuf | auto when sink is `NativeRXSink` + UDP + salt + IPv4 (native_rx.go:115-125); off by `recvImpl=go` or env `RAVE_MATE_NATIVE_RX=0` (native_rx.go:101-109). TCP → Go always | yes |
| Decode+publish | native GPU decode into destination | ffmpeg decode + CPU upload | `zigDecode`, env `RAVE_MATE_ZIGMEDIA_DECODE` (config.go:643-652) | yes |
| Destination | keeper (K) | in-proc GPU sender → CPU frame sender | `senderKeeper` (config.go:718-727) + failures (mediaroute.go:1281-1323) | yes |

Six config tri-states + six env overrides choose among these; only `subprocess` is in the UI.

## 4. Findings (ranked by user impact)

**F1 - Remembered receives are immortal and invisible → stale/duplicate senders in Resolume.** HIGH.
Evidence: claim at start for every remembered entry regardless of peer presence (mediaroute.go:1055-1104), exempt
from reaping (mediaroute.go:1012-1013). Only removal path = `StopReceive` of a session that is LIVE in `Receives()`
(mediaresume.go:148-166); UI rows come from `Receives()`+adverts only (render_peers.go:566-596); ctl `route-stop`
same (peerctl.go:688-716). Unpair does not cascade (peerlink/manager.go:863-872; `ForgetReceive` sole caller
mediaresume.go:162). INCIDENT_GPU_HANG_PARSEC_2026-11-13.md:185 already had to tell the user to hand-forget them.
→ MERGE INTO "Receives" list: show remembered-offline receives with Forget; Unpair cascades; drop entries whose
source was not advertised for N days (owner decision on N).

**F2 - Keeper-hosted destinations leak across renames/forgets/restarts.** HIGH.
Evidence: `Release` only from `keeperSink.Destroy` (keepersink.go:78) via explicit stop / in-process reap; no
`List()`-based reconciliation (supervisor.go:100,145 only); rename via SetRememberedGeometry (config.go:602-616)
leaves the old name hosted. Keeper idle-exits only with 0 senders (main.zig:23). → ADD reconciliation: on media
child start, release every keeper `rave-mate link *` not in rememberedReceives ∪ live receives.

**F3 - Same source, two source kinds, two names.** HIGH (the reported `VRCSender1` pair).
Evidence: Spout share `spout:X`/`X` (mediaroute.go:314) vs pwcapture `pw:<node>`/node description
(pwcapture/manager.go:160-163). Different ids → separate remembered receives → separate destinations. → RENAME:
derive the destination name from a normalized source label (pwcapture: strip the `Spout2PW (<app>): ` prefix, i.e.
the Spout sender name it re-exports) and let the user set an explicit output name per receive (target model §5).
Owner decision: whether a pwcapture and a Spout source with the same normalized name may share one destination.

**F4 - "Share Spout senders" toggle does not control what is shared.** HIGH (confusing master switch).
Evidence: `shareVideo` gates only the Spout scanner (mediaroute.go:272-283, sole reader). Webcam source registers
whenever the camera runs (webcam/manager.go:209-212). pwcapture offers every capturable PipeWire node with no
gate at all (feat_media.go:208 `pwcapture.Config{}`; manager.go:15,107 nil = always on). Toggle label/id
`medialink` (render_settings.go:64; en.json:4017) reads like the media-plane master; the real master is
`peers.enabled` (status text en.json "media plane off (enable LAN peers)", render_settings.go:1588-1594).
→ MERGE INTO one per-PC "Share sources" with per-kind switches (Spout / PipeWire / Webcam); RENAME card.

**F5 - Destination name not peer-qualified; collision across peers.** MED-HIGH.
Evidence: mediaroute.go:538, parked/kSinks maps keyed by sender name (mediaroute.go:171,185), claim busy-check by
`Name+Peer` but destination by name only (mediaroute.go:1068-1076). → Qualify on collision
(`rave-mate link <peer nick>: <name>`) or per-receive explicit output name (§5).

**F6 - Keeper busy → same-name in-process sender.** MED (possible duplicate/fighting registration; Spout behaviour
unknown). Evidence: ErrBusy mapped to ErrUnavailable (supervisor.go:57-58); daemon KeepAlive dials the single pipe
every minute (keeperalive.go:14,28; supervisor.go:169-178); fallback opens in-process sender with same name
(mediaroute.go:1298-1306). → Retry on ErrBusy (bounded) and never open an in-process sender while
`keeper.Has(name)`; hold instead.

**F7 - Webcam remote control gated on the LOCAL webcam toggle.** MED (owner: receiver has webcam off while a webcam
ROUTE is active). Evidence: render_peers.go:640-641 hides all instances when local `webcam.enabled` false; hint
string points to "Settings ▸ Media" (en.json:2595) but the section is "Streaming & remote"
(render_settings.go:146). Turning webcam on also keeps the media child resident with no peer (app.go:1785).
→ Show remote instances regardless; gate only the local instance row. Fix string. Show the receiver-side name
(`rave-mate link Webcam X`) next to remote instances instead of their local `rave-mate cam X` (render_peers.go:718-720).

**F8 - Bitrate select lies at default.** MED. Evidence: UI shows `mf.Bitrate()/1000` = 20 when `bitrateKbps` is
0 (settings_medialink.go:61-63; config.go:798-803), but in auto mode 0 means NO ceiling (config.go:825-830).
Picking "20" silently changes behaviour; `bitrateMode` (auto/fixed) has no UI at all. Five overlapping rate knobs:
global `bitrateKbps` (ceiling or target by mode), `bitrateMode`, per-source `maxKbps` (config.go:553;
render_peers.go:581), `linkFracPct` (config.go:405), governor ladder (VRAM, config.go:487-493); fps: global
sender `maxFps` (config.go:407, FPSCap :834-842, also clamps advert mediaroute.go:398-400), per-source `maxFps`
(receiver, rate hint), governor fps step. → Replace global select with "auto (no cap) / cap N Mbps"; drop
`bitrateMode=fixed` from UI forever (config-only); keep per-receive caps as the user-facing caps.

**F9 - Legacy in-proc media plane still user-toggleable + duplicate daemon wiring.** MED (risk, not visible
confusion). Evidence: UI toggle settings_medialink.go:65 → `SetSubprocess` (render_settings.go:2082). CLAUDE.md
names in-proc media the Parsec-killing cautionary tale. Daemon builds router/mediaroute/webcam + VRAM budget even
in child mode (app.go:753,767,870,1073); in-proc mode silently lacks pwcapture. → REMOVE UI toggle (owner
decision); later build the daemon-side plane only when in-proc is selected.

**F10 - Two "balanced" presets + three "max height" knobs.** LOW-MED (naming). `playout` default "balanced"
(config.go:396-398) vs `vramPolicy` default "balanced" (config.go:498-503); `maxHeight` (sender encode downscale,
config.go:408) vs `senderMaxHeight` (receiver destination texture, config.go:529-532) vs governor downscale.
None of playout/vramPolicy/senderMaxHeight has UI; they surface only in logs. → RENAME in logs/ctl
(`playout=balanced` → `jitter=balanced`, `vram=balanced`); keep config-only.

**F11 - Webcam source id constant `webcam`.** LOW-MED. webcam/manager.go:52: one id per PC for any device; device
switch renames the receive (F2 leak). Owner may want the receive to follow "the camera of that PC" (keep) - then
F2's release-on-rename is required. → KEEP id, fix F2.

**F12 - Receive-row de-dup by name, not id.** LOW. render_peers.go:574,589 key `peer+Name`; two sources with one
name on one peer hide each other. → key by `SourceID`.

**F13 - Three renderers of the same peer/media settings.** LOW (maintenance). Fyne legacy
internal/ui/view_peers_media.go, view_settings_medialink.go, view_settings_webcam.go; Go golden
internal/webui/render_peers.go + settings_medialink.go; Zig native/zigui/src/peers.zig. Fyne copy still says
"Share" semantics (view_settings_medialink.go:18-21,63). → Fixes land in webui+zigui; Fyne frozen (retire per
CLAUDE.md).

**F14 - Deck senders cased differently.** LOW. `RaveMate Deck A` (videoshare.go:48) and OBS inputs
`RaveMate Deck ` (overlayobs.go:38) vs `rave-mate link/cam/testcard`. With `shareVideo` on, a deck sender is
re-shared and lands on the other PC as `rave-mate link RaveMate Deck A` next to that PC's own `RaveMate Deck A`.
→ KEEP names (external Resolume/OBS compositions bind to them; renaming breaks sets - owner decision); exclude
own deck senders from Spout share by default.

KEEP (no overlap found): peerbridge / eventbus / remotectl (three channels, distinct semantics: broadcast state,
pub/sub, req/resp); TC plane composed into timecode (`tcSvc.AttachPlane`, app.go:1236); filexfer (own AEAD
stream by design, filexfer doc); accountBridge (off-LAN only). rtspServe can open the same dshow device as webcam
(`rtspServe.source` free-form, config.go:1054-1055) - exclusive-device conflict possible, not verified.

## 5. Target model

One mental model, three nouns:
- **Peers** = who. `peers.enabled` (the ONLY media master switch) + nickname + paired list. Unpair cascades to
  that peer's Receives.
- **Sources** = what each peer offers. Per-PC share policy: `share.spout` (from `shareVideo`), `share.pipewire`
  (NEW gate; default = old `shareVideo` value), `share.webcam` (default on while camera runs), own deck/testcard/
  link/cam senders excluded. Each source has stable id + kind + display label.
- **Receives** = what I take and under which Spout name. ONE store: `mediaLink.receives[]`
  `{peer, sourceId, output, maxKbps, maxFps}` (from `rememberedReceives`; `output` = explicit Spout name,
  default `rave-mate link <normalized label>`, peer-qualified on collision, editable). Listed always (live,
  waiting, held, offline) with Stop/Forget. Keeper, parked map, claim set are caches reconciled against it.

Minimal user settings: Peers on/off · nickname · share switches (3) · per-receive output name + caps ·
"Quality: auto | cap N Mbps" · sender fps cap · Advanced (encode GPU, engine, codec). Everything else config/env
diagnostics, not UI.

Migration (additive, no version bump needed except the rename):
| Old key | New |
|---|---|
| `mediaLink.shareVideo` | `mediaLink.share.spout`; seed `share.pipewire` with same value |
| `mediaLink.rememberedReceives[].name` | `receives[].label`; `output` = `rave-mate link <name>` (keeps existing Resolume bindings) |
| `rememberedReceives[].maxKbps/maxFps/w/h/fps` | same fields on `receives[]` |
| `bitrateKbps` + `bitrateMode` | `bitrateCeilKbps` (0 = auto/no cap); `fixed` kept config-only |
| `subprocess`, `zig*`, `vram*`, `senderKeeper`, `recvImpl`, `transport`, `playout`, `linkFracPct`, `senderMaxHeight`, `cpuDecode*`, `hwPromote*` | unchanged keys, removed from any UI, documented as diagnostics |
| `webcam.enabled` | local camera only; no longer gates remote-camera UI |

## 6. Removal plan (small units, each shippable)

| # | Unit | Verify | Status |
|---|---|---|---|
| U1 | Peers ▸ Receive video lists remembered receives with no live route (state "waiting for <peer>"/"source gone") + Forget button; `ctl route-forget <peer> <source>`; Unpair → ForgetReceive for that peer | unit: rememberingReceives forget w/o session; golden render_peers + zigui peers.zig; ctl round-trip | SAFE NOW |
| U2 | Keeper reconciliation at media-child start + on Forget: `List()` → `Release` `rave-mate link *` ∉ remembered ∪ live | senderkeeper fake test; live: forget a receive, Resolume source list loses it after restart | SAFE NOW |
| U3 | Release old destination when SetRememberedGeometry renames (webcam device switch) | mediaresume test with fake keeper | SAFE NOW |
| U4 | Keeper ErrBusy → bounded retry; never in-process sender while `keeper.Has(name)` (hold) | supervisor test (busy dial); mediaroute test | SAFE NOW |
| U5 | Webcam section: show remote instances when local webcam off; fix `peers.webcamOff` section name (all locales); remote instance shows receiver-side output name | golden + i18n_check; `ctl screenshot-all` | SAFE NOW |
| U6 | Bitrate select: "auto (no cap)" option for 0; label "Bitrate cap" | settings_medialink_test + golden | SAFE NOW |
| U7 | Receive rows keyed by SourceID (F12) | render_peers_test | SAFE NOW |
| U8 | `share.pipewire` gate on pwcapture (`Config.Enabled`), seeded from shareVideo; toggle card renamed "Share sources" with 3 switches | feat_media test; Linux rig `ctl media-sources` with switch off shows no `pw:` | OWNER (changes Linux sender default) |
| U9 | Output name: normalized label + peer-qualified on collision + editable per receive; migration keeps existing names | mediaroute name tests; config migration test | OWNER (Resolume bindings) |
| U10 | Auto-expire remembered receives not advertised for N days | resume test with clock seam | OWNER (N) |
| U11 | Remove "isolated process" UI toggle; build daemon-side media plane only when in-proc selected | app wiring test; `ctl status` child present | OWNER |
| U12 | Exclude own `RaveMate Deck *` from Spout share | mediaroute scan test | OWNER (someone may route decks cross-PC) |
| U13 | Retire Go recv path / ffmpeg decode once native parity soaked (per ZIGMEDIA_DESIGN) | 7-day soak + 2-PC 4K60 | OWNER, later |

Order: U1→U2→U3→U4 first (directly remove the extra Resolume sources), then U5-U7 (UI honesty), then owner items.

## 7. Not covered / unknown

- Spout runtime behaviour when keeper and an in-process sender register the same name (F6) - needs a rig test.
- `OverlayRaveMateSpout` producer - not rave-mate; unknown.
- Zig UI (`peers.zig`) checked only as golden mirror of render_peers.go (CLAUDE.md gate), not line-by-line.
- assetsync / libsync / remotectl / peerfed / crewlink / bridge: one-line inventory only, no overlap analysis.
- Audio routes (medialink KindAudio) not audited.
- No runtime verification (read-only audit; no app run, no ctl against a live rig).
