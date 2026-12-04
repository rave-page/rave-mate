package main

import (
	"fmt"
	"os"
	"runtime"

	"rave.page/mate/internal/desktopentry"
	"rave.page/mate/internal/ui"
)

// runDesktopCmd handles install-desktop / uninstall-desktop: the per-user freedesktop launcher
// (Linux). Exec = this binary, bare - so a desktop launch opens the running service's window.
func runDesktopCmd(cmd string, args []string) int {
	if runtime.GOOS != "linux" {
		fmt.Fprintln(os.Stderr, cmd+": Linux only")
		return 2
	}
	home, _ := os.UserHomeDir()
	p, err := desktopentry.PathsFor(os.Getenv, home)
	if err != nil {
		fmt.Fprintln(os.Stderr, cmd+":", err)
		return 1
	}
	if cmd == "uninstall-desktop" {
		if err := desktopentry.Uninstall(p); err != nil {
			fmt.Fprintln(os.Stderr, cmd+":", err)
			return 1
		}
		fmt.Println("removed", p.Desktop, "and", p.Icon)
		return 0
	}
	exe, err := os.Executable()
	if len(args) == 2 && args[0] == "--exec" { // e.g. a stable symlink in ~/.local/bin
		exe, err = args[1], nil
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, cmd+":", err)
		return 1
	}
	if err := desktopentry.Install(p, exe, ui.IconPNG()); err != nil {
		fmt.Fprintln(os.Stderr, cmd+":", err)
		return 1
	}
	fmt.Println("installed", p.Desktop, "(Exec="+exe+") and", p.Icon)
	return 0
}
