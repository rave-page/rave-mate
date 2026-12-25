//go:build !windows

package automation

import (
	"errors"
	"syscall"
)

// fileLocked: no mandatory share modes off Windows; fileBusy relies on the mtime settle window.
func fileLocked(string) bool { return false }

// isCrossDevice reports whether a rename failed only because src and dst sit on different filesystems.
func isCrossDevice(err error) bool {
	return errors.Is(err, syscall.EXDEV)
}
