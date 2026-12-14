// Package tray is rave-mate's native system-tray helper menu for the webview renderer (the Fyne
// renderer keeps its own desktop.App tray). A tray icon whose right-click menu surfaces Open /
// contextual items / Check for updates / Quit. Windows uses Shell_NotifyIcon (pure stdlib syscall,
// no new dep); Linux drives the Zig tray host (`rave-shell --tray`: StatusNotifierItem + dbusmenu,
// native/zigui/src/shell/lintray.zig) over stdio; other OSes are a no-op stub. Ported from
// rave-app/internal/tray. See tray_windows.go / tray_linux.go / tray_other.go.
package tray

// Options configures the tray. Labels are supplied by the caller (already localized). All
// callbacks are optional and run off the tray's message loop; a nil callback omits its menu item.
type Options struct {
	Tooltip        string
	OpenLabel      string
	CheckLabel     string
	QuitLabel      string
	OnShow         func()
	OnCheckUpdates func()
	OnQuit         func()
	// UpdateLabel is consulted each time the menu opens: a non-empty return adds a
	// state-dependent update item ("Download update X", "Install update", "Restart to finish
	// update") wired to OnUpdate. "" (or nil func) omits the item - no dead chrome when
	// up to date.
	UpdateLabel func() string
	OnUpdate    func()
	// Items is consulted each time the menu is built (Windows: on open; Linux: on open + a slow
	// poll): contextual controls between Open and the update/quit block. nil = none.
	Items func() []Item
	// HostExe is the Linux tray host (rave-shell). "" = no tray on Linux (Start is a no-op).
	HostExe string
	// IconPNG is the tray icon on Linux (the host has no icon resource of its own).
	IconPNG []byte
}

// Item is one contextual menu entry. A Separator ignores every other field; Children make it a
// submenu (its own OnClick is ignored). OnClick runs off the tray's loop.
type Item struct {
	Label     string
	Separator bool
	Checkable bool // draws a checkmark slot; Checked = ticked
	Checked   bool
	Disabled  bool
	Children  []Item
	OnClick   func()
}
