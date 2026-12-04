# Focus steal audit - 2026-12-04

Owner report (live set 2026-12-03, nightly-3007551 b479, windowed, Zig shell child): "rave-mate keeps
stealing focus" while Traktor/Resolume/OBS in use. Branch `fix/no-focus-steal`.

## Policy (now)

Foreground/keyboard focus ONLY on explicit user request. One seam each side:
- Go `internal/webui/focuspolicy.go`: `showMode(activate)`, `launchActivates(hidden, bgLaunch)`.
- Zig `native/zigui/src/shell/focus.zig`: `showMode(activate, iconic)`.
- Wire: `show {activate:true}`; absent/false = reveal without activation (SW_SHOWNA).
- `UI.Show()` (activates) is for user-initiated callers ONLY.

## Activation sites (before fix)

| Site | Trigger | Verdict |
|---|---|---|
| `native/zigui/src/shell/winshell.zig` `.show` (was ~1530: SW_SHOW + SetForegroundWindow) | every daemon `show` | **defect**: no user/background distinction. Now `focus.showMode` |
| `internal/webui/shell_proc.go` `onChildReady` gen 1 (was :253) | EVERY daemon start with startHidden=false | **defect**: self-update relaunch, GPU-fault relaunch (`app/gpurecover.go`, up to 3/5 min), guardian crash relaunch (`guardian/guardian.go` Run) all came up with SetForegroundWindow. Now activates only on user launch |
| `internal/webui/shell_proc.go` `s.hidden` | set once at run | **defect**: child respawn after close-to-tray re-revealed window (no-activate, but over Traktor). Now tracks hide/user-show |
| `internal/webui/screenshot_windows.go` `showWindow` (was :55) | Go window child / in-proc shell `show` | same policy via `showMode`; NOT called by screenshots (capture never raised) |
| `winshell.zig` scriptInvoke reveal (:1233) | child ready | ok: SW_SHOWNOACTIVATE |
| `winshell.zig` wm_activate → `MoveFocus` | only after window already activated | ok |
| `internal/tray/tray_windows.go:374` | tray right-click menu | ok: user-initiated, required for menu dismiss |
| `UI.Show` callers: tray Open (`webui/ui.go:245`), tray Check updates (`ui.go:229` via `showUpdateSettings`), tray update item while downloading (`update_actions.go:186`), update balloon CLICK (`update_actions.go:75`, NIN_BALLOONUSERCLICK only), second instance (`app/app.go:185` → `instance.go:234`), `ctl show` | user | ok (activate) |
| Toasts (`UI.Notify`) | background | ok: in-page DOM + tray balloon / hidden powershell toast, no window activation |
| `mpvembed/host_windows.go:213` | player embed | ok: SW_SHOWNA |
| zigvfx `isf.zig:544` GL window | offscreen | ok: never shown |
| Fyne `internal/ui` (`RequestFocus`, `win.Show`) | legacy renderer | not reachable by default (webview default); untouched |

Self-launch marker: `selfupdate.AwaitRestartEnv` (update + GPU relaunch, existing) or new
`sysexec.BackgroundLaunchEnv` (guardian sets it before `StartDetached`) → `ui.Services.BackgroundLaunch`.

## Spawn sites

~100 `exec.Command`/`CommandContext`/`os.StartProcess` sites. Gate: `internal/sysexec/spawnhide_test.go`
(source scan, windows/amd64 + all feature tags; enclosing func must call `sysexec.Hide` / `auth.hideCmd`
/ an `*exec.Cmd` wrapper like `worker.prepareCmd`, or set `HideWindow`; opt-out `// spawn:visible <why>`).

Already hidden: all worker tools incl. fingerprint ffmpeg + fpcalc (`worker/fingerprint.go:81,101` via
`prepareCmd`), transcode/probe/silence/render, featurehost + worker children, zig shell spawn, vfx,
sysnotify powershell, guardian. Zig spawns: `zigcore/probe_main.zig:685` (`create_no_window = true`);
zigenc/zigvfx are console-subsystem but spawned through hidden Go paths; zigkeeper/rave-shell GUI subsystem.

Defects fixed: `ui/view_settings_rekordbox.go:185` python.exe (Fyne only), `webcam/devices_v4l2.go:111`
(Linux runtime only). Annotated `spawn:visible`: `webui/osopen.go` (rundll32 = GUI, user click),
`sysexec/startdetached.go` (deliberate app relaunch, crash-recovery), `selfupdate/relaunch_windows.go`
(own GUI exe, DETACHED), `selfupdate/guard.go` Probe (own exe, Linux caller).

Conclusion: no console-flash source on the default Windows path. fpcalc exit 2 (~7/min) is a separate
failure (bad input/segment), not a focus source.

## Rig evidence 2026-12-03: relaunch path did NOT fire

Rig log (b479, one process 22:48:59-23:53:39, set 22:57-23:57): ONE `[app] starting`, no `gpuwatch`
relaunch, no "webview child restarted", `guardian_restarts.json` last entry July, one webview child
(visual hosting). The relaunch/startup fix above is correct but is NOT the 2026-12-03 cause. Focus was
taken inside one running instance with one shell child.

## Single-instance pass (2026-12-04)

