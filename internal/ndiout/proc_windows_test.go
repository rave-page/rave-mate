//go:build windows

package ndiout

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// realChild points RAVE_MATE_NDI_EXE at the in-repo build (skip when not built).
func realChild(t *testing.T) {
	t.Helper()
	p, _ := filepath.Abs(filepath.Join("..", "..", "native", "zigndi", "zig-out", "bin", ExeName))
	if _, err := os.Stat(p); err != nil {
		t.Skip("rave-mate-ndi.exe not built (cd native/zigndi && zig build -Drelease)")
	}
	t.Setenv("RAVE_MATE_NDI_EXE", p)
}

// The real child with no NDI runtime reachable: exit 3 -> runtime_missing, never restarted.
func TestRealChildRuntimeMissingParks(t *testing.T) {
	realChild(t)
	empty := t.TempDir()
	t.Setenv("NDI_RUNTIME_DIR_V6", empty)
	t.Setenv("NDI_RUNTIME_DIR_V5", empty)
	spawns := 0
	s := New(Options{Spawn: func() (Proc, error) { spawns++; return Spawn() }, BackoffMin: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	s.Set([]Want{{Name: "rave-mate-ndi gotest absent"}})
	waitFor(t, "runtime_missing", func() bool { return s.Status().State == StateRuntimeMissing })
	time.Sleep(200 * time.Millisecond)
	if spawns != 1 {
		t.Fatalf("runtime-missing child spawned %d times", spawns)
	}
}

// The real child against the installed runtime: ready, the wanted sender reported (absent sender =
// idle/waiting), empty set = clean stop.
func TestRealChildProtocol(t *testing.T) {
	realChild(t)
	if os.Getenv("NDI_RUNTIME_DIR_V6") == "" && os.Getenv("NDI_RUNTIME_DIR_V5") == "" {
		t.Skip("NDI runtime not installed")
	}
	s := New(Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	s.Set([]Want{{Name: "rave-mate-ndi gotest absent", FPS: 30}})
	waitFor(t, "running", func() bool { return s.Status().State == StateRunning })
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := s.Status()
		if len(st.Senders) == 1 && (st.Senders[0].Idle > 0 || st.Senders[0].SkippedNoSender > 0) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no stats for the wanted sender: %+v", st)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if s.Status().Runtime == "" {
		t.Fatal("runtime version not mirrored")
	}
	s.Set(nil)
	waitFor(t, "off", func() bool { return s.Status().State == StateOff })
}
