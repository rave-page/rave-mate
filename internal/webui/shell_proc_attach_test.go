package webui

// Linux-attach lifecycle of a DETACHABLE procShell, against the same real loopback child process as
// the B5 gates: open → user close (procEvClosed) → reopen, the attaching session's env reaching ONLY
// the child, and a child that never comes up being stopped again instead of crash-looping.

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/sessionenv"
	"rave.page/mate/internal/ui"
)

type spawnLog struct {
	mu   sync.Mutex
	cmds []*exec.Cmd
}

func (l *spawnLog) add(c *exec.Cmd) {
	l.mu.Lock()
	l.cmds = append(l.cmds, c)
	l.mu.Unlock()
}

func (l *spawnLog) env(i int) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i >= len(l.cmds) {
		return nil
	}
	return l.cmds[i].Env
}

func (l *spawnLog) n() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.cmds)
}

// attachTestUI builds a UI over a detachable procShell whose child spawn is mk (logged).
func attachTestUI(t *testing.T, mk func() *exec.Cmd) (*UI, *procShell, *spawnLog) {
	t.Helper()
	log := logbus.New(512)
	shellLog = log
	procVirtualChild = true
	sl := &spawnLog{}
	procChildCmd = func() *exec.Cmd {
		c := mk()
		sl.add(c)
		return c
	}
	t.Cleanup(func() { procVirtualChild, procChildCmd, shellLog = false, nil, nil })
	u := &UI{svc: ui.Services{Cfg: &config.Config{}, Log: log}, log: log, active: "live",
		started: time.Now(), stop: make(chan struct{}), evalKick: make(chan struct{}, 1),
		actQ: make(chan actMsg, maxActQueue)}
	sh, ok := newProcShellWith("rave-mate test", 800, 600, u.onAction, nil, "rave-shell-unused")
	if !ok {
		t.Fatal("newProcShellWith failed")
	}
	ps := sh.(*procShell)
	u.shell = ps
	ps.onReattach = u.reattach
	ps.onDrop = u.dropFragCache
	go u.evalFlusher()
	go u.actWorker()
	t.Cleanup(func() {
		ps.terminate()
		select {
		case <-ps.done:
		case <-time.After(15 * time.Second):
			t.Error("terminate did not unblock run()")
		}
		close(u.stop)
		releaseUIState(u)
	})
	return u, ps, sl
}

func loopbackChild(t *testing.T) func() *exec.Cmd {
	return func() *exec.Cmd {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "-test.run=TestProcChildNoop")
		// DISPLAY=:99 stands for the daemon's own (stale) display var: the attach must replace it.
		cmd.Env = append(os.Environ(), procTestChildEnv+"=1", procTestModeEnv+"=", "DISPLAY=:99")
		return cmd
	}
}

func TestProcShellDetachOpenCloseReopen(t *testing.T) {
	u, ps, sl := attachTestUI(t, loopbackChild(t))
	if ps.initParams().(procInit).CloseDetaches != true {
		t.Fatal("detachable shell must ask its child for close-detaches")
	}

	// 1. first attach: the caller starts run() (UI.AttachWindow does `go u.Run`).
	v1 := sessionenv.Vars{"WAYLAND_DISPLAY": "wayland-7", "XDG_RUNTIME_DIR": "/run/user/1000"}
	ready, first := ps.attach(v1)
	if !first {
		t.Fatal("first attach must report first")
	}
	go ps.run(lbDoc, false)
	select {
	case <-ready:
	case <-time.After(20 * time.Second):
		t.Fatal("window child never ready")
	}
	if !ps.windowLive() || !u.WindowOpen() {
		t.Fatal("attached window not live")
	}
	env := sl.env(0)
	if !slices.Contains(env, "WAYLAND_DISPLAY=wayland-7") || !slices.Contains(env, "XDG_RUNTIME_DIR=/run/user/1000") {
		t.Errorf("attach env missing from child: %v", grepEnv(env))
	}
	if slices.Contains(env, "DISPLAY=:99") {
		t.Error("daemon's own DISPLAY leaked into the attached child")
	}
	if os.Getenv("WAYLAND_DISPLAY") == "wayland-7" {
		t.Error("attach env leaked into the daemon's own process env")
	}
	if got := u.Snapshot(); !strings.Contains(got, "Track A") {
		t.Fatalf("ctl through attached child = %q", got)
	}

	// 2. user closes the window: child stopped, run() + UI stay.
	ps.evClosed(nil)
	procWaitFor(t, "child stopped after close", func() bool { return !ps.host.Running() && !ps.windowLive() })
	select {
	case <-ps.done:
		t.Fatal("close ended run() - the service UI must survive a closed window")
	case <-time.After(300 * time.Millisecond):
	}
	if n := sl.n(); n != 1 {
		t.Fatalf("closed window respawned (%d spawns)", n)
	}

	// 3. reopen with a different session: fresh child, new env, page rebuilt, raised.
	v2 := sessionenv.Vars{"DISPLAY": ":1", "XDG_ACTIVATION_TOKEN": "kwin-42"}
	if err := u.AttachWindow(v2, 20*time.Second); err != nil {
		t.Fatalf("reattach: %v", err)
	}
	env = sl.env(1)
	if !slices.Contains(env, "DISPLAY=:1") || !slices.Contains(env, "XDG_ACTIVATION_TOKEN=kwin-42") || slices.Contains(env, "WAYLAND_DISPLAY=wayland-7") {
		t.Errorf("reattach env wrong: %v", grepEnv(env))
	}
	procWaitFor(t, "page served by the new child", func() bool { return strings.Contains(u.Snapshot(), "Track A") })
	if g := ps.gens.Load(); g != 2 {
		t.Errorf("generations = %d, want 2", g)
	}

	// 4. attach while open = raise only (no new child).
	if err := u.AttachWindow(v1, 5*time.Second); err != nil {
		t.Fatalf("attach while open: %v", err)
	}
	if n := sl.n(); n != 2 {
		t.Errorf("attach while open spawned a child (%d spawns)", n)
	}
}

func TestProcShellAttachFailureStops(t *testing.T) {
	// A child that exits at once never answers init - e.g. no display / no WebKitGTK.
	u, ps, sl := attachTestUI(t, func() *exec.Cmd {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		return exec.Command(exe, "-test.run=^$")
	})
	ready, first := ps.attach(sessionenv.Vars{"DISPLAY": ":0"})
	if !first {
		t.Fatal("want first")
	}
	go ps.run(lbDoc, false)
	select {
	case <-ready:
		t.Fatal("dead child reported ready")
	case <-time.After(1500 * time.Millisecond):
	}
	err := u.AttachWindow(sessionenv.Vars{"DISPLAY": ":0"}, 2*time.Second) // joins the pending attach
	if err == nil {
		t.Fatal("attach of a dead child succeeded")
	}
	t.Logf("attach error: %v", err)
	procWaitFor(t, "host stopped after the failed attach", func() bool { return !ps.host.Running() && !ps.windowLive() })
	n := sl.n()
	time.Sleep(1500 * time.Millisecond)
	if sl.n() != n {
		t.Errorf("failed attach kept respawning (%d → %d)", n, sl.n())
	}
	if n > procAttachMaxAttempts {
		t.Errorf("spawned %d times, cap %d", n, procAttachMaxAttempts)
	}
}

func grepEnv(env []string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if slices.Contains(sessionenv.Keys, k) {
			out = append(out, kv)
		}
	}
	return out
}