| # | Candidate | Verdict | Evidence |
|---|---|---|---|
| 1 | WebView2 re-navigation | RULED OUT | full `doc` (NavigateToString, `winshell.zig:1611`) only from `UI.reattach` (`webui/ui.go:542`) = child restart, which did not happen; all refreshes (tickers, toasts, MIDI, now-playing) are `eval_js` |
| 1 | MoveFocus | RULED OUT as cause | only in `wm_activate` when already active (`winshell.zig:1683`) |
| 1 | put_IsVisible / NotifyParentWindowPositionChanged | RULED OUT | `boundsToClient` (`:1298`) via `resizeWidget` on WM_SIZE + init + DPI change; `.resize` UiMsg only from `ctl resize` (`webui/control.go:173`); NotifyParent... only in WM_SIZE (`:1699`) |
| 1 | visual hosting input | RULED OUT | `SendMouseInput` (`:1567`) only forwards real mouse messages; SetCapture only on button-down on our window; no SetFocus on host HWND anywhere |
| 1 | page JS focus | RULED OUT | `.focus()` only in ctl `__tap` (`webui/shell.go:478`) + user-opened SmartSelect (`smartselect.go:261`); focus inside a page cannot activate an inactive top-level; no alert/confirm/prompt/window.open/getUserMedia in the page |
| 2 | `[notify]` (GPU memory x3) | RULED OUT | `UI.Notify` = in-page toast eval (`ui.go:847`) + `sysnotify.Send` (`ui.go:312`) -> tray balloon `Shell_NotifyIcon NIM_MODIFY NIF_INFO` (`tray/tray_windows.go:287`); no window created, no click handler (only NIN_BALLOONUSERCLICK runs one, `:317`) |
| 3 | automation runs / scheduler | RULED OUT | steps rename/trim/transcode/move/copy/delete run on hidden workers (spawn gate); no Notify/Show/dialog in `internal/automation`; recorder/overlay/now-playing writers are file/HTTP only |
| 4 | SetFocus/SetActiveWindow/AttachThreadInput/keybd_event/SendInput/BringWindowToTop/AllowSetForegroundWindow | RULED OUT | none in Go or Zig; SetForegroundWindow only tray menu (`tray_windows.go:374`, right-click) + `showWindow`/`.show` (user path); MIDI uimap (`webui/midibind.go:28`) only posts page acts, never Show |
| 5 | own child windows | RULED OUT (low residual) | keeper GUI subsystem, no window; enc/vfx console + CREATE_NO_WINDOW; vfx GL window never shown; feature children create no top-level windows except SpoutLibrary's hidden GL window (never shown; UNKNOWN only in that it is third-party code) |
| - | WebView2 runtime internals (msedgewebview2.exe GPU-process loss under VRAM pressure - three "GPU memory nearly full" toasts that hour) | UNKNOWN | not observable from code; new log line will show it |
| - | something outside rave-mate (Windows, LoopBe/Traktor, OBS, Resolume) activating our window, or the user clicking it | UNKNOWN | new log line distinguishes user vs programmatic |

No activation source found in rave-mate code for a single running instance.

## Evidence capture (commit 784504c5)

`native/zigui/src/shell/focuslog.zig` + `winshell.zig` `logFocus`: every gain of activation (WM_ACTIVATE,
with WM_ACTIVATEAPP's thread->pid as fallback) or keyboard focus without activation (WM_SETFOCUS) logs
`focus: rave-mate window activate (<cause>) from hwnd=.. pid=.. exe=.. lastUi=<UiMsg tag>@<age>ms
ourInput=<age>ms sysInput=<age>ms suppressed=N` to the rave-mate log (source `webui`, proc `webview`).
Cause: `user_click` (mouse/key/WM_MOUSEACTIVATE on our window <= 200 ms), `user_input` (any system
input <= 200 ms, e.g. Alt-Tab), `no_user_input` (WARN - programmatic). 1 line/s, rest counted.

Next occurrence: grep the log for `focus: rave-mate window`. `no_user_input` + `lastUi=show+activate`
= daemon show; `no_user_input` + other lastUi = external/WebView2; `user_click` = a click on the window.
Note: MIDI input is not keyboard/mouse - a MIDI-only set shows sysInput ages in seconds.

## Previously suspected (startup / relaunch)


Daemon relaunches (GPU hung-window recovery, guardian crash restart) each foregrounded the new
window - fixed, but rig log shows none fired on 2026-12-03. DJ input is MIDI, not keyboard/mouse, so
Windows' foreground lock (~200 s since last kbd/mouse input) does not protect Traktor from ANY
programmatic activation.

## Unverified (needs the rig)

- Focus log never ran against a live window (compiled + unit-tested only); first occurrence on a
  build containing 784504c5 settles the cause.

- No live focus test possible here. Owner should observe: during a set, rave-mate never becomes the
  active window (Traktor keeps keyboard shortcuts) even across a crash/GPU/update relaunch; a relaunched
  window appears without activation (may sit above other windows in z-order). Tray Open / launching the
  exe again still brings it to front.
- Check rig logs for `gpuwatch` "relaunching rave-mate", `webview child restarted`, and
  `guardian_restarts.json` around the incident to confirm which relaunch fired.
- Shell child calling SetForegroundWindow on a user show may be refused by the foreground lock (taskbar
  flash) when the tray click went to the daemon; `AllowSetForegroundWindow(childPID)` from the daemon
  would fix it - not done (user-path UX only).
