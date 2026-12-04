package webui

// Focus policy (2026-12-03 live-set focus steal, .devnotes/FOCUS_STEAL_2026-12-04.md): the window
// takes foreground/keyboard focus ONLY on an explicit user request - tray Open / menu / balloon
// click, second-instance launch, ctl show (UI.Show), or a user-started launch. Startup after a
// self-relaunch (update, GPU fault, guardian crash), child respawn, toasts and background events
// reveal without activating. Mirrored in native/zigui/src/shell/winshell.zig (showMode).

const (
	swShow           = 5 // SW_SHOW: activates
	swShowNoActivate = 4 // SW_SHOWNOACTIVATE: first reveal of a never-shown window
	swShowNA         = 8 // SW_SHOWNA: current state, no activation (minimized stays minimized)
)

// showMode maps a show request to the Win32 show command + whether to SetForegroundWindow.
func showMode(activate bool) (sw int, foreground bool) {
	if activate {
		return swShow, true
	}
	return swShowNA, false
}

// launchActivates reports whether the first window of this instance may take focus: only a
// user-started, non-tray launch does.
func launchActivates(startHidden, bgLaunch bool) bool { return !startHidden && !bgLaunch }
