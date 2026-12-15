package webui

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/i18n"
	"rave.page/mate/internal/mediaroute"
	"rave.page/mate/internal/ndiout"
	"rave.page/mate/internal/testcard"
	"rave.page/mate/internal/ui"
)

// capRoutes is a ReceiveControl + SourceCapper fake: one active receive, records cap pushes.
type capRoutes struct {
	mu   sync.Mutex
	set  [][2]int
	recv []mediaroute.Receive
}

func (c *capRoutes) Start(context.Context)                         {}
func (c *capRoutes) RemoteVideoSources() []mediaroute.RemoteSource { return nil }
func (c *capRoutes) Receives() []mediaroute.Receive                { return c.recv }
func (c *capRoutes) StartReceive(string, string) (string, error)   { return "", nil }
func (c *capRoutes) StopReceive(string)                            {}
func (c *capRoutes) FrameShot(string, int, int, int, [4]int) (mediaroute.FrameShot, error) {
	return mediaroute.FrameShot{}, nil
}
func (c *capRoutes) Testcard(string, int, int, int) (testcard.Report, error) {
	return testcard.Report{}, nil
}
func (c *capRoutes) SetSourceCaps(_, _ string, k, f int) error {
	c.mu.Lock()
	c.set = append(c.set, [2]int{k, f})
	c.mu.Unlock()
	return nil
}

// An active receive renders both cap selects at the stored values (a non-preset ctl value is kept as
// an option), and picking one axis pushes it with the other axis unchanged.
func TestPeersRecvCapsStateAndAction(t *testing.T) {
	cfg := &config.Config{}
	cfg.Features.MediaLink.RememberedReceives = []config.RememberedReceive{
		{Peer: "node1", SourceID: "spout:cam", Name: "cam", MaxKbps: 12500, MaxFPS: 30}}
	rt := &capRoutes{recv: []mediaroute.Receive{{Session: "s1", Peer: "node1", SourceID: "spout:cam", Name: "cam"}}}
	u := &UI{svc: ui.Services{Cfg: cfg, MediaRoutes: rt}}
	st := u.peerRecvState(func(s string) string { return s })
	if len(st.Rows) != 1 || !st.Rows[0].Caps || st.Note == "" {
		t.Fatalf("active receive must carry caps + note: %+v", st)
	}
	r := st.Rows[0]
	if r.Kbps.CurLabel == "" || r.FPS.CurLabel != "30" {
		t.Fatalf("current labels: kbps %q fps %q", r.Kbps.CurLabel, r.FPS.CurLabel)
	}
	opts := capKbpsOptions(12500)
	if opts[0][0] != "0" || opts[5][0] != "12000" || opts[6][0] != "12500" || opts[7][0] != "20000" {
		t.Fatalf("non-preset 12500 not kept in order: %v", opts)
	}
	if opts[1] != [2]string{"1000", "1 Mbps"} || opts[2] != [2]string{"2000", "2 Mbps"} { // webcam presets
		t.Fatalf("low presets missing: %v", opts)
	}
	u.mediaSetCap("node1/spout:cam", "8000", true)
	deadline := time.Now().Add(2 * time.Second)
	for {
		rt.mu.Lock()
		n := len(rt.set)
		rt.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cap pick never reached the media plane")
		}
		time.Sleep(5 * time.Millisecond)
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.set[0] != [2]int{8000, 30} {
		t.Fatalf("pushed %v, want 8000 kbps with fps 30 kept", rt.set[0])
	}
}

// ndiRoutes adds the NDI surface (app rememberingReceives) to capRoutes.
type ndiRoutes struct {
	capRoutes
	cfg    *config.Config
	st     ndiout.Status
	live   bool
	global []bool
}

