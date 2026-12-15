// Package ndiout supervises rave-mate-ndi (native/zigndi): the native child that republishes local
// Spout senders (the destinations of received link routes) as NDI(R) sources of the same name.
// Control + policy only - no frame ever crosses into Go. NDI(R) is a registered trademark of Vizrt
// NDI AB.
//
// Lifecycle: no wanted sender = no child (zero footprint). A wanted set spawns the child, sends the
// declarative set, mirrors its newline-JSON events into Status and the log, and restarts a crashed
// child with capped exponential backoff. A child reporting "NDI runtime not installed" (exit 3) or a
// broken runtime (exit 4), or a missing exe, is NOT restarted until the wanted set changes.
package ndiout

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	"rave.page/mate/internal/logbus"
)

// ExeName is the child binary (Windows build artefact name without extension on other OSes).
const ExeName = "rave-mate-ndi.exe"

// MaxSenders mirrors the child's slot cap (native/zigndi max_senders).
const MaxSenders = 8

// Child exit codes (native/zigndi main.zig).
const (
	exitRuntimeMissing = 3
	exitInit           = 4
)

// Sender modes + the stalled sender state (child stats).
const (
	ModeEvent     = "event"
	ModeTimer     = "timer"
	SenderStalled = "stalled"
)

// Status states.
const (
	StateOff            = "off"
	StateStarting       = "starting"
	StateRunning        = "running"
	StateBackoff        = "backoff"
	StateRuntimeMissing = "runtime_missing" // NDI runtime not installed: no restart until the set changes
	StateUnavailable    = "unavailable"     // child exe missing / unsupported OS / runtime broken
)

// ErrUnsupported: no rave-mate-ndi on this OS.
var ErrUnsupported = errors.New("ndiout: NDI output is Windows-only")

// Want is one sender to republish (Name = Spout sender = NDI source name). FPS paces timer mode
// (writer without the frame event); SrcFPS is the route's nominal source fps (0 = unknown), declared
// as NDI frame rate in event mode when the measured signal rate agrees.
type Want struct {
	Name   string `json:"name"`
	FPS    int    `json:"fps"`
	SrcFPS int    `json:"src_fps,omitempty"`
}

// SenderStat is the child's per-sender telemetry (field names = the child's stats line).
type SenderStat struct {
	Name            string  `json:"name"`
	State           string  `json:"state"`
	Sent            uint64  `json:"sent"`
	SkippedMutex    uint64  `json:"skipped_mutex"`
	SkippedNoSender uint64  `json:"skipped_nosender"`
	Idle            uint64  `json:"idle"`
	Errors          uint64  `json:"errors"`
	Connections     int     `json:"connections"`
	FPS             float64 `json:"fps"`
	W               int     `json:"w"`
	H               int     `json:"h"`
	Detail          string  `json:"detail,omitempty"`
	// Mode: "event" (one NDI frame per frame the decode child publishes) or "timer" (fixed-rate pacing:
	// writer without the frame event). State "stalled" = event mode, no frame for 1 s (idle).
	Mode        string  `json:"mode,omitempty"`
	DeclaredFPS float64 `json:"declared_fps,omitempty"` // NDI frame rate metadata last sent
}

// Status is the supervisor's snapshot (mirrored up in media telemetry).
type Status struct {
	State    string       `json:"state"`
	Err      string       `json:"err,omitempty"`
	Runtime  string       `json:"runtime,omitempty"` // NDI runtime version string from the child
	Restarts int          `json:"restarts,omitempty"`
	Senders  []SenderStat `json:"senders,omitempty"`
}

// Proc is one running child.
type Proc interface {
	Stdin() io.WriteCloser
	Stdout() io.Reader
	Wait() int // exit code (-1 = unknown / killed)
	Kill()
}

// Options wires a Supervisor.
type Options struct {
	Log      *logbus.Bus
	Spawn    func() (Proc, error) // nil = platform Spawn
	LogEvery time.Duration        // per-sender stats log cadence (default 10 s = route telemetry cadence)
	// BackoffMin/Max bound the crash-restart backoff (default 1 s .. 60 s); uptime > BackoffMax resets it.
	BackoffMin, BackoffMax time.Duration
}

// Supervisor owns the child. Bounded: the wanted set is capped at MaxSenders; stats are kept only
// for wanted senders.
type Supervisor struct {
	o      Options
	wantCh chan struct{} // cap 1: coalesced "wanted set changed"

	mu      sync.Mutex
	want    []Want
	gen     int // bumps on every wanted-set change
	st      Status
	stats   map[string]*SenderStat
	lastLog map[string]time.Time
}

