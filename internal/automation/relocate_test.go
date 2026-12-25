package automation

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

type relocCall struct{ from, to string }

// relocRec records OnRelocate calls (runs may fire from a run goroutine).
type relocRec struct {
	mu    sync.Mutex
	calls []relocCall
}

func (r *relocRec) fn(from, to string) {
	r.mu.Lock()
	r.calls = append(r.calls, relocCall{from, to})
	r.mu.Unlock()
}

func (r *relocRec) get() []relocCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]relocCall(nil), r.calls...)
}

func wantCalls(t *testing.T, got []relocCall, want ...relocCall) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("relocate calls = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("relocate call %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func renameSvc(t *testing.T, start time.Time) (*Service, *relocRec) {
	t.Helper()
	m := newTestSvc(t)
	m.SetBackgroundCredentials(eventsServer(t, start).URL, "tok")
	rec := &relocRec{}
	m.OnRelocate(rec.fn)
	return m, rec
}

func TestRelocateHookRename(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, filepath.Join(dir, "set.wav"))
	start := time.Now().Add(-time.Hour)
	m, rec := renameSvc(t, start)
	a, _ := m.Save(Automation{Label: "r", WatchDir: dir, Actions: []Action{{Type: ActionRename}}})
	run, err := m.RunManual(context.Background(), a.ID, src)
	if err != nil || run.Status != "success" {
		t.Fatalf("run: %v %+v", err, run)
	}
	want := filepath.Join(dir, start.UTC().Format("2006-01-02")+"_Club-X_tonight.wav")
	wantCalls(t, rec.get(), relocCall{src, want})
}

func TestRelocateHookRenameInteractive(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, filepath.Join(dir, "set.wav"))
	start := time.Now().Add(-time.Hour)
	m, rec := renameSvc(t, start)
	a, _ := m.Save(Automation{Label: "r", WatchDir: dir, Actions: []Action{{Type: ActionRename}}})
	get, unsub := collectEvents(m)
	defer unsub()
	if _, err := m.StartRun(ModeOnce, a.ID, src); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, get, func(e []RunEvent) bool { return hasTerminal(e, 1) })
	want := filepath.Join(dir, start.UTC().Format("2006-01-02")+"_Club-X_tonight.wav")
	wantCalls(t, rec.get(), relocCall{src, want})
}

// TestRelocateHookChain: rename then move fire in step order, each hop once.
func TestRelocateHookChain(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, filepath.Join(dir, "set.wav"))
	start := time.Now().Add(-time.Hour)
	m, rec := renameSvc(t, start)
	dest := filepath.Join(dir, "done")
	a, _ := m.Save(Automation{Label: "r", WatchDir: dir, Actions: []Action{
		{Type: ActionRename}, {Type: ActionMove, OutputDir: dest},
	}})
	if run, err := m.RunManual(context.Background(), a.ID, src); err != nil || run.Status != "success" {
		t.Fatalf("run: %v %+v", err, run)
	}
	name := start.UTC().Format("2006-01-02") + "_Club-X_tonight.wav"
	mid := filepath.Join(dir, name)
	wantCalls(t, rec.get(), relocCall{src, mid}, relocCall{mid, filepath.Join(dest, name)})
}

func TestRelocateHookNoopRename(t *testing.T) {
	dir := t.TempDir()
	start := time.Now().Add(-time.Hour)
	// Already carries its template name (dedupe form): alreadyNamed → no relocation.
	src := writeFile(t, filepath.Join(dir, start.UTC().Format("2006-01-02")+"_Club-X_tonight-2.wav"))
	m, rec := renameSvc(t, start)
	a, _ := m.Save(Automation{Label: "r", WatchDir: dir, Actions: []Action{{Type: ActionRename}}})
	if _, err := m.RunManual(context.Background(), a.ID, src); err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("no-op rename moved the file: %v", err)
	}
	wantCalls(t, rec.get())
}

func TestRelocateHookSkippedRename(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, filepath.Join(dir, "set.wav"))
	m := newTestSvc(t) // no credentials → skip
	rec := &relocRec{}
	m.OnRelocate(rec.fn)
	a, _ := m.Save(Automation{Label: "r", WatchDir: dir, Actions: []Action{{Type: ActionRename}}})
	if run, err := m.RunManual(context.Background(), a.ID, src); err != nil || run.Status != "partial" {
		t.Fatalf("run: %v %+v", err, run)
	}
	wantCalls(t, rec.get())
}

