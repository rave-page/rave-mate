package webui

// WINDOWED Linux webview (NewWindowed/RunWindow): main owns run(); the first window follows the
// launch's activation policy (self-relaunch = no focus steal); close keeps run(); a start-hidden
// instance spawns nothing until an attach. Same loopback child as the attach gates.

import (
	"sync"
	"testing"
	"time"

	"rave.page/mate/internal/sessionenv"
)

type showRec struct {
	mu    sync.Mutex
	shows []bool // Activate of every show frame written to the child
}

func (r *showRec) wrap(ps *procShell) {
	ps.sendFn = func(ev string, data any) error {
		if m, ok := data.(procShow); ok && ev == procEvShow {
			r.mu.Lock()
			r.shows = append(r.shows, m.Activate)
			r.mu.Unlock()
		}
		return ps.host.Send(ev, data)
	}
}

func (r *showRec) activations() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, a := range r.shows {
		if a {
			n++
		}
	}
	return n
}

func TestProcShellWindowedBackgroundFirstWindow(t *testing.T) {
	u, ps, sl := attachTestUI(t, loopbackChild(t))
	u.ownsRun = true
	rec := &showRec{}
	rec.wrap(ps)
	closed := make(chan struct{}, 1)
	ps.onClosed = func() { closed <- struct{}{} }

	// guardian / self-update relaunch: window comes up, never activated.
	ready, first := ps.attachAs(sessionenv.Vars{"DISPLAY": ":0"}, false)
	if !first {
		t.Fatal("want first")
	}
	go ps.run(lbDoc, false) // main's RunWindow → Run
	select {
	case <-ready:
	case <-time.After(20 * time.Second):
		t.Fatal("window never ready")
	}
	time.Sleep(300 * time.Millisecond)
	if n := rec.activations(); n != 0 {
		t.Fatalf("background first window activated %d times", n)
	}

	// user closes it: process (run) stays, closed hook fires once.
	ps.evClosed(nil)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("onClosed not called")
	}
	procWaitFor(t, "child stopped", func() bool { return !ps.host.Running() && !ps.windowLive() })
	select {
	case <-ps.done:
		t.Fatal("window close ended run() - windowed Linux must keep running")
	case <-time.After(300 * time.Millisecond):
	}

	// second launch (ATTACH with its session): reopened in front, run() not started twice.
	if err := u.AttachWindow(sessionenv.Vars{"WAYLAND_DISPLAY": "wayland-1"}, 20*time.Second); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	procWaitFor(t, "reopen activates", func() bool { return rec.activations() == 1 })
	if n := sl.n(); n != 2 {
		t.Fatalf("spawns = %d, want 2", n)
	}
}

func TestProcShellWindowedStartHidden(t *testing.T) {
	u, ps, sl := attachTestUI(t, loopbackChild(t))
	u.ownsRun = true
	go ps.run(lbDoc, true) // StartHidden: no window, no child
	procWaitFor(t, "run entered", func() bool {
		ps.mu.Lock()
		defer ps.mu.Unlock()
		return ps.everRun
	})
	time.Sleep(500 * time.Millisecond)
	if n := sl.n(); n != 0 || ps.host.Running() {
		t.Fatalf("start-hidden spawned a child (%d)", n)
	}
	if err := u.AttachWindow(sessionenv.Vars{"DISPLAY": ":0"}, 20*time.Second); err != nil {
		t.Fatalf("first show of a start-hidden instance: %v", err)
	}
	if n := sl.n(); n != 1 || !u.WindowOpen() {
		t.Fatalf("spawns=%d open=%v", n, u.WindowOpen())
	}
}
