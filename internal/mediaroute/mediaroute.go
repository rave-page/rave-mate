// Package mediaroute is the medialink P4 route glue (MEDIALINK_DESIGN.md §3/§8 P4): it
// advertises this instance's local Spout senders as medialink video sources (opt-in
// MediaLink.ShareVideo), materializes received routes as local Spout senders
// ("rave-mate link <source>"), and drives receive-route creation from the Peers tab.
// Same-PC rule (§3): a route to an instance on the SAME machine is refused - the Spout sender
// is already directly visible there; encoding locally is never allowed.
package mediaroute

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/debuglog"
	"rave.page/mate/internal/framedebug"
	"rave.page/mate/internal/gpumem"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/medialink"
	"rave.page/mate/internal/testcard"
	"rave.page/mate/internal/videoshare"
)

const (
	source        = "mediaroute"
	scanEvery     = 2 * time.Second
	linkPrefix    = "rave-mate link " // receive-output sender names (excluded from sharing: loop guard)
	camPrefix     = "rave-mate cam "  // the webcam feature's OWN capture sender - already a direct "webcam" source; re-sharing it double-advertises the camera
	receiveGrace  = 30 * time.Second  // offered-but-never-up receives are cleaned after this
	defaultFPSAdv = 60                // Spout carries no fps metadata: initial advert + ceiling of a measured one
	// minMeasuredFPS floors a MEASURED advert: the negotiated rate caps the route's capture, so a
	// sender sampled during a slow spell must not pin a later-faster route to a crawl.
	minMeasuredFPS = 15
	// parkTTL bounds how long a kept-alive republish sender is held after its route ended before it
	// is destroyed; parkCap bounds the held set (= medialink's concurrent-route cap). Both keep the
	// VRAM-churn fix (kept senders survive a route restart, 12b25a7) from leaking DX11 textures.
	parkTTL = 10 * time.Minute
	parkCap = 8
)

// Router is the medialink surface mediaroute drives (satisfied by *medialink.RouteManager).
type Router interface {
	RegisterSource(medialink.SourceDesc, medialink.SourceOpen)
	UnregisterSource(id string)
	RegisterSink(medialink.SinkDesc, medialink.SinkOpen)
	UnregisterSink(id string)
	OfferRoute(target, sourceID, sinkID string, opt medialink.OfferOptions) (string, error)
	CloseRoute(session string)
	RemoteAdverts() map[string]medialink.Advert
	Stats() []medialink.RouteStat
}

// Options wires a Manager. Log + Router + Cfg required; the seams default to videoshare.
type Options struct {
	Log      *logbus.Bus
	Router   Router
	Cfg      func() config.MediaLinkFeature
	SameHost func(peer string) bool // §3 same-PC guard; nil = no guard
	// Headroom reports primary-adapter VRAM headroom for the sender-creation gate (governor). nil =
	// no gating (fail open). Same wiring as the mfenc.DecHeadroom seam.
	Headroom func() gpumem.Headroom
	// AdmitSender gates a NEW Spout sender through the UNIFIED VRAM budget (geometry-aware cost +
	// reserve + self-cap). nil => the static-floor senderCreateGate below. allow=false => the sender
	// is not created (the source waits for VRAM), so one policy governs decode, sender and encode.
	AdmitSender func(w, h int) Admission
	// AdmitReceive is the pre-offer gate: the decoder, plus a new sender + its receiver follow cost when
	// newSender (a kept destination costs nothing new). nil => AdmitSender / static floor.
	AdmitReceive func(w, h, fps int, newSender bool) Admission
	// Keeper hosts GPU destinations outside this process (rave-mate-keeper, 1b) when
	// MediaLink.SenderKeeper is on; nil or unreachable => the in-process SpoutLibrary sender.
	Keeper Keeper

	// Test seams (default: videoshare Spout backend).
	ListSenders func() []string
	// SenderFrame reads a sender's Spout frame counter (scan cadence only, never per frame).
	SenderFrame func(name string) (frame int64, ok bool)
	SenderSize  func(name string) (w, h int, ok bool)
	// SenderShare resolves a sender's GPU shared-texture handle + DXGI format (zero-copy
	// encode, zigmedia inc 1). Scalars only - no pixels, no capture opened.
	SenderShare func(name string) (handle uint64, dxgiFormat uint32, w, h int, ok bool)
	// NewSharedSender opens the receive-route's local sender EAGERLY and exposes its destination
	// GPU texture, so the decoder child can render into it (zigmedia inc 2). nil = videoshare.
	NewSharedSender func(name string, w, h int) (videoshare.SharedSender, error)
	// GrabFrame reads a sender's CURRENT content once (diagnostic oracle, not a hot path).
	GrabFrame func(name string, w, h int) (*image.NRGBA, error)
	// NewFrameSender opens a plain named sender (testcard generator). nil = videoshare.
	NewFrameSender func(name string) (videoshare.FrameSender, error)
	OpenSource     func(name string, w, h int) (medialink.Source, error)
	OpenSink       func(name string, w, h int) (medialink.Sink, error)
	OpenReceiver   func(name string, maxFPS float64) (videoshare.FrameReceiver, error) // shared-capture backend
	PutPix         func([]byte)                                                        // pooled-buffer recycler
}

// Receive is one requested receive route (UI listing + sink cleanup bookkeeping).
type Receive struct {
	Session  string
	Peer     string
	SourceID string // remote source id (de-dup key: one receive per source)
	SinkID   string
	Name     string // remote source name (display; may change on the peer)
	Dest     string // destination name: sender = "rave-mate link <Dest>" (stable alias; "" = Name)
	Since    time.Time
	Active   bool // route is LIVE in the router now (vs offered-but-not-up / ended-but-not-yet-GC'd)
	EverUp   bool // route was LIVE at least once (distinguishes a still-establishing offer from a died route)
	// Refused: why the offer did not come up (sender refusal reason / no answer); "" = none known.
	Refused string `json:",omitempty"`
	// NoSignal: a LIVE route that has delivered no frame for >= noSignalAfter ("" = frames flowing).
	NoSignal string `json:",omitempty"`
}

// noSignalAfter: a live route with no frame progress this long is reported "no signal from sender".
const noSignalAfter = 10 * time.Second

// rejectionReporter is the optional router surface (medialink.RouteManager) naming why an offer failed.
type rejectionReporter interface {
	Rejection(session string) (string, bool)
}

// signalObs is one live receive's frame-progress state (scan cadence). Bounded by m.receives.
type signalObs struct {
	frames  uint64
	advance time.Time // last time frames moved (or the route went live)
	warned  bool
}

// routeFrames is a recv route's delivered-frame counter: wire frames, or the native receive child's
// delivered/published counts (the native path does not count Frames in the Go stat).
func routeFrames(s medialink.RouteStat) uint64 {
	f := s.Frames
	if n := s.NativeRX; n != nil {
		f = max(f, n.Delivered, n.Published)
	}
	return f
}

// Sender is the local destination sender name of this receive.
func (r Receive) Sender() string {
	if r.Dest != "" {
		return linkPrefix + r.Dest
	}
	return linkPrefix + r.Name
}

// receiveEstablishGrace is how long an offered-but-not-yet-live receive is treated as IN-FLIGHT (do
// not re-offer or reclaim it): the offer→answer→dial→reachability→route-up handshake. Prevents a
// start-up burst of triggers (resume tick, advert-driven reconcile, UI) from stacking a SECOND offer
// for a source whose first offer is still coming up (the second killed the first → blackout).
const receiveEstablishGrace = 8 * time.Second

// Occupied reports whether this receive should block a new offer/reclaim for its (peer, source): it is
// LIVE, or still establishing (never came up AND within the establish grace). A route that came up
// then DIED (EverUp && !Active) is NOT occupied - it is re-offered fast.
func (r Receive) Occupied(now time.Time) bool {
	return r.Active || (!r.EverUp && r.Refused == "" && now.Sub(r.Since) < receiveEstablishGrace) // a refused offer is not in flight
}

