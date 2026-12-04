package desktopentry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRender(t *testing.T) {
	d := Render("/home/dj/.local/share/rave-mate/rave-mate")
	for _, want := range []string{
		"[Desktop Entry]\n", "Type=Application\n",
		"Exec=/home/dj/.local/share/rave-mate/rave-mate\n", // bare binary: no --service/--takeover
		"Icon=rave-mate\n", "StartupWMClass=rave-mate\n", "StartupNotify=true\n", "Terminal=false\n",
	} {
		if !strings.Contains(d, want) {
			t.Errorf("missing %q in\n%s", want, d)
		}
	}
	if strings.Contains(d, "--") {
		t.Errorf("Exec must be the bare binary:\n%s", d)
	}
}

func TestQuoteExec(t *testing.T) {
	cases := map[string]string{
		"/opt/rave-mate/rave-mate":      "/opt/rave-mate/rave-mate",
		"/home/a b/rave-mate":           `"/home/a b/rave-mate"`,
		`/x/$HOME"q/rm`:                 `"/x/\$HOME\"q/rm"`,
		"/x/100%/rm":                    "/x/100%%/rm",
		"/x/back`tick/rm":               "\"/x/back\\`tick/rm\"",
		`/x/back\slash/rm`:              `"/x/back\\slash/rm"`,
		"/x/semi;colon/rm":              `"/x/semi;colon/rm"`,
		"/home/dj/.local/bin/rave-mate": "/home/dj/.local/bin/rave-mate",
	}
	for in, want := range cases {
		if got := quoteExec(in); got != want {
			t.Errorf("quoteExec(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPathsFor(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	p, err := PathsFor(get, "/home/dj")
	if err != nil {
		t.Fatal(err)
	}
	if p.Desktop != filepath.Join("/home/dj", ".local", "share", "applications", "rave-mate.desktop") {
		t.Errorf("desktop = %s", p.Desktop)
	}
	env["XDG_DATA_HOME"] = t.TempDir() // absolute on every OS
	if p, _ = PathsFor(get, "/home/dj"); !strings.HasPrefix(p.Icon, env["XDG_DATA_HOME"]) {
		t.Errorf("XDG_DATA_HOME ignored: %s", p.Icon)
	}
	env["XDG_DATA_HOME"] = "relative/dir" // spec: relative = invalid, ignore
	if p, _ = PathsFor(get, "/home/dj"); strings.HasPrefix(p.Icon, "relative") {
		t.Errorf("relative XDG_DATA_HOME used: %s", p.Icon)
	}
}

func TestInstallUninstall(t *testing.T) {
	dir := t.TempDir()
	p := Paths{Desktop: filepath.Join(dir, "applications", "rave-mate.desktop"), Icon: filepath.Join(dir, "icons", "rave-mate.png")}
	exe, err := filepath.Abs(filepath.Join(dir, "rave-mate"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Install(p, exe, []byte("\x89PNG")); err != nil {
		t.Fatal(err)
	}
	d, err := os.ReadFile(p.Desktop)
	if err != nil || !strings.Contains(string(d), "Icon=rave-mate") {
		t.Fatalf("desktop file: %v %q", err, d)
	}
	if err := Install(p, "rave-mate", nil); err == nil {
		t.Error("relative exe accepted")
	}
	if err := Uninstall(p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.Desktop); !os.IsNotExist(err) {
		t.Error("desktop file left behind")
	}
	if err := Uninstall(p); err != nil {
		t.Errorf("second uninstall: %v", err)
	}
}
