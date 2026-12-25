package automation

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type capLog struct {
	mu    sync.Mutex
	warns []string
}

func (l *capLog) Info(string, string, map[string]any) {}
func (l *capLog) Warn(_, msg string, _ map[string]any) {
	l.mu.Lock()
	l.warns = append(l.warns, msg)
	l.mu.Unlock()
}

func readStr(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeStr(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

const cueBody = "PERFORMER \"DJ\"\nTITLE \"Set\"\nFILE \"2026-12-25 03-58-17.wav\" WAVE\n  TRACK 01 AUDIO\n"

// TestRenameMovesCueSidecar: rename-from-event moves <base>.cue along and repoints FILE.
func TestRenameMovesCueSidecar(t *testing.T) {
	m := newTestSvc(t)
	m.SetBackgroundCredentials(noEventAPI(t), "tok")
	dir := t.TempDir()
	src := namedFile(t, dir, "2026-12-25 03-58-17.wav")
	writeStr(t, filepath.Join(dir, "2026-12-25 03-58-17.cue"), cueBody)
	e := m.engine()
	act := Action{Type: ActionRename}
	out, err := runStep(context.Background(), e, act, dir, src, src, survivors{})
	if err != nil {
		t.Fatal(err)
	}
	e.relocated(act, src, out)
	if want := filepath.Join(dir, "2026-12-01_no-event_no-event.wav"); out != want {
		t.Fatalf("out %s", out)
	}
	cue := filepath.Join(dir, "2026-12-01_no-event_no-event.cue")
	if got := readStr(t, cue); got != strings.Replace(cueBody, "2026-12-25 03-58-17.wav", "2026-12-01_no-event_no-event.wav", 1) {
		t.Fatalf("cue:\n%s", got)
	}
	if exists(filepath.Join(dir, "2026-12-25 03-58-17.cue")) {
		t.Fatal("old cue left behind")
	}
	// The moved cue is not an automation input of its own; the renamed pair is stable.
	if m.eligible(Automation{}, cue) || !m.eligible(Automation{Match: Match{Extensions: []string{".cue"}}}, cue) {
		t.Fatal("cue eligibility")
	}
	if got := m.sweepEntries(Automation{WatchDir: dir}); len(got) != 1 || got[0].Path != out {
		t.Fatalf("sweep picks %+v", got)
	}
	if n := renamePass(t, e, dir, act); n != 0 {
		t.Fatalf("second pass renamed %d: %v", n, dirNames(t, dir))
	}
}

// TestMoveToMovesCueSidecar: move-to into another dir carries the cue too (runChain path).
func TestMoveToMovesCueSidecar(t *testing.T) {
	dir, outDir := t.TempDir(), filepath.Join(t.TempDir(), "archive")
	src := namedFile(t, dir, "2026-12-25 03-58-17.wav")
	writeStr(t, filepath.Join(dir, "2026-12-25 03-58-17.cue"), cueBody)
	var moved [][2]string
	e := engine{reloc: func(o, n string) { moved = append(moved, [2]string{o, n}) }}
	a := Automation{ID: "a", WatchDir: dir, Actions: []Action{{Type: ActionMove, OutputDir: outDir}}}
	run := runChain(context.Background(), e, &capLog{}, a, src, "manual")
	if run.Status != "success" {
		t.Fatalf("run %+v", run)
	}
	if got := readStr(t, filepath.Join(outDir, "2026-12-25 03-58-17.cue")); got != cueBody {
		t.Fatalf("cue changed on same-name move:\n%s", got)
	}
	if exists(filepath.Join(dir, "2026-12-25 03-58-17.cue")) || len(moved) != 1 {
		t.Fatalf("old cue left or reloc %v", moved)
	}
}

func TestSidecarNoneIsFine(t *testing.T) {
	dir := t.TempDir()
	log := &capLog{}
	src := namedFile(t, dir, "a.wav")
	dst := filepath.Join(dir, "b.wav")
	if err := os.Rename(src, dst); err != nil {
		t.Fatal(err)
	}
	(engine{log: log}).relocated(Action{Type: ActionRename}, src, dst)
	if len(log.warns) != 0 {
		t.Fatalf("warns %v", log.warns)
	}
}

// TestSidecarExistingDestKept: an existing destination cue is never overwritten; the old one stays
// and the media relocation stands.
func TestSidecarExistingDestKept(t *testing.T) {
	m := newTestSvc(t)
	m.SetBackgroundCredentials(noEventAPI(t), "tok")
	dir := t.TempDir()
	log := &capLog{}
	src := namedFile(t, dir, "2026-12-25 03-58-17.wav")
	oldCue := filepath.Join(dir, "2026-12-25 03-58-17.cue")
	writeStr(t, oldCue, cueBody)
	destCue := filepath.Join(dir, "2026-12-01_no-event_no-event.cue")
	writeStr(t, destCue, "OTHER")
	e := m.engine()
	e.log = log
	act := Action{Type: ActionRename}
	out, err := runStep(context.Background(), e, act, dir, src, src, survivors{})
	if err != nil || out == src || !exists(out) {
		t.Fatalf("media not relocated: %s %v", out, err)
	}
	e.relocated(act, src, out)
	if readStr(t, destCue) != "OTHER" || readStr(t, oldCue) != cueBody {
		t.Fatal("cue overwritten or moved")
	}
	if len(log.warns) != 1 {
		t.Fatalf("warns %v", log.warns)
	}
}

// TestSidecarNoopRenameUntouched: an already-named file relocates nothing, so its cue stays put.
func TestSidecarNoopRenameUntouched(t *testing.T) {
	m := newTestSvc(t)
	m.SetBackgroundCredentials(noEventAPI(t), "tok")
	dir := t.TempDir()
	src := namedFile(t, dir, "2026-12-01_no-event_no-event.wav")
	cue := filepath.Join(dir, "2026-12-01_no-event_no-event.cue")
	writeStr(t, cue, cueBody)
	a := Automation{ID: "a", WatchDir: dir, Actions: []Action{{Type: ActionRename}}}
	run := runChain(context.Background(), m.engine(), &capLog{}, a, src, "manual")
	if run.Steps[0].OutputPath != src || readStr(t, cue) != cueBody {
		t.Fatalf("run %+v", run.Steps)
	}
}

func TestRewriteCue(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"crlf+bom", "\xEF\xBB\xBFTITLE \"S\"\r\nFILE \"a b.wav\" WAVE\r\n  TRACK 01 AUDIO\r\n",
			"\xEF\xBB\xBFTITLE \"S\"\r\nFILE \"c.wav\" WAVE\r\n  TRACK 01 AUDIO\r\n"},
		{"bom on FILE line", "\xEF\xBB\xBFFILE \"a b.wav\" WAVE", "\xEF\xBB\xBFFILE \"c.wav\" WAVE"},
		{"go-quoted", "FILE \"a\\\\b.wav\" WAVE\n", "FILE \"c.wav\" WAVE\n"},
		{"other file untouched", "FILE \"x.wav\" WAVE\n", "FILE \"x.wav\" WAVE\n"},
		{"lower-case + indent", "  file \"a b.wav\" MP3\n", "  file \"c.wav\" MP3\n"},
	}
	for _, tc := range cases {
		old := "a b.wav"
		if tc.name == "go-quoted" {
			old = `a\b.wav`
		}
		got, _ := rewriteCue([]byte(tc.in), old, "c.wav")
		if string(got) != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

// A symlinked .cue is not a sidecar: neither moved nor written through.
func TestSidecarSymlinkIgnored(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim.cue")
	body := "FILE \"old.flac\" WAVE\n"
	if err := os.WriteFile(victim, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "old.cue")
	if err := os.Symlink(victim, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	moveSidecars(nil, filepath.Join(dir, "old.flac"), filepath.Join(dir, "new.flac"))
	if _, err := os.Lstat(filepath.Join(dir, "new.cue")); err == nil {
		t.Fatal("symlinked sidecar was moved")
	}
	got, err := os.ReadFile(victim)
	if err != nil || string(got) != body {
		t.Fatalf("link target changed: %q err=%v", got, err)
	}
}
