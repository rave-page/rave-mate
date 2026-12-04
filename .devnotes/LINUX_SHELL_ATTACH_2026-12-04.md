# Linux shell attach (2026-12-04)

Owner: "I need to be able to launch/open it from the desktop. It should support attaching the
running service." Follow-up to `LINUX_SERVICE_TAKEOVER_2026-12-04.md` (bare launch = hint).

## Process model

```
KDE launcher ─ rave-mate (bare) ──STATUS──▶ rave-mate --service (systemd user unit, holds :47620)
                    │                              │ ui=attach|probing|none(<why>)
                    └──ATTACH <b64 env>───────────▶│ same-uid check (/proc/net/tcp)
                       exit 0 on "ok"              │ probe cache: rave-shell --probe
                       hint + reason otherwise     │ 1st ATTACH: webui.NewAttachable(svc) (lazy, once)
                                                   └─ featurehost ─ rave-shell-<hash> feature webview
                                                        env = service env − display vars + caller's
                                                        GTK 4 + WebKitGTK 6.0 window (PSH1)
```

- Service builds the webview frontend on the FIRST ATTACH and keeps it (UI state survives close).
  Its procShell is **detachable**: closing the window stops only the child; `run()` keeps
  blocking; next ATTACH restarts the child host with the new caller's env. Window open + ATTACH =
  raise (`show{activate}`), no new child.
- Detached = governor `focused=false, minimized=true` → livePush idles (same as hidden-to-tray).
- Child that never comes up: ATTACH waits 10 s for ready, then stops the host and replies
  `failed: <featurehost lastErr>`; host `MaxAttempts=3` stops respawn loops into a dead display.
- Service stop with a window open: terminate → child quits; Pdeathsig (sysexec.Hide) backstop.
- Windows / macOS: unchanged. `--takeover` unchanged. A bare Linux launch with NO service runs
  windowed on the SAME window child (follow-up below), not Fyne.

## Follow-up 2026-12-04 (owner rejected the remaining gaps)

### A - windowed Linux = webview, not Fyne

`internal/app/frontend_select.go` `pickFrontend` (pure, table-tested: OS x renderer x probe):

| OS | renderer | probe | frontend |
|---|---|---|---|
| windows | default/webview | WebView2 runtime ok | webview |
| windows | default/webview | no runtime / nocgo | Fyne, Warn `reason=...` |
| linux | default/webview | desktop session in env + `rave-shell --probe` ok | webview (detachable rave-shell) |
| linux | default/webview | no session / probe fails | Fyne, Warn `reason=Linux window child unusable: <probe line>` |
| any | `fyne` | not run | Fyne, Info (no degradation) |
| darwin | default | - | Fyne, Warn `no webview host on darwin` |

Close semantics, windowed Linux (no tray in the Linux shell; tray-app rule = never quit-on-close):
closing the window stops the window CHILD only; the process keeps running headless-like (governor
idles livePush), one-time OS notification "rave-mate keeps running - open it again from the
launcher; quit: `rave-mate ctl quit`". Reopen paths:
- second bare launch → arbitration `arbShow`; holder STATUS carries `ui=attach` → `ATTACH <env>`
  with the LAUNCHER's session env (child respawned on that session, activated). Fallback: SHOW.
