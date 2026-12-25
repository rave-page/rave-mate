//go:build !windows

package automation

import "syscall"

func crossDeviceErr() error { return syscall.EXDEV }
