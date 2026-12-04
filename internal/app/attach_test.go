package app

import (
	"bufio"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"rave.page/mate/internal/sessionenv"
)

type fakeFrontend struct {
	frontend // ctl seam; methods a test does not override panic (never reached)
	mu       sync.Mutex
	opens    []sessionenv.Vars
	fail     error
	stopped  bool
	open     bool
	clicks   []string
}

func (f *fakeFrontend) WindowOpen() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open
}

func (f *fakeFrontend) Snapshot() string { return "tab live\n" }

func (f *fakeFrontend) Click(q string) bool {
	f.mu.Lock()
	f.clicks = append(f.clicks, q)
	f.mu.Unlock()
	return true
}

func (f *fakeFrontend) Screenshot(string) error {
	return errors.New("screenshot not supported by the Linux window child")
}

func (f *fakeFrontend) AttachWindow(v sessionenv.Vars, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opens = append(f.opens, v)
	f.open = f.fail == nil
	return f.fail
}

func (f *fakeFrontend) Stop() {
	f.mu.Lock()
	f.stopped = true
	f.mu.Unlock()
}

func TestUIAttachLazyBuildReuse(t *testing.T) {
	builds := 0
	ff := &fakeFrontend{}
	a := &uiAttach{
		probe: func() (string, bool, string) { return "/x/rave-shell", true, "ok webkitgtk-6.0" },
		build: func(exe string) attachFrontend {
			if exe != "/x/rave-shell" {
				t.Errorf("built with exe %q", exe)
			}
			builds++
			return ff
		},
	}
	if tok := a.statusToken(); tok != uiTokProbing {
		t.Fatalf("before probe token = %q", tok)
	}
	if builds != 0 {
		t.Fatal("frontend built before any attach (must be lazy)")
	}
	v := sessionenv.Vars{"WAYLAND_DISPLAY": "wayland-0"}
	for i := 0; i < 3; i++ { // open, (close happens in the frontend), reopen, raise
		if r := a.attach(v); r != "ok" {
			t.Fatalf("attach %d = %q", i, r)
		}
	}
	if builds != 1 || len(ff.opens) != 3 {
		t.Fatalf("builds=%d opens=%d, want 1/3", builds, len(ff.opens))
	}
	if tok := a.statusToken(); tok != uiTokAttach {
		t.Fatalf("token = %q", tok)
	}
	ff.fail = errors.New("window child did not come up: no display")
	if r := a.attach(v); !strings.HasPrefix(r, "failed: ") || !strings.Contains(r, "no display") {
		t.Fatalf("failed attach reply = %q", r)
	}
	a.stop()
	if !ff.stopped {
		t.Fatal("stop did not stop the frontend")
	}
	if r := a.attach(v); !strings.HasPrefix(r, "unavailable") {
		t.Fatalf("attach after stop = %q", r)
	}
}

func TestUIAttachUnavailableCachedThenRetried(t *testing.T) {
	probes := 0
	ok := false
	a := &uiAttach{
		probe: func() (string, bool, string) {
			probes++
			if ok {
				return "/x/rave-shell", true, "ok"
			}
			return "", false, "libwebkitgtk-6.0.so.4: cannot open shared object file"
		},
		build: func(string) attachFrontend { return &fakeFrontend{} },
	}
	r := a.attach(sessionenv.Vars{"DISPLAY": ":0"})
	if !strings.HasPrefix(r, "unavailable: libwebkitgtk-6.0.so.4") {
		t.Fatalf("reply = %q", r)
	}
	_ = a.attach(sessionenv.Vars{"DISPLAY": ":0"})
	if probes != 1 {
		t.Fatalf("failed probe not cached: %d probes", probes)
	}
	tok := a.statusToken()
	if attach, why := parseUIToken("rave-mate service | api=x | " + tok); attach || !strings.Contains(why, "libwebkitgtk-6.0.so.4") {
		t.Fatalf("token %q parsed as attach=%v why=%q", tok, attach, why)
	}
	// Infra installs WebKitGTK while the service runs: the stale failure is re-probed.
	ok = true
	a.mu.Lock()
	a.capAt = time.Now().Add(-2 * attachProbeRetry)
	a.mu.Unlock()
	if tok := a.statusToken(); tok != uiTokProbing {
		t.Fatalf("stale failure must invite a re-probe, token = %q", tok)
	}
	if r := a.attach(sessionenv.Vars{"DISPLAY": ":0"}); r != "ok" {
		t.Fatalf("after install: %q", r)
	}
}

