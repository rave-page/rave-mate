package app

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/module"
	"rave.page/mate/internal/sessionenv"
)

func statusCtl(t *testing.T) *appControl {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &appControl{cfg: &config.Config{}, mods: module.NewManager(logbus.New(8), ctx)}
}

func attachedCtl(t *testing.T, open bool) (*appControl, *fakeFrontend) {
	ff := &fakeFrontend{open: open}
	c := statusCtl(t)
	c.service = true
	c.attach = &uiAttach{probe: func() (string, bool, string) { return "/x/rave-shell", true, "ok" },
		build: func(string) attachFrontend { return ff }}
	c.attach.capability()
	c.attach.cur = ff
	return c, ff
}

// TestStatusStrings pins STATUS: the mode token is mode only (never "is a window up"), the ui= token
// is the host capability, window= is the window itself. classifyHolder/parseUIToken keep meaning.
func TestStatusStrings(t *testing.T) {
	const base = " | api= | signed_in=false | features=[] | running=[traktor=false studio=false]"
	svcOpen, _ := attachedCtl(t, true)
	svcClosed, _ := attachedCtl(t, false)
	svcNever, _ := attachedCtl(t, false) // never attached: no frontend built yet
	svcNever.attach.cur = nil
	winPlain := statusCtl(t)
	winPlain.ui = &fakeFrontend{}
	winLinux := statusCtl(t)
	wf := &fakeFrontend{open: false}
	winLinux.ui = wf
	winLinux.attach = newWindowedAttach(nil, "/x/rave-shell", "", wf, sessionenv.Vars{"DISPLAY": ":0"})

	cases := []struct {
		name   string
		c      *appControl
		want   string
		holder holderKind
		attach bool
	}{
		{"service+attached", svcOpen, "rave-mate service" + base + " | ui=attach | window=open", holderService, true},
		{"service+detached", svcClosed, "rave-mate service" + base + " | ui=attach | window=closed", holderService, true},
		{"service never attached", svcNever, "rave-mate service" + base + " | ui=attach | window=closed", holderService, true},
		{"windowed (Windows/Fyne)", winPlain, "rave-mate windowed" + base, holderWindowed, false},
		{"windowed Linux webview, closed", winLinux, "rave-mate windowed" + base + " | ui=attach | window=closed", holderWindowed, true},
	}
	for _, c := range cases {
		got := c.c.Status()
		if got != c.want {
			t.Errorf("%s:\n got  %q\n want %q", c.name, got, c.want)
		}
		if h := classifyHolder(got, nil); h != c.holder {
			t.Errorf("%s: classifyHolder = %d, want %d", c.name, h, c.holder)
		}
		if a, _ := parseUIToken(got); a != c.attach {
			t.Errorf("%s: parseUIToken attach = %v", c.name, a)
		}
	}
}

// ctlRoundTrip runs one ctl command through handleConn (the real wire path) and returns the reply.
func ctlRoundTrip(t *testing.T, c Control, cmd string) string {
	t.Helper()
	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close() }()
	go handleConn(c2, c)
	_ = c1.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c1.Write([]byte(cmd + "\n")); err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(c1)
	return strings.TrimSpace(string(b))
}

