# Linux tray icon + contextual tray menu (2026-12-14)

Owner ask: Quit on Linux must stop the service, not detach; plus contextual controls in the tray
(release the webcam for other apps, share video sources, Twitch title presets).

Finding: Linux had no tray at all. Closing the window detaches (child stops, service stays); the
only quit was `rave-mate ctl quit` / `systemctl --user stop`.

## Shape

- Host: `rave-shell --tray [icon.argb]` (`native/zigui/src/shell/lintray.zig`). StatusNotifierItem
  + `com.canonical.dbusmenu` on the session bus via GIO GDBus, dlopen'ed (glib/gobject/gio only -
  no GTK/WebKit/display). Registers with `org.kde.StatusNotifierWatcher`, re-registers when the
  watcher reappears (plasmashell restart). No watcher = no icon, nothing else breaks.
- Model + actions: Go (`internal/tray`). `menu.go` builds one flat node list for both OSes: Open,
  contextual `Options.Items`, update block, Quit. Windows renders it with Win32 popups
  (checkmarks, submenus); Linux sends it as one JSON line to the host.
- Wire: stdin `{"tip","items":[{id,parent,label,sep,toggle,disabled}]}` replaces the menu
  (`LayoutUpdated`); stdout `registered` / `activate` / `click <id>` / `about` / `error <why>`.
  stdin EOF = daemon gone, host exits. Bounds: line 64 KiB, 256 items, label 200 B.
- Lifetime: app-owned (`internal/app/traylinux.go`), service AND windowed-webview Linux - not the
  window's (`webui.startTray` stays Windows-only: no `HostExe` = no-op). Host respawn: 2 s doubling
  to 60 s. Model re-push: on `about`, after a click, and a 3 s poll (dedup by line).
- Icon: `IconPixmap` from the embedded PNG (64 px ARGB, staged in `~/.cache/rave-mate/`); theme
  name `rave-mate` only when there is no pixmap.

## Semantics

- Quit = `appControl.Quit()` = clean exit 0. systemd `Restart=on-failure` leaves the unit stopped
  until next login / `systemctl --user start rave-mate`.
- Open / left click = attach the window. Session env: `systemctl --user show-environment`
  (`sessionenv.FromEnviron`, same allow-list + validation as ATTACH), else the last attaching
  session. Failure = log + notification with the reason.
- Contextual items (`webui.TrayItems`, only shown when actionable):
  - Webcam (feature on): tick = capturing; untick = `cam.stop` (device released), tick = `cam.start`
    on the configured device. `autoStart` still starts it at the next service start.
  - Share video sources (peers on): `mediaLink.shareVideo`, saved.
  - Twitch title > presets (Twitch on, presets exist): `ApplyTitlePreset` with last-used vars;
    result as a notification.

## Verified

- Host on sus (KDE Plasma, Wayland), standalone: registered with the watcher, `GetLayout` /
  `GetGroupProperties` serve separators, checkmarks, submenu, escaped labels; `Event clicked`,
  `Activate`, `AboutToShow` reach stdout; exits on stdin EOF.
- See the commit message / session report for the end-to-end run of the service build.

## Limits

- GNOME needs the AppIndicator extension (no StatusNotifierWatcher otherwise).
- No tray on macOS (unchanged).
- Tooltip progress (`tray.SetTooltip`, grid fix) reaches the Linux tray too.
