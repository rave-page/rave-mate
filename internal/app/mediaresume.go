package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/debuglog"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/mediaroute"
	"rave.page/mate/internal/ndiout"
	"rave.page/mate/internal/webcam"
)

// rememberingReceives wraps the video-receive control so the set of remote sources the user
// activated is PERSISTED (config.RememberedReceives) and AUTO-REACTIVATED when the source PC
// advertises them again - across restarts, reconnects and the source going offline and back.
//
// Intent capture: an explicit StartReceive remembers (peer, sourceID); an explicit StopReceive
// forgets it. A source merely going offline does NOT forget - that is exactly the case we want to
// resume. Reconcile runs on a ticker in the daemon, uses the ReceiveControl surface (so it works
// identically for the in-proc manager and the media-child proxy), and calls the INNER StartReceive
// (already remembered - no re-persist). The daemon owns cfg.Save().
type rememberingReceives struct {
	mediaroute.ReceiveControl
	log     *logbus.Bus
	cfg     *config.Config
	save    func()
	mu      sync.Mutex               // guards RememberedReceives writes + Save + kick
	kick    map[string]bool          // resumed keys: reconcile resets their backoff (bounded by the remembered set)
	backoff map[string]*reoffBackoff // per (peer,source) re-offer backoff; reconcile-goroutine only (no lock)
	// peerUp reports whether the peer link to a node is connected (nil = always). A down->up
	// transition (link flap recovered) resets that peer's backoff so its remembered receives resume
	// at once instead of after up to reoffCap. reconcile-goroutine only.
	peerUp func(node string) bool
	wasUp  map[string]bool
	// successor reports peerlink identity succession (nil = none): the remembered peer's address is now
	// answered by another TRUSTED, connected node (peerlink.Manager.Successor).
	successor func(node string) (string, bool)
	// staleRel: keys whose destination was released this session for succession (reconcile-goroutine
	// only; bounded by the remembered set).
	staleRel map[string]bool
	clock    func() time.Time // nil = time.Now (fake clock in tests)
	// holds: VRAM-held remembered receives (key peer\x00source) with the numbers the media plane sent back
	// in the held error (ctl routes / encoder-scan). Bounded by the remembered set; holdMu since ctl reads.
	holdMu sync.Mutex
	holds  map[string]mediaroute.Hold
	// states: one ReceiveState per remembered entry (ctl routes / UI). holdMu; bounded by the remembered
	// set (pruned every reconcile).
	states map[string]ReceiveState
	// lastReset: per peer, when a reconnect last reset its backoff (flap guard; reconcile goroutine).
	lastReset map[string]time.Time
	// NDI output (app/ndi.go): ndiKick pushes a changed selection at once (ndiPlane.Kick), ndiStatus
	// reads the media child's rave-mate-ndi status. Both nil without the media child; set before the UI.
	ndiKick   func()
	ndiStatus func() (ndiout.Status, bool)
}

var _ mediaroute.HoldReporter = (*rememberingReceives)(nil)

// noteHold records the hold carried by a held StartReceive error.
func (r *rememberingReceives) noteHold(key string, err error) {
	h, ok := mediaroute.ParseHeld(err)
	if !ok {
		return
	}
	r.holdMu.Lock()
	defer r.holdMu.Unlock()
	if r.holds == nil {
		r.holds = map[string]mediaroute.Hold{}
	}
	r.holds[key] = h
}

func (r *rememberingReceives) clearHold(key string) {
	r.holdMu.Lock()
	delete(r.holds, key)
	r.holdMu.Unlock()
}

