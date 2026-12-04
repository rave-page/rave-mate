# Stale remembered receives - 2026-12-03 live-set incident (fix 2026-12-04)

Branch `fix/route-stale-receives` (base origin/development 30075518). Rig: receiver "lil-biatch"
(Windows, republishes Spout `rave-mate link <name>` for Resolume), sender "sus" (Linux; reinstalled
2026-11-11: old node `f949…` dead, now `cze9…` at the same 192.168.120.3).

## Root causes (file:line = base 30075518)

| # | Defect | Root cause |
|---|---|---|
| 3 | Explicit stop == forget | `internal/app/mediaresume.go:162` StopReceive called `ForgetReceive` (log `:166`); `mediaroute.go:671-696` StopReceive destroyed the sender. Next start: entry gone -> no auto-reactivate, no claim (`mediaroute.go:1064`) -> Resolume clip black. |
| 1 | Zombie sender | `mediaroute.go:1055-1104` claimRemembered claims EVERY remembered entry with geometry at child start (log `:1102`); nothing ever ages an entry (`config.go:541` had no lastSeen). Dead `f949` entry -> permanent blank `rave-mate link VRCSender1`. |
| 2 | Endless redial | `peerlink/manager.go:627-659` redialDue re-dials every trusted remembered peer forever (cap 30 s); `handshake.go:91` uses expectPeerID only for the enc pref - never enforced. The re-dial to 192.168.120.3 completed a handshake with `cze9` and `manager.go:437-443` REPLACED cze9's live link (`old.link.Close()`) -> media plane rekeyed on every re-dial. |
| 1b | Second sender on rename | `mediaroute.go:538` sender = `linkPrefix + desc.Name` (advert name); `config.go:613` remembered Name follows the advert. A peer-side rename opens a 2nd destination. (Not the 12-03 cause - that was the identity change - but the same symptom class.) |
| 4 | Dead source accepted | `webcam/manager.go:210` registers "webcam" once at camera start and never withdraws it while the capture restarts (`capture.go:145-176`, `v4l2Path` "not connected" at `:182`); `openTap` (`:274`) only checks `running`; `medialink/router.go:811-899` onOffer accepts any registered source. Receiver: `router.go:957-960` logged a refusal and dropped the reason; mediaroute had no frame-progress signal -> `published:0` looked healthy. |
| 5 | Offer loop every 9 s | `app/mediaresume.go:248` provisional backoff + `mediaroute.go:126` establish grace 8 s; the backoff was reset by `mediaresume.go:256-279` resetOnReconnect on any peer down->up and by `noteLive` on a "live" route without frames. Refusals (`encoders not ready…`) were never seen by the resume layer. Most likely driver of the steady 9 s: defect 2 (each f949 re-dial replaced cze9's link -> rekey kills the in-flight offer + down->up blip resets backoff -> re-offer at grace 8 s + 1 s tick). UNVERIFIED on the rig - consistent with the logs, not reproduced. |
| 6 | "implausibly low auto target" | NOT a plumbing bug: inputs were known (1280x720@30). `adaptbudget.go:88` bpp 0.110 @720p x `:107` HEVC 0.63 x 921600 x 30 = 1916 kbps = the model. `adaptbudget.go:348` asserted an absolute `< 2000`, which every 720p30 HEVC/AV1 route trips. |

## Fixes (commits)

| Commit | Defect |
|---|---|
| 517f74e6 | 3 stop != forget |
| edc92241 | 1 + 2 succession / lastSeen / no blank destination / redial |
| 1eea31de | 1b stable destination alias |
| 4866ae19 | 4 dead source refused, no-signal reported |
| f3f15024 | 5 state machine + bounded backoff |
| 0de3ca57 | 6 input-aware budget check |

## Remembered-receive state machine (`app/mediaresume.go` step, one state per entry)

Evaluated every 1 s tick, first match wins:

1. `paused` - explicit stop. Never offered; destination kept (claimed, no TTL). Exit: explicit start / `route-resume`; `route-forget` removes.
2. `superseded` - SupersededBy set and peer down. Never offered, destination released once. Exit: old id seen again (clears).
3. occupied receive: `offering` (offer in flight, not refused, < 8 s) / `no signal: 0 frames for Ns` (live, no frame progress >= 10 s) / `live`.
4. a refused / unanswered offer arms the refusal backoff (5, 10, 20, 40, 60 s cap), reason logged once per distinct reason.
5. `waiting for peer` (link down; reason "not seen since <date>" when stale) / `peer up, no source` - wait, no backoff step burned.
6. `source unavailable: <reason>` - advertised with Unavailable; not offered (sender would refuse).
7. backoff pending: `offer refused: <reason>` or `backing off`.
8. offer -> `held` (VRAM, 2 s recheck) / `backing off` (sync error) / `offering`.

Backoff: normal 1 s .. 30 s; after a refusal the cap is 60 s until a stable route. Reset only after
5 s live WITH frames; peer reconnect resets at most once per 30 s, never on first observation.
`auto-reactivated` logs attempts 1, 2, 4, 8 … only.

Identity succession (`peerlink`): an outbound dial expecting node X that gets a hello from Y aborts
before auth (`PeerMismatchError`) - the far side never registers a link. old->new is recorded ONLY when
Y is trusted AND holds an authenticated connected link from the same host (the hello claim itself is
unverified and grants nothing). While Y is connected X is not re-dialed. X connecting again clears it
(dual-boot safe). Entries are never deleted automatically.

## Config (`features.mediaLink.rememberedReceives[]`, all additive/omitempty - old configs load)

| Field | Meaning |
|---|---|
| `paused` | explicit stop; kept, not auto-reactivated |
| `lastSeen` | unix s; peer link up or source advertised; 10 min step. 0 = untracked, stamped at first reconcile |
| `supersededBy` | successor node id (peerlink succession) while the peer is down |
| `dest` | pinned destination suffix (`rave-mate link <dest>`); "" = `name`. Legacy entries pin the old name before a rename |

Stale bound: `config.RememberedStaleAfter = 14 d` (weekly-set rig stays pre-claimed; the dead identity
was 22 d). Stale = superseded OR lastSeen older than 14 d. Stale entries are NOT pre-claimed at start; they
still auto-reactivate if the peer returns. Wire: `SourceDesc.unavailable` (advert, additive).

## ctl

- `route-stop <peer> <source|all>` - PAUSES (also an entry with no live route).
- `route-resume <peer> <source>`, `route-forget <peer> <source>` (route + destination + entry).
- `routes` - new "remembered receives:" section: state, reason, age, next try, lastSeen.

## UI follow-ups (Zig owns the GUI - not done here)

- Peers -> Receive video: the Stop button now pauses (label still "Stop"). Needs: a Forget action
  (`media-forget:<peer>/<source>` -> `rememberingReceives.ForgetReceive`) and a Resume action for paused
  entries, plus rows for remembered entries that have no live session (paused / superseded / waiting /
  refused) from `ReceiveStates()` - today only live sessions + advertised sources render. Zig side
  (`native/zigui/src/peers.zig`) + Go state (`webui/render_peers.go peerRecvState`) + golden.
- Done in Go state only: receive rows append "offer refused: …" / "no signal from sender (…)"; remote
  source rows append "unavailable: …" (i18n keys `peers.receiveRefused|receiveNoSignal|sourceUnavailable`,
  7 locales). Zig renders the line text as given.

## Rig verification (unverified - what to observe)

Receiver (lil-biatch) with the 12-03 config (f949 + cze9 entries):
1. Start: `[peerlink] remembered peer superseded … peer:f949 successor:cze9` once, then NO further
   `re-dialed remembered peer … f949` while sus is up. cze9's link must not flap (no `peer link down` for cze9).
2. `[mediaroute] remembered receive superseded … destination released` once; Resolume source list
   no longer shows `rave-mate link VRCSender1`. After a restart: `remembered destination NOT claimed - peer stale`.
3. `ctl routes` -> `remembered receives:` lists f949 as `superseded`, cze9 entries `live` / other states.
4. `ctl route-stop cze9 Spout2PW`, restart app: entry `paused`, `rave-mate link Spout2PW (VRChat): VRCSender1`
   still listed in Resolume (claimed), no auto-offer; `ctl route-resume …` brings it live on the SAME sender.
5. Unplug the C920 on sus: sus logs `network source marked unavailable`; receiver row shows
   `unavailable: capture device not delivering (…)`, state `source unavailable`, no offers. Unplug during a
   live route: receiver logs `no signal from sender` within ~10 s; row shows `no signal from sender (…)`.
6. No `adaptive budget: implausibly low` warn on the 720p30 webcam route.
7. `ctl route-forget <f949> VRCSender1` removes the entry for good.