// Manager owns the share scanner + receive bookkeeping. Safe for concurrent use.
type Manager struct {
	log       *logbus.Bus
	router    Router
	cfg       func() config.MediaLinkFeature
	sameHost  func(string) bool
	headroom  func() gpumem.Headroom
	admitSndr func(w, h int) Admission
	admitRecv func(w, h, fps int, newSender bool) Admission
	keeper    Keeper
	// VRAM hold + verified-attempt state (mu). All keyed by receive sender name; bounded by the number
	// of distinct receives (remembered set / medialink route cap), pruned by reapParked.
	holds    map[string]Hold          // current holds (visible state)
	holdLog  map[string]time.Time     // last hold log line per sender (rate limit)
	release  map[string]*releaseState // hold-release hysteresis per held sender (bounded, gateRelease)
	attempts map[string]*attemptState // failed verified attempts
	pending  map[string]Admission     // NEW destination admitted pre-offer (tier + attempt), consumed at sink open
	claimAt  map[string]time.Time     // last claim try per remembered destination (bounded by the remembered set)

	listSenders  func() []string
	senderFrame  func(string) (int64, bool)
	senderSize   func(string) (int, int, bool)
	senderShare  func(string) (uint64, uint32, int, int, bool)
	grabFrame    func(string, int, int) (*image.NRGBA, error)
	newFrameSnd  func(string) (videoshare.FrameSender, error)
	newSharedSnd func(string, int, int) (videoshare.SharedSender, error)
	openSource   func(string, int, int) (medialink.Source, error)
	openSink     func(string, int, int) (medialink.Sink, error)
	hub          *captureHub // one capture per Spout source, fanned out to N routes

	now func() time.Time // seam for the park TTL reaper (default time.Now)

	mu       sync.Mutex
	shared   map[string]medialink.SourceDesc // sender name → advertised desc
	rates    map[string]*fpsObs              // sender name → frame-counter rate state (pruned with shared)
	receives map[string]Receive              // session → state
	tc       *testcard.Gen                   // running diagnostic generator (nil = off)
	// parked holds republish senders whose route ended but whose Spout sender (+ DX11 shared
	// texture) is kept open for the next reconnect, so Resolume never re-registers GL/DX interop.
	// Keyed by sender name (linkPrefix + source). Bounded: cap parkCap, drop-oldest on overflow
	// (evicted inner sink is closed) - a held 4K sender is ~33 MB of texture, so an unbounded cache
	// is a VRAM leak. Reaped after parkTTL idle, or earlier under sustained VRAM pressure (pressure.go).
	parked map[string]*parkedSink
	// stopping marks senders whose NEXT keptSink.Close must destroy (explicit StopReceive) rather
	// than park. Keyed by sender name; deleted when consumed.
	stopping map[string]bool
	// kept / released: daemon-pushed destination intent over the cfg spawn snapshot (the media child's
	// RememberedReceives is only the spawn copy). kept = a paused receive's destination (claimed, no TTL);
	// released = a forgotten/stale destination (never claimed again this process). Keyed by sender
	// name; bounded by the remembered set (one entry per remembered destination; a name lives in at most
	// one of the two maps).
	kept     map[string]bool
	released map[string]bool
	// dests pins each (peer, source)'s destination name at its first receive in this process, so a
	// peer-side rename never opens a second sender (keyed peer\x00sourceID; capped at destsMax, past
	// which the advert name is used unpinned).
	dests map[string]string
	// signal: per live receive session frame progress (no-signal detection). Bounded by receives.
	signal map[string]*signalObs

	// VRAM-pressure release of parked senders (pressure.go). pressureFloor = enter threshold (MB).
	pressureFloor func() uint64
	pressure      pressureState // scan-loop goroutine only
	// zero is the ONE shared transparent park frame (all zero, never written after make), grown to the
	// largest sender up to zeroFrameCap; replaces a w*h*4 blank per parked sender. zeroMu guards it.
	zeroMu sync.Mutex
	zero   []byte
	// kSinks: keeper-hosted destinations this process opened (live or parked), checked for loss on the
	// scan cadence. One per sender name (replaced on reopen); bounded like parked/receives.
	kSinks map[string]*keeperSink
	// srcCaps: per-source caps pushed live by the daemon (SetSourceCaps), keyed peer\x00sourceID. An
	// entry (zeros included) WINS over cfg().RememberedReceives, whose copy in the media child is only
	// the spawn snapshot. Bounded: one entry per user-capped source, refused past srcCapsMax.
	srcCaps map[string][2]int
}

// srcCapsMax bounds the live per-source cap overrides (user-set; far above any real source count).
const srcCapsMax = 256

// New builds the manager (inert until Start).
func New(o Options) *Manager {
	m := &Manager{
		log: o.Log, router: o.Router, cfg: o.Cfg, sameHost: o.SameHost, headroom: o.Headroom, admitSndr: o.AdmitSender, admitRecv: o.AdmitReceive,
		listSenders: o.ListSenders, senderFrame: o.SenderFrame, senderSize: o.SenderSize, senderShare: o.SenderShare,
		grabFrame: o.GrabFrame, newFrameSnd: o.NewFrameSender,
		newSharedSnd: o.NewSharedSender, openSource: o.OpenSource, openSink: o.OpenSink,
		shared: map[string]medialink.SourceDesc{}, rates: map[string]*fpsObs{}, receives: map[string]Receive{},
		parked: map[string]*parkedSink{}, stopping: map[string]bool{}, now: time.Now,
		kept: map[string]bool{}, released: map[string]bool{}, dests: map[string]string{}, signal: map[string]*signalObs{},
		holds: map[string]Hold{}, holdLog: map[string]time.Time{}, release: map[string]*releaseState{}, attempts: map[string]*attemptState{},
		pending: map[string]Admission{}, claimAt: map[string]time.Time{}, keeper: o.Keeper,
		kSinks: map[string]*keeperSink{}, srcCaps: map[string][2]int{},
	}
	m.pressureFloor = m.systemFloorMB
	m.hub = newCaptureHub(o.Log, o.OpenReceiver, o.PutPix)
	if m.listSenders == nil {
		m.listSenders = videoshare.ListSenders
	}
	if m.senderSize == nil {
		m.senderSize = videoshare.SenderSize
	}
	if m.senderFrame == nil {
		m.senderFrame = func(n string) (int64, bool) {
			f, _, ok := videoshare.SenderFrame(n)
			return f, ok
		}
	}
	if m.grabFrame == nil {
		m.grabFrame = videoshare.GrabSenderFrame
	}
	if m.senderShare == nil {
		m.senderShare = videoshare.SenderShare
	}
	if m.newSharedSnd == nil {
		m.newSharedSnd = func(n string, w, h int) (videoshare.SharedSender, error) {
			return videoshare.NewSharedSender(o.Log, n, w, h)
		}
	}
	if m.newFrameSnd == nil {
		m.newFrameSnd = func(n string) (videoshare.FrameSender, error) {
			return videoshare.NewFrameSender(o.Log, n)
		}
	}
	if m.openSource == nil {
		m.openSource = m.openSpoutSource
	}
	if m.openSink == nil {
		m.openSink = m.openSpoutSink
	}
	return m
}

// Start runs the scan/cleanup loop (ctx-bound). Non-blocking.
func (m *Manager) Start(ctx context.Context) {
	debuglog.Go(m.log, source, func() {
		t := time.NewTicker(scanEvery)
		defer t.Stop()
		defer m.destroyAllParked() // release every held sender on shutdown
		m.claimRemembered()        // 1a: remembered destinations exist before any peer/advert
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.scan()
				m.checkKeeper()
				m.cleanup()
				m.reapParked()
				m.relievePressure()
				m.claimRemembered()
			}
		}
	})
}

// scan diffs the local sender registry against the advertised set (ShareVideo only).
func (m *Manager) scan() {
	share := m.cfg().ShareVideo
	var names []string
	if share {
		for _, n := range m.listSenders() {
			// Never re-share a RECEIVED route (loop guard) or the webcam's OWN capture sender - the
			// webcam already advertises itself as a direct "webcam" source, so re-sharing its Spout
			// preview double-lists the same camera (the "two sources for one device" bug).
			if strings.HasPrefix(n, linkPrefix) || strings.HasPrefix(n, camPrefix) {
				continue
			}
			names = append(names, n)
		}
	}
	live := map[string]bool{}
	for _, n := range names {
		live[n] = true
		w, h, ok := m.senderSize(n)
		if !ok || w <= 0 || h <= 0 {
			continue
		}
		m.mu.Lock()
		prev, had := m.shared[n]
		m.mu.Unlock()
		fps, measured, counter := m.advertFPS(n, prev, had)
		if had && prev.Width == w && prev.Height == h && prev.FPS == fps {
			continue
		}
		switch {
		case measured > 0:
			by := "Spout frame counter"
			if !counter {
				by = "GPU frame compare"
			}
			m.log.Info(source, "sharing sender at its MEASURED frame rate", map[string]any{
				"sender": n, "measuredFPS": fmt.Sprintf("%.1f", measured), "advertisedFPS": fps, "by": by, "w": w, "h": h})
		case !counter && fps > 30:
			// No counter: Spout carries no frame-rate metadata, so this number is an ASSUMPTION until
			// a live zero-copy route measures the producer. Duplicates are not encoded either way: the
			// encoder child's exact GPU compare skips them (it still pays one copy per tick).
			m.log.Info(source, "sharing sender at an ASSUMED frame rate until a live route measures it - it publishes no Spout frame counter", map[string]any{
				"sender": n, "assumedFPS": fps, "w": w, "h": h})
		}
		desc := medialink.SourceDesc{ID: "spout:" + n, Name: n, Kind: medialink.KindVideo,
			Codec: medialink.CodecNRGBA, Width: w, Height: h, FPS: fps}
		name := n
		m.router.RegisterSource(desc, func(context.Context, medialink.Offer) (medialink.Source, error) {
			ww, hh, ok := m.senderSize(name)
			if !ok {
				return nil, fmt.Errorf("mediaroute: sender %q is gone", name)
			}
			return m.openSource(name, ww, hh)
		})
		m.mu.Lock()
		m.shared[n] = desc
		m.mu.Unlock()
	}
	// Vanished senders drop from the advert.
	m.mu.Lock()
	var gone []string
	for n := range m.shared {
		if !live[n] {
			gone = append(gone, n)
		}
	}
	for _, n := range gone {
		delete(m.shared, n)
		delete(m.rates, n)
	}
	m.mu.Unlock()
	for _, n := range gone {
		m.router.UnregisterSource("spout:" + n)
	}
}

