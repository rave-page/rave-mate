package automation

import (
	"fmt"
	"time"

	"rave.page/mate/internal/debuglog"
)

// Live-session gate: while this instance knows a recording or stream is live, no unattended run
// (watch, schedule, Run-now sweep) starts, and in-flight ones are cancelled. Single-file manual and
// interactive runs are explicit user actions and stay allowed; the busy-file gate still protects
// the file being recorded.

// LiveGate reports whether a recording/stream is live now and a short reason. Must be cheap and
// non-blocking (cached state only); unknown state counts as not live.
type LiveGate func() (reason string, live bool)

// liveTick is how often the Service samples the gate for the live edge (cancel in-flight runs on
// rising, wake the queue on falling). One goroutine per Service, fixed period. Var for tests.
var liveTick = 2 * time.Second

// SetLiveGate installs the live-session gate (nil = never live). Safe at any time.
func (m *Service) SetLiveGate(fn LiveGate) {
	m.liveMu.Lock()
	m.liveFn = fn
	m.liveMu.Unlock()
}

// liveNow samples the gate; a panicking gate counts as not live.
func (m *Service) liveNow() (reason string, live bool) {
	m.liveMu.Lock()
	fn := m.liveFn
	m.liveMu.Unlock()
	if fn == nil {
		return "", false
	}
	defer func() {
		if r := recover(); r != nil {
			reason, live = "", false
		}
	}()
	return fn()
}

// liveMsg is the user-facing reason an unattended run did not start.
func liveMsg(reason string) string {
	return fmt.Sprintf("recording or stream is live (%s)", reason)
}

// watchLive runs until ctx ends: on the live rising edge it cancels in-flight unattended runs and
// drops queued ones; on the falling edge it wakes the coordinator.
func (m *Service) watchLive(done <-chan struct{}) {
	defer debuglog.Recover(nil, source, false) // nil bus: service decoupled via Logger iface
	t := time.NewTicker(liveTick)
	defer t.Stop()
	was := false
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		reason, live := m.liveNow()
		switch {
		case live && !was:
			n := 0
			if m.coord != nil {
				n = m.coord.cancelUnattended()
			}
			m.log.Info(source, "live session started - unattended automations paused", map[string]any{
				"reason": reason, "cancelled": n,
			})
		case !live && was:
			m.log.Info(source, "live session ended - unattended automations resumed", nil)
			if m.coord != nil {
				m.coord.wake()
			}
		}
		was = live
	}
}
