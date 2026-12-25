package automation

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestMain zeroes the busy gate's settle window: most tests create a file and run on it at once.
// Busy-gate tests set it explicitly.
func TestMain(m *testing.M) {
	busySettle = 0
	os.Exit(m.Run())
}

func setDur(t *testing.T, p *time.Duration, v time.Duration) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

func TestFileBusy(t *testing.T) {
	setDur(t, &busySettle, 10*time.Second)
	dir := t.TempDir()
	old := time.Now().Add(-time.Hour)

	fresh := filepath.Join(dir, "fresh.mp4")
	touch(t, fresh)
	if !fileBusy(fresh) {
		t.Error("fresh mtime: want busy")
	}

	settled := filepath.Join(dir, "settled.mp4")
	touch(t, settled)
	if err := os.Chtimes(settled, old, old); err != nil {
		t.Fatal(err)
	}
	if fileBusy(settled) {
		t.Error("old mtime + closed: want free")
	}

	future := filepath.Join(dir, "future.mp4")
	touch(t, future)
	if at := time.Now().Add(time.Hour); os.Chtimes(future, at, at) != nil {
		t.Fatal("chtimes")
	}
	if fileBusy(future) {
		t.Error("future mtime: want free (would otherwise stay busy forever)")
	}

	if fileBusy(filepath.Join(dir, "missing.mp4")) {
		t.Error("missing: want free (chain surfaces the error)")
	}

	if runtime.GOOS == "windows" {
		held := filepath.Join(dir, "held.mp4")
		touch(t, held)
		if err := os.Chtimes(held, old, old); err != nil {
			t.Fatal(err)
		}
		h, err := os.OpenFile(held, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !fileBusy(held) {
			t.Error("old mtime but held open: want busy")
		}
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
		if fileBusy(held) {
			t.Error("released: want free")
		}
	}
}

// TestRunManualBusyFailsFast: a hand-picked busy file errors before any step runs.
func TestRunManualBusyFailsFast(t *testing.T) {
	setDur(t, &busySettle, 10*time.Second)
	dir := t.TempDir()
	src := filepath.Join(dir, "rec.mp4")
	touch(t, src)
	m := newTestSvc(t)
	a, err := m.Save(Automation{Label: "cp", WatchDir: dir, Actions: []Action{{Type: ActionCopy, OutputDir: filepath.Join(dir, "out")}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.RunManual(t.Context(), a.ID, src); err == nil {
		t.Fatal("RunManual on busy file: want error")
	}
	if _, err := m.StartRun(ModeBackground, a.ID, src); err == nil {
		t.Fatal("StartRun on busy file: want error")
	}
	if _, err := os.Stat(filepath.Join(dir, "out")); !os.IsNotExist(err) {
		t.Fatalf("a step ran: %v", err)
	}
}

// TestSweepSkipsBusyFile: sweep runs only settled files and records no Run for the busy one; the
// preview still lists it.
func TestSweepSkipsBusyFile(t *testing.T) {
	setDur(t, &busySettle, 10*time.Second)
	dir := t.TempDir()
	settled := oldFile(t, dir, "a.wav", 1)
	touch(t, filepath.Join(dir, "b.wav")) // fresh = busy
	m := newTestSvc(t)
	a, err := m.Save(Automation{Label: "cp", WatchDir: dir, Enabled: true, Match: Match{Extensions: []string{".wav"}},
		Actions: []Action{{Type: ActionCopy, OutputDir: filepath.Join(t.TempDir(), "out")}}})
	if err != nil {
		t.Fatal(err)
	}
	res := m.sweepRun(t.Context(), a, "schedule")
	if len(res.Runs) != 1 || res.Runs[0].FilePath != settled {
		t.Fatalf("runs = %+v, want one over %s", res.Runs, settled)
	}
	if p := m.previewOf(a); p.Total != 2 {
		t.Fatalf("preview total = %d, want 2 (busy file still listed)", p.Total)
	}
}

// TestWatcherRetriesBusyFile: a dispatched busy file is not handed on, then is once it frees up.
func TestWatcherRetriesBusyFile(t *testing.T) {
	setDur(t, &debounceDelay, 50*time.Millisecond)
	setDur(t, &busyRetryDelay, 100*time.Millisecond)
	setDur(t, &busySettle, 400*time.Millisecond) // non-Windows writers: mtime is the only signal
	dir := t.TempDir()
	got := make(chan string, 8)
	w, err := NewWatcher(noopLog{}, func(_, p string) { got <- p })
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	w.Set([]Automation{{ID: "a", Enabled: true, WatchDir: dir}})

	src := filepath.Join(dir, "rec.mp4")
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("frame"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	release := 600 * time.Millisecond // Windows: handle held until then
	time.AfterFunc(release, func() { _ = f.Close() })
	t.Cleanup(func() { _ = f.Close() })

	select {
	case p := <-got:
		el := time.Since(start)
		if el < busySettle {
			t.Fatalf("dispatched %s after %v, before the file settled", filepath.Base(p), el)
		}
		if runtime.GOOS == "windows" && el < release {
			t.Fatalf("dispatched after %v while still held open (release at %v)", el, release)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("busy file never dispatched after it freed up")
	}
}
