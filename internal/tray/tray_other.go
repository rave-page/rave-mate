//go:build !windows && !linux

package tray

// Start is a no-op on macOS/BSD - macOS requires the tray on the main thread (taken by the webview).
// Linux: tray_linux.go. The returned stop is safe to call.
func Start(Options) (stop func(), err error) { return func() {}, nil }

// SetTooltip is a no-op here (no tray icon).
func SetTooltip(string) {}