// New builds a Supervisor (no child until Run + a non-empty Set).
func New(o Options) *Supervisor {
	if o.Spawn == nil {
		o.Spawn = Spawn
	}
	if o.LogEvery <= 0 {
		o.LogEvery = 10 * time.Second
	}
	if o.BackoffMin <= 0 {
		o.BackoffMin = time.Second
	}
	if o.BackoffMax <= 0 {
		o.BackoffMax = time.Minute
	}
	return &Supervisor{o: o, wantCh: make(chan struct{}, 1), st: Status{State: StateOff},
		stats: map[string]*SenderStat{}, lastLog: map[string]time.Time{}}
}

// Normalize dedups by name, drops empty names, clamps fps (0 = 60, max 240) and src fps (0..240),
// sorts, caps MaxSenders.
func Normalize(w []Want) []Want {
	seen := map[string]bool{}
	out := make([]Want, 0, len(w))
	for _, x := range w {
		if x.Name == "" || len(x.Name) >= 256 || seen[x.Name] {
			continue
		}
		seen[x.Name] = true
		if x.FPS <= 0 {
			x.FPS = 60
		}
		if x.FPS > 240 {
			x.FPS = 240
		}
		x.SrcFPS = max(0, min(x.SrcFPS, 240))
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if len(out) > MaxSenders {
		out = out[:MaxSenders]
	}
	return out
}

func equalWants(a, b []Want) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Set replaces the wanted sender set (declarative; no-op when unchanged).
func (s *Supervisor) Set(w []Want) {
	n := Normalize(w)
	s.mu.Lock()
	if equalWants(n, s.want) {
		s.mu.Unlock()
		return
	}
	s.want = n
	s.gen++
	keep := map[string]bool{}
	for _, x := range n {
		keep[x.Name] = true
	}
	for k := range s.stats {
		if !keep[k] {
			delete(s.stats, k)
			delete(s.lastLog, k)
		}
	}
	s.mu.Unlock()
	select {
	case s.wantCh <- struct{}{}:
	default:
	}
}

// Wanted returns the current wanted set.
func (s *Supervisor) Wanted() []Want {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Want(nil), s.want...)
}

// Status returns a snapshot (senders sorted by name; wanted senders without stats yet listed as "starting").
func (s *Supervisor) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	st.Senders = nil
	for _, w := range s.want {
		if x, ok := s.stats[w.Name]; ok {
			st.Senders = append(st.Senders, *x)
		} else {
			st.Senders = append(st.Senders, SenderStat{Name: w.Name, State: StateStarting})
		}
	}
	return st
}

func (s *Supervisor) setState(state, err string) {
	s.mu.Lock()
	s.st.State, s.st.Err = state, err
	s.mu.Unlock()
}

func (s *Supervisor) snapshotWant() ([]Want, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Want(nil), s.want...), s.gen
}

// Run drives the child until ctx ends.
func (s *Supervisor) Run(ctx context.Context) {
	backoff := s.o.BackoffMin
	parkedGen := -1 // wanted-set generation a non-restartable failure parked on
	for {
		select { // drop a stale change signal: the snapshot below already includes it
		case <-s.wantCh:
		default:
		}
		want, gen := s.snapshotWant()
		if len(want) == 0 || gen == parkedGen {
			if len(want) == 0 {
				s.setState(StateOff, "")
			}
			select {
			case <-ctx.Done():
				return
			case <-s.wantCh:
				continue
			}
		}
		s.setState(StateStarting, "")
		p, err := s.o.Spawn()
		if err != nil {
			s.setState(StateUnavailable, err.Error())
			s.warn("NDI output unavailable - rave-mate-ndi could not start", map[string]any{"err": err.Error()})
			parkedGen = gen
			continue
		}
		started := time.Now()
		code := s.runChild(ctx, p)
		if ctx.Err() != nil {
			return
		}
		switch code {
		case exitRuntimeMissing:
			s.setState(StateRuntimeMissing, "NDI runtime not installed (install NDI Tools / NDI Runtime, then re-enable)")
			s.warn("NDI runtime not installed - NDI output parked until the selection changes", nil)
			parkedGen = gen
			continue
		case exitInit:
			s.setState(StateUnavailable, "NDI runtime failed to initialise")
			s.warn("NDI runtime failed to initialise - NDI output parked until the selection changes", nil)
			parkedGen = gen
			continue
		case 0:
			backoff = s.o.BackoffMin // clean exit (wanted set emptied / quit): no penalty
			continue
		}
		if time.Since(started) > s.o.BackoffMax {
			backoff = s.o.BackoffMin
		}
		s.mu.Lock()
		s.st.Restarts++
		s.st.State, s.st.Err = StateBackoff, fmt.Sprintf("child exited (code %d), restart in %s", code, backoff)
		s.mu.Unlock()
		s.warn("rave-mate-ndi exited - restarting with backoff", map[string]any{"code": code, "backoff": backoff.String()})
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > s.o.BackoffMax {
			backoff = s.o.BackoffMax
		}
	}
}