func (n *ndiRoutes) SetReceiveNDI(peer, src string, on bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cfg.Features.MediaLink.SetReceiveNDI(peer, src, on)
	return nil
}
func (n *ndiRoutes) SetNDIOutput(enabled bool, _ int) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.global = append(n.global, enabled)
	return nil
}
func (n *ndiRoutes) NDIStatus() (ndiout.Status, bool) { return n.st, n.live }

// An active receive carries the NDI chip (pressed state = selection) + the child's sender state;
// the chip action flips the selection; the settings switch goes through the receive control.
func TestPeersRecvNDIChip(t *testing.T) {
	cfg := &config.Config{}
	cfg.Features.MediaLink.RememberedReceives = []config.RememberedReceive{{Peer: "node1", SourceID: "webcam", Name: "cam", Dest: "cam"}}
	recv := mediaroute.Receive{Session: "s1", Peer: "node1", SourceID: "webcam", Name: "cam", Dest: "cam"}
	rt := &ndiRoutes{capRoutes: capRoutes{recv: []mediaroute.Receive{recv}}, cfg: cfg}
	u := &UI{svc: ui.Services{Cfg: cfg, MediaRoutes: rt}}
	row := func() peerNDISt {
		t.Helper()
		st := u.peerRecvState(func(s string) string { return s })
		if len(st.Rows) != 1 || st.Rows[0].NDI == nil {
			t.Fatalf("active receive without NDI line: %+v", st)
		}
		return *st.Rows[0].NDI
	}
	if n := row(); n.On || n.Act != "media-ndi:node1/webcam" || n.State != i18n.T("peers.ndiOff") {
		t.Fatalf("off: %+v", n)
	}
	html := peerRecvHTML(u.peerRecvState(func(s string) string { return s }))
	if !strings.Contains(html, `<button class="rp-chip" type=button aria-pressed=false data-act="media-ndi:node1/webcam">`) {
		t.Fatalf("chip markup: %s", html)
	}
	u.mediaToggleNDI("node1/webcam")
	deadline := time.Now().Add(2 * time.Second)
	for !func() bool {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return cfg.Features.MediaLink.ReceiveNDI("node1", "webcam")
	}() {
		if time.Now().After(deadline) {
			t.Fatal("chip never flipped the selection")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := row(); !n.On || n.State != i18n.T("peers.ndiGlobalOff") {
		t.Fatalf("selected, global off: %+v", n)
	}
	cfg.Features.MediaLink.NDIOutput.Enabled = true
	for _, tc := range []struct {
		st   ndiout.Status
		live bool
		want string
	}{
		{ndiout.Status{}, false, i18n.T("peers.ndiStarting")},
		{ndiout.Status{State: ndiout.StateRuntimeMissing}, true, i18n.T("peers.ndiRuntimeMissing")},
		{ndiout.Status{State: ndiout.StateRunning, Senders: []ndiout.SenderStat{{Name: recv.Sender(), State: "live", FPS: 59.94, Connections: 2}}}, true,
			i18n.T("peers.ndiLive", i18n.A{"fps": "59.9", "n": "2"})},
		{ndiout.Status{State: ndiout.StateRunning, Senders: []ndiout.SenderStat{{Name: recv.Sender(), State: ndiout.SenderStalled}}}, true, i18n.T("peers.ndiStalled")},
		{ndiout.Status{State: ndiout.StateRunning, Senders: []ndiout.SenderStat{{Name: "other", State: "live"}}}, true, i18n.T("peers.ndiStarting")},
	} {
		rt.st, rt.live = tc.st, tc.live
		if n := row(); n.State != tc.want {
			t.Errorf("%+v: state %q, want %q", tc.st, n.State, tc.want)
		}
	}
	u.applySet("ml-ndi", "false")
	deadline = time.Now().Add(2 * time.Second)
	for !func() bool { rt.mu.Lock(); defer rt.mu.Unlock(); return len(rt.global) == 1 && !rt.global[0] }() {
		if time.Now().After(deadline) {
			t.Fatal("settings switch never reached SetNDIOutput")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
