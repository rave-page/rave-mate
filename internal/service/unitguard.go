package service

import (
	"fmt"
	"os"
	"path/filepath"
)

// Admin-unit guard (systemd --user). A unit in ~/.config/systemd/user SHADOWS one of the same name
// in the admin/package dirs, silently dropping their MemoryMax/ConditionUser/ExecStart. 2026-12-03
// (sus): an app-written per-user unit shadowed the infra unit, then crash-looped 462×. OS-neutral
// so it is unit-tested on every host; only service_linux.go calls it.

// AdminManagedError: the unit is owned by an admin/package dir; the app must not write or disable
// a per-user unit of the same name.
type AdminManagedError struct {
	Admin  string // admin unit file
	Shadow string // existing per-user unit shadowing it ("" = none)
}

func (e *AdminManagedError) Error() string {
	s := fmt.Sprintf("%s.service is admin-managed (%s) - not touching a per-user unit; control it with systemctl --user start|stop|status %s.service", Name, e.Admin, Name)
	if e.Shadow != "" {
		s += fmt.Sprintf("; WARNING: per-user unit %s shadows it - remove it via infra, then systemctl --user daemon-reload", e.Shadow)
	}
	return s
}

// adminUnit returns the first existing <dir>/<Name>.service across dirs ("" = none).
func adminUnit(dirs []string) string {
	for _, d := range dirs {
		p := filepath.Join(d, Name+".service")
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return ""
}

// checkUserUnit returns *AdminManagedError when an admin unit exists (writing/enabling/disabling
// userUnit would shadow or stop it), else nil. Never deletes anything.
func checkUserUnit(adminDirs []string, userUnit string) error {
	admin := adminUnit(adminDirs)
	if admin == "" {
		return nil
	}
	e := &AdminManagedError{Admin: admin}
	if fi, err := os.Stat(userUnit); err == nil && !fi.IsDir() {
		e.Shadow = userUnit
	}
	return e
}

// shadowNote is the Status suffix when a per-user unit shadows an admin unit ("" = clean).
func shadowNote(adminDirs []string, userUnit string) string {
	if e, ok := checkUserUnit(adminDirs, userUnit).(*AdminManagedError); ok && e.Shadow != "" {
		return fmt.Sprintf(" (admin-managed %s SHADOWED by %s - remove the per-user unit via infra)", e.Admin, e.Shadow)
	}
	return ""
}
