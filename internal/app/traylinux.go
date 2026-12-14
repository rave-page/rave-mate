package app

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"rave.page/mate/internal/i18n"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/sessionenv"
	"rave.page/mate/internal/sysexec"
	"rave.page/mate/internal/sysnotify"
	"rave.page/mate/internal/tray"
	"rave.page/mate/internal/ui"
	"rave.page/mate/internal/version"
	"rave.page/mate/internal/webui"
)

// Linux tray: owned by the app, not the window - it lives for the whole process (headless service
// or windowed), because on Linux the window is a detachable child and closing it leaves the
// service running. Open = attach the window on the desktop session; Quit = stop the service (clean
// exit 0: systemd Restart=on-failure leaves it stopped until the next login or a manual start).
// Host = the Zig rave-shell (`--tray`). .devnotes/LINUX_TRAY_2026-12-14.md.

// startLinuxTray starts the tray when this is Linux and the build carries the tray host. The
// returned stop is always safe to call.
func startLinuxTray(log *logbus.Bus, svc ui.Services, c *appControl) (stop func()) {
	if runtime.GOOS != "linux" {
		return func() {}
	}
	exe, err := webui.AttachShellExe()
	if err != nil {
		log.Info("tray", "no tray: "+err.Error(), nil)
		return func() {}
	}
	notify := func(title, body string) {
		if svc.Cfg == nil || svc.Cfg.Features.Notifications.Enabled {
			_ = sysnotify.Send(title, body)
		}
	}
	stop, err = tray.Start(tray.Options{
		HostExe:   exe,
		IconPNG:   ui.IconPNG(),
		Tooltip:   i18n.T("tray.tooltip", i18n.A{"version": version.String()}),
		OpenLabel: i18n.T("tray.open"),
		QuitLabel: i18n.T("tray.quit"),
		OnShow:    func() { c.trayShow(log, notify) },
		OnQuit: func() {
			log.Info("tray", "quit from the tray - stopping", nil)
			c.Quit()
		},
		Items: func() []tray.Item {
			return webui.TrayItems(svc, notify, func(idx int) { c.trayEditPreset(log, notify, idx) })
		},
	})
	if err != nil {
		log.Warn("tray", "tray host unavailable", map[string]any{"error": err.Error()})
		return func() {}
	}
	log.Info("tray", "tray host started", map[string]any{"exe": exe})
	return stop
}

// trayShow opens (or raises) the window for a tray click. The tray host carries no display
// environment, so the session comes from the systemd user manager (the desktop imports its display
// variables there at login), else the last session a launcher attached from.
func (c *appControl) trayShow(log *logbus.Bus, notify func(title, body string)) {
	if c.attach == nil {
		if c.ui != nil {
			c.ui.Show()
		}
		return
	}
	reply := ""
	if v := userManagerSession(); v.Validate() == nil {
		reply = c.attach.attach(v)
	} else if reply = c.attach.reshow(); reply == "" {
		reply = "ok"
	}
	if reply != "ok" {
		log.Warn("tray", "open: no window", map[string]any{"reason": reply})
		notify(i18n.T("tray.noWindow"), reply)
	}
}

// trayEditPreset opens the window (attaching it if closed) on a Twitch preset's apply dialog.
func (c *appControl) trayEditPreset(log *logbus.Bus, notify func(title, body string), idx int) {
	c.trayShow(log, notify)
	type presetUI interface{ ShowTwitchPreset(int) }
	if c.attach != nil {
		if p, ok := c.attach.current().(presetUI); ok {
			p.ShowTwitchPreset(idx)
		}
	} else if p, ok := c.ui.(presetUI); ok {
		p.ShowTwitchPreset(idx)
	}
}

// userManagerSession reads the desktop session's display environment from the systemd user
// manager. Empty when there is none (no systemd, no graphical session).
func userManagerSession() sessionenv.Vars {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemctl", "--user", "show-environment")
	sysexec.Hide(cmd)
	out, err := cmd.Output()
	if err != nil {
		return sessionenv.Vars{}
	}
	return sessionenv.FromEnviron(strings.Split(string(out), "\n"))
}