// Holds lists the current VRAM-held remembered receives, oldest first.
func (r *rememberingReceives) Holds() []mediaroute.Hold {
	r.holdMu.Lock()
	defer r.holdMu.Unlock()
	out := make([]mediaroute.Hold, 0, len(r.holds))
	for _, h := range r.holds {
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

// re-offer backoff: a died route is retried fast (immediate, then 1s, 2s, 4s … capped), so a stage
// blip recovers in ~1s, but a source that stays gone/unreachable is not hammered. The backoff resets
// once a route has stayed up for reoffResetStable (so flapping keeps backing off, a stable route does
// not inherit old penalty).
const (
	reoffBase        = 1 * time.Second
	reoffCap         = 30 * time.Second
	reoffResetStable = 5 * time.Second
	reoffHeldRecheck = 2 * time.Second // VRAM-held source: local admission re-check cadence (no offer sent)
	// reoffRefusedCap bounds the backoff after a REFUSED / unanswered offer (the sender said no, or never
	// answered): 5 s, 10 s, ... 60 s - not the establish-grace loop (every 9 s forever, 2026-12-03).
	reoffRefusedBase = 5 * time.Second
	reoffRefusedCap  = 60 * time.Second
	// reoffFlapGuard: a peer reconnect resets backoff at most once per this window (a flapping link must
	// not turn the backoff into a fixed fast loop).
	reoffFlapGuard = reoffCap
)

type reoffBackoff struct {
	next      time.Time     // earliest next re-offer attempt
	interval  time.Duration // current backoff step
	liveSince time.Time     // when the current live route (with frames) was first seen (zero = not live)
	attempts  int           // offers since the last stable live route (log thinning)
	// lastReason: the last refusal reason (logged once per distinct reason; cleared by a stable route).
	lastReason string
	// refusedSeen: sessions whose refusal already armed the backoff (bounded: reset past 8 entries).
	refusedSeen map[string]bool
}

func (b *reoffBackoff) markRefused(sess string) {
	if b.refusedSeen == nil || len(b.refusedSeen) >= 8 {
		b.refusedSeen = map[string]bool{}
	}
	b.refusedSeen[sess] = true
}

// Remembered-receive states (one per entry; ctl routes / UI).
const (
	StatePaused      = "paused"             // explicit stop: kept, destination kept, not auto-reactivated
	StateSuperseded  = "superseded"         // peer gone, address answered by another paired node
	StateWaitingPeer = "waiting for peer"   // peer link down
	StateNoSource    = "peer up, no source" // peer up, source not advertised
	StateUnavailable = "source unavailable" // advertised, but the sender says it cannot deliver
	StateHeld        = "held"               // VRAM admission holds the offer locally
	StateOffering    = "offering"           // offer in flight
	StateRefused     = "offer refused"      // last offer refused / unanswered; backing off
	StateBackoff     = "backing off"        // waiting out the re-offer backoff
	StateLive        = "live"               // route up, frames flowing
	StateNoSignal    = "no signal"          // route up, no frames from the sender
)

// ReceiveState is one remembered receive's current state.
type ReceiveState struct {
	Peer, SourceID, Name, Sender string
	State                        string
	Reason                       string
	Since                        time.Time // entered this state
	NextTry                      time.Time // next offer attempt (backoff states)
	LastSeen                     time.Time // peer last seen (zero = untracked)
}

// setState records an entry's state (Since kept while unchanged).
func (r *rememberingReceives) setState(w config.RememberedReceive, key, st, reason string, next, now time.Time) {
	r.holdMu.Lock()
	defer r.holdMu.Unlock()
	if r.states == nil {
		r.states = map[string]ReceiveState{}
	}
	since := now
	if old, ok := r.states[key]; ok && old.State == st && old.Reason == reason {
		since = old.Since
	}
	rs := ReceiveState{Peer: w.Peer, SourceID: w.SourceID, Name: w.Name, Sender: mediaroute.SenderName(w.DestName()),
		State: st, Reason: reason, Since: since}
	if st == StateRefused || st == StateBackoff || st == StateHeld {
		rs.NextTry = next
	}
	if w.LastSeen > 0 {
		rs.LastSeen = time.Unix(w.LastSeen, 0)
	}
	r.states[key] = rs
}

// pruneStates drops states of entries no longer remembered (keys nil = all).
func (r *rememberingReceives) pruneStates(keys map[string]bool) {
	r.holdMu.Lock()
	defer r.holdMu.Unlock()
	for k := range r.states {
		if !keys[k] {
			delete(r.states, k)
		}
	}
}

// ReceiveStates lists every remembered receive's state, stable order (peer, source).
func (r *rememberingReceives) ReceiveStates() []ReceiveState {
	r.holdMu.Lock()
	defer r.holdMu.Unlock()
	out := make([]ReceiveState, 0, len(r.states))
	for _, s := range r.states {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Peer != out[j].Peer {
			return out[i].Peer < out[j].Peer
		}
		return out[i].SourceID < out[j].SourceID
	})
	return out
}

// armRefused schedules the next attempt after a refused / unanswered offer (own base + cap).
func (r *rememberingReceives) armRefused(b *reoffBackoff, now time.Time) {
	if b.interval < reoffRefusedBase {
		b.interval = reoffRefusedBase
	}
	b.next = now.Add(b.interval)
	if b.interval *= 2; b.interval > reoffRefusedCap {
		b.interval = reoffRefusedCap
	}
}

// SetTransportOverride forwards to the wrapped control when it supports per-route overrides.
func (r *rememberingReceives) SetTransportOverride(peer, sourceID, mode string) error {
	if t, ok := r.ReceiveControl.(mediaroute.TransportOverrider); ok {
		return t.SetTransportOverride(peer, sourceID, mode)
	}
	return errors.New("per-route transport override unsupported by this media plane")
}

// SetSourceCaps persists one received source's per-source caps (0 = none on that axis) with its
// remembered receive and pushes them to the media plane, where a running route applies them on the
// next governor tick. A source that is not received (not remembered) is refused: caps live with it.
func (r *rememberingReceives) SetSourceCaps(peer, sourceID string, kbps, fps int) error {
	if !config.ValidSourceCaps(kbps, fps) {
		return fmt.Errorf("caps out of range: kbps 0 or %d..%d, fps 0 or %d..%d",
			config.SourceCapMinKbps, config.SourceCapMaxKbps, config.SourceCapMinFPS, config.SourceCapMaxFPS)
	}
	r.mu.Lock()
	changed, found := r.cfg.Features.MediaLink.SetSourceCaps(peer, sourceID, kbps, fps)
	r.mu.Unlock()
	if !found {
		return errors.New("source is not being received - start the route first")
	}
	if changed {
		r.save()
		r.log.Info("mediaroute", "per-source caps saved", map[string]any{"peer": peer, "source": sourceID, "maxKbps": kbps, "maxFps": fps})
	}
	if sc, ok := r.ReceiveControl.(mediaroute.SourceCapper); ok {
		return sc.SetSourceCaps(peer, sourceID, kbps, fps)
	}
	return nil // media plane without live caps: the next offer reads them from config
}

var _ mediaroute.SourceCapper = (*rememberingReceives)(nil)

func (r *rememberingReceives) StartReceive(peer, sourceID string) (string, error) {
	sess, err := r.ReceiveControl.StartReceive(peer, sourceID)
	if err != nil {
		return sess, err
	}
	r.mu.Lock()
	changed := r.cfg.Features.MediaLink.RememberReceive(peer, sourceID, r.sourceName(peer, sourceID))
	r.mu.Unlock()
	if changed {
		r.save()
		r.log.Info("mediaroute", "remembered remote source - auto-reactivates when it reappears",
			map[string]any{"peer": peer, "source": sourceID})
	}
	return sess, nil
}

// StopReceive is the explicit STOP: the route ends, a remembered entry is PAUSED (kept, destination
// sender kept so Resolume's clip stays bound, not auto-reactivated until resumed). Forget is separate
// (ForgetReceive). A session of a non-remembered source is a plain stop.
func (r *rememberingReceives) StopReceive(session string) {
	// Resolve session -> (peer, sourceID) BEFORE the route is gone.
	var peer, sid string
	for _, rc := range r.ReceiveControl.Receives() {
		if rc.Session == session {
			peer, sid = rc.Peer, rc.SourceID
			break
		}
	}
	r.mu.Lock()
	_, remembered := r.cfg.Features.MediaLink.FindReceive(peer, sid)
	r.mu.Unlock()
	if peer == "" || !remembered {
		r.ReceiveControl.StopReceive(session)
		return
	}
	r.pause(peer, sid, session)
}

// PauseRemembered pauses a remembered receive by key (ctl route-stop on an entry with no live session).
func (r *rememberingReceives) PauseRemembered(peer, sourceID string) error {
	r.mu.Lock()
	_, ok := r.cfg.Features.MediaLink.FindReceive(peer, sourceID)
	r.mu.Unlock()
	if !ok {
		return errors.New("source is not remembered")
	}
	sess := ""
	for _, rc := range r.ReceiveControl.Receives() {
		if rc.Peer == peer && rc.SourceID == sourceID {
			sess = rc.Session
			break
		}
	}
	r.pause(peer, sourceID, sess)
	return nil
}

// pause ends the live session (if any) keeping its destination, and persists Paused.
func (r *rememberingReceives) pause(peer, sid, session string) {
	if session != "" {
		if dc, ok := r.ReceiveControl.(mediaroute.DestinationControl); ok {
			dc.PauseReceive(session)
		} else {
			r.ReceiveControl.StopReceive(session)
		}
	}
	r.mu.Lock()
	changed, _ := r.cfg.Features.MediaLink.SetReceivePaused(peer, sid, true)
	r.mu.Unlock()
	if changed {
		r.save()
	}
	r.log.Info("mediaroute", "paused remote source (explicit stop) - entry + destination kept, not auto-reactivated; route-resume restarts, route-forget removes",
		map[string]any{"peer": peer, "source": sid})
}

// ResumeReceive clears Paused; the next reconcile tick offers it at once (backoff reset).
func (r *rememberingReceives) ResumeReceive(peer, sourceID string) error {
	r.mu.Lock()
	changed, found := r.cfg.Features.MediaLink.SetReceivePaused(peer, sourceID, false)
	if found {
		if r.kick == nil {
			r.kick = map[string]bool{}
		}
		r.kick[peer+"\x00"+sourceID] = true
	}
	r.mu.Unlock()
	if !found {
		return errors.New("source is not remembered")
	}
	if changed {
		r.save()
		r.log.Info("mediaroute", "resumed remote source - auto-reactivates", map[string]any{"peer": peer, "source": sourceID})
	}
	return nil
}

// ForgetReceive is the explicit FORGET: ends any route, destroys the destination sender, removes the
// remembered entry. Distinct from stop (pause).
func (r *rememberingReceives) ForgetReceive(peer, sourceID string) error {
	r.mu.Lock()
	rec, ok := r.cfg.Features.MediaLink.FindReceive(peer, sourceID)
	r.mu.Unlock()
	if !ok {
		return errors.New("source is not remembered")
	}
	dc, hasDC := r.ReceiveControl.(mediaroute.DestinationControl)
	for _, rc := range r.ReceiveControl.Receives() {
		if rc.Peer == peer && rc.SourceID == sourceID && (!hasDC || rec.DestName() == "") {
			r.ReceiveControl.StopReceive(rc.Session) // destroys the kept sender
		}
	}
	if hasDC && rec.DestName() != "" {
		dc.ReleaseDestination(mediaroute.SenderName(rec.DestName())) // closes the live route too (destroy)
	}
	r.mu.Lock()
	changed := r.cfg.Features.MediaLink.ForgetReceive(peer, sourceID)
	r.mu.Unlock()
	r.clearHold(peer + "\x00" + sourceID)
	if changed {
		r.save()
		r.log.Info("mediaroute", "forgot remote source (explicit forget) - route + destination sender removed",
			map[string]any{"peer": peer, "source": sourceID, "name": rec.Name})
	}
	return nil
}

// sourceName resolves a display name for a remembered source (best-effort; "" if not advertised).
func (r *rememberingReceives) sourceName(peer, sourceID string) string {
	for _, s := range r.ReceiveControl.RemoteVideoSources() {
		if s.Peer == peer && s.Desc.ID == sourceID {
			return s.Desc.Name
		}
	}
	return ""
}

// reconcile drives the per-entry state machine (see ReceiveState): it re-offers every remembered
// source that is advertised + available but whose route is NOT live - immediately on the first miss,
// then with bounded exponential backoff (a refused / unanswered offer backs off up to reoffRefusedCap,
// not the 9 s establish loop of incident 2026-12-03). A route resets the backoff only once it has
// delivered frames for reoffResetStable. Paused / superseded / unavailable entries never offer.
func (r *rememberingReceives) reconcile() {
	r.mu.Lock()
	wanted := append([]config.RememberedReceive(nil), r.cfg.Features.MediaLink.RememberedReceives...)
	kicked := r.kick
	r.kick = nil
	r.mu.Unlock()
	for k := range kicked {
		b := r.backoffFor(k)
		b.next, b.interval = time.Time{}, reoffBase
	}
	if len(wanted) == 0 {
		r.pruneStates(nil)
		return
	}
	now := r.now()
	r.resetOnReconnect(wanted, now)
	recv := map[string]mediaroute.Receive{}
	for _, rc := range r.ReceiveControl.Receives() {
		k := rc.Peer + "\x00" + rc.SourceID
		if old, ok := recv[k]; !ok || rc.Since.After(old.Since) {
			recv[k] = rc // newest session per source
		}
	}
	avail := map[string]bool{}
	unavail := map[string]string{}
	geomChanged := false
	for _, s := range r.ReceiveControl.RemoteVideoSources() {
		k := s.Peer + "\x00" + s.Desc.ID
		avail[k] = true
		if s.Desc.Unavailable != "" {
			unavail[k] = s.Desc.Unavailable
		}
		// Persist the nominal geometry of remembered sources so the destination can be claimed at the
		// next start before any advert arrives (1a). Advert size = nominal; coded size never shows here.
		r.mu.Lock()
		if r.cfg.Features.MediaLink.SetRememberedGeometry(s.Peer, s.Desc.ID, s.Desc.Name, s.Desc.Width, s.Desc.Height, int(s.Desc.FPS)) {
			geomChanged = true
		}
		r.mu.Unlock()
	}
	if r.trackSeen(wanted, avail, now) {
		geomChanged = true
	}
	if geomChanged {
		r.save()
	}
	r.mu.Lock()
	wanted = append(wanted[:0], r.cfg.Features.MediaLink.RememberedReceives...) // seen/superseded updates
	r.mu.Unlock()
	keys := map[string]bool{}
	for _, w := range wanted {
		key := w.Peer + "\x00" + w.SourceID
		keys[key] = true
		r.step(w, key, recv, avail, unavail, now)
	}
	r.pruneStates(keys)
}

// step advances one remembered entry's state machine (reconcile goroutine).
func (r *rememberingReceives) step(w config.RememberedReceive, key string, recv map[string]mediaroute.Receive,
	avail map[string]bool, unavail map[string]string, now time.Time) {
	b := r.backoffFor(key)
	rc, hasRecv := recv[key]
	set := func(st, reason string) { r.setState(w, key, st, reason, b.next, now) }
	switch {
	case w.Paused:
		r.clearHold(key)
		set(StatePaused, "")
		return
	case w.SupersededBy != "" && !r.up(w.Peer):
		r.clearHold(key)
		set(StateSuperseded, "address now answered by paired node "+w.SupersededBy)
		return
	}
	if hasRecv && rc.Occupied(now) {
		r.clearHold(key)
		switch {
		case !rc.Active:
			set(StateOffering, "")
		case rc.NoSignal != "":
			b.liveSince = time.Time{} // no frames: not a stable route, keep the backoff
			set(StateNoSignal, rc.NoSignal)
		default:
			r.noteLive(b, now) // live + frames: arm the stable-reset timer
			set(StateLive, "")
		}
		return
	}
	b.liveSince = time.Time{} // not live: restart the stability clock for the next up period
	if hasRecv && rc.Refused != "" && !b.refusedSeen[rc.Session] {
		// The last offer was refused / unanswered: back off on the refusal cap, log each reason once.
		r.armRefused(b, now)
		b.markRefused(rc.Session)
		if b.lastReason != rc.Refused {
			b.lastReason = rc.Refused
			r.log.Warn("mediaroute", "remembered source offer refused - backing off", map[string]any{
				"peer": w.Peer, "source": w.SourceID, "reason": rc.Refused, "retryIn": b.next.Sub(now).Round(time.Second).String()})
		}
	}
	switch {
	case !avail[key]:
		r.clearHold(key) // a hold is only meaningful while the source is offered
		if !r.up(w.Peer) {
			reason := ""
			if w.Stale(now) {
				reason = "not seen since " + time.Unix(w.LastSeen, 0).Format("2006-01-02")
			}
			set(StateWaitingPeer, reason)
		} else {
			set(StateNoSource, "")
		}
		return // source PC has not advertised it (yet): wait, do not burn a backoff step
	case unavail[key] != "":
		r.clearHold(key)
		set(StateUnavailable, unavail[key]) // the sender would refuse: do not offer, wait for the advert
		return
	}
	if now.Before(b.next) {
		if b.lastReason != "" {
			set(StateRefused, b.lastReason)
		} else {
			set(StateBackoff, "")
		}
		return
	}
	if _, err := r.ReceiveControl.StartReceive(w.Peer, w.SourceID); err != nil {
		if mediaroute.IsHeld(err) {
			// Pre-offer VRAM hold: nothing was sent to the source PC; re-check admission locally on a
			// short fixed cadence (cheap) so the route comes up promptly once VRAM is freed. The hold
			// is logged by mediaroute on entry/exit, not per tick; its numbers are kept for ctl/UI.
			b.next = now.Add(reoffHeldRecheck)
			r.noteHold(key, err)
			set(StateHeld, "VRAM")
			return
		}
		r.armBackoff(b, now)
		set(StateBackoff, err.Error())
		r.log.Debug("mediaroute", "auto-reactivate deferred", map[string]any{
			"peer": w.Peer, "source": w.SourceID, "err": err.Error()})
		return
	}
	r.clearHold(key)
	r.armBackoff(b, now) // provisional: don't re-offer again until it has had a chance to come up
	b.attempts++
	set(StateOffering, "")
	if b.attempts == 1 || b.attempts&(b.attempts-1) == 0 { // 1, 2, 4, 8 ... : a stuck source never floods the log
		r.log.Info("mediaroute", "auto-reactivated remembered remote source", map[string]any{
			"peer": w.Peer, "source": w.SourceID, "name": w.Name, "attempt": b.attempts})
	}
}

func (r *rememberingReceives) now() time.Time {
	if r.clock != nil {
		return r.clock()
	}
	return time.Now()
}

// up reports whether a peer link is connected (no peerUp seam = assume up).
func (r *rememberingReceives) up(peer string) bool { return r.peerUp == nil || r.peerUp(peer) }

// trackSeen stamps LastSeen for peers that are up / advertising and records identity succession for
// unreachable peers whose address is answered by another paired node: the entry is marked superseded
// (persisted -> not claimed at the next start) and its destination is released now, once (the blank
// "rave-mate link <name>" Resolume showed for the 2026-12-03 dead identity). Entries are never deleted
// here - a dual-boot box returning with the old identity clears SupersededBy. Returns true if cfg changed.
func (r *rememberingReceives) trackSeen(wanted []config.RememberedReceive, avail map[string]bool, now time.Time) bool {
	var release []config.RememberedReceive // destinations to release, outside r.mu (media-child RPC)
	var succOf []string
	r.mu.Lock()
	ml := &r.cfg.Features.MediaLink
	changed := ml.TrackUnseen(now)
	advertising := map[string]bool{}
	for k := range avail {
		peer, _, _ := strings.Cut(k, "\x00")
		advertising[peer] = true
	}
	done := map[string]bool{}
	for _, w := range wanted {
		if done[w.Peer] {
			continue
		}
		done[w.Peer] = true
		if r.up(w.Peer) || advertising[w.Peer] {
			if ml.MarkPeerSeen(w.Peer, now) {
				changed = true
			}
			for _, x := range wanted {
				if x.Peer == w.Peer {
					delete(r.staleRel, x.Peer+"\x00"+x.SourceID)
				}
			}
			continue
		}
		if r.successor == nil {
			continue
		}
		nw, ok := r.successor(w.Peer)
		if !ok {
			continue
		}
		if ml.SetSuperseded(w.Peer, nw) {
			changed = true
		}
		for _, x := range wanted {
			key := x.Peer + "\x00" + x.SourceID
			if x.Peer != w.Peer || r.staleRel[key] {
				continue
			}
			if r.staleRel == nil {
				r.staleRel = map[string]bool{}
			}
			r.staleRel[key] = true
			release, succOf = append(release, x), append(succOf, nw)
		}
	}
	r.mu.Unlock()
	dc, hasDC := r.ReceiveControl.(mediaroute.DestinationControl)
	for i, x := range release {
		if hasDC && x.DestName() != "" {
			dc.ReleaseDestination(mediaroute.SenderName(x.DestName()))
		}
		r.log.Warn("mediaroute", "remembered receive superseded - its peer is gone and the address is answered by another paired node; destination released, entry kept (ctl route-forget removes it; it resumes if the old peer returns)",
			map[string]any{"peer": x.Peer, "source": x.SourceID, "name": x.Name, "successor": succOf[i]})
	}
	return changed
}

// resetOnReconnect clears the re-offer backoff of every remembered source whose peer link just came
// back (down -> up): a flap must not leave a route waiting out a 30 s backoff step.
func (r *rememberingReceives) resetOnReconnect(wanted []config.RememberedReceive, now time.Time) {
	if r.peerUp == nil {
		return
	}
	if r.wasUp == nil {
		r.wasUp = map[string]bool{}
	}
	for _, w := range wanted {
		up := r.peerUp(w.Peer)
		was, seen := r.wasUp[w.Peer]
		if up && seen && !was && now.Sub(r.lastReset[w.Peer]) >= reoffFlapGuard {
			if r.lastReset == nil {
				r.lastReset = map[string]time.Time{}
			}
			r.lastReset[w.Peer] = now
			for _, x := range wanted {
				if x.Peer == w.Peer {
					if b := r.backoff[x.Peer+"\x00"+x.SourceID]; b != nil {
						b.next, b.interval = time.Time{}, reoffBase
					}
				}
			}
			if r.log != nil {
				r.log.Info("mediaroute", "peer link up - resuming remembered receives now", map[string]any{"peer": w.Peer})
			}
		}
		r.wasUp[w.Peer] = up
	}
}

// backoffFor returns the (reconcile-goroutine-only) backoff record for a key, creating it at the base.
func (r *rememberingReceives) backoffFor(key string) *reoffBackoff {
	if r.backoff == nil {
		r.backoff = map[string]*reoffBackoff{}
	}
	b := r.backoff[key]
	if b == nil {
		b = &reoffBackoff{interval: reoffBase}
		r.backoff[key] = b
	}
	return b
}

// armBackoff schedules the next attempt and doubles the step (capped).
func (r *rememberingReceives) armBackoff(b *reoffBackoff, now time.Time) {
	if b.interval <= 0 {
		b.interval = reoffBase
	}
	b.next = now.Add(b.interval)
	limit := reoffCap
	if b.lastReason != "" {
		limit = reoffRefusedCap // a refusing sender keeps the longer cap until a stable route clears it
	}
	if b.interval *= 2; b.interval > limit {
		b.interval = limit
	}
}

// noteLive resets the backoff once a live route has been stable for reoffResetStable.
func (r *rememberingReceives) noteLive(b *reoffBackoff, now time.Time) {
	if b.liveSince.IsZero() {
		b.liveSince = now
	}
	if now.Sub(b.liveSince) >= reoffResetStable {
		b.interval = reoffBase
		b.next = time.Time{}
		b.attempts, b.lastReason = 0, ""
	}
}

// runReceiveResume drives reconcile on a 1s ticker (fast recovery; backoff bounds the retry rate).
func runReceiveResume(ctx context.Context, r *rememberingReceives) {
	t := time.NewTicker(1 * time.Second)
	defer t.Stop()
	r.reconcile() // resume immediately at startup (sources already advertised)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.reconcile()
		}
	}
}

