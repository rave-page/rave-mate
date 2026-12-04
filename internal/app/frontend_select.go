package app

import (
	"fmt"

	"rave.page/mate/internal/sessionenv"
	"rave.page/mate/internal/webui"
)

// Windowed frontend selection (pure pickFrontend + table test). Webview = default everywhere it can
// host a window: Windows via WebView2, Linux via the rave-shell child (GTK 4 + WebKitGTK 6.0, same
// probe the service attach uses). Fyne only on an explicit renderer="fyne" or a failed probe - and
// then the log says exactly why. .devnotes/LINUX_SHELL_ATTACH_2026-12-04.md.

// uiChoice is the frontend a windowed launch builds.
type uiChoice int

const (
	uiFyne         uiChoice = iota
	uiWebview               // WebView2 host (Windows; in-proc or proc child)
	uiWebviewLinux          // detachable rave-shell window (Linux): close = child stops, process stays
)

// frontendHost is what selection asks of the host. Probes are lazy: only the OS's own probe runs.
type frontendHost struct {
	goos       string
	useWebview bool                          // features.ui.renderer != "fyne"
	compiled   bool                          // webui.Available(): cgo WebView2 host compiled in (Windows)
	webview2   func() bool                   // webui.ProbeWebview(): WebView2 runtime usable now
	linux      func() (string, string, bool) // exe, probe/why line, ok: webui.ProbeAttach + session env
}

// pickFrontend returns the frontend, the Linux shell exe (uiWebviewLinux) and the one-line reason
// when Fyne is chosen ("" for an explicit renderer="fyne" - that is not a degradation).
func pickFrontend(h frontendHost) (c uiChoice, exe, why string) {
	if !h.useWebview {
		return uiFyne, "", ""
	}
	switch h.goos {
	case "windows":
		if !h.compiled {
			return uiFyne, "", "webview host not compiled in (nocgo build)"
		}
		if !h.webview2() {
			return uiFyne, "", "WebView2 runtime not detected"
		}
		return uiWebview, "", ""
	case "linux":
		exe, line, ok := h.linux()
		if !ok {
			return uiFyne, "", "Linux window child unusable: " + line
		}
		return uiWebviewLinux, exe, ""
	}
	return uiFyne, "", "no webview host on " + h.goos
}

// linuxWindowProbe is the Linux leg of frontendHost: the attach capability probe plus a usable
// desktop session in THIS process's env (the window child gets exactly these vars).
func linuxWindowProbe(getenv func(string) string) func() (string, string, bool) {
	return func() (string, string, bool) {
		if err := sessionenv.Collect(getenv).Validate(); err != nil {
			return "", fmt.Sprintf("no desktop session (%v)", err), false
		}
		exe, ok, line := webui.ProbeAttach()
		return exe, line, ok
	}
}
