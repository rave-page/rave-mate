//go:build linux

package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Linux: a systemd *user* unit (~/.config/systemd/user) - no root needed, runs in the
// user session. UNTESTED on the Windows dev host; the unit + systemctl calls are standard.
// Written ONLY by an explicit install (CLI / Settings button), never on start. When an admin
// unit of the same name exists (infra-managed hosts), install/uninstall refuse (unitguard.go).

// adminUnitDirs are the systemd user-unit dirs owned by the admin / package manager.
var adminUnitDirs = []string{"/etc/systemd/user", "/usr/local/lib/systemd/user", "/usr/lib/systemd/user"}

// StopHint is the command that stops the background service.
func StopHint() string { return "systemctl --user stop " + Name + ".service" }

func unitPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", Name+".service"), nil
}

func Install() error {
	exe, err := exePath()
	if err != nil {
		return err
	}
	p, err := unitPath()
	if err != nil {
		return err
	}
	if err := checkUserUnit(adminUnitDirs, p); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	// Self-update: the unattended updater swaps exe in place and re-execs (same PID), so it needs
	// no Restart= - but the rollback guard counts boots of a crashing new build, which only happen
	// when systemd restarts it: keep Restart=on-failure. ExecStart is the resolved exe; its dir
	// must be writable by this user for updates (a user install always is). TimeoutStopSec covers
	// the app's 15 s graceful-quit backstop.
	unit := fmt.Sprintf(`[Unit]
Description=%s
After=network-online.target

[Service]
ExecStart=%s --service
Restart=on-failure
RestartSec=5
TimeoutStopSec=30

[Install]
WantedBy=default.target
`, Description, exe)
	if err := os.WriteFile(p, []byte(unit), 0o644); err != nil {
		return err
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	if err := exec.Command("systemctl", "--user", "enable", "--now", Name+".service").Run(); err != nil {
		return fmt.Errorf("systemctl enable: %w", err)
	}
	return nil
}

func Uninstall() error {
	p, err := unitPath()
	if err != nil {
		return err
	}
	if err := checkUserUnit(adminUnitDirs, p); err != nil {
		return err // disable --now would stop the admin unit
	}
	_ = exec.Command("systemctl", "--user", "disable", "--now", Name+".service").Run()
	_ = os.Remove(p)
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	return nil
}

func Status() (string, error) {
	out, _ := exec.Command("systemctl", "--user", "is-active", Name+".service").Output()
	s := strings.TrimSpace(string(out))
	if s == "" {
		return "not installed", nil
	}
	if p, err := unitPath(); err == nil {
		s += shadowNote(adminUnitDirs, p)
	}
	return s, nil
}