func TestCtlUICommandsFollowTheWindow(t *testing.T) {
	c, ff := attachedCtl(t, false)
	for _, cmd := range []string{"SNAPSHOT", "CLICK Settings", "TAP 1 2", "TYPE x", "READ a", "SET a b",
		"ACT nav x", "SCREENSHOT /tmp/a.png", "SCREENSHOT-ALL /tmp/d", "SCREENSHOT-REGION /tmp/a.png 0 0 1 1",
		"RESIZE 400x800", "TAB live", "SCROLL 10", "DRAG 1 2"} {
		if r := ctlRoundTrip(t, c, cmd); r != "error: "+noWindowReply {
			t.Errorf("detached %q = %q", cmd, r)
		}
	}
	if r := ctlRoundTrip(t, c, "STATUS"); !strings.HasPrefix(r, "rave-mate service") {
		t.Errorf("STATUS must not be gated: %q", r)
	}

	ff.mu.Lock()
	ff.open = true
	ff.mu.Unlock()
	if r := ctlRoundTrip(t, c, "SNAPSHOT"); r != "tab live" {
		t.Errorf("attached SNAPSHOT = %q", r)
	}
	if r := ctlRoundTrip(t, c, "CLICK Settings"); r != "ok" || len(ff.clicks) != 1 || ff.clicks[0] != "Settings" {
		t.Errorf("attached CLICK = %q clicks=%v", r, ff.clicks)
	}
	if r := ctlRoundTrip(t, c, "SCREENSHOT /tmp/a.png"); r != "failed: screenshot not supported by the Linux window child" {
		t.Errorf("attached SCREENSHOT = %q", r)
	}

	// Headless service with no window host (Windows/macOS service): says so, not "no match".
	plain := statusCtl(t)
	plain.service = true
	if r := ctlRoundTrip(t, plain, "CLICK x"); r != "error: no UI - running in service mode" {
		t.Errorf("hostless service CLICK = %q", r)
	}
	// Windowed without a Linux host: straight to the frontend, as before.
	win := statusCtl(t)
	wf := &fakeFrontend{}
	win.ui = wf
	if r := ctlRoundTrip(t, win, "CLICK Library"); r != "ok" {
		t.Errorf("windowed CLICK = %q", r)
	}
}

// TestShowReopensOnLastSession: a bare SHOW (second launch without a session env / old client) on a
// closed Linux window reopens it on the last attaching session; an open one is only raised.
func TestShowReopensOnLastSession(t *testing.T) {
	c := statusCtl(t)
	wf := &fakeFrontend{}
	own := sessionenv.Vars{"WAYLAND_DISPLAY": "wayland-0", "XDG_RUNTIME_DIR": "/run/user/1000"}
	c.ui = wf
	c.attach = newWindowedAttach(nil, "/x/rave-shell", "", wf, own)
	if r := ctlRoundTrip(t, c, showMsg); r != "ok" {
		t.Fatalf("SHOW = %q", r)
	}
	if len(wf.opens) != 1 || wf.opens[0]["WAYLAND_DISPLAY"] != "wayland-0" {
		t.Fatalf("SHOW did not reopen on the own session: %v", wf.opens)
	}
	// ATTACH from another session (ctl show / second launch) replaces it.
	other := sessionenv.Vars{"DISPLAY": ":1"}
	if r := c.Attach(other); r != "ok" || c.attach.lastEnv["DISPLAY"] != ":1" {
		t.Fatalf("attach = %q last=%v", r, c.attach.lastEnv)
	}
	// Service never attached: SHOW has no session to open on.
	svc, _ := attachedCtl(t, false)
	svc.attach.cur = nil
	if why := svc.attach.reshow(); !strings.Contains(why, "ctl show") {
		t.Fatalf("reshow without a session = %q", why)
	}
}

func TestShowWindowClient(t *testing.T) {
	var sent, attached []string
	send := func(cmd string) (string, error) { sent = append(sent, cmd); return "ok", nil }
	att := func(func(string) string) (string, error) { attached = append(attached, "x"); return "ok", nil }
	desk := func(k string) string {
		return map[string]string{"WAYLAND_DISPLAY": "wayland-0", "XDG_RUNTIME_DIR": "/run/user/1000"}[k]
	}
	none := func(string) string { return "" }
	if _, err := showWindow(true, desk, att, send); err != nil || len(attached) != 1 || len(sent) != 0 {
		t.Fatalf("linux desktop: attached=%v sent=%v err=%v", attached, sent, err)
	}
	if _, _ = showWindow(true, none, att, send); len(sent) != 1 || sent[0] != showMsg {
		t.Fatalf("linux ssh (no display): sent=%v", sent)
	}
	if _, _ = showWindow(false, desk, att, send); len(sent) != 2 || len(attached) != 1 {
		t.Fatalf("non-linux: sent=%v attached=%v", sent, attached)
	}
}
