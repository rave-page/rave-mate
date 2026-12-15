package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/mediaroute"
	"rave.page/mate/internal/ndiout"
)

// NDI output (receiving side): selected received routes' destination senders are republished as
// NDI(R) sources of the same name by rave-mate-ndi, supervised in the media child. The daemon owns
// the policy (config: MediaLink.NDIOutput + RememberedReceive.NDI) and pushes the declarative set.
// NDI(R) is a registered trademark of Vizrt NDI AB.

const ndiTrademark = "NDI® is a registered trademark of Vizrt NDI AB."

// ndiPushEvery bounds how stale the child's set may get after a config change not made through ctl
// (route forget, succession); ctl changes push at once.
const ndiPushEvery = 2 * time.Second

// ndiWantsFrom maps the config's selected routes to sender names.
func ndiWantsFrom(m config.MediaLinkFeature) []ndiout.Want {
	var w []ndiout.Want
	for _, s := range m.NDISenders() {
		w = append(w, ndiout.Want{Name: mediaroute.SenderName(s.Dest), FPS: s.FPS, SrcFPS: s.SrcFPS})
	}
	return ndiout.Normalize(w)
}

// ndiProxy is the media-child surface (featurehost.MediaProxy).
type ndiProxy interface {
	SetNDI([]ndiout.Want)
	NDIStatus() (ndiout.Status, bool)
}

// ndiPlane pushes the wanted set to the media child on change (ticker + kick).
type ndiPlane struct {
	wants func() []ndiout.Want
	proxy ndiProxy
	kick  chan struct{} // cap 1, coalesced
}

func newNDIPlane(wants func() []ndiout.Want, proxy ndiProxy) *ndiPlane {
	return &ndiPlane{wants: wants, proxy: proxy, kick: make(chan struct{}, 1)}
}

// Kick asks for an immediate re-evaluation.
func (p *ndiPlane) Kick() {
	if p == nil {
		return
	}
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

func (p *ndiPlane) run(ctx context.Context) {
	t := time.NewTicker(ndiPushEvery)
	defer t.Stop()
	var last []ndiout.Want
	pushed := false
	for {
		w := ndiout.Normalize(p.wants())
		if !pushed || !slices.Equal(w, last) {
			p.proxy.SetNDI(w)
			last, pushed = w, true
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-p.kick:
		}
	}
}

// ndiSelector is the persisted-intent surface (rememberingReceives): selection + global switch.
type ndiSelector interface {
	SetReceiveNDI(peer, sourceID string, on bool) error
	SetNDIOutput(enabled bool, fps int) error
	NDIConfig() (config.NDIOutputConfig, []config.RememberedReceive)
}

// SetReceiveNDI persists one remembered receive's NDI selection.
func (r *rememberingReceives) SetReceiveNDI(peer, sourceID string, on bool) error {
	r.mu.Lock()
	changed, found := r.cfg.Features.MediaLink.SetReceiveNDI(peer, sourceID, on)
	r.mu.Unlock()
	if !found {
		return errors.New("source is not being received - start the route first")
	}
	if changed {
		r.save()
		r.log.Info("ndi", "route NDI output selection saved", map[string]any{"peer": peer, "source": sourceID, "ndi": on})
		r.kickNDI()
	}
	return nil
}

func (r *rememberingReceives) kickNDI() {
	if r.ndiKick != nil {
		r.ndiKick()
	}
}

// NDIStatus is the media child's rave-mate-ndi status (live=false: no media child / child not up).
func (r *rememberingReceives) NDIStatus() (ndiout.Status, bool) {
	if r.ndiStatus == nil {
		return ndiout.Status{}, false
	}
	return r.ndiStatus()
}

// SetNDIOutput persists the global NDI output switch (fps < 0 = unchanged, 0 = per route).
func (r *rememberingReceives) SetNDIOutput(enabled bool, fps int) error {
	if fps > 240 {
		return errors.New("fps must be 0 (per route) .. 240")
	}
	r.mu.Lock()
	changed := r.cfg.Features.MediaLink.SetNDIOutput(enabled, fps)
	r.mu.Unlock()
	if changed {
		r.save()
		r.log.Info("ndi", "NDI output setting saved", map[string]any{"enabled": enabled, "fps": fps})
		r.kickNDI()
	}
	return nil
}

// NDIConfig returns the global switch and a copy of the remembered receives (under the write lock).
func (r *rememberingReceives) NDIConfig() (config.NDIOutputConfig, []config.RememberedReceive) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg.Features.MediaLink.NDIOutput, append([]config.RememberedReceive(nil), r.cfg.Features.MediaLink.RememberedReceives...)
}

// NDIWants is the wanted republish set, read under the write lock.
func (r *rememberingReceives) NDIWants() []ndiout.Want {
	r.mu.Lock()
	defer r.mu.Unlock()
	return ndiWantsFrom(r.cfg.Features.MediaLink)
}