// fpsObs is one sender's frame-counter rate state (scan cadence: one reading per 2 s).
type fpsObs struct {
	frame int64
	at    time.Time
	fps   float64 // last measured producer rate; 0 = not measured yet
}

// advertFPS picks sender n's advertised rate. With a Spout frame counter: the MEASURED producer rate
// once two readings exist (rounded, clamped to [minMeasuredFPS, defaultFPSAdv]; a reading with no
// progress keeps the last rate - a static picture is not a slow source), re-advertised only on a
// material change. Without one: the rate the encoder child's GPU frame compare measured on a live
// route (compareFPS), else the assumed defaultFPSAdv. The MediaLink fps cap always wins.
// measured > 0 = the rate was measured; counter = the sender publishes a frame counter at all.
func (m *Manager) advertFPS(n string, prev medialink.SourceDesc, had bool) (fps, measured float64, counter bool) {
	fps = defaultFPSAdv
	f, ok := m.senderFrame(n)
	var cmpFPS float64
	var cmpSat bool
	if !ok {
		cmpFPS, cmpSat = m.compareFPS(n) // router lock: taken before m.mu, never inside it
	}
	now := m.now()
	m.mu.Lock()
	o := m.rates[n]
	switch {
	case !ok:
		// No counter: the encoder child's GPU frame compare measures the producer on live routes.
		if o == nil {
			o = &fpsObs{}
			m.rates[n] = o
		}
		compareObs(o, cmpFPS, cmpSat)
		measured = o.fps
	case o == nil:
		m.rates[n] = &fpsObs{frame: f, at: now}
	default:
		dt := now.Sub(o.at).Seconds()
		if df := f - o.frame; dt >= 1 && df > 0 {
			if r := float64(df) / dt; r >= minMeasuredFPS/2 {
				o.fps = r
			}
		}
		o.frame, o.at = f, now
		measured = o.fps
	}
	m.mu.Unlock()
	if measured > 0 {
		fps = math.Min(math.Max(math.Round(measured), minMeasuredFPS), defaultFPSAdv)
		if had && math.Abs(fps-prev.FPS) < math.Max(2, prev.FPS/10) {
			fps = prev.FPS // hysteresis: a 59/60/61 jitter must not re-advertise every scan
		}
	}
	if c := m.cfg().FPSCap(); c > 0 && float64(c) < fps {
		fps = float64(c) // the sender-side cap is the real delivery rate - advertise it
	}
	return fps, measured, ok
}

// cleanup unregisters per-receive sinks whose route never came up / already ended, and tracks frame
// progress of live receives (no-signal detection, logged on transition).
func (m *Manager) cleanup() {
	active := map[string]bool{}
	stats := m.router.Stats()
	for _, s := range stats {
		active[s.Session] = true
	}
	m.trackSignal(stats)
	m.mu.Lock()
	var drop []Receive
	for sess, r := range m.receives {
		if !active[sess] && time.Since(r.Since) > receiveGrace {
			drop = append(drop, r)
			delete(m.receives, sess)
		}
	}
	m.mu.Unlock()
	for _, r := range drop {
		m.router.UnregisterSink(r.SinkID)
	}
}

// trackSignal updates frame progress of live receive routes; a route with no progress for
// noSignalAfter is logged once ("no signal from sender") and reported via Receive.NoSignal.
func (m *Manager) trackSignal(stats []medialink.RouteStat) {
	now := m.now()
	byS := map[string]medialink.RouteStat{}
	for _, s := range stats {
		byS[s.Session] = s
	}
	type ev struct {
		r       Receive
		lost    bool
		silence time.Duration
	}
	var evs []ev
	m.mu.Lock()
	for sess, r := range m.receives {
		s, live := byS[sess]
		if !live {
			delete(m.signal, sess)
			continue
		}
		f := routeFrames(s)
		o := m.signal[sess]
		if o == nil {
			m.signal[sess] = &signalObs{frames: f, advance: now}
			continue
		}
		if f != o.frames {
			o.frames, o.advance = f, now
			if o.warned {
				o.warned = false
				evs = append(evs, ev{r: r})
			}
			continue
		}
		if d := now.Sub(o.advance); d >= noSignalAfter && !o.warned {
			o.warned = true
			evs = append(evs, ev{r: r, lost: true, silence: d})
		}
	}
	for sess := range m.signal {
		if _, ok := m.receives[sess]; !ok {
			delete(m.signal, sess)
		}
	}
	m.mu.Unlock()
	for _, e := range evs {
		if e.lost {
			m.log.Warn(source, "no signal from sender - live route delivers no frames (sender capture down?)",
				map[string]any{"peer": e.r.Peer, "source": e.r.SourceID, "sender": e.r.Sender(), "silentS": int(e.silence.Seconds())})
		} else {
			m.log.Info(source, "signal restored on receive route", map[string]any{"peer": e.r.Peer, "source": e.r.SourceID})
		}
	}
}

// noSignalLocked is the Receive.NoSignal text for a session (caller holds m.mu).
func (m *Manager) noSignalLocked(sess string, now time.Time) string {
	o := m.signal[sess]
	if o == nil {
		return ""
	}
	if d := now.Sub(o.advance); d >= noSignalAfter {
		return fmt.Sprintf("0 frames for %ds", int(d.Seconds()))
	}
	return ""
}

// RemoteSource is one receivable video source on a paired instance (UI listing).
type RemoteSource struct {
	Peer string
	Desc medialink.SourceDesc
}