type setCmd struct {
	Op      string `json:"op"`
	Senders []Want `json:"senders,omitempty"`
}

// runChild feeds one child its wanted set until it exits, the set empties, or ctx ends. Returns the exit code.
func (s *Supervisor) runChild(ctx context.Context, p Proc) int {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.readEvents(p.Stdout())
	}()
	in := p.Stdin()
	send := func(c setCmd) bool {
		b, err := json.Marshal(c)
		if err != nil {
			return false
		}
		_, err = in.Write(append(b, '\n'))
		return err == nil
	}
	sent, _ := s.snapshotWant()
	send(setCmd{Op: "set", Senders: sent})
	exited := make(chan int, 1)
	go func() { exited <- p.Wait() }()
	stop := func() int {
		_ = send(setCmd{Op: "quit"})
		_ = in.Close()
		select {
		case c := <-exited:
			<-done
			return c
		case <-time.After(5 * time.Second):
			p.Kill()
			c := <-exited
			<-done
			return c
		}
	}
	for {
		select {
		case <-ctx.Done():
			stop()
			return 0
		case c := <-exited:
			_ = in.Close()
			<-done
			return c
		case <-s.wantCh:
			w, _ := s.snapshotWant()
			if len(w) == 0 {
				return stop()
			}
			if equalWants(w, sent) { // signal raced the snapshot already sent
				continue
			}
			sent = w
			if !send(setCmd{Op: "set", Senders: w}) {
				p.Kill()
			}
		}
	}
}

// childEvent is any stdout line of the child (stats fields promoted from SenderStat).
type childEvent struct {
	Ev   string `json:"ev"`
	Code string `json:"code"`
	Msg  string `json:"msg"`
	NDI  string `json:"ndi"`
	SenderStat
}

func (s *Supervisor) readEvents(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 8*1024), 64*1024) // bounded line buffer
	for sc.Scan() {
		s.handleLine(sc.Bytes(), time.Now())
	}
}

// handleLine applies one child event (exported to tests via the package).
func (s *Supervisor) handleLine(line []byte, now time.Time) {
	var ev childEvent
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	switch ev.Ev {
	case "ready":
		s.mu.Lock()
		s.st.State, s.st.Err, s.st.Runtime = StateRunning, "", ev.NDI
		s.mu.Unlock()
		s.info("rave-mate-ndi up", map[string]any{"runtime": ev.NDI})
	case "error":
		s.warn("rave-mate-ndi error", map[string]any{"code": ev.Code, "msg": ev.Msg})
	case "sender":
		s.mu.Lock()
		if x, ok := s.stats[ev.Name]; ok && ev.Detail != "" {
			x.Detail = ev.Detail
		} else if !ok && s.isWanted(ev.Name) {
			s.stats[ev.Name] = &SenderStat{Name: ev.Name, State: StateStarting, Detail: ev.Detail}
		}
		s.mu.Unlock()
		f := map[string]any{"sender": ev.Name, "state": ev.State}
		if ev.Detail != "" {
			f["detail"] = ev.Detail
		}
		s.info("NDI sender "+ev.State, f)
	case "stats":
		s.mu.Lock()
		if !s.isWanted(ev.Name) { // stale line for a sender just removed: never re-grow the map
			s.mu.Unlock()
			return
		}
		st := ev.SenderStat
		if old, ok := s.stats[ev.Name]; ok && st.Detail == "" {
			st.Detail = old.Detail
		}
		s.stats[ev.Name] = &st
		due := now.Sub(s.lastLog[ev.Name]) >= s.o.LogEvery
		if due {
			s.lastLog[ev.Name] = now
		}
		s.mu.Unlock()
		if due {
			s.info("sender stats", map[string]any{"sender": st.Name, "state": st.State, "mode": st.Mode, "sent": st.Sent,
				"skippedMutex": st.SkippedMutex, "skippedNoSender": st.SkippedNoSender, "connections": st.Connections,
				"fps": fmt.Sprintf("%.1f", st.FPS), "declaredFps": fmt.Sprintf("%.3f", st.DeclaredFPS), "w": st.W, "h": st.H})
		}
	}
}

// isWanted: caller holds s.mu.
func (s *Supervisor) isWanted(name string) bool {
	for _, w := range s.want {
		if w.Name == name {
			return true
		}
	}
	return false
}

func (s *Supervisor) info(msg string, f map[string]any) {
	if s.o.Log != nil {
		s.o.Log.Info("ndi", msg, f)
	}
}

func (s *Supervisor) warn(msg string, f map[string]any) {
	if s.o.Log != nil {
		s.o.Log.Warn("ndi", msg, f)
	}
}