func TestRelocateHookMove(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, filepath.Join(dir, "set.wav"))
	m := newTestSvc(t)
	rec := &relocRec{}
	m.OnRelocate(rec.fn)
	dest := filepath.Join(dir, "done")
	a, _ := m.Save(Automation{Label: "mv", WatchDir: dir, Actions: []Action{{Type: ActionMove, OutputDir: dest}}})
	if run, err := m.RunManual(context.Background(), a.ID, src); err != nil || run.Status != "success" {
		t.Fatalf("run: %v %+v", err, run)
	}
	wantCalls(t, rec.get(), relocCall{src, filepath.Join(dest, "set.wav")})
}

func TestRelocateHookCopyAndFailedMove(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, filepath.Join(dir, "set.wav"))
	blocker := writeFile(t, filepath.Join(dir, "blocker")) // a file where the move wants a dir
	m := newTestSvc(t)
	rec := &relocRec{}
	m.OnRelocate(rec.fn)
	a, _ := m.Save(Automation{Label: "cp", WatchDir: dir, Actions: []Action{
		{Type: ActionCopy, OutputDir: filepath.Join(dir, "copies")},
		{Type: ActionMove, OutputDir: blocker},
	}})
	run, err := m.RunManual(context.Background(), a.ID, src)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if run.Status == "success" {
		t.Fatalf("move into a file must fail: %+v", run.Steps)
	}
	if _, err := os.Stat(filepath.Join(dir, "copies", "set.wav")); err != nil {
		t.Fatalf("copy missing: %v", err)
	}
	wantCalls(t, rec.get())
}

// TestRelocateHookPanicKeepsRun: a panicking subscriber is recovered; the run still completes.
func TestRelocateHookPanicKeepsRun(t *testing.T) {
	dir := t.TempDir()
	src := writeFile(t, filepath.Join(dir, "set.wav"))
	m := newTestSvc(t)
	m.OnRelocate(func(string, string) { panic("boom") })
	rec := &relocRec{}
	m.OnRelocate(rec.fn)
	dest := filepath.Join(dir, "done")
	a, _ := m.Save(Automation{Label: "mv", WatchDir: dir, Actions: []Action{{Type: ActionMove, OutputDir: dest}}})
	if run, err := m.RunManual(context.Background(), a.ID, src); err != nil || run.Status != "success" {
		t.Fatalf("run: %v %+v", err, run)
	}
	wantCalls(t, rec.get(), relocCall{src, filepath.Join(dest, "set.wav")})
}

// ── Relocations ──

func TestRelocationsResolve(t *testing.T) {
	r := NewRelocations(nil)
	a := filepath.Join("rec", "a.mp4")
	b := filepath.Join("rec", "b.mp4")
	c := filepath.Join("out", "c.mp4")
	if got := r.Resolve(a); got != a {
		t.Fatalf("empty resolve = %q", got)
	}
	r.Record(a, b)
	if got := r.Resolve(a); got != b {
		t.Fatalf("resolve = %q, want %q", got, b)
	}
	r.Record(b, c)
	if got := r.Resolve(a); got != c {
		t.Fatalf("chain resolve = %q, want %q", got, c)
	}
	if got := r.Resolve(b); got != c {
		t.Fatalf("mid resolve = %q, want %q", got, c)
	}
	if got := r.Resolve(c); got != c {
		t.Fatalf("tail resolve = %q", got)
	}
	r.Record(c, a) // cycle: only newer hops are followed, so it terminates
	if got := r.Resolve(a); got != a {
		t.Fatalf("cycle resolve = %q, want %q", got, a)
	}
}

func TestRelocationsCapEvictsOldest(t *testing.T) {
	r := NewRelocations(nil)
	for i := 0; i <= relocMaxEntries; i++ { // cap+1 entries
		r.Record(filepath.Join("in", strconv.Itoa(i)), filepath.Join("out", strconv.Itoa(i)))
	}
	if got := r.Resolve(filepath.Join("in", "0")); got != filepath.Join("in", "0") {
		t.Fatalf("oldest must be evicted, resolved to %q", got)
	}
	if got := r.Resolve(filepath.Join("in", "1")); got != filepath.Join("out", "1") {
		t.Fatalf("second-oldest must survive, got %q", got)
	}
	r.mu.Lock()
	n := len(r.list)
	r.mu.Unlock()
	if n != relocMaxEntries {
		t.Fatalf("len = %d, want %d", n, relocMaxEntries)
	}
}

func TestRelocationsExpire(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	r := NewRelocations(func() time.Time { return now })
	r.Record("a", "b")
	now = now.Add(relocMaxAge - time.Second)
	if got := r.Resolve("a"); got != "b" {
		t.Fatalf("fresh entry lost: %q", got)
	}
	now = now.Add(2 * time.Second)
	if got := r.Resolve("a"); got != "a" {
		t.Fatalf("expired entry still resolves: %q", got)
	}
}
