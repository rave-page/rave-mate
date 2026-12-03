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

## Most likely cause on the rig

Repeated daemon relaunches (GPU hung-window recovery during VRAM saturation, or guardian crash restart)
each foregrounding the new window. DJ input is MIDI, not keyboard/mouse, so Windows' foreground lock
(ForegroundLockTimeout, ~200 s since last kbd/mouse input) does not protect Traktor.

## Unverified (needs the rig)

- No live focus test possible here. Owner should observe: during a set, rave-mate never becomes the
  active window (Traktor keeps keyboard shortcuts) even across a crash/GPU/update relaunch; a relaunched
  window appears without activation (may sit above other windows in z-order). Tray Open / launching the
  exe again still brings it to front.
- Check rig logs for `gpuwatch` "relaunching rave-mate", `webview child restarted`, and
  `guardian_restarts.json` around the incident to confirm which relaunch fired.
- Shell child calling SetForegroundWindow on a user show may be refused by the foreground lock (taskbar
  flash) when the tray click went to the daemon; `AllowSetForegroundWindow(childPID)` from the daemon
  would fix it - not done (user-path UX only).
