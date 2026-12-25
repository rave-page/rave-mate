package obscontrol

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeMuter is a MuteSetter recording calls in order; delay simulates obs-websocket latency,
// fail makes unmute (muted=false) calls error.
type fakeMuter struct {
	mu        sync.Mutex
	calls     []string // "input=muted"
	state     map[string]bool
	delay     time.Duration
	failUnmut bool
	inflight  int
	maxInfl   int
}

func (f *fakeMuter) set(ctx context.Context, input string, muted, _ bool) error {
	f.mu.Lock()
	f.inflight++
	if f.inflight > f.maxInfl {
		f.maxInfl = f.inflight
	}
	f.mu.Unlock()
	select {
	case <-time.After(f.delay):
	case <-ctx.Done():
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inflight--
	f.calls = append(f.calls, input+"="+strconv.FormatBool(muted))
	if f.failUnmut && !muted {
		return errors.New("obs not connected")
	}
	if f.state == nil {
		f.state = map[string]bool{}
	}
	f.state[input] = muted
	return nil
}

func (f *fakeMuter) snap() ([]string, map[string]bool, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := map[string]bool{}
	for k, v := range f.state {
		st[k] = v
	}
	return append([]string(nil), f.calls...), st, f.maxInfl
}

// TestMuteSyncRapidPressReleaseEndsMuted: push-to-talk press (unmute) + release (mute) arriving
// back-to-back while the first call is in flight must land in order, ending muted.
func TestMuteSyncRapidPressReleaseEndsMuted(t *testing.T) {
	f := &fakeMuter{delay: 20 * time.Millisecond}
	s := NewMuteSync(f.set, time.Second, nil)
	for i := 0; i < 50; i++ {
		s.Set("SM7B", false, true) // press
		s.Set("SM7B", true, false) // release
	}
	if !s.Wait(5 * time.Second) {
		t.Fatal("edges never drained")
	}
	calls, st, maxInfl := f.snap()
	if muted, ok := st["SM7B"]; !ok || !muted {
		t.Fatalf("final state must be muted: %v (calls %v)", st, calls)
	}
	if calls[len(calls)-1] != "SM7B=true" {
		t.Fatalf("last call must be the release's mute: %v", calls)
	}
	if maxInfl != 1 {
		t.Fatalf("calls for one input must be serial, saw %d in flight", maxInfl)
	}
	if len(calls) > 4 {
		t.Fatalf("in-flight edges must coalesce (newest wins), got %d calls", len(calls))
	}
}

// TestMuteSyncSetNeverBlocks: Set returns immediately even when OBS hangs (MIDI dispatch path).
func TestMuteSyncSetNeverBlocks(t *testing.T) {
	f := &fakeMuter{delay: time.Hour} // hung OBS: bounded only by the sync timeout
	s := NewMuteSync(f.set, 50*time.Millisecond, nil)
	start := time.Now()
	for i := 0; i < 1000; i++ {
		s.Set("Mic", i%2 == 1, i%2 == 0)
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("Set blocked the caller for %v", d)
	}
	if !s.Wait(2 * time.Second) {
		t.Fatal("timeout-bounded calls never drained")
	}
}

// TestMuteSyncFailedUnmuteStillMutesOnRelease: OBS rejects the press's unmute; the release's
// mute is still sent; failures are reported.
func TestMuteSyncFailedUnmuteStillMutesOnRelease(t *testing.T) {
	f := &fakeMuter{failUnmut: true}
	var errMu sync.Mutex
	var errs []string
	s := NewMuteSync(f.set, time.Second, func(in string, muted bool, err error) {
		errMu.Lock()
		errs = append(errs, in+"="+strconv.FormatBool(muted)+":"+err.Error())
		errMu.Unlock()
	})
	s.Set("SM7B", false, true)
	if !s.Wait(time.Second) {
		t.Fatal("press never drained")
	}
	s.Set("SM7B", true, false)
	if !s.Wait(time.Second) {
		t.Fatal("release never drained")
	}
	calls, st, _ := f.snap()
	if strings.Join(calls, ",") != "SM7B=false,SM7B=true" || !st["SM7B"] {
		t.Fatalf("calls=%v state=%v", calls, st)
	}
	if len(errs) != 1 || errs[0] != "SM7B=false:obs not connected" {
		t.Fatalf("errs=%v", errs)
	}
}

// TestMuteSyncEmptyInputReported: a bind without an input name never calls OBS.
func TestMuteSyncEmptyInputReported(t *testing.T) {
	f := &fakeMuter{}
	var got error
	s := NewMuteSync(f.set, time.Second, func(_ string, _ bool, err error) { got = err })
	s.Set("", false, true)
	s.Wait(time.Second)
	if calls, _, _ := f.snap(); len(calls) != 0 || !errors.Is(got, ErrNoInput) {
		t.Fatalf("calls=%v err=%v", calls, got)
	}
}

// TestMuteSyncInputsIndependent: a hung input never delays another input's edges.
func TestMuteSyncInputsIndependent(t *testing.T) {
	block := make(chan struct{})
	var mu sync.Mutex
	var fast []string
	s := NewMuteSync(func(ctx context.Context, in string, muted, _ bool) error {
		if in == "Hung" {
			select {
			case <-block:
			case <-ctx.Done():
			}
			return ctx.Err()
		}
		mu.Lock()
		fast = append(fast, in)
		mu.Unlock()
		return nil
	}, 2*time.Second, nil)
	s.Set("Hung", false, true)
	s.Set("Mic", true, false)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(fast)
		mu.Unlock()
		if n == 1 {
			close(block)
			s.Wait(time.Second)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(block)
	t.Fatal("Mic edge waited behind the hung input")
}