// RemoteVideoSources lists every paired instance's advertised video sources, stable order.
func (m *Manager) RemoteVideoSources() []RemoteSource {
	var out []RemoteSource
	for peer, ad := range m.router.RemoteAdverts() {
		for _, s := range ad.Sources {
			if s.Kind == medialink.KindVideo {
				out = append(out, RemoteSource{Peer: peer, Desc: s})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Peer != out[j].Peer {
			return out[i].Peer < out[j].Peer
		}
		return out[i].Desc.ID < out[j].Desc.ID
	})
	return out
}

// Receives snapshots the receive routes this instance requested, each flagged with whether its route
// is LIVE now (Active) - so the resume layer re-offers a DIED route immediately instead of waiting out
// the GC grace (a dead session lingers in the map until cleanup).
func (m *Manager) Receives() []Receive {
	live := m.liveSessions()
	now := m.now()
	// Rejection reasons are read BEFORE m.mu: the router lock is never taken inside m.mu.
	refused := map[string]string{}
	if rr, ok := m.router.(rejectionReporter); ok {
		m.mu.Lock()
		sess := make([]string, 0, len(m.receives))
		for s := range m.receives {
			if !live[s] {
				sess = append(sess, s)
			}
		}
		m.mu.Unlock()
		for _, s := range sess {
			if why, ok := rr.Rejection(s); ok {
				refused[s] = why
			}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Receive, 0, len(m.receives))
	for sess, r := range m.receives {
		if live[sess] && !r.EverUp {
			r.EverUp = true
			m.receives[sess] = r // once live, always "was up" (so a later death re-offers fast, not as in-flight)
		}
		r.Active = live[sess]
		if r.Active {
			r.NoSignal = m.noSignalLocked(sess, now)
		} else {
			r.Refused = refused[sess]
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

// liveSessions is the set of sessions with a LIVE route in the router right now.
func (m *Manager) liveSessions() map[string]bool {
	live := map[string]bool{}
	for _, s := range m.router.Stats() {
		live[s.Session] = true
	}
	return live
}

// SetTransportOverride forwards a per-route transport override to the router (udp|tcp|auto).
func (m *Manager) SetTransportOverride(peer, sourceID, mode string) error {
	r, ok := m.router.(TransportOverrider)
	if !ok {
		return errors.New("mediaroute: router has no per-route transport override")
	}
	return r.SetTransportOverride(peer, sourceID, mode)
}

// StartReceive offers to pull peer's source into a fresh local Spout sender
// ("rave-mate link <name>"). Returns the route session id.
func (m *Manager) StartReceive(peer, sourceID string) (string, error) {
	if m.sameHost != nil && m.sameHost(peer) {
		return "", errors.New("same PC: pick the Spout sender directly - a route would re-encode for nothing (§3)")
	}
	// De-dup: one LIVE receive per (peer, source). Activating the same source twice stacked a second
	// full route (each pinning its own jitter buffer + Spout sender) - a big multiplier in the RAM
	// blowup. A DEAD entry for this source (route ended, not yet GC'd) is NOT a live dup: reclaim it so
	// a fresh route starts now (the resume layer's fast re-offer depends on this - else it got the dead
	// session back and no route came up until the 30s GC).
	live := m.liveSessions()
	now := time.Now()
	var staleSess, staleSink string
	m.mu.Lock()
	for sess, r := range m.receives {
		if r.Peer == peer && r.SourceID == sourceID {
			r.Active = live[sess]
			if r.Occupied(now) {
				m.mu.Unlock()
				return sess, nil // live OR still establishing - idempotent, never a second route
			}
			staleSess, staleSink = sess, r.SinkID
			delete(m.receives, sess)
			break
		}
	}
	m.mu.Unlock()
	if staleSess != "" { // tear the dead route/sink down before re-offering
		m.router.CloseRoute(staleSess)
		m.router.UnregisterSink(staleSink)
	}
	ad, ok := m.router.RemoteAdverts()[peer]
	if !ok {
		return "", fmt.Errorf("mediaroute: no advert from %s", peer)
	}
	var desc medialink.SourceDesc
	found := false
	for _, s := range ad.Sources {
		if s.ID == sourceID {
			desc, found = s, true
			break
		}
	}
	if !found {
		return "", fmt.Errorf("mediaroute: %s no longer advertises %q", peer, sourceID)
	}
	if desc.Width <= 0 || desc.Height <= 0 {
		return "", fmt.Errorf("mediaroute: source %q has no dimensions yet", desc.Name)
	}
	sinkID := "net:" + randID()
	dest := m.destFor(peer, sourceID, desc.Name)
	sender := linkPrefix + dest
	w, h := desc.Width, desc.Height
	// VRAM hold: admit BEFORE offering. Refusing only at sink open (after the answer) made the sender
	// open capture + encoder every re-offer cycle for nothing (live: `vaapi-native encode engaged` then
	// `broken pipe` every ~9 s per source on the gaming PC). A parked sender is reused, never gated.
	// A parked (kept) destination costs nothing new and triggers nothing in Resolume; only its decoder
	// is gated. A NEW destination is gated with its receiver follow cost.
	m.mu.Lock()
	_, parked := m.parked[sender]
	m.mu.Unlock()
	parked = parked || m.keeperHas(sender) // keeper-hosted: adopted after a restart, nothing new
	a := m.receiveGate(w, h, int(desc.FPS), !parked)
	now = m.now()
	m.mu.Lock()
	a = m.gateAttempt(sender, a, now)
	a = m.gateRelease(sender, a, now)
	if !a.Allow {
		hold := m.holdFor(sender, peer, sourceID, a, now)
		m.holds[sender] = hold
		m.mu.Unlock()
		m.logHeld(hold)
		return "", heldError(desc.Name, hold)
	}
	if !parked {
		m.pending[sender] = a // the answer-time open honours THIS decision (tier, verified attempt)
	}
	delete(m.released, sender) // (re)activated: its destination is wanted again
	m.mu.Unlock()
	m.clearHeld(sender, a)
	m.router.RegisterSink(medialink.SinkDesc{ID: sinkID, Name: sender, Kind: medialink.KindVideo},
		func(context.Context, medialink.Answer) (medialink.Sink, error) {
			return m.openReceiveSink(sender, w, h)
		})
	opt := m.offerOptions(peer, sourceID, desc, ad.Caps)
	session, err := m.router.OfferRoute(peer, sourceID, sinkID, opt)
	if err != nil {
		m.router.UnregisterSink(sinkID)
		return "", err
	}
	m.mu.Lock()
	m.receives[session] = Receive{Session: session, Peer: peer, SourceID: sourceID, SinkID: sinkID,
		Name: desc.Name, Dest: dest, Since: time.Now()}
	m.mu.Unlock()
	m.log.Info(source, "receive offered", map[string]any{"peer": peer, "source": desc.Name,
		"session": session, "sender": sender})
	return session, nil
}

// destsMax bounds the in-process destination pins (far above any real received-source count).
const destsMax = 256

// destFor resolves the stable destination name of (peer, sourceID): the remembered pin (cfg), else the
// first name this process used, else the advert name (pinned now). A rename then reuses the existing
// sender: one remembered source -> one "rave-mate link ..." sender.
func (m *Manager) destFor(peer, sourceID, advertName string) string {
	key := peer + "\x00" + sourceID
	var pinned string
	if m.cfg != nil {
		if r, ok := m.cfg().FindReceive(peer, sourceID); ok {
			pinned = r.DestName()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if pinned == "" {
		pinned = m.dests[key]
	}
	if pinned == "" {
		pinned = advertName
	}
	if _, ok := m.dests[key]; ok || len(m.dests) < destsMax {
		m.dests[key] = pinned
	}
	if pinned != advertName {
		m.log.Debug(source, "source renamed on the peer - keeping its existing destination sender", map[string]any{
			"peer": peer, "source": sourceID, "advertName": advertName, "sender": linkPrefix + pinned})
	}
	return pinned
}

// offerOptions builds a receive Offer's options. Adaptive budget: in auto mode the Offer carries the
// quality-model target (capped by the user ceiling) for the preferred codec + source geometry, and
// asks the sender for constant-quality rate control; fixed mode sends the configured number. The
// per-source cap (SourceCaps) then caps it in both modes. The governor refines continuously.
func (m *Manager) offerOptions(peer, sourceID string, desc medialink.SourceDesc, caps *medialink.Caps) medialink.OfferOptions {
	cfg := m.cfg()
	mode := medialink.NormalizeBitrateMode(cfg.BitrateModeString())
	base := medialink.AdaptiveBaseKbps(mode, cfg.UserBitrateCeilKbps(), cfg.Bitrate(),
		preferredCodecForModel(cfg.PreferCodec), desc.Width, desc.Height, int(desc.FPS))
	capK, _ := m.SourceCaps(peer, sourceID)
	return medialink.OfferOptions{
		BitrateKbps: medialink.CapOfferKbps(base, capK),
		Decoders:    preferDecoders(cfg.PreferCodec, caps),
		QualityMode: mode == medialink.BitrateAuto,
	}
}

// SourceCaps returns the per-source caps (kbps, fps; 0 = none) for a received source: the live
// override when the daemon pushed one, else the config's remembered receive. Wired into the router
// (medialink.Options.RouteCaps) so both governors read it every tick.
func (m *Manager) SourceCaps(peer, sourceID string) (kbps, fps int) {
	m.mu.Lock()
	c, ok := m.srcCaps[peer+"\x00"+sourceID]
	m.mu.Unlock()
	if ok {
		return c[0], c[1]
	}
	return m.cfg().SourceCaps(peer, sourceID)
}

// SetSourceCaps installs a live per-source cap override (0 = none on that axis). A running route
// applies it on its next governor tick; the next offer carries the bitrate cap.
func (m *Manager) SetSourceCaps(peer, sourceID string, kbps, fps int) error {
	if !config.ValidSourceCaps(kbps, fps) {
		return fmt.Errorf("mediaroute: caps out of range (kbps 0 or %d..%d, fps 0 or %d..%d)",
			config.SourceCapMinKbps, config.SourceCapMaxKbps, config.SourceCapMinFPS, config.SourceCapMaxFPS)
	}
	key := peer + "\x00" + sourceID
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.srcCaps[key]; !ok && len(m.srcCaps) >= srcCapsMax {
		return errors.New("mediaroute: too many per-source caps")
	}
	m.srcCaps[key] = [2]int{kbps, fps}
	m.log.Info(source, "per-source caps set", map[string]any{"peer": peer, "source": sourceID, "maxKbps": kbps, "maxFps": fps})
	return nil
}

// heldPrefix marks a receive refused BEFORE the offer (VRAM admission); survives the media-child RPC
// (string errors), so callers test it with IsHeld.
const heldPrefix = "mediaroute: held:"

// IsHeld reports whether a StartReceive error is a pre-offer VRAM hold (retry cheaply, no backoff).
func IsHeld(err error) bool { return err != nil && strings.Contains(err.Error(), heldPrefix) }

// logHeld logs a VRAM hold on entry and at most once a minute while it lasts.
func (m *Manager) logHeld(h Hold) {
	now := m.now()
	m.mu.Lock()
	last, was := m.holdLog[h.Sender]
	logIt := !was || now.Sub(last) >= time.Minute
	if logIt {
		m.holdLog[h.Sender] = now
	}
	m.mu.Unlock()
	if logIt {
		m.log.Warn(source, "receive HELD - VRAM budget refuses the receive; no offer sent (the sender does not start capture/encode). Re-checked every 2s; resumes when it fits.",
			map[string]any{"sender": h.Sender, "freeMB": h.FreeMB, "needMB": h.NeedMB, "requiredMB": h.RequiredMB,
				"policy": h.Policy, "reason": h.Reason, "failedAttempts": h.Attempts})
	}
}

// clearHeld ends a VRAM hold (logs the release with the admitting numbers).
func (m *Manager) clearHeld(sender string, a Admission) {
	m.mu.Lock()
	_, was := m.holds[sender]
	delete(m.holds, sender)
	delete(m.holdLog, sender)
	m.mu.Unlock()
	if was {
		m.log.Info(source, "receive hold released - VRAM budget admits the receive; offering", map[string]any{
			"sender": sender, "freeMB": a.FreeMB, "needMB": a.NeedMB, "attempt": a.Attempt, "policy": a.Policy})
	}
}

// StopReceive tears one receive route down and unregisters its sink. Unlike a route restart, an
// explicit stop DESTROYS the kept-alive sender: mark it so the pending keptSink.Close closes the
// inner, or - if the route already ended and the sender is parked - close it directly here.
func (m *Manager) StopReceive(session string) {
	m.mu.Lock()
	r, ok := m.receives[session]
	delete(m.receives, session)
	var destroyNow medialink.Sink
	if ok {
		name := r.Sender()
		if p, parked := m.parked[name]; parked {
			delete(m.parked, name)
			destroyNow = p.inner
		} else {
			m.stopping[name] = true
		}
	}
	m.mu.Unlock()
	m.router.CloseRoute(session)
	if ok {
		m.router.UnregisterSink(r.SinkID)
	}
	if destroyNow != nil {
		closeOrDestroy(destroyNow)
		m.log.Info(source, "receive stopped - kept-alive sender destroyed", map[string]any{"session": session})
	}
}

// SenderName is the local republish sender ("rave-mate link <name>") for a received source name.
func SenderName(name string) string { return linkPrefix + name }

// PauseReceive ends one receive route but KEEPS its destination sender (parked as claimed, no idle
// TTL): Resolume's clip stays bound to the same sender while the route is paused. The daemon keeps the
// remembered entry (paused); ReleaseDestination is the forget path.
func (m *Manager) PauseReceive(session string) {
	m.mu.Lock()
	r, ok := m.receives[session]
	delete(m.receives, session)
	if ok {
		name := r.Sender()
		m.kept[name] = true
		delete(m.released, name)
		delete(m.stopping, name)
		if p, parked := m.parked[name]; parked {
			p.claimed = true
		}
	}
	m.mu.Unlock()
	m.router.CloseRoute(session) // keptSink.Close parks the sender (claimed via kept)
	if ok {
		m.router.UnregisterSink(r.SinkID)
		m.log.Info(source, "receive paused - destination sender kept", map[string]any{"session": session, "sender": r.Sender()})
	}
}

// ReleaseDestination destroys a remembered destination sender (forget / stale entry): a live route
// on it is closed with destroy semantics, a parked one is destroyed, and claimRemembered never claims
// it again in this process (the cfg spawn snapshot may still list it). Idempotent.
func (m *Manager) ReleaseDestination(sender string) {
	if !strings.HasPrefix(sender, linkPrefix) {
		sender = linkPrefix + sender
	}
	m.mu.Lock()
	var sessions []Receive
	for sess, r := range m.receives {
		if r.Sender() == sender {
			sessions = append(sessions, r)
			delete(m.receives, sess)
		}
	}
	var destroyNow medialink.Sink
	if p, parked := m.parked[sender]; parked {
		delete(m.parked, sender)
		destroyNow = p.inner
	} else if len(sessions) > 0 {
		m.stopping[sender] = true // the closing route's keptSink.Close destroys instead of parking
	}
	delete(m.kept, sender)
	delete(m.claimAt, sender)
	m.released[sender] = true
	m.mu.Unlock()
	for _, r := range sessions {
		m.router.CloseRoute(r.Session)
		m.router.UnregisterSink(r.SinkID)
	}
	if destroyNow != nil {
		closeOrDestroy(destroyNow)
	}
	m.log.Info(source, "destination sender released", map[string]any{"sender": sender, "routesClosed": len(sessions), "wasParked": destroyNow != nil})
}

// preferredCodecForModel maps the config preferred-codec string to the wire codec used to estimate
// the adaptive budget's model target at offer time (the governor refines with the actual negotiated
// codec). Unknown/auto => H.264 (the highest-bitrate estimate, a safe initial ceiling).
func preferredCodecForModel(prefer string) medialink.Codec {
	switch strings.ToLower(strings.TrimSpace(prefer)) {
	case "hevc", "h265":
		return medialink.CodecHEVC
	case "av1":
		return medialink.CodecAV1
	default:
		return medialink.CodecH264
	}
}

// preferDecoders narrows the offered decode caps to the preferred codec - only when the target
// actually holds a matching encoder (else nil = full matrix, never a broken raw fallback).
func preferDecoders(prefer string, caps *medialink.Caps) []string {
	var want string
	switch strings.ToLower(strings.TrimSpace(prefer)) {
	case "hevc":
		want = medialink.DecodeHEVC
	case "h264":
		want = medialink.DecodeH264
	case "mjpeg":
		want = medialink.DecodeJPEG
	default:
		return nil // auto
	}
	if caps == nil {
		return nil
	}
	for _, enc := range caps.Encoders {
		if encoderCodec(enc) == want {
			return []string{want}
		}
	}
	return nil
}

// encoderCodec maps an ffmpeg encoder name to its decode-capability name.
func encoderCodec(enc string) string {
	switch {
	case strings.HasPrefix(enc, "hevc") || enc == "libx265":
		return medialink.DecodeHEVC
	case strings.HasPrefix(enc, "h264") || enc == "libx264":
		return medialink.DecodeH264
	case enc == "mjpeg":
		return medialink.DecodeJPEG
	}
	return ""
}

// ── kept-alive republish senders (VRAM interop-churn fix, mirrors 12b25a7) ────

// keptSink wraps a route's inner Spout sink so a route restart (peer reconnect, decoder hard-fail)
// PARKS the sender instead of destroying it. Destroying it makes a NEW DX11 shared texture on the
// next route, which forces Resolume to re-register its GL/DX interop; on NVIDIA that churn is
// cumulative and ends in E_OUTOFVIDEOMEMORY mid-set. It delegates Write/Close and forwards the
// optional ZeroCopySink / PipelineReporter surfaces so the native GPU decode path and the route
// panel keep working.
type keptSink struct {
	m     *Manager
	inner medialink.Sink
	name  string
	w, h  int
}

var _ medialink.ZeroCopySink = (*keptSink)(nil)
var _ medialink.PipelineReporter = (*keptSink)(nil)

func (k *keptSink) Write(f *medialink.Frame) error { return k.inner.Write(f) }

// SharedTexture forwards the inner sink's destination texture (medialink.ZeroCopySink) so the
// native decoder can still render straight into it; zero/false when the inner has none (CPU sink).
func (k *keptSink) SharedTexture() (uint64, uint32, int, int, string, bool) {
	if zc, ok := k.inner.(medialink.ZeroCopySink); ok {
		return zc.SharedTexture()
	}
	return 0, 0, 0, 0, "", false
}

// PipeStats forwards the inner sink's telemetry (medialink.PipelineReporter); zero when absent.
func (k *keptSink) PipeStats() medialink.PipelineStats {
	if pr, ok := k.inner.(medialink.PipelineReporter); ok {
		return pr.PipeStats()
	}
	return medialink.PipelineStats{}
}

// Close parks the inner sink (kept alive) unless StopReceive flagged it for destruction.
func (k *keptSink) Close() error { return k.m.closeKept(k) }

// parkedSink is a kept-alive republish sender held between routes.
type parkedSink struct {
	inner medialink.Sink
	w, h  int
	since time.Time
	// claimed: the destination of a REMEMBERED receive (claimed at start or kept for it): no idle TTL
	// and last in line for cap eviction - it lives until the receive is forgotten or the app exits.
	claimed bool
}

// openReceiveSink is the route sink open path: reuse a parked sender (same dims) so its shared
// handle is unchanged, replace it on a dims change, or open a fresh one. The result is always a
// keptSink so the next Close parks rather than destroys.
func (m *Manager) openReceiveSink(name string, w, h int) (medialink.Sink, error) {
	m.mu.Lock()
	p, ok := m.parked[name]
	if ok {
		delete(m.parked, name)
	}
	m.mu.Unlock()
	if ok {
		if ks, isK := p.inner.(*keeperSink); isK && (ks.lost.Load() || !ks.k.Has(name)) {
			// Keeper lost it since parking (checkKeeper may not have run yet): open a fresh destination.
			ks.lost.Store(true)
			ok = false
		}
	}
	if ok {
		// IMMORTAL SENDER: reuse the kept-alive sender REGARDLESS of a source-resolution change, so
		// its DX11 shared texture + handle never change. Resolume registered its GL/DX interop against
		// this handle once, early; forcing it to re-register on a saturated card is the mid-set crash.
		// A source-res change is absorbed downstream - the native decoder's video processor scales the
		// new source into this fixed texture (in!=out already works), and the CPU/foreign path drops a
		// mismatched frame (stale picture) instead of relinking. Geometry is pinned at the FIRST open
		// for the whole session; keptSink carries the sender's OWN dims, not the new source's.
		if p.w != w || p.h != h {
			m.log.Info(source, "receive sink reopened at a new source resolution - keeping the immortal Spout sender (decode scales into it; handle unchanged)",
				map[string]any{"sender": name, "senderW": p.w, "senderH": p.h, "sourceW": w, "sourceH": h})
		} else {
			m.log.Info(source, "receive sink reopened - reusing kept-alive Spout sender (shared handle unchanged)",
				map[string]any{"sender": name, "w": p.w, "h": p.h})
		}
		return &keptSink{m: m, inner: p.inner, name: name, w: p.w, h: p.h}, nil
	}
	// Governor gate: a NEW sender registers a NEW GL/DX interop (Resolume opens the shared texture).
	// On a saturated card that registration FAILS and can wedge Resolume. Under low free VRAM refuse
	// the new sender - the source does not appear (missing beats a crash) and the route retries when
	// headroom returns. Existing routes (the parked-reuse path above) are never gated.
	if m.keeperHas(name) { // adopt the keeper-hosted destination: no admission, no new sender
		inner, err := m.openSink(name, w, h)
		if err != nil {
			return nil, err
		}
		return &keptSink{m: m, inner: inner, name: name, w: w, h: h}, nil
	}
	m.mu.Lock()
	a, preAdmitted := m.pending[name]
	delete(m.pending, name)
	if !preAdmitted {
		// No pre-offer decision (a route not started by StartReceive): the full new-sender gate.
		a = m.gateAttempt(name, m.senderCreateGate(w, h), m.now())
	}
	m.mu.Unlock()
	if !a.Allow {
		m.log.Warn(source, "receive sink NOT opened - VRAM budget refuses a new destination sender (Resolume would register a new interop on a full card). Source appears when VRAM recovers.",
			map[string]any{"sender": name, "freeMB": a.FreeMB, "needMB": a.NeedMB, "requiredMB": a.RequiredMB, "policy": a.Policy, "reason": a.Reason})
		return nil, fmt.Errorf("mediaroute: refusing new sender %q under VRAM pressure (%s)", name, a.Reason)
	}
	inner, err := m.openNewSender(name, w, h, a.Attempt, a.FreeMB)
	if err != nil {
		return nil, err
	}
	return &keptSink{m: m, inner: inner, name: name, w: w, h: h}, nil
}

// openNewSender opens a NEW destination sender (already admitted). attempt = admitted only as a
// verified attempt: the allocation happened in THIS media child (GL path behind the survivable interop
// probe) - re-read headroom; a collapse backs the sender out at once, before a decoder or Resolume
// builds on it, and the caller holds under the attempt bounds.
func (m *Manager) openNewSender(name string, w, h int, attempt bool, freeBefore uint64) (medialink.Sink, error) {
	inner, err := m.openSink(name, w, h)
	if err != nil {
		if attempt {
			m.noteAttempt(name, false, freeBefore, "open failed: "+err.Error())
		}
		return nil, err
	}
	if !attempt {
		return inner, nil
	}
	ok, free, why := m.verifyAttempt()
	m.noteAttempt(name, ok, free, why)
	if !ok {
		closeOrDestroy(inner)
		m.log.Warn(source, "receive sink attempt BACKED OUT - free VRAM collapsed after creating the destination; holding",
			map[string]any{"sender": name, "freeMB": free, "why": why})
		return nil, fmt.Errorf("mediaroute: sender %q backed out after a verified attempt (%s)", name, why)
	}
	m.log.Info(source, "receive sink opened as a verified attempt on a tight card", map[string]any{"sender": name, "freeMB": free, "why": why})
	return inner, nil
}

// receiveGate is the pre-offer admission: the unified receive gate (decoder + new sender + follow)
// when wired, else the sender gate (only for a new sender). Same fail-open rules as senderCreateGate.
func (m *Manager) receiveGate(w, h, fps int, newSender bool) Admission {
	if m.admitRecv == nil || m.cfg == nil || !m.cfg().VramGovernorEnabled() {
		if !newSender {
			return Admission{Allow: true, Reason: "kept destination"}
		}
		return m.senderCreateGate(w, h)
	}
	return m.admitRecv(w, h, fps, newSender)
}

// senderCreateFloorMB is the free-VRAM floor below which a NEW sender (a fresh interop registration)
// is refused; matches the decode rebuild floor - a sender + its shared texture needs comparable
// headroom to come up.
const senderCreateFloorMB = 768

// senderCreateGate reports whether a NEW sender creation (w x h) must be refused for lack of VRAM,
// with the reason + numbers. Prefers the UNIFIED budget seam (geometry-aware cost + reserve +
// self-cap); falls back to the static floor when the budget is not wired. Fails open: governor
// disabled, no seam, or headroom unknown => never blocks.
func (m *Manager) senderCreateGate(w, h int) Admission {
	if m.cfg == nil || !m.cfg().VramGovernorEnabled() {
		return Admission{Allow: true, Reason: "governor off"}
	}
	if m.admitSndr != nil {
		return m.admitSndr(w, h)
	}
	if m.headroom == nil {
		return Admission{Allow: true, Reason: "no headroom source"}
	}
	floor := uint64(senderCreateFloorMB)
	if r := m.cfg().ResolvedVramReserveMB(); r > 0 {
		floor = uint64(r)
	}
	hr := m.headroom()
	return Admission{Allow: !hr.Present || hr.FreeMB >= floor, Policy: "static-floor",
		Reason: fmt.Sprintf("free %d MB vs floor %d MB", hr.FreeMB, floor), FreeMB: hr.FreeMB, RequiredMB: floor}
}

// closeKept is keptSink.Close: destroy on an explicit stop, else publish ONE transparent frame and
// park the sender. Blocking sink I/O runs outside m.mu (Send waits for the worker read; Close joins).
func (m *Manager) closeKept(k *keptSink) error {
	m.mu.Lock()
	destroy := m.stopping[k.name]
	if destroy {
		delete(m.stopping, k.name)
	}
	m.mu.Unlock()
	if destroy {
		closeOrDestroy(k.inner)
		return nil
	}
	if ks, ok := k.inner.(*keeperSink); ok { // keeper destination: park = keeper clear, no host blank
		if ks.lost.Load() {
			return nil // keeper lost it: nothing to park, the reopen builds a new destination
		}
		if err := ks.k.Clear(ks.s.Name); err != nil {
			m.log.Debug(source, "kept-alive park: keeper clear failed", map[string]any{"sender": k.name, "err": err.Error()})
		}
		m.parkKept(k)
		return nil
	}
	if blank := m.zeroFrame(k.w * k.h * 4); blank != nil {
		if err := k.inner.Write(&medialink.Frame{Kind: medialink.KindVideo, Codec: medialink.CodecNRGBA, Payload: blank}); err != nil {
			m.log.Debug(source, "kept-alive park: transparent frame write failed", map[string]any{"sender": k.name, "err": err.Error()})
		}
	} else {
		m.log.Debug(source, "kept-alive park: sender above the shared blank cap - last picture kept", map[string]any{"sender": k.name, "w": k.w, "h": k.h})
	}
	m.parkKept(k)
	return nil
}

// parkKept adds k to the parked cache under the cap (drop-oldest; evicted inner closed outside mu).
func (m *Manager) parkKept(k *keptSink) {
	m.parkInner(k.name, k.inner, k.w, k.h, m.isRemembered(k.name))
}

// parkInner adds a sender to the parked cache under the cap. Eviction is drop-oldest among UNCLAIMED
// entries first; a claimed (remembered) destination is evicted only when every entry is claimed.
func (m *Manager) parkInner(name string, inner medialink.Sink, w, h int, claimed bool) {
	entry := &parkedSink{inner: inner, w: w, h: h, since: m.now(), claimed: claimed}
	m.mu.Lock()
	var evName string
	var evicted medialink.Sink
	if old, exists := m.parked[name]; exists {
		if old.inner != inner {
			evName, evicted = name, old.inner // stale duplicate under one name: close it, don't leak
		}
	} else if len(m.parked) >= parkCap {
		var oldest time.Time
		oldestClaimed := true
		for n, p := range m.parked {
			better := evName == "" || (oldestClaimed && !p.claimed) ||
				(p.claimed == oldestClaimed && p.since.Before(oldest))
			if better {
				evName, oldest, oldestClaimed = n, p.since, p.claimed
			}
		}
		evicted = m.parked[evName].inner
		delete(m.parked, evName)
	}
	m.parked[name] = entry
	m.mu.Unlock()
	if evicted != nil {
		closeOrDestroy(evicted)
		m.log.Info(source, "kept-alive sender evicted - cache full (drop-oldest)", map[string]any{"sender": evName})
	}
}

// reapParked destroys parked senders idle longer than parkTTL (inner Close runs outside mu).
func (m *Manager) reapParked() {
	now := m.now()
	m.mu.Lock()
	var expired []struct {
		name  string
		inner medialink.Sink
	}
	for n, p := range m.parked {
		if p.claimed && m.rememberedLocked(n) {
			continue // a remembered receive's destination is kept for the whole session
		}
		if now.Sub(p.since) > parkTTL {
			expired = append(expired, struct {
				name  string
				inner medialink.Sink
			}{n, p.inner})
			delete(m.parked, n)
		}
	}
	m.mu.Unlock()
	for _, e := range expired {
		closeOrDestroy(e.inner)
		m.log.Info(source, "kept-alive sender released after idle TTL", map[string]any{"sender": e.name})
	}
}

// isRemembered reports whether sender name is the destination of a remembered receive.
func (m *Manager) isRemembered(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rememberedLocked(name)
}

// rememberedLocked is isRemembered for callers holding m.mu (cfg is a pure snapshot read). Daemon
// pushes (kept / released) win over the spawn snapshot.
func (m *Manager) rememberedLocked(name string) bool {
	if m.released[name] {
		return false
	}
	if m.kept[name] {
		return true
	}
	if m.cfg == nil {
		return false
	}
	for _, r := range m.cfg().RememberedReceives {
		if r.DestName() != "" && linkPrefix+r.DestName() == name {
			return true
		}
	}
	return false
}

// claimRetry bounds how often an unclaimed remembered destination is re-tried (admission is cheap,
// but a refused claim must not log/allocate every scan).
const claimRetry = 10 * time.Second

// claimRemembered (1a "claim early, keep forever") opens the destination of every remembered receive
// whose nominal geometry is known BEFORE its route exists - at media-plane start and then on the scan
// cadence while unclaimed - and parks it as claimed (no TTL). A later route reuses it (same handle:
// Resolume registers once). Admission-gated like any new sender (verified attempt on a tight card).
// GPU destinations only (ZeroCopyDecode): the frame path has nothing to pre-claim.
func (m *Manager) claimRemembered() {
	if m.cfg == nil {
		return
	}
	cfg := m.cfg()
	if !cfg.ZeroCopyDecode() {
		return
	}
	now := m.now()
	for _, r := range cfg.RememberedReceives {
		if r.DestName() == "" || r.W <= 0 || r.H <= 0 {
			continue
		}
		name := linkPrefix + r.DestName()
		m.mu.Lock()
		_, parked := m.parked[name]
		busy := false
		for _, rc := range m.receives {
			if rc.Sender() == name && rc.Peer == r.Peer {
				busy = true // a route owns (or is opening) this destination
				break
			}
		}
		last, tried := m.claimAt[name]
		if parked || busy || m.released[name] || (tried && now.Sub(last) < claimRetry) {
			m.mu.Unlock()
			continue
		}
		m.claimAt[name] = now
		m.mu.Unlock()
		if r.Stale(now) {
			// Gone/superseded identity: no blank sender in Resolume for it (incident 2026-12-03). The
			// route still opens one on demand if the peer returns and advertises the source.
			if !tried {
				m.log.Info(source, "remembered destination NOT claimed - peer stale (superseded or unseen); a route recreates it if the peer returns",
					map[string]any{"sender": name, "peer": r.Peer, "supersededBy": r.SupersededBy, "lastSeen": r.LastSeen})
			}
			continue
		}
		a := Admission{Allow: true, Reason: "adopt keeper-hosted destination"}
		if !m.keeperHas(name) {
			m.mu.Lock()
			a = m.gateAttempt(name, m.senderCreateGate(r.W, r.H), now)
			m.mu.Unlock()
		}
		if !a.Allow {
			m.log.Debug(source, "remembered destination not claimed yet - VRAM budget", map[string]any{
				"sender": name, "freeMB": a.FreeMB, "requiredMB": a.RequiredMB, "reason": a.Reason})
			continue
		}
		inner, err := m.openNewSender(name, r.W, r.H, a.Attempt, a.FreeMB)
		if err != nil {
			m.log.Debug(source, "remembered destination claim failed", map[string]any{"sender": name, "err": err.Error()})
			continue
		}
		m.parkInner(name, inner, r.W, r.H, true)
		m.log.Info(source, "remembered destination claimed at start - kept for the session (Resolume sees one sender, once)",
			map[string]any{"sender": name, "w": r.W, "h": r.H, "attempt": a.Attempt})
	}
}

// destroyAllParked closes every held sender (Start shutdown).
func (m *Manager) destroyAllParked() {
	m.mu.Lock()
	all := m.parked
	m.parked = map[string]*parkedSink{}
	m.mu.Unlock()
	for _, p := range all {
		_ = p.inner.Close() // a keeper destination only DETACHES here: it outlives this process (1b)
	}
	if len(all) > 0 {
		m.log.Info(source, "kept-alive senders released on shutdown", map[string]any{"count": len(all)})
	}
}

// ── videoshare-backed source/sink ─────────────────────────────────────────────

// spoutSource adapts a shared capture subscription to a medialink Source. Frames carry a Release
// hook (refcounted pooled capture buffer); the per-route fps cap drops over-budget frames here,
// before any encode/crypto cost - the readback itself is already capped inside the receiver
// (videoshare.RecvOptions.MaxFPS), which is what actually bounds sender bandwidth.
//
// The capture attaches LAZILY, on the first Next. A zero-copy encode session (the native MF
// child reading the sender's shared texture itself, medialink.ZeroCopySource) never calls Next,
// and an eager attach would spin the GL context + readback + pooled buffers for a consumer that
// does not exist - exactly the cost zigmedia inc 1 removes.
type spoutSource struct {
	name    string
	maxFPS  float64
	attach  func(name string, maxFPS float64) (captureFeed, error)
	shareOf func(name string) (uint64, uint32, int, int, bool)

	minGap time.Duration // MediaLink.MaxFPS cap (0 = uncapped)
	last   time.Time
	// capped counts frames discarded BY THE FPS CAP - deliberate rate limiting, not loss. It
	// rides PipelineStats.RateCapped so the panel can say so; folding it into Dropped alone made
	// a healthy 60 fps source feeding a 40 fps route read "dropped 41902 and climbing".
	capped atomic.Uint64

	mu   sync.Mutex
	feed captureFeed // nil until the first Next attaches (or a test injects one)
}

func (m *Manager) openSpoutSource(name string, _, _ int) (medialink.Source, error) {
	fps := m.cfg().FPSCap()
	s := &spoutSource{
		name: name, maxFPS: float64(fps), shareOf: m.senderShare,
		// Shared capture: N routes on one Spout sender fan out from ONE readback (capture.go).
		attach: func(n string, f float64) (captureFeed, error) { return m.hub.attach(n, f) },
	}
	if fps > 0 {
		s.minGap = time.Duration(float64(time.Second) / float64(fps))
	}
	return s, nil
}

// SharedTexture implements medialink.ZeroCopySource: the sender's DX11 shared-texture handle +
// format, resolved from the (cached) registry scan. Pure lookup - it never opens a capture.
func (s *spoutSource) SharedTexture() (uint64, uint32, int, int, string, bool) {
	if s.shareOf == nil || s.name == "" {
		return 0, 0, 0, 0, "", false
	}
	h, fmt, w, hh, ok := s.shareOf(s.name)
	if !ok {
		return 0, 0, 0, 0, "", false
	}
	return h, fmt, w, hh, s.name, true
}

// PipeStats implements medialink.PipelineReporter: the per-route fps-cap discards, reported BOTH
// in the Dropped total (so the whole-chain number stays complete) and in RateCapped (so the panel
// can separate deliberate throttling from real frame loss).
func (s *spoutSource) PipeStats() medialink.PipelineStats {
	n := s.capped.Load()
	return medialink.PipelineStats{Dropped: n, RateCapped: n}
}

// feedOrAttach returns this route's capture feed, opening the shared capture on first use.
func (s *spoutSource) feedOrAttach() (captureFeed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.feed != nil {
		return s.feed, nil
	}
	if s.attach == nil {
		return nil, errors.New("mediaroute: spout source has no capture backend")
	}
	f, err := s.attach(s.name, s.maxFPS)
	if err != nil {
		return nil, err
	}
	s.feed = f
	return f, nil
}

func (s *spoutSource) Next(ctx context.Context) (*medialink.Frame, error) {
	feed, err := s.feedOrAttach()
	if err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case f, ok := <-feed.frames():
			if !ok {
				return nil, io.EOF // capture ended - route ends cleanly
			}
			if s.minGap > 0 {
				now := time.Now()
				if now.Sub(s.last) < s.minGap {
					f.ref.release() // over this route's fps budget - drop our reference
					s.capped.Add(1)
					continue
				}
				s.last = now
			}
			ref := f.ref
			return &medialink.Frame{Kind: medialink.KindVideo, Codec: medialink.CodecNRGBA,
				Payload: f.img.Pix, Release: ref.release}, nil
		}
	}
}

// Close releases this route's capture subscription. A source that never attached (zero-copy
// route) has nothing to close - the readback was never opened.
func (s *spoutSource) Close() error {
	s.mu.Lock()
	f := s.feed
	s.feed = nil
	s.mu.Unlock()
	if f != nil {
		f.close()
	}
	return nil
}

// spoutSink presents decoded frames as a named local Spout sender. Write is called serially by the
// route's jitter drain, so the diagnostic counters need no locking.
type spoutSink struct {
	log *logbus.Bus
	fs  videoshare.FrameSender
	// shared is non-nil when the sender was opened eagerly with its destination GPU texture
	// exposed (zigmedia inc 2). It IS fs - the same object - so a refused native decode session
	// still publishes through Write without needing a second sender under this name.
	shared    videoshare.SharedSender
	name      string
	w, h      int
	sentOne   bool          // logged the first delivered frame (sender is now visible)
	dropped   atomic.Uint64 // frames skipped for wrong kind/size (compressed passthrough, dims mismatch)
	loggedBad bool          // logged the first drop once (rate-limit)
	// pubFrames/pubBytes are the volume Write actually PUBLISHED. Write returns nil for a frame it
	// threw away - an error-shaped contract over a volume-shaped operation, which is exactly how a
	// total failure hides: "no error" is indistinguishable from "nothing happened". Dropped cannot
	// stand in for it either, because a sink that drops nothing and publishes nothing reports the
	// same zero as a healthy idle one.
	pubFrames atomic.Uint64
	pubBytes  atomic.Uint64
}

// PipeStats implements medialink.PipelineReporter: the decode wrapper sums these drops into the
// route's Dropped and carries the published volume up, so "route up, frames arriving, no Spout
// sender" is visible as a number instead of as a Write that answered nil.
func (s *spoutSink) PipeStats() medialink.PipelineStats {
	fs := framedebug.For(s.stage()).Stats()
	return medialink.PipelineStats{Dropped: s.dropped.Load(),
		PubFrames: s.pubFrames.Load(), PubBytes: s.pubBytes.Load(),
		PubStalledMs: fs.StalledMs, PubChanges: fs.Changes, PubHash: fs.Hash,
		PubPeakFrac: fs.PeakFrac}
}

// stage names this sink's framedebug recorder. Per-sender, so two routes publishing different
// pictures cannot average each other's stall away.
func (s *spoutSink) stage() string { return "out:" + s.name }

func (m *Manager) openSpoutSink(name string, w, h int) (medialink.Sink, error) {
	// Native decode wanted → open the sender EAGERLY so its destination texture exists before the
	// decode engine is chosen (a decoder cannot create one). A failure here is not fatal: fall
	// straight through to the lazy frame sender, i.e. today's path byte for byte.
	if m.cfg().ZeroCopyDecode() && m.keeper != nil && m.cfg().SenderKeeperEnabled() {
		// 1b: the destination lives in rave-mate-keeper - ADOPTED when it already exists (restart /
		// update: same handle, nothing new in Resolume), created otherwise (admitted by the caller).
		s, created, err := m.keeper.Ensure(name, w, h)
		if err == nil {
			m.log.Info(source, "receive sink open (keeper-hosted GPU destination)", map[string]any{
				"sender": name, "w": s.W, "h": s.H, "adopted": !created})
			ks := &keeperSink{m: m, k: m.keeper, s: s}
			m.mu.Lock()
			m.kSinks[name] = ks
			m.mu.Unlock()
			return ks, nil
		}
		// Missing sidecar, spawn failure, keeper dead, or its one re-create spent: today's in-process sender.
		m.log.Warn(source, "sender keeper unavailable - using the in-process sender", map[string]any{
			"sender": name, "err": err.Error()})
	}
	if m.cfg().ZeroCopyDecode() && m.newSharedSnd != nil {
		if ss, err := m.newSharedSnd(name, w, h); err == nil {
			m.log.Info(source, "receive sink open (GPU destination texture)", map[string]any{
				"sender": name, "w": w, "h": h, "fmt": ss.Format()})
			return &spoutSink{log: m.log, fs: ss, shared: ss, name: name, w: w, h: h}, nil
		} else if why, hold := m.noFramePathFallback(err, w, h); hold {
			// The frame path is HEAVIER on a full card (CPU upload + a fresh GL/DX interop + 2x 33 MB host
			// buffers at 4K): never step down to it under VRAM pressure - hold instead.
			m.log.Warn(source, "no GPU destination texture under VRAM pressure - holding (no CPU frame-path fallback)",
				map[string]any{"sender": name, "err": err.Error(), "why": why})
			return nil, fmt.Errorf("mediaroute: GPU destination for %q unavailable under VRAM pressure (%s): %w", name, why, err)
		} else {
			m.log.Warn(source, "no GPU destination texture for this receive sink - using the frame path",
				map[string]any{"sender": name, "err": err.Error()})
		}
	}
	fs, err := videoshare.NewFrameSender(m.log, name)
	if err != nil {
		return nil, fmt.Errorf("mediaroute: video share unavailable: %w", err)
	}
	m.log.Info(source, "receive sink open", map[string]any{"sender": name, "w": w, "h": h})
	return &spoutSink{log: m.log, fs: fs, name: name, w: w, h: h}, nil
}

// noFramePathFallback decides whether a failed GPU-destination open may fall back to the CPU frame
// path. hold=true when the failure is VRAM/interop-shaped or the budget would not fully admit a new
// sender now (an attempt band counts as pressure).
func (m *Manager) noFramePathFallback(err error, w, h int) (why string, hold bool) {
	msg := strings.ToLower(err.Error())
	for _, sig := range []string{"interop", "0x8876017c", "outofvideomemory", "did not initialise"} {
		if strings.Contains(msg, sig) {
			return "interop/VRAM-shaped failure: " + sig, true
		}
	}
	if a := m.senderCreateGate(w, h); !a.Allow || a.Attempt {
		return "budget: " + a.Reason, true
	}
	return "", false
}

// SharedTexture implements medialink.ZeroCopySink: the local sender's destination texture. Pure
// lookup of scalars resolved at open - it never touches a pixel and never creates anything.
func (s *spoutSink) SharedTexture() (uint64, uint32, int, int, string, bool) {
	if s.shared == nil {
		return 0, 0, 0, 0, "", false
	}
	h := s.shared.Handle()
	if h == 0 {
		return 0, 0, 0, 0, "", false
	}
	return h, s.shared.Format(), s.w, s.h, s.name, true
}

func (s *spoutSink) Write(f *medialink.Frame) error {
	want := s.w * s.h * 4
	// EXACT match only: the sender geometry is immortal (pinned at first open), so a frame at any
	// other size must NOT be published - wrapping it at s.w stride would garble it, and a differently
	// sized SendImage would relink the sender (new texture => Resolume re-registers interop => crash).
	// Drop it instead: the picture goes stale on its last good frame, which the composition rides out.
	if f.Kind != medialink.KindVideo || len(f.Payload) != want {
		// Undecoded/foreign frame - skip, never fatal. But a *sustained* stream of these means the
		// Spout sender never materializes (it's created on the first real SendImage), so surface it
		// once: this is the "route up, frames received, but no Spout source" failure.
		s.dropped.Add(1)
		if !s.loggedBad {
			s.loggedBad = true
			s.log.Warn(source, "receive sink dropping frames - no Spout sender will appear", map[string]any{
				"sender": s.name, "kind": int(f.Kind), "gotBytes": len(f.Payload), "wantBytes": want,
				"hint": "compressed frame reached the raw sink (decode bypassed) or dims mismatch"})
		}
		return nil
	}
	img := &image.NRGBA{Pix: f.Payload, Stride: s.w * 4, Rect: image.Rect(0, 0, s.w, s.h)}
	// Observe BEFORE Send: the payload is a pooled buffer the sink does not own past this call.
	framedebug.For(s.stage()).Frame(img)
	// Testcard self-detects (6 samples on a non-card frame): when the diagnostic card is routed,
	// this stage proves exactly which frames arrived, repeated or went missing.
	testcard.Observe(s.stage(), img)
	if err := s.fs.Send(img); err != nil {
		return err
	}
	s.pubFrames.Add(1)
	s.pubBytes.Add(uint64(want))
	if !s.sentOne {
		s.sentOne = true
		s.log.Info(source, "receive sink live - Spout sender publishing", map[string]any{
			"sender": s.name, "w": s.w, "h": s.h, "droppedBefore": s.dropped.Load()})
	}
	return nil
}

func (s *spoutSink) Close() error { s.fs.Close(); return nil }

func randID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
