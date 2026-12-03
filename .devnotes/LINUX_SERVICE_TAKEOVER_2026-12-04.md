# Linux service takeover incident (sus, 2026-12-03) - root cause + fix

Live set: sus (Arch, KDE Wayland) runs rave-mate as systemd USER service (infra unit
`/etc/systemd/user/rave-mate.service`). Bare desktop launch displaced it; machine ended with NO
instance; DJ PC had no video from sus for the set. Line refs = origin/development 30075518.

## Root cause

1. **Takeover** - `internal/app/app.go:170-183` (pre-fix). Non-primary windowed launch sent
   `STATUS`; reply prefix `rave-mate service` → `Send("QUIT")` + `acquireWithRetry(20s)`. Designed
   for the Windows SCM service (SYSTEM account, no tray) but unconditional on every OS. QUIT =
   clean shutdown = exit 0 → `Restart=on-failure` never revives the unit.
   22:49:36 repeat: the service had just won the slot back (22:49:29, one of the restart-loop
   attempts); a second bare launch ~7 s later hit the same branch. Launcher of that process =
   a desktop relaunch or the crash guardian (`internal/guardian/guardian.go:63-80`, relaunches the
   bare exe = windowed if the windowed instance died without disarm). Code can't tell which - the
   journal scope does (`app-rave\x2dmate@…` = KDE launch). Same code path either way.
2. **Unit rewrite** - `internal/service/service_linux.go:24-62` `Install()` writes
   `~/.config/systemd/user/rave-mate.service` + `systemctl --user enable --now`, no check for an
   admin unit of the same name → per-user unit SHADOWS `/etc/systemd/user` (drops MemoryMax,
   ConditionUser, ...). NOT written on a normal start: only callers are explicit installs -
   `rave-mate install` (`cmd/rave-mate/main.go:78` → `runServiceCmd` :1243), Fyne Settings
   "Install service" (`internal/ui/view_settings.go:922`), webui `settings-svc-install`
   (`internal/webui/settings_actions.go:690`). At 22:10 the Fyne window was up after the takeover
   and looked like "service missing" → install (button or CLI) is the only path that writes that
   exact Description. `Uninstall()` had the mirror bug: `disable --now` would stop the admin unit.
3. **Crash loop** - `enable --now` started the new unit while the windowed instance held the slot.
   Duplicate `--service` → `app.go:180-182` returned "another rave-mate instance is already
   running" → `main.go:105-107` exit 1 → `Restart=on-failure`, `RestartSec=5`. 5 starts take 25 s
   > default `StartLimitIntervalSec=10s`, so the start limit never tripped: 462 restarts / 39 min.
4. **Fyne spam** - `internal/ui/view_peers_webcam.go:42-70` `section()` → `camNodePanel.update()`
   mutated persistent live widgets (SetText/Refresh/RemoveAll; :224 = `senderBox.Refresh()`) from the
   Peers refresh goroutine (`internal/ui/view_peers.go:184-191`, 2 s ticker). Fyne 2.7 logs
   `Error in Fyne call thread` + stack for every off-thread call → 113k journal lines. Linux shows
   it because webview host is unavailable there (nocgo/non-windows) → Fyne fallback.

## New behaviour

Arbitration (`internal/app/arbitrate.go`, pure `decide()` + table test):

| holder \ launch | windowed (bare) | `--takeover` | `--service` |
|---|---|---|---|
| none (race) | run | run | run |
| service | **hint, exit 0** (Windows: takeover, legacy) | takeover (QUIT + run) | standby |
| windowed | SHOW it, exit 0 | SHOW it, exit 0 | standby |
| unknown | SHOW, exit 1 | SHOW, exit 1 | standby |

- Hint (stderr + notify-send): `rave-mate ctl status|logs|<cmd>`, stop =
  `systemctl --user stop rave-mate.service`, window = `rave-mate --takeover`.
- `--takeover` new flag (beside `--service`/`--headless`); displaced service does not return on
  its own - explicit user choice. Windowed holder never displaced.
- **Standby** (item 4 choice): duplicate `--service` neither exits 1 (crash loop) nor exits 0 (unit
  dead once a windowed holder quits - the 22:50 end state). It blocks before loading config, polls
  the slot every 2 s, runs the moment it frees; SIGTERM/SCM stop → exit 0. Unit stays `active`,
  stderr says `service on standby`. Never zero instances while the unit is enabled.
- Windows default unchanged: SCM service runs as SYSTEM with own config; `-H windowsgui` exe has
  no stderr for a hint. Lead decision if Windows should follow.
- Unit guard (`internal/service/unitguard.go`): Install/Uninstall refuse when
  `/etc/systemd/user`, `/usr/local/lib/systemd/user` or `/usr/lib/systemd/user` has
  `rave-mate.service`; error names the admin unit + any shadowing per-user unit. Never deletes.
  `Status()` appends a SHADOWED note when both exist.
- Fyne: `section()` runs all widget mutation inside `fyne.DoAndWait` (service call stays off-thread);
  `setControl`/`onPeerState` dispatch refresh via `goUI` (never on the Fyne thread).

## Infra steps on sus (rave-mate does not delete the shadow)

```sh
systemctl --user disable --now rave-mate.service   # stops + unlinks the SHADOW unit's wants symlink
rm ~/.config/systemd/user/rave-mate.service
rm -f ~/.config/systemd/user/default.target.wants/rave-mate.service
systemctl --user daemon-reload
systemctl --user cat rave-mate.service             # must show /etc/systemd/user/rave-mate.service
systemctl --user enable --now rave-mate.service    # admin unit (WantedBy per infra unit)
rave-mate ctl status                               # expect "rave-mate service | ..."
```
Consider in the infra unit: `StartLimitIntervalSec`/`StartLimitBurst` that can trip at
`RestartSec=5`, and `Restart=always` (a clean exit after a takeover then still revives it).

## Unverified

Linux behaviour not exercised (no Linux build here: app needs cgo + X11/pkg-config = the pinned
docker box; Docker daemon not running). Needs the nightly on sus: bare launch with service up →
hint + service stays; `--takeover` → window; `systemctl --user start` while windowed → standby.
