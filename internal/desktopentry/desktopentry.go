// Package desktopentry installs the freedesktop launcher for rave-mate (Linux): a per-user
// rave-mate.desktop whose Exec is the bare binary - with the headless service running, that launch
// opens the service's window (Linux attach); without it, rave-mate starts windowed. Writes ONLY
// under $XDG_DATA_HOME (~/.local/share): applications/ + icons/hicolor/512x512/apps/. Never touches
// systemd units (internal/service/unitguard.go). System-wide installs: contrib/linux/.
package desktopentry

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ID is the desktop file id and icon name. It equals the shell child's Wayland app_id / X11
// WM_CLASS (linshell.zig g_set_prgname), which is how the compositor maps the window to this entry.
const ID = "rave-mate"

// Render returns the .desktop file for exe.
func Render(exe string) string {
	q := quoteExec(exe)
	var b strings.Builder
	b.WriteString("[Desktop Entry]\n")
	b.WriteString("Type=Application\n")
	b.WriteString("Version=1.5\n")
	b.WriteString("Name=rave-mate\n")
	b.WriteString("GenericName=DJ / VJ live suite\n")
	b.WriteString("Comment=Open rave-mate - shows the running background service's window\n")
	b.WriteString("Exec=" + q + "\n")
	b.WriteString("TryExec=" + tryExecValue(exe) + "\n")
	b.WriteString("Icon=" + ID + "\n")
	b.WriteString("Terminal=false\n")
	b.WriteString("Categories=AudioVideo;Audio;Video;\n")
	b.WriteString("Keywords=dj;vj;stream;traktor;vr;\n")
	// StartupNotify: the launcher hands the session's XDG_ACTIVATION_TOKEN to rave-mate, which
	// forwards it to the window child, so the opened window may take focus on Wayland.
	b.WriteString("StartupNotify=true\n")
	b.WriteString("StartupWMClass=" + ID + "\n")
	b.WriteString("SingleMainWindow=true\n")
	return b.String()
}

// quoteExec quotes an Exec program path per the Desktop Entry spec: reserved characters force
// double quotes, inside which " ` $ \ are backslash-escaped; a literal % is doubled.
func quoteExec(p string) string {
	p = strings.ReplaceAll(p, "%", "%%")
	if !strings.ContainsAny(p, " \t\n\"'\\><~|&;$*?#()`") {
		return p
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", `$`, `\$`)
	return `"` + r.Replace(p) + `"`
}

// tryExecValue is the TryExec value: a plain string (escape-only, never quoted).
func tryExecValue(p string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(p)
}

// Paths are the files Install writes.
type Paths struct {
	Desktop string
	Icon    string
}

// PathsFor resolves the per-user locations ($XDG_DATA_HOME, else ~/.local/share).
func PathsFor(getenv func(string) string, home string) (Paths, error) {
	base := getenv("XDG_DATA_HOME")
	if base == "" || !filepath.IsAbs(base) {
		if home == "" {
			return Paths{}, errors.New("no home directory")
		}
		base = filepath.Join(home, ".local", "share")
	}
	return Paths{
		Desktop: filepath.Join(base, "applications", ID+".desktop"),
		Icon:    filepath.Join(base, "icons", "hicolor", "512x512", "apps", ID+".png"),
	}, nil
}

// Install writes the launcher for exe + the 512 px PNG icon (atomic per file).
func Install(p Paths, exe string, iconPNG []byte) error {
	if !filepath.IsAbs(exe) {
		return errors.New("exe must be an absolute path: " + exe)
	}
	if err := writeAtomic(p.Icon, iconPNG, 0o644); err != nil {
		return err
	}
	return writeAtomic(p.Desktop, []byte(Render(exe)), 0o644)
}

// Uninstall removes what Install wrote (missing files are fine).
func Uninstall(p Paths) error {
	var errs []error
	for _, f := range []string{p.Desktop, p.Icon} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