- bare `SHOW` (old client, or no display in the caller) → `uiAttach.reshow`: reopen on the last
  attaching session (windowed: the instance's own).
- `features.ui.startHidden`: no child at boot; first show/launch spawns it.
- Quit: `rave-mate ctl quit` / SIGTERM / logout. No in-window Quit yet (limit below).

Relaunches: guardian (`RAVE_BG_LAUNCH`) and self-update (`RAVE_AWAIT_RESTART`) set
BackgroundLaunch → first window `attachAs(activate=false)`: shown, never focus-stealing; later
user attaches activate. Guardian fix: `sysexec.Hide` sets Pdeathsig on Linux, so the guardian died
WITH the process it exists to relaunch (never relaunched anything on Linux). `sysexec.Outlive` drops
it for the guardian (own process group kept).

### B - ctl reaches the window; mode ≠ window

- `appControl.service` = mode. STATUS prefix stays `rave-mate service` / `rave-mate windowed`
  (classifyHolder + Windows takeover unchanged); `ctl.ui` stays nil in service mode.
- Tokens (Linux window host only): `ui=attach|probing|none(<why>)` = capability, `window=open|closed`
  = window itself. Pinned in `TestStatusStrings`:
  `rave-mate service | api=… | … | ui=attach | window=open|closed`,
  `rave-mate windowed | … | ui=attach | window=…` (Linux webview), `rave-mate windowed | …` (others).
- UI ctl commands (snapshot/click/act/tap/tap2/drag/type/read/set/screenshot*/scroll/resize/tab)
  go through `appControl.window()`; no window → "error: no window attached - launch rave-mate or
  `rave-mate ctl show`" (hostless Windows/macOS service: `error: no UI - running in service
  mode`); ctl exits 1 on `error:`/`failed:`.
- `ctl show` on Linux with a desktop session sends `ATTACH <env>` (same allow-list + same-uid check
  as a bare launch) → a detached service opens the window on the caller's session. No display in
  the caller → plain SHOW → reopen on the last session.
- Screenshot: `failed: <child reason>`. procShell no longer pre-fails on the Linux child's zero
  window handle. A page-side capture is not possible without a JS rasterizer dep (no
  foreignObject path that survives WebKit's canvas tainting with our CSS/fonts) → needs the shell:
  `shot{rid,path,x,y,w,h}` on the GTK thread → `webkit_web_view_get_snapshot(view,
  WEBKIT_SNAPSHOT_REGION_VISIBLE, WEBKIT_SNAPSHOT_OPTIONS_NONE, NULL, cb, ud)` → cb:
  `webkit_web_view_get_snapshot_finish` → `GdkTexture*` (6.0) → full: `gdk_texture_save_to_png`;
  region (device px, w/h<=0 = full): `gdk_texture_downloader`/`gdk_texture_download` to RGBA, crop,
  `gdk_memory_texture_new` + save; reply `shotres{rid,err}` within procShotTimeout (5 s). Routed to
  the surfaces owner (linshell.zig).

## Protocol deltas

| Where | Delta |
|---|---|
| ctl (TCP 127.0.0.1:47620) | `ATTACH <base64url(JSON env)>` → `ok` \| `unavailable: <why>` \| `failed: <why>` \| `refused: <why>`. Client read budget 18 s (`SendMultiTimeout`). |
| ctl STATUS | service appends ` \| ui=attach` / `ui=probing` / `ui=none(<why>)`. A failure older than 30 s reports `probing` so the next launch re-probes (WebKitGTK installed while running). No token = pre-attach build → hint. |
| PSH1 init | `closeDetaches` (bool, omitempty). Absent = close hides (Windows contract unchanged). |
| PSH1 child→daemon | `closed`: user closed a closeDetaches window; child destroyed it and waits for `stop`. A `gone` from a detachable child that is not quitting is treated the same. |
| rave-shell CLI | `--probe` (Linux): dlopen libs + resolve EVERY symbol the window calls; stdout `ok webkitgtk-6.0 X.Y.Z gtk X.Y.Z` exit 0, or `missing: <dlerror>` exit 3. |
| test mode | `RAVE_MATE_WEBVIEW_TEST_MODE=close`: window closes itself 1.5 s after ready (gtk_window_close = title-bar X). |

Env allow-list (`internal/sessionenv`): WAYLAND_DISPLAY, DISPLAY, XAUTHORITY, XDG_RUNTIME_DIR,
DBUS_SESSION_BUS_ADDRESS, XDG_CURRENT_DESKTOP, XDG_SESSION_TYPE, XDG_ACTIVATION_TOKEN. Unknown
names rejected; values shape-checked (no control chars, ≤1 KiB, absolute clean paths, DISPLAY
`[host]:N[.S]`, ...); needs WAYLAND_DISPLAY or DISPLAY. Applied to the child only: `Overlay`
strips every allow-listed name from the service's env, adds the caller's. Never the service's env.

## Auth of the instance channel (stated, not widened)

The ctl channel is **not** per-user: it is TCP on 127.0.0.1, unauthenticated, reachable by every
local account - that is the pre-existing trust model for all ctl commands (QUIT, ACT, ...).
ATTACH is the one command that spawns a process for the caller, so it adds a check: the caller's
socket owner (kernel-reported uid in `/proc/net/tcp`, matched on the exact 4-tuple) must equal the
service uid, else `refused:`. IPv4 only (lockAddr); not found = refused. Non-Linux = refused.
Follow-up worth doing: move ctl to a 0600 unix socket in `$XDG_RUNTIME_DIR` on Linux.

## Linux shell child (`native/zigui/src/shell/linshell.zig`)

- Same `main.zig` (wire, init/stop, loopback test model, all events); host module picked at
  comptime. `wire.zig` / `sync.zig` gained POSIX paths; Windows paths byte-for-byte as before
  (binding shim string identical; Windows `zig build test` + build green).
- GTK 4 + WebKitGTK 6.0, **dlopen'ed** (glib, gobject, gtk-4, javascriptcoregtk-6.0,
  webkitgtk-6.0 sonames). The exe links only libc → builds anywhere (no -dev packages, so
  `contrib/linux-build/Dockerfile` is unchanged on purpose) and the probe gives the exact reason.
- Threads: stdin reader (main), one GTK thread (window, webview, GMainLoop), act worker. Cross-
  thread = `g_idle_add`. Init blocks until the window exists → init error `DisplayUnavailable`
  when `gtk_init_check` fails (no display) → ATTACH `failed:`.
- Page channel: script message handler `rave` (`window.webkit.messageHandlers.rave.postMessage`),
  same `{m:a|r|s}` messages; heartbeat = 2 s GTK-thread timer → `__beat`.
- `g_set_prgname("rave-mate")` → Wayland app_id / X11 WM_CLASS `rave-mate` = desktop-file id →
  icon + launcher grouping. Sizes are logical px; GTK applies the monitor scale (HiDPI).
- `allowGpu=false` (default) → `WEBKIT_HARDWARE_ACCELERATION_POLICY_NEVER` (WebView2
  `--disable-gpu` parity). No custom data dir: WebKit's default per-user session.
- Native surfaces + screenshot / surface-shot: since 2026-12-04, LINUX_SHELL_SURFACES_2026-12-04.md
  (degrade to DOM-only + `shotres{err}` when a surface symbol is missing). Streaming priority
  recorded only; no tray.

## Packaging

Embedded like Windows (`shellembed_linux.go`, tag `shellembed`; `scripts/build-zig.sh` stages
`internal/webui/embedded/rave-shell`), extracted hash-stamped to
`~/.cache/rave-mate/proc/rave-shell-<hash>` (`shellstage.go`). The self-updater replaces one
binary - the child rides inside it. +4.5 MB. Nightly Linux tags now
`pipewire zigdsp zigui zigvr shellembed`; `build-in-container.sh` runs build-zig for shellembed.
CI Linux job already builds/tests with `shellembed` and runs `zig build test` in native/zigui
(now includes the Linux shell's tests natively). B6 Zig-child gates (`shell_zigproc_test.go`)
now also run against the Linux rave-shell.

## Desktop integration

- `rave-mate install-desktop [--exec <path>]` → `$XDG_DATA_HOME/applications/rave-mate.desktop`
  (Exec = the bare binary, StartupNotify, StartupWMClass=rave-mate) + 512 px icon under
  `icons/hicolor/512x512/apps/rave-mate.png`. `uninstall-desktop` removes both. Never touches
  systemd units.
- `contrib/linux/rave-mate.desktop`: system-wide variant for infra (Exec path to adjust).

## Runtime packages (infra installs, not the app)

Arch (sus): `webkitgtk-6.0` (pulls gtk4, glib2, libsoup3, gstreamer bits). gtk4 already there.
Debian/Ubuntu: `libwebkitgtk-6.0-4`. Check: `~/.cache/rave-mate/proc/rave-shell-* --probe`.
The WebKit sandbox (bubblewrap) works on Arch as shipped; do NOT set
`WEBKIT_DISABLE_SANDBOX_THIS_IS_DANGEROUS` on the rig (test containers only).
Service unit needs nothing new: display env comes from the launcher per ATTACH.

## Verified here (Windows dev box + Docker)

- Go: sessionenv (allow-list/shape/overlay), attach controller (lazy build, probe cache + stale
  re-probe, failure replies), decide table, ATTACH refused without a same-uid TCP peer,
  `/proc/net/tcp` parser; detachable procShell open → close → reopen + env reaching ONLY the
  child + failed attach stopping instead of looping (real loopback child process).
- Linux box (pinned trixie image): `zig build test` in native/zigui (Linux shell tests native);
  Go tests of app/webui/sessionenv/desktopentry with `zigdsp zigui zigvr shellembed`, incl. the
  B6 Zig-child gates against the LINUX rave-shell and a real same-uid loopback peer check. Full
  `rave-mate-linux` build with `shellembed` (glibc max 2.34; no new NEEDED libs).
- Archlinux container (webkitgtk-6.0 2.54.4, gtk4 4.24.2, headless weston): `--probe`; PSH1 e2e
  (init/ready/heartbeat/eval→evalres/page act/doc reload re-injects runtime/show/resize/
  screenshot error/quit→gone exit 0); close-detaches (`closed`, waits for stop) and close-to-tray
  (win hidden, re-show works); no display → init error `DisplayUnavailable`, exit 1.
- Same container, the real daemon: `rave-mate --service` + bare launches with
  WAYLAND_DISPLAY/XDG_ACTIVATION_TOKEN: (4) no GTK/WebKit → hint `no window: missing:
  libgtk-4.so.1 ...`, exit 0, service alive; WebKitGTK installed while running → 30 s later
  `ui=probing` → (1) launch opens: child is the service's child, child env has the session vars,
  `GTK_MODULES` from the launcher NOT forwarded, service env untouched, STATUS still `service`;
  launch while open = no new child; `ctl quit` with window open → no orphan child; (2) window
  closed (test mode) → child stopped, service alive; (3) launch again → reopened.
- Windows: zigui `zig build test`; `-tags zigui` TestZig goldens (131 pass) incl. B6 gates; the
  real WebView2 windowed smoke (97.1 % non-black).
- Not exercised: a WebKit web process with its bubblewrap sandbox (containers run
  `WEBKIT_DISABLE_SANDBOX_THIS_IS_DANGEROUS=1`), real input/focus, GPU.

- Follow-up (A+B), Linux box (trixie, tags `pipewire zigdsp zigui zigvr shellembed`): vet + tests of
  app/webui/sysexec/guardian/sessionenv incl. B6 gates against the Linux rave-shell, windowed
  procShell gates (background first window, start-hidden), `TestOutliveDropsPdeathsigKeepsGroup`.
- Follow-up, Arch + headless weston, real daemon (nightly tags): (4a) no WebKitGTK, bare launch →
  Fyne, log `webview unavailable - using Fyne reason=Linux window child unusable: missing:
  libgtk-4.so.1 ...`, no child; (4b) service: hint with reason, `ctl click` → no-window error, exit 1;
  (1) no service, bare launch → webview (holder's child, holder env), `ctl snapshot|tab|click` work,
  `ctl screenshot` → `failed: screenshot not supported by the Linux window child` exit 1, launch
  while open = raise only, `ctl quit` → exit, no orphan; (1b) window closed → process alive,
  `window=closed`, `ctl snapshot` error exit 1, next launch respawns the child with the LAUNCHER's
  env; (2) service: no-window error before attach, attach → `window=open`, mode still `service`,
  snapshot/click work; (2b)+(3) after close: click error, `ctl show` from a session → ok, service's
  child with the ctl caller's env; `ctl show` without display → reopen on last session; (5) kill -9
  of a guardian-armed windowed holder → guardian relaunches → webview window again.
- Windows: `go vet ./...`, `go test ./...`, `-tags zigui` TestZig goldens green.
- Note: ctl evals right after `window=open` can hit evalTimeout (3 s) while the page still loads in
  software-rendered WebKit; ~3 s later snapshot = ~30 ms.

## Unverified

- Real KDE Plasma Wayland session on sus: focus/activation with the launcher's
  XDG_ACTIVATION_TOKEN (KWin focus-stealing prevention), taskbar icon/grouping via app_id,
  fractional scaling, multi-monitor placement.
- Software rendering (`hardware_acceleration_policy=NEVER`) performance of the full UI on sus.
- Long-run memory of a service that keeps the webview UI state after a close (UI updater manager
  also starts on first attach, next to the service's own unattended updater - both read the same
  feed; only user-initiated installs act).
- Remaining limits (follow-up): no in-window Quit on Linux (`ctl quit` only); screenshot needs the
  shell snapshot above; self-update relaunch on Linux windowed not exercised end-to-end (no feed in
  the container) - same BackgroundLaunch seam as the guardian path, which was; non-activation of a
  relaunched window proven by unit gate only (headless weston has no focus to observe); native file
  pickers for the web studio client (`studioSrv.SetPicker`) are Windows-only in webui - Linux
  webview returns "no picker" where Fyne opened a dialog (in-page browser unaffected).
- Rig (sus) additions: no service → KDE launch → webview window (not Fyne); close → `pgrep -fa
  'rave-mate$'` still there + notification; relaunch → window back; `rave-mate ctl show` from a
  terminal in the session → opens on that session.

## Rig test (sus, after the nightly with this change lands + infra installed webkitgtk-6.0)

```sh
rave-mate install-desktop --exec ~/.local/share/rave-mate/rave-mate  # once, as the desktop user
systemctl --user status rave-mate          # active (running)
rave-mate ctl status                       # "rave-mate service | ... | ui=attach"
```
1. KDE menu → rave-mate: window opens in front. `systemctl --user status rave-mate` still active;
   `systemd-cgls --user-unit rave-mate.service` shows ONE tree: rave-mate --service →
   rave-shell-<hash> feature webview (no second rave-mate process left running).
2. Close the window (X): service still active; `pgrep -fa rave-shell` empty; `rave-mate ctl logs -n
   50 | grep -i "window closed"`.
3. KDE menu → rave-mate again: window reopens, same UI state (tab), new rave-shell pid.
   Launch again while open: window raised, no new pid.
4. Box without webkitgtk-6.0 (or `sudo pacman -Rdd webkitgtk-6.0` on a test box): launch from a
   terminal → stderr hint incl. `no window: missing: libwebkitgtk-6.0.so.4 ...`, exit 0, service
   untouched (`systemctl --user status`), `ctl status` ends `ui=none(...)`. Reinstall → within 30 s
   the next launch opens the window (no service restart).
