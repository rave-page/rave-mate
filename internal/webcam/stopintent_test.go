package webcam

import (
	"context"
	"testing"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/eventbus"
	"rave.page/mate/internal/logbus"
)

// startAndSettle starts m and waits for runLoop's first status (published after the auto-start step).
func startAndSettle(t *testing.T, cfg *config.WebcamFeature) (*Manager, *fakeSeams, context.CancelFunc) {
	t.Helper()
	bus := eventbus.New(logbus.New(64), "node-x")
	m, fs := newFakeManager(t, bus, "node-x", cfg)
	first := make(chan struct{}, 1)
	unsub := bus.Subscribe(TopicStatus, func(eventbus.Event) {
		select {
		case first <- struct{}{}:
		default:
		}
	})
	t.Cleanup(unsub)
	ctx, cancel := context.WithCancel(context.Background())
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first status", func() bool {
		select {
		case <-first:
			return true
		default:
			return false
		}
	})
	return m, fs, cancel
}

func (fs *fakeSeams) startCount() int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return len(fs.started)
}

func TestAutoStartSkippedWhenStopped(t *testing.T) {
	cfg := &config.WebcamFeature{Enabled: true, Device: "FakeCam", AutoStart: true, Stopped: true}
	m, fs, cancel := startAndSettle(t, cfg)
	defer cancel()
	defer m.Stop()
	if n := fs.startCount(); n != 0 {
		t.Fatalf("explicitly stopped camera auto-started (%d starts)", n)
	}
	if st := m.status(); !st.Stopped || st.Running {
		t.Fatalf("status = stopped %v running %v, want stopped true running false", st.Stopped, st.Running)
	}
}

func TestAutoStartRunsWhenNotStopped(t *testing.T) {
	cfg := &config.WebcamFeature{Enabled: true, Device: "FakeCam", AutoStart: true}
	m, fs, cancel := startAndSettle(t, cfg)
	defer cancel()
	defer m.Stop()
	waitFor(t, "auto-start", func() bool { return fs.startCount() == 1 })
	if st := m.status(); st.Stopped || !st.Running {
		t.Fatalf("status = stopped %v running %v, want stopped false running true", st.Stopped, st.Running)
	}
}

func TestStopStartCmdTracksIntent(t *testing.T) {
	cfg := &config.WebcamFeature{Enabled: true, Device: "FakeCam", AutoStart: true}
	m, fs, cancel := startAndSettle(t, cfg)
	defer cancel()
	defer m.Stop()
	waitFor(t, "auto-start", func() bool { return fs.startCount() == 1 })

	m.execCmd(Cmd{Action: ActStop})
	if st := m.status(); !st.Stopped || st.Running {
		t.Fatalf("after cam.stop: stopped %v running %v", st.Stopped, st.Running)
	}
	m.execCmd(Cmd{Action: ActStart})
	if st := m.status(); st.Stopped || !st.Running {
		t.Fatalf("after cam.start: stopped %v running %v", st.Stopped, st.Running)
	}
	if n := fs.startCount(); n != 2 {
		t.Fatalf("starts = %d, want 2", n)
	}
}

func TestTeardownDoesNotSetStopped(t *testing.T) {
	cfg := &config.WebcamFeature{Enabled: true, Device: "FakeCam", AutoStart: true}
	m, fs, cancel := startAndSettle(t, cfg)
	waitFor(t, "auto-start", func() bool { return fs.startCount() == 1 })
	m.Stop()
	cancel()
	if st := m.status(); st.Stopped || st.Running {
		t.Fatalf("after teardown: stopped %v running %v, want both false", st.Stopped, st.Running)
	}
}
