package ndiout

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeProc is a scripted child: lines written by the supervisor arrive on cmds; the test writes
// stdout lines with emit and ends the process with exit.
type fakeProc struct {
	inR    *io.PipeReader
	inW    *io.PipeWriter
	outR   *io.PipeReader
	outW   *io.PipeWriter
	exitCh chan int
	once   sync.Once
	cmds   chan setCmd
}

func newFake() *fakeProc {
	f := &fakeProc{exitCh: make(chan int, 1), cmds: make(chan setCmd, 16)}
	f.inR, f.inW = io.Pipe()
	f.outR, f.outW = io.Pipe()
	go func() {
		sc := bufio.NewScanner(f.inR)
		for sc.Scan() {
			var c setCmd
			if json.Unmarshal(sc.Bytes(), &c) == nil {
				f.cmds <- c
				if c.Op == "quit" {
					f.exit(0)
				}
			}
		}
	}()
	return f
}

func (f *fakeProc) Stdin() io.WriteCloser { return f.inW }
func (f *fakeProc) Stdout() io.Reader     { return f.outR }
func (f *fakeProc) Kill()                 { f.exit(-1) }
func (f *fakeProc) Wait() int             { return <-f.exitCh }
func (f *fakeProc) emit(s string)         { _, _ = f.outW.Write([]byte(s + "\n")) }
func (f *fakeProc) exit(code int) {
	f.once.Do(func() {
		_ = f.outW.Close()
		_ = f.inR.Close()
		f.exitCh <- code
	})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func nextCmd(t *testing.T, f *fakeProc) setCmd {
	t.Helper()
	select {
	case c := <-f.cmds:
		return c
	case <-time.After(3 * time.Second):
		t.Fatal("no command from supervisor")
		return setCmd{}
	}
}

type spawner struct {
	mu    sync.Mutex
	procs []*fakeProc
	n     atomic.Int32
}

func (s *spawner) spawn() (Proc, error) {
	f := newFake()
	s.mu.Lock()
	s.procs = append(s.procs, f)
	s.mu.Unlock()
	s.n.Add(1)
	return f, nil
}

func (s *spawner) last() *fakeProc {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.procs[len(s.procs)-1]
}

func TestNormalize(t *testing.T) {
	got := Normalize([]Want{{Name: "b", FPS: 0, SrcFPS: -3}, {Name: "a", FPS: 500, SrcFPS: 1000}, {Name: "b", FPS: 30}, {Name: ""}})
	if len(got) != 2 || got[0] != (Want{Name: "a", FPS: 240, SrcFPS: 240}) || got[1] != (Want{Name: "b", FPS: 60}) {
		t.Fatalf("normalize: %+v", got)
	}
	many := make([]Want, 20)
	for i := range many {
		many[i] = Want{Name: string(rune('a' + i))}
	}
	if n := len(Normalize(many)); n != MaxSenders {
		t.Fatalf("cap: %d", n)
	}
}

func TestNoChildWithoutSenders(t *testing.T) {
	sp := &spawner{}
	s := New(Options{Spawn: sp.spawn})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	time.Sleep(50 * time.Millisecond)
	if sp.n.Load() != 0 || s.Status().State != StateOff {
		t.Fatalf("spawned %d, state %s", sp.n.Load(), s.Status().State)
	}
}

func TestSetSpawnsAndForwardsDeclarativeSet(t *testing.T) {
	sp := &spawner{}
	s := New(Options{Spawn: sp.spawn})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	s.Set([]Want{{Name: "rave-mate link A", FPS: 30}})
	waitFor(t, "spawn", func() bool { return sp.n.Load() == 1 })
	f := sp.last()
	c := nextCmd(t, f)
	if c.Op != "set" || len(c.Senders) != 1 || c.Senders[0].Name != "rave-mate link A" || c.Senders[0].FPS != 30 {
		t.Fatalf("first command %+v", c)
	}
	f.emit(`{"ev":"ready","proto":1,"ndi":"6.3.2.0","pid":1}`)
	f.emit(`{"ev":"stats","name":"rave-mate link A","state":"live","sent":120,"skipped_mutex":2,"skipped_nosender":0,"idle":0,"errors":0,"connections":1,"fps":30.0,"w":1280,"h":720,"mode":"event","declared_fps":29.970}`)
	f.emit(`{"ev":"stats","name":"ghost","state":"live","sent":1}`) // not wanted: ignored
	waitFor(t, "stats", func() bool { st := s.Status(); return len(st.Senders) == 1 && st.Senders[0].Sent == 120 })
	st := s.Status()
	if st.State != StateRunning || st.Runtime != "6.3.2.0" || st.Senders[0].Connections != 1 || st.Senders[0].SkippedMutex != 2 ||
		st.Senders[0].Mode != ModeEvent || st.Senders[0].DeclaredFPS != 29.97 {
		t.Fatalf("status %+v", st)
	}
	f.emit(`{"ev":"stats","name":"rave-mate link A","state":"stalled","sent":120,"mode":"event"}`)
	waitFor(t, "stalled", func() bool { return s.Status().Senders[0].State == SenderStalled })
	s.Set([]Want{{Name: "rave-mate link A", FPS: 30}, {Name: "rave-mate link B"}})
	c = nextCmd(t, f)
	if c.Op != "set" || len(c.Senders) != 2 {
		t.Fatalf("live update %+v", c)
	}
	s.Set(nil) // empty set: child told to quit, no respawn
	c = nextCmd(t, f)
	if c.Op != "quit" {
		t.Fatalf("want quit, got %+v", c)
	}
	waitFor(t, "off", func() bool { return s.Status().State == StateOff })
	time.Sleep(50 * time.Millisecond)
	if sp.n.Load() != 1 {
		t.Fatalf("respawned after empty set: %d", sp.n.Load())
	}
}

func TestRuntimeMissingDoesNotRestartLoop(t *testing.T) {
	sp := &spawner{}
	s := New(Options{Spawn: sp.spawn, BackoffMin: time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	s.Set([]Want{{Name: "x"}})
	waitFor(t, "spawn", func() bool { return sp.n.Load() == 1 })
	f := sp.last()
	nextCmd(t, f)
	f.emit(`{"ev":"error","code":"ndi_runtime_missing","msg":"NDI runtime not installed"}`)
	f.exit(exitRuntimeMissing)
	waitFor(t, "parked", func() bool { return s.Status().State == StateRuntimeMissing })
	time.Sleep(100 * time.Millisecond)
	if sp.n.Load() != 1 {
		t.Fatalf("runtime-missing child restarted %d times", sp.n.Load()-1)
	}
	s.Set([]Want{{Name: "x"}, {Name: "y"}}) // a changed selection retries once
	waitFor(t, "retry", func() bool { return sp.n.Load() == 2 })
}

func TestCrashRestartsWithBackoff(t *testing.T) {
	sp := &spawner{}
	s := New(Options{Spawn: sp.spawn, BackoffMin: 20 * time.Millisecond, BackoffMax: 80 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	s.Set([]Want{{Name: "x"}})
	waitFor(t, "spawn", func() bool { return sp.n.Load() == 1 })
	nextCmd(t, sp.last())
	t0 := time.Now()
	sp.last().exit(0xC0000005 & 0x7fffffff) // access violation-ish
	waitFor(t, "respawn", func() bool { return sp.n.Load() == 2 })
	if d := time.Since(t0); d < 15*time.Millisecond {
		t.Fatalf("respawned without backoff after %s", d)
	}
	c := nextCmd(t, sp.last())
	if c.Op != "set" || len(c.Senders) != 1 {
		t.Fatalf("respawn did not re-push the set: %+v", c)
	}
	if s.Status().Restarts != 1 {
		t.Fatalf("restarts %d", s.Status().Restarts)
	}
}

func TestSpawnFailureParks(t *testing.T) {
	var n atomic.Int32
	s := New(Options{Spawn: func() (Proc, error) { n.Add(1); return nil, ErrUnsupported }})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	s.Set([]Want{{Name: "x"}})
	waitFor(t, "unavailable", func() bool { return s.Status().State == StateUnavailable })
	time.Sleep(50 * time.Millisecond)
	if n.Load() != 1 {
		t.Fatalf("spawn retried %d times", n.Load())
	}
}