// NDI implements `ctl ndi [status|on|off|fps <N|auto>]`.
func (c *appControl) NDI(args string) string {
	sel, ok := c.mediaRoutes.(ndiSelector)
	if !ok {
		return "error: NDI output needs the receive plane (no media plane on this instance)"
	}
	f := strings.Fields(strings.TrimSpace(args))
	cur, _ := sel.NDIConfig()
	if len(f) > 0 {
		var err error
		switch strings.ToLower(f[0]) {
		case "status":
		case "on", "enable":
			err = sel.SetNDIOutput(true, -1)
		case "off", "disable":
			err = sel.SetNDIOutput(false, -1)
		case "fps":
			if len(f) < 2 {
				return "usage: ctl ndi fps <1..240|auto>"
			}
			n := 0
			if !strings.EqualFold(f[1], "auto") {
				v, e := strconv.Atoi(f[1])
				if e != nil || v < 1 || v > 240 {
					return "usage: ctl ndi fps <1..240|auto>"
				}
				n = v
			}
			err = sel.SetNDIOutput(cur.Enabled, n)
		default:
			return "usage: ctl ndi [status|on|off|fps <1..240|auto>] ; per route: ctl route-ndi <peer> <source> on|off"
		}
		if err != nil {
			return "error: " + err.Error()
		}
		c.ndi.Kick()
	}
	return c.ndiStatus(sel)
}

// RouteNDI implements `ctl route-ndi <peer> <source> [on|off]` (no on/off = show).
func (c *appControl) RouteNDI(peer, arg string) string {
	sel, ok := c.mediaRoutes.(ndiSelector)
	if !ok || c.cfg == nil {
		return "error: NDI output needs the receive plane (no media plane on this instance)"
	}
	arg = strings.TrimSpace(arg)
	op := ""
	if i := strings.LastIndexByte(arg, ' '); i > 0 {
		switch strings.ToLower(arg[i+1:]) {
		case "on", "off":
			op, arg = strings.ToLower(arg[i+1:]), strings.TrimSpace(arg[:i])
		}
	}
	gcfg, list := sel.NDIConfig()
	r, err := resolveRemembered(list, c.routePeers(), peer, arg)
	if err != nil {
		return "error: " + err.Error()
	}
	sender := mediaroute.SenderName(r.DestName())
	if op == "" {
		return fmt.Sprintf("route %s %s -> %q: ndi=%v (global %s)", peerShort(r.Peer), r.SourceID, sender, r.NDI, onOff(gcfg.Enabled))
	}
	if err := sel.SetReceiveNDI(r.Peer, r.SourceID, op == "on"); err != nil {
		return "error: " + err.Error()
	}
	c.ndi.Kick()
	msg := fmt.Sprintf("route %s %s -> %q: ndi=%s", peerShort(r.Peer), r.SourceID, sender, op)
	if op == "on" && !gcfg.Enabled {
		msg += " (global NDI output is OFF - `ctl ndi on` starts publishing)"
	}
	return msg
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func (c *appControl) ndiStatus(sel ndiSelector) string {
	gcfg, list := sel.NDIConfig()
	var b strings.Builder
	fps := "per route"
	if gcfg.FPS > 0 {
		fps = strconv.Itoa(gcfg.FPS)
	}
	fmt.Fprintf(&b, "NDI output: %s (fps %s)\n", onOff(gcfg.Enabled), fps)
	selected := false
	for _, r := range list {
		if !r.NDI {
			continue
		}
		selected = true
		fmt.Fprintf(&b, "  selected: %s %s -> %q\n", peerShort(r.Peer), r.SourceID, mediaroute.SenderName(r.DestName()))
	}
	if !selected {
		fmt.Fprintln(&b, "  no route selected (ctl route-ndi <peer> <source> on)")
	}
	np, ok := c.mediaCtl.(ndiProxy)
	if !ok {
		fmt.Fprintln(&b, "child: n/a (media plane is not isolated in the media child - NDI output requires it)")
	} else if st, live := np.NDIStatus(); !live {
		fmt.Fprintln(&b, "child: not running")
	} else {
		fmt.Fprintf(&b, "child: %s", st.State)
		if st.Runtime != "" {
			fmt.Fprintf(&b, "  runtime %q", st.Runtime)
		}
		if st.Restarts > 0 {
			fmt.Fprintf(&b, "  restarts %d", st.Restarts)
		}
		if st.Err != "" {
			fmt.Fprintf(&b, "  (%s)", st.Err)
		}
		fmt.Fprintln(&b)
		for _, s := range st.Senders {
			mode := s.Mode
			if mode == "" {
				mode = "-"
			}
			fmt.Fprintf(&b, "  sender %q: %s (%s) %dx%d %.1f fps (declared %.3f)  sent %d  skipped mutex/nosender %d/%d  connections %d",
				s.Name, s.State, mode, s.W, s.H, s.FPS, s.DeclaredFPS, s.Sent, s.SkippedMutex, s.SkippedNoSender, s.Connections)
			if s.Detail != "" {
				fmt.Fprintf(&b, "  [%s]", s.Detail)
			}
			fmt.Fprintln(&b)
		}
	}
	b.WriteString(ndiTrademark)
	return b.String()
}
