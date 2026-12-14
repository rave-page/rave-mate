package webui

// Linux attach: a headless `--service` daemon opens the webview window on demand for a desktop
// launch (ATTACH ctl command, internal/app/attach.go). The window child is the Zig rave-shell
// (native/zigui/src/shell/linshell.zig: GTK 4 + WebKitGTK 6.0, dlopen'ed) behind the unchanged PSH1
// contract; the procShell is DETACHABLE: closing the window stops the child, the service and the UI
// state stay, the next attach spawns a fresh child with that session's display env.
// .devnotes/LINUX_SHELL_ATTACH_2026-12-04.md.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"rave.page/mate/internal/i18n"
	"rave.page/mate/internal/sessionenv"
	"rave.page/mate/internal/sysexec"
	"rave.page/mate/internal/sysnotify"
	"rave.page/mate/internal/ui"
)

// attachProbeTimeout bounds one `rave-shell --probe` (a dlopen + dlsym sweep; ms in practice).
const attachProbeTimeout = 5 * time.Second

// AttachShellExe resolves the window child for attach: $RAVE_MATE_SHELL_EXE, the embedded child
// (extracted, hash-stamped - always this build's), then rave-shell beside the daemon.
func AttachShellExe() (string, error) {
	var cands []string
	if p := os.Getenv(zigShellExeEnv); p != "" {
		cands = append(cands, p)
	} else {
		p, err := stagedShellExe()
		if err != nil {
			return "", err
		}
		if p != "" {
			cands = append(cands, p)
		}
		if self, err := os.Executable(); err == nil {
			cands = append(cands, filepath.Join(filepath.Dir(self), zigShellExeName()))
		}
	}
	for _, p := range cands {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", errors.New("window child (rave-shell) not in this build")
}

// zigShellExeEnv overrides where the rave-shell exe is looked for (dev/test convenience).
const zigShellExeEnv = "RAVE_MATE_SHELL_EXE"

// ProbeAttach reports whether this host can open an attached window: Linux, a window child present,
// and its `--probe` (dlopen GTK 4 + WebKitGTK 6.0, resolve every symbol it calls) passing. reason
// is the one-line why-not (shown in the launch hint).
func ProbeAttach() (exe string, ok bool, reason string) {
	if runtime.GOOS != "linux" {
		return "", false, "attach is Linux-only"
	}
	exe, err := AttachShellExe()
	if err != nil {
		return "", false, err.Error()
	}
	ok, reason = runProbe(exe)
	return exe, ok, reason
}

// runProbe runs `exe --probe`: exit 0 + "ok ..." = usable; else the child's first output line.
func runProbe(exe string) (bool, string) {
	ctx, cancel := context.WithTimeout(context.Background(), attachProbeTimeout)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, exe, "--probe")
	sysexec.Hide(cmd)
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	line := firstLine(out.String())
	if err == nil && strings.HasPrefix(line, "ok") {
		return true, line
	}
	if line == "" && err != nil {
		line = err.Error()
	}
	return false, line
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) > 240 {
		s = s[:240]
	}
	return s
}

// NewAttachable builds the webview UI a headless service opens on demand, with exe as its
// detachable window child. Nothing spawns until AttachWindow.
func NewAttachable(svc ui.Services, exe string) *UI {
	svc.BackgroundLaunch = false // every attach is a user launch
	return newUI(svc, exe)
}

// NewWindowed builds the WINDOWED Linux webview UI: exe is its detachable window child. Closing the
// window stops only the child (the app-owned tray stays - the process keeps running, "tray app, not
// quit-on-close"); a second launch re-attaches with its session env. main drives RunWindow.
func NewWindowed(svc ui.Services, exe string) *UI {
	u := newUI(svc, exe)
	u.ownsRun = true
	if ps, ok := u.shell.(*procShell); ok {
		var once sync.Once
		ps.onClosed = func() {
			once.Do(func() { _ = sysnotify.Send(i18n.T("tray.closedTitle"), i18n.T("tray.closedBody")) })
		}
	}
	return u
}

// RunWindow opens the first window on session v (unless startHidden) and blocks until Stop -
// window closes in between do not return. activation follows svc.BackgroundLaunch (focuspolicy.go).
func (u *UI) RunWindow(v sessionenv.Vars, startHidden bool) {
	if ps, ok := u.shell.(*procShell); ok && ps.detachable && !startHidden {
		ps.attachAs(v, !u.svc.BackgroundLaunch)
	}
	u.Run(startHidden)
}

// AttachWindow opens the window for session env v (or raises the open one) and waits up to wait
// for it to come up. A child that does not come up is stopped again and the reason returned.
func (u *UI) AttachWindow(v sessionenv.Vars, wait time.Duration) error {
	ps, ok := u.shell.(*procShell)
	if !ok || !ps.detachable {
		return errors.New("no detachable window host")
	}
	ready, first := ps.attach(v)
	if first && !u.ownsRun {
		go u.Run(false)
	}
	select {
	case <-ready:
		return nil
	case <-u.stop:
		return errors.New("UI stopped")
	case <-time.After(wait):
	}
	_, _, _, lastErr := ps.Stats()
	ps.detach()
	if lastErr == "" {
		lastErr = "no window within " + wait.String()
	}
	return errors.New("window child did not come up: " + lastErr)
}

// WindowOpen reports the attached window is up.
func (u *UI) WindowOpen() bool {
	ps, ok := u.shell.(*procShell)
	return ok && ps.detachable && ps.windowLive()
}
