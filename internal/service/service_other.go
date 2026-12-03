//go:build !windows && !linux && !darwin

package service

import "errors"

var errUnsupported = errors.New("service install not supported on this platform")

// StopHint is the command that stops the background service ("" = none).
func StopHint() string { return "" }

func Install() error          { return errUnsupported }
func Uninstall() error        { return errUnsupported }
func Status() (string, error) { return "", errUnsupported }
