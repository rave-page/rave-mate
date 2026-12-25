package obscontrol

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrNoInput reports a mute edge for a bind with no OBS input name set.
var ErrNoInput = errors.New("obscontrol: no OBS input name set on the bind")

// MuteSetter sets an input's mute state (Manager.SetLocalMute). hold = unmute held by
// push-to-talk.
type MuteSetter func(ctx context.Context, input string, muted, hold bool) error

// MuteSync applies OBS input mute edges (push-to-talk, mute/unmute keybinds) off the caller's
// goroutine - the MIDI dispatch path never waits on obs-websocket. Per input: one desired
// state + at most one worker running the setter serially, each call bounded by timeout.
// Newest-wins: edges arriving while a call is in flight overwrite the desired state, and the
// worker re-applies until the last edge has landed - so press+release always ends at the
// release's state, never reordered. A failed call is not retried (the next edge supersedes it);
// failures go to onErr (caller rate-limits).
//
// Bound: one entry per distinct input with a pending/in-flight edge (removed when its worker
// drains); input names come from user-authored binds.
type MuteSync struct {
	set     MuteSetter
	timeout time.Duration
	onErr   func(input string, muted bool, err error)

	mu sync.Mutex
	in map[string]*muteIn
	wg sync.WaitGroup
}

// muteIn is one input's desired state; seq counts edges, done = last seq applied.
type muteIn struct {
	seq, done   uint64
	muted, hold bool
}

// NewMuteSync builds the sync. onErr may be nil.
func NewMuteSync(set MuteSetter, timeout time.Duration, onErr func(input string, muted bool, err error)) *MuteSync {
	return &MuteSync{set: set, timeout: timeout, onErr: onErr, in: map[string]*muteIn{}}
}

// Set records the desired mute state for input and returns immediately.
func (s *MuteSync) Set(input string, muted, hold bool) {
	if input == "" {
		if s.onErr != nil {
			s.onErr(input, muted, ErrNoInput)
		}
		return
	}
	s.mu.Lock()
	st := s.in[input]
	spawn := st == nil
	if spawn {
		st = &muteIn{}
		s.in[input] = st
	}
	st.seq++
	st.muted, st.hold = muted, hold
	if spawn {
		s.wg.Add(1)
	}
	s.mu.Unlock()
	if spawn {
		go s.run(input, st)
	}
}

// run drains one input's edges until its latest desired state has been applied.
func (s *MuteSync) run(input string, st *muteIn) {
	defer s.wg.Done()
	for {
		s.mu.Lock()
		if st.done == st.seq {
			delete(s.in, input)
			s.mu.Unlock()
			return
		}
		seq, muted, hold := st.seq, st.muted, st.hold
		s.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
		err := s.set(ctx, input, muted, hold)
		cancel()
		if err != nil && s.onErr != nil {
			s.onErr(input, muted, err)
		}

		s.mu.Lock()
		st.done = seq
		s.mu.Unlock()
	}
}

// Wait blocks until every pending edge has been applied or d elapses; reports drained.
func (s *MuteSync) Wait(d time.Duration) bool {
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}
