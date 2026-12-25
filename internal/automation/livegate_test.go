package automation

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rave.page/mate/internal/transcode"
	"rave.page/mate/internal/worker"
)

// liveFlag is an injectable live gate.
type liveFlag struct{ on atomic.Bool }

func (l *liveFlag) gate() (string, bool) { return "OBS recording", l.on.Load() }

// infoLog records Info lines (msg + reason field).
type infoLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *infoLog) Info(_, msg string, f map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r, _ := f["reason"].(string)
	l.lines = append(l.lines, msg+"|"+r)
}
func (l *infoLog) Warn(_, msg string, f map[string]any) { l.Info("", msg, f) }
func (l *infoLog) has(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// TestWatcherDefersWhileLive: a settled file arriving while live is not dispatched, then is once
// the session ends.
func TestWatcherDefersWhileLive(t *testing.T) {
	setDur(t, &debounceDelay, 30*time.Millisecond)
	setDur(t, &busyRetryDelay, 50*time.Millisecond)
	setDur(t, &busySettle, time.Millisecond)
	dir := t.TempDir()
	got := make(chan string, 8)
	log := &infoLog{}
	w, err := NewWatcher(log, func(_, p string) { got <- p })
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	lf := &liveFlag{}
	lf.on.Store(true)
	w.SetLive(lf.gate)
	w.Set([]Automation{{ID: "a", Enabled: true, WatchDir: dir}})
	if err := os.WriteFile(filepath.Join(dir, "rec.mp4"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-got:
		t.Fatalf("dispatched %s while live", p)
	case <-time.After(400 * time.Millisecond):
	}
	if !log.has("session live (OBS recording)") {
		t.Fatalf("no deferral log: %v", log.lines)
	}
	lf.on.Store(false)
	select {
	case <-got:
	case <-time.After(time.Second):
		t.Fatal("never dispatched after the session ended")
	}
}

// TestScheduleSkippedWhileLive: a fire while live is gated with the live reason; fires again after.
func TestScheduleSkippedWhileLive(t *testing.T) {
	fc := &fireCounter{}
	log := &infoLog{}
	s := NewScheduler(log, fc.fire)
	s.act = fakeAct{}
	s.byID = map[string]Schedule{"s1": {ID: "s1", Kind: ScheduleInterval}}
	lf := &liveFlag{}
	lf.on.Store(true)
	s.SetLive(lf.gate)
	s.fireGated("s1")
	if fc.count("s1") != 0 || !log.has("scheduler gated (skipped)|recording or stream is live (OBS recording)") {
		t.Fatalf("fired=%d log=%v", fc.count("s1"), log.lines)
	}
	lf.on.Store(false)
	s.fireGated("s1")
	if fc.count("s1") != 1 {
		t.Fatalf("not fired after live ended")
	}
}

// TestRunSweepRefusedWhileLiveManualAllowed: Run-now sweep is refused while live; a single picked
// file still runs; a nil gate changes nothing.
func TestRunSweepRefusedWhileLiveManualAllowed(t *testing.T) {
	dir := t.TempDir()
	src := oldFile(t, dir, "a.wav", 1)
	m := newTestSvc(t)
	a, err := m.Save(Automation{Label: "cp", WatchDir: dir, Enabled: true,
		Actions: []Action{{Type: ActionCopy, OutputDir: filepath.Join(t.TempDir(), "out")}}})
	if err != nil {
		t.Fatal(err)
	}
	lf := &liveFlag{}
	lf.on.Store(true)
	m.SetLiveGate(lf.gate)
	if _, err := m.RunSweep(t.Context(), a.ID); err == nil || !strings.Contains(err.Error(), "recording or stream is live") {
		t.Fatalf("sweep while live: %v", err)
	}
	run, err := m.RunManual(t.Context(), a.ID, src)
	if err != nil || run.Status != "success" {
		t.Fatalf("manual file while live: %+v %v", run, err)
	}
	m.SetLiveGate(nil)
	res, err := m.RunSweep(t.Context(), a.ID)
	if err != nil || len(res.Runs) != 1 {
		t.Fatalf("nil gate sweep: %+v %v", res, err)
	}
}

// blockingEncoder writes a partial output, then blocks until its ctx is cancelled (ffmpeg mid-encode).
type blockingEncoder struct{ started chan string }

func (w blockingEncoder) RunStream(ctx context.Context, _, method string, params any, _ worker.ProgressFunc) (json.RawMessage, error) {
	p, _ := params.(map[string]any)
	out, _ := p["output"].(string)
	if err := os.WriteFile(out, []byte("partial"), 0o644); err != nil {
		return nil, err
	}
	w.started <- out
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestLiveCancelsInFlightWatchRun: a watch-triggered transcode in flight when a session goes live is
// cancelled: partial output removed, original intact, run recorded as cancelled, and the file is
// handed back to the watcher, which dispatches it again once the session ends.
func TestLiveCancelsInFlightWatchRun(t *testing.T) {
	setDur(t, &liveTick, 20*time.Millisecond)
	setDur(t, &busyRetryDelay, 50*time.Millisecond)
	setDur(t, &busySettle, time.Millisecond)
	dir, outDir := t.TempDir(), t.TempDir()
	src := oldFile(t, dir, "set.wav", 1)
	enc := blockingEncoder{started: make(chan string, 1)}
	m := NewManager(mustStore(t), enc, func(id string) (transcode.Preset, bool) {
		return transcode.Preset{ID: "mp3", Container: "mp3", AudioCodec: "mp3", AudioBitrateK: 320}, id == "mp3"
	}, noopLog{})
	a, err := m.Save(Automation{Label: "tc", WatchDir: dir, Enabled: true,
		Actions: []Action{{Type: ActionTranscode, PresetID: "mp3", OutputDir: outDir}}})
	if err != nil {
		t.Fatal(err)
	}
	redispatched := make(chan string, 4)
	w, err := NewWatcher(noopLog{}, func(_, p string) { redispatched <- p })
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	w.Set([]Automation{a})
	m.watcher = w
	lf := &liveFlag{}
	m.SetLiveGate(lf.gate)
	w.SetLive(m.liveNow)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.watchLive(ctx.Done())

	m.onWatchFile(a.ID, src)
	var partial string
	select {
	case partial = <-enc.started:
	case <-time.After(2 * time.Second):
		t.Fatal("encode never started")
	}
	lf.on.Store(true)
	deadline := time.Now().Add(2 * time.Second)
	var runs []Run
	for time.Now().Before(deadline) {
		if runs = m.Runs(10); len(runs) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(runs) != 1 || runs[0].Steps[0].OK || !strings.HasPrefix(runs[0].Steps[0].Error, "cancelled:") {
		t.Fatalf("runs %+v", runs)
	}
	if _, err := os.Stat(partial); !os.IsNotExist(err) {
		t.Fatalf("partial output left: %v", err)
	}
	if !exists(src) {
		t.Fatal("original gone")
	}
	select {
	case p := <-redispatched:
		t.Fatalf("redispatched %s while still live", p)
	case <-time.After(200 * time.Millisecond):
	}
	lf.on.Store(false)
	select {
	case p := <-redispatched:
		if p != src {
			abs, _ := filepath.Abs(src)
			if p != abs {
				t.Fatalf("redispatched %s", p)
			}
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled file never handed back")
	}
}

// TestCancelUnattendedDropsQueued: queued unattended jobs are dropped (hook fired), attended ones
// stay; running attended jobs are not cancelled.
func TestCancelUnattendedDropsQueued(t *testing.T) {
	c := newCoordinator(1, nil)
	defer c.stop()
	rel := make(chan struct{})
	ctxCh := make(chan context.Context, 1)
	run := &coordJob{autoID: "r", dirs: []string{"/x"}, ctx: context.Background(),
		run: func(ctx context.Context) []Run { ctxCh <- ctx; <-rel; return nil }}
	c.submit(run)
	var hooked atomic.Int32
	un := &coordJob{autoID: "u", dirs: []string{"/x"}, unattended: true, ctx: context.Background(),
		onLiveCancel: func() { hooked.Add(1) }}
	at := &coordJob{autoID: "m", dirs: []string{"/x"}, ctx: context.Background()}
	if r := c.submit(un); !r.queued {
		t.Fatal("unattended not queued")
	}
	if r := c.submit(at); !r.queued {
		t.Fatal("attended not queued")
	}
	if n := c.cancelUnattended(); n != 1 {
		t.Fatalf("cancelled %d, want 1", n)
	}
	if hooked.Load() != 1 || len(c.Status().Queued) != 1 || c.Status().Queued[0].AutomationID != "m" {
		t.Fatalf("hook=%d queued=%+v", hooked.Load(), c.Status().Queued)
	}
	if attendedCtx := <-ctxCh; attendedCtx.Err() != nil {
		t.Fatal("attended running job cancelled")
	}
	close(rel)
}
