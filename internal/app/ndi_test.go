package app

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/medialink"
	"rave.page/mate/internal/ndiout"
)

type fakeNDIProxy struct {
	mu     sync.Mutex
	pushes [][]ndiout.Want
	st     ndiout.Status
	live   bool
}

func (p *fakeNDIProxy) SetNDI(w []ndiout.Want) {
	p.mu.Lock()
	p.pushes = append(p.pushes, w)
	p.mu.Unlock()
}
func (p *fakeNDIProxy) NDIStatus() (ndiout.Status, bool) { return p.st, p.live }
func (p *fakeNDIProxy) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.pushes)
}
func (p *fakeNDIProxy) last() []ndiout.Want {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pushes[len(p.pushes)-1]
}

const ndiPeer = "cze9ZwhbT-3MCn00g02_6xvRiGUJUYFhBljPV4hlJiU"

func ndiRR() *rememberingReceives {
	return newRR(&fakeRecv{},
		config.RememberedReceive{Peer: ndiPeer, SourceID: "webcam", Name: "Webcam HD Pro Webcam C920", FPS: 30, MaxFPS: 15},
		config.RememberedReceive{Peer: ndiPeer, SourceID: "pw:spout2pw.VRChat.VRCSender1", Name: "Spout2PW (VRChat): VRCSender1", FPS: 60})
}

func TestNDIWantsFollowSelectionAndGlobalSwitch(t *testing.T) {
	rr := ndiRR()
	if w := rr.NDIWants(); len(w) != 0 {
		t.Fatalf("default must be off: %+v", w)
	}
	if err := rr.SetReceiveNDI(ndiPeer, "webcam", true); err != nil {
		t.Fatal(err)
	}
	if w := rr.NDIWants(); len(w) != 0 {
		t.Fatalf("selection without global switch must stay off: %+v", w)
	}
	if err := rr.SetNDIOutput(true, -1); err != nil {
		t.Fatal(err)
	}
	w := rr.NDIWants()
	if len(w) != 1 || w[0].Name != "rave-mate link Webcam HD Pro Webcam C920" || w[0].FPS != 15 || w[0].SrcFPS != 30 {
		t.Fatalf("wants %+v", w)
	}
	if err := rr.SetReceiveNDI(ndiPeer, "nope", true); err == nil {
		t.Fatal("unknown route must be refused")
	}
}

func TestNDIPlanePushesOnChangeOnly(t *testing.T) {
	rr := ndiRR()
	px := &fakeNDIProxy{}
	pl := newNDIPlane(rr.NDIWants, px)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go pl.run(ctx)
	waitCond(t, func() bool { return px.count() == 1 }) // initial (empty) declarative push
	pl.Kick()
	time.Sleep(30 * time.Millisecond)
	if px.count() != 1 {
		t.Fatalf("unchanged set re-pushed: %d", px.count())
	}
	_ = rr.SetNDIOutput(true, -1)
	_ = rr.SetReceiveNDI(ndiPeer, "pw:spout2pw.VRChat.VRCSender1", true)
	pl.Kick()
	waitCond(t, func() bool { return px.count() == 2 })
	if l := px.last(); len(l) != 1 || l[0].Name != "rave-mate link Spout2PW (VRChat): VRCSender1" || l[0].FPS != 60 {
		t.Fatalf("pushed %+v", l)
	}
}

func TestCtlNDIAndRouteNDI(t *testing.T) {
	rr := ndiRR()
	px := &fakeNDIProxy{live: true, st: ndiout.Status{State: ndiout.StateRunning, Runtime: "6.3.2.0",
		Senders: []ndiout.SenderStat{{Name: "rave-mate link Webcam HD Pro Webcam C920", State: "live", Sent: 42, W: 1280, H: 720, FPS: 15, Connections: 1}}}}
	c := &appControl{cfg: rr.cfg, mediaRoutes: rr, mediaCtl: ndiMediaCtl{fakeNDIProxy: px}}
	out := c.RouteNDI("cze9", "Webcam HD Pro Webcam C920 on")
	if !strings.Contains(out, "ndi=on") || !strings.Contains(out, "global NDI output is OFF") {
		t.Fatalf("route-ndi on: %s", out)
	}
	out = c.NDI(" on")
	if !strings.Contains(out, "NDI output: on") || !strings.Contains(out, `selected: cze9`) || !strings.Contains(out, "sent 42") || !strings.Contains(out, "Vizrt NDI AB") {
		t.Fatalf("ndi on/status: %s", out)
	}
	if out = c.NDI(" fps 30"); !strings.Contains(out, "fps 30") {
		t.Fatalf("fps: %s", out)
	}
	if out = c.NDI(" fps 999"); !strings.HasPrefix(out, "usage") {
		t.Fatalf("fps range: %s", out)
	}
	if out = c.RouteNDI("cze9", "Webcam HD Pro Webcam C920"); !strings.Contains(out, "ndi=true") {
		t.Fatalf("route-ndi show: %s", out)
	}
	if !rr.cfg.Features.MediaLink.NDIOutput.Enabled || rr.cfg.Features.MediaLink.NDIOutput.FPS != 30 {
		t.Fatalf("not persisted: %+v", rr.cfg.Features.MediaLink.NDIOutput)
	}
	if out = c.NDI(" off"); !strings.Contains(out, "NDI output: off") {
		t.Fatalf("off: %s", out)
	}
}

// ndiMediaCtl satisfies the ndiProxy assertion appControl makes on mediaCtl (the real one is
// featurehost.MediaProxy); the medialink.MediaControl surface is not exercised here.
type ndiMediaCtl struct {
	medialink.MediaControl // nil: never called
	*fakeNDIProxy
}

func waitCond(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