func TestParseUIToken(t *testing.T) {
	cases := []struct {
		st      string
		attach  bool
		whyPart string
	}{
		{"rave-mate service | api=x | ui=attach", true, ""},
		{"rave-mate service | api=x | build=9 | update=idle | ui=probing", true, ""},
		{"rave-mate service | api=x | ui=none(window child (rave-shell) not in this build)", false, "not in this build"},
		{"rave-mate service | api=x | signed_in=true", false, "predates"},
	}
	for _, c := range cases {
		a, why := parseUIToken(c.st)
		if a != c.attach || !strings.Contains(why, c.whyPart) {
			t.Errorf("parseUIToken(%q) = %v,%q", c.st, a, why)
		}
	}
	// a reason can never break the STATUS framing
	a := &uiAttach{probed: true, capWhy: "a|b) c\nd"}
	if tok := a.statusToken(); strings.ContainsAny(tok[len(uiTokNone)+1:len(tok)-1], "|)\n") {
		t.Fatalf("unsanitized token %q", tok)
	}
}

func TestProcNetUID(t *testing.T) {
	// Real /proc/net/tcp shape: client 127.0.0.1:51234 -> server 127.0.0.1:47620, uid 1000; the
	// accepted server-side socket (uid 0 here) must not be the one matched.
	dump := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:BA04 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1 1 0000000000000000 100 0 0 10 0
   1: 0100007F:BA04 0100007F:C822 01 00000000:00000000 00:00000000 00000000     0        0 2 1 0000000000000000 20 4 30 10 -1
   2: 0100007F:C822 0100007F:BA04 01 00000000:00000000 00:00000000 00000000  1000        0 3 1 0000000000000000 20 4 30 10 -1
`
	client := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0xC822}
	server := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 47620}
	uid, err := procNetUID(dump, client, server)
	if err != nil || uid != 1000 {
		t.Fatalf("uid=%d err=%v, want 1000", uid, err)
	}
	if _, err := procNetUID(dump, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}, server); err == nil {
		t.Fatal("unknown socket must fail closed")
	}
	if _, err := procNetUID(dump, &net.TCPAddr{IP: net.IPv6loopback, Port: 1}, server); err == nil {
		t.Fatal("IPv6 must fail closed")
	}
}

// TestHandleConnAttachRefusesNonTCPPeer: ATTACH without a verifiable same-uid TCP peer (net.Pipe here,
// or any non-Linux host) is refused before the env is even parsed - Control.Attach never runs.
func TestHandleConnAttachRefusesNonTCPPeer(t *testing.T) {
	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close() }()
	go handleConn(c2, nil) // nil Control: reaching Attach would panic
	tok, err := sessionenv.Vars{"DISPLAY": ":0"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	_ = c1.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c1.Write([]byte(attachCmd + " " + tok + "\n")); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(c1).ReadString('\n')
	if !strings.HasPrefix(line, "refused: ") {
		t.Fatalf("reply = %q, want refused", line)
	}
}

// TestWindowedReshowUsesOwnSession: windowed Linux webview - a bare SHOW (no session env) on a closed
// window reopens it on the instance's own session; an ATTACH from another session replaces that.
func TestWindowedReshowUsesOwnSession(t *testing.T) {
	ff := &fakeFrontend{}
	own := sessionenv.Vars{"WAYLAND_DISPLAY": "wayland-0"}
	c := &appControl{attach: newWindowedAttach(nil, "/x/rave-shell", "", ff, own)}
	c.Show()
	if len(ff.opens) != 1 || ff.opens[0]["WAYLAND_DISPLAY"] != "wayland-0" {
		t.Fatalf("SHOW did not reopen on own session: %v", ff.opens)
	}
	if r := c.Attach(sessionenv.Vars{"DISPLAY": ":1"}); r != "ok" || c.attach.lastEnv["DISPLAY"] != ":1" {
		t.Fatalf("attach = %q last=%v", r, c.attach.lastEnv)
	}
	if why := (&uiAttach{probed: true, capOK: true, cur: ff}).reshow(); !strings.Contains(why, "ctl show") {
		t.Fatalf("reshow without a session = %q", why)
	}
}
