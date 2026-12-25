//go:build windows

package automation

import (
	"errors"

	"golang.org/x/sys/windows"
)

// fileLocked tries an exclusive (share mode 0) open: any other open handle - OBS mid-recording,
// a copy in flight - fails it with a sharing/lock violation. Other errors = not locked.
func fileLocked(path string) bool {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION)
	}
	_ = windows.CloseHandle(h) // probe handle, read-only; nothing to flush
	return false
}

// isCrossDevice reports whether a rename failed only because src and dst sit on different volumes.
func isCrossDevice(err error) bool {
	return errors.Is(err, windows.ERROR_NOT_SAME_DEVICE)
}
