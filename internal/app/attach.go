package app

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"

	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/sessionenv"
)

// Linux attach: a bare desktop launch while the headless `--service` holds the slot asks the service
// to OPEN ITS UI (ATTACH) instead of exiting with a hint. The service builds the webview frontend
// lazily on the first ATTACH and spawns the window child with the caller's session display env;
// closing the window stops only the child. .devnotes/LINUX_SHELL_ATTACH_2026-12-04.md.

// attachSupported: a headless service can open its own window for a desktop launch - Linux only
// (GTK 4 + WebKitGTK window child).
var attachSupported = runtime.GOOS == "linux"

const (
	attachCmd = "ATTACH"
	// attachReadyWait bounds how long ATTACH waits for the window to come up (GTK + WebKit start).
	attachReadyWait = 10 * time.Second
	// attachReplyWait is the client's read budget for the ATTACH reply (> attachReadyWait + probe).
	attachReplyWait = attachReadyWait + 8*time.Second
	// attachProbeRetry: a failed capability probe is re-run after this (infra may install WebKitGTK
	// while the service runs); a passing one is kept.
	attachProbeRetry = 30 * time.Second
)

// STATUS token a service appends: ui=attach | ui=probing | ui=none(<reason>).
const (
	uiTokAttach  = "ui=attach"
	uiTokProbing = "ui=probing"
	uiTokNone    = "ui=none"
)

// attachFrontend is the lazily-built UI (webui.UI) as the attacher needs it.
type attachFrontend interface {
	AttachWindow(v sessionenv.Vars, wait time.Duration) error
	Stop()
}

// uiAttach owns a service's on-demand UI: capability probe (cached) + one lazily-built frontend.
type uiAttach struct {
	log   *logbus.Bus
	probe func() (exe string, ok bool, reason string) // webui.ProbeAttach
	build func(exe string) attachFrontend             // webui.NewAttachable

	mu      sync.Mutex
	probed  bool
	capOK   bool
	capWhy  string
	capExe  string
	capAt   time.Time
	cur     attachFrontend
	stopped bool
	opMu    sync.Mutex // serializes attaches (one window, one build)
}

// capability returns the cached probe, (re)probing when none yet or a failure is stale.
func (a *uiAttach) capability() (exe string, ok bool, why string) {
	a.mu.Lock()
	if a.probed && (a.capOK || time.Since(a.capAt) < attachProbeRetry) {
		defer a.mu.Unlock()
		return a.capExe, a.capOK, a.capWhy
	}
	a.mu.Unlock()
	exe, ok, why = a.probe()
	a.mu.Lock()
	a.probed, a.capOK, a.capWhy, a.capExe, a.capAt = true, ok, why, exe, time.Now()
	a.mu.Unlock()
	if a.log != nil {
		if ok {
			a.log.Info("ui", "attach: window host available", map[string]any{"exe": exe, "probe": why})
		} else {
			a.log.Warn("ui", "attach: no window host - desktop launches get the ctl hint", map[string]any{"reason": why})
		}
	}
	return exe, ok, why
}

// statusToken is the STATUS suffix; never probes (STATUS must answer within the client's deadline).
func (a *uiAttach) statusToken() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case !a.probed, !a.capOK && time.Since(a.capAt) >= attachProbeRetry:
		// stale failure: let the next launch try ATTACH, which re-probes (WebKitGTK installed since)
		return uiTokProbing
	case a.capOK:
		return uiTokAttach
	}
	return uiTokNone + "(" + strings.NewReplacer("|", "/", ")", "]", "\n", " ").Replace(a.capWhy) + ")"
}

// attach opens (or raises) the window for session v. Reply line: "ok" | "unavailable: <why>" |
// "failed: <why>".
func (a *uiAttach) attach(v sessionenv.Vars) string {
	a.opMu.Lock()
	defer a.opMu.Unlock()
	exe, ok, why := a.capability()
	if !ok {
		return "unavailable: " + why
	}
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return "unavailable: service stopping"
	}
	if a.cur == nil {
		a.cur = a.build(exe)
	}
	f := a.cur
	a.mu.Unlock()
	if err := f.AttachWindow(v, attachReadyWait); err != nil {
		if a.log != nil {
			a.log.Error("ui", "attach: window did not open", map[string]any{"error": err.Error()})
		}
		return "failed: " + err.Error()
	}
	if a.log != nil {
		a.log.Info("ui", "attach: window open", nil)
	}
	return "ok"
}

// stop tears the frontend down (service shutdown).
func (a *uiAttach) stop() {
	a.mu.Lock()
	a.stopped = true
	f := a.cur
	a.mu.Unlock()
	if f != nil {
		f.Stop()
	}
}

// parseUIToken reads a holder's STATUS ui token: attach = it can host a window (or is still
// probing - ATTACH then probes itself); why = the reason when it cannot. No token = a service build
// that predates attach.
func parseUIToken(status string) (attach bool, why string) {
	for _, f := range strings.Split(status, "|") {
		f = strings.TrimSpace(f)
		switch {
		case f == uiTokAttach || f == uiTokProbing:
			return true, ""
		case strings.HasPrefix(f, uiTokNone):
			return false, strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(f, uiTokNone), "("), ")")
		}
	}
	return false, "the running service predates window attach (update it)"
}

// requestAttach sends ATTACH with this process's session env. reply "ok" = window open.
func requestAttach(getenv func(string) string) (string, error) {
	v := sessionenv.Collect(getenv)
	if err := v.Validate(); err != nil {
		return "", fmt.Errorf("session environment: %w", err)
	}
	tok, err := v.Encode()
	if err != nil {
		return "", err
	}
	out, err := SendMultiTimeout(attachCmd+" "+tok, attachReplyWait)
	return strings.TrimSpace(out), err
}