// runWebcamSettingsPersist snapshots the LOCAL camera's live UVC props on a ticker and persists any
// change to config, so zoom/exposure/etc. are remembered PER DEVICE and re-applied on the next open
// (webcam.Manager.restoreProps). Catches every set - local UI and remote peer commands alike - by
// reading the published status rather than intercepting the command path. Auto props store value 0
// (the device drives the value in auto), so a drifting auto value never churns the config. Runs in
// the daemon, which owns cfg.Save().
func runWebcamSettingsPersist(ctx context.Context, cam webcam.CamControl, cfg *config.Config, save func(), log *logbus.Bus) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		persistWebcamState(cam.Instances(), cfg, save, log)
	}
}

// persistWebcamState is one runWebcamSettingsPersist tick: explicit-stop intent + per-device UVC props
// of the LOCAL instance into cfg; save only on change.
func persistWebcamState(insts []webcam.Instance, cfg *config.Config, save func(), log *logbus.Bus) {
	for _, inst := range insts {
		if !inst.Local || inst.ID == "" {
			continue
		}
		// Before the props skip: Linux reports no props (UVC control is Windows-only).
		if inst.Stopped != cfg.Features.Webcam.Stopped {
			cfg.Features.Webcam.Stopped = inst.Stopped
			save()
			log.Info("webcam", "remembered camera stop intent (auto-start skipped while stopped)", map[string]any{"stopped": inst.Stopped})
		}
		if inst.Device == "" || len(inst.Props) == 0 {
			continue
		}
		changed := false
		for _, p := range inst.Props {
			val := p.Value
			if p.Auto {
				val = 0
			}
			if cfg.Features.Webcam.RememberProp(inst.Device, p.ID, val, p.Auto) {
				changed = true
			}
		}
		if changed {
			save()
			log.Info("webcam", "remembered UVC settings for device", map[string]any{"device": inst.Device})
		}
	}
}

// gpuCSVPath is gpumem.csv in the fixed log dir ("" = none resolvable: CSV off).
func gpuCSVPath() string {
	d := debuglog.LogDir()
	if d == "" || os.MkdirAll(d, 0o700) != nil {
		return ""
	}
	return filepath.Join(d, "gpumem.csv")
}
