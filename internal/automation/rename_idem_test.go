package automation

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(filepath.Base(p)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// TestCommitRenameIdempotent: a file already carrying the template name (or its -N dedupe form)
// stays put; anything else is renamed.
func TestCommitRenameIdempotent(t *testing.T) {
	cases := []struct {
		name    string
		current string // relative to dir
		noop    bool
	}{
		{"exact", "X.mp4", true},
		{"dedupe -2", "X-2.mp4", true},
		{"dedupe -17", "X-17.mp4", true},
		{"not a dedupe suffix", "X-2b.mp4", false},
		{"other name", "Y.mp4", false},
		{"-1 is never a dedupe", "X-1.mp4", false},
		{"leading zero is never a dedupe", "X-02.mp4", false},
		{"different ext", "X.mkv", false},
		{"same name, other dir", filepath.Join("sub", "X.mp4"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "X.mp4")
			touch(t, target) // the slot is already taken, like after the first rename
			cur := filepath.Join(dir, tc.current)
			if tc.current != "X.mp4" {
				touch(t, cur)
			}
			got, err := commitRename(cur, target)
			if err != nil {
				t.Fatalf("commitRename: %v", err)
			}
			if tc.noop {
				if got != cur {
					t.Fatalf("renamed %s -> %s, want no-op", tc.current, filepath.Base(got))
				}
				if _, err := os.Stat(cur); err != nil {
					t.Fatalf("no-op lost file: %v", err)
				}
				return
			}
			if got == cur || filepath.Dir(got) != dir {
				t.Fatalf("got %s, want a rename into %s", got, dir)
			}
		})
	}
}

// TestCommitRenameCaseInsensitiveWindows: on Windows X.MP4 already is X.mp4.
func TestCommitRenameCaseInsensitiveWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("case-insensitive filesystem semantics")
	}
	dir := t.TempDir()
	cur := filepath.Join(dir, "x-3.MP4")
	touch(t, cur)
	got, err := commitRename(cur, filepath.Join(dir, "X.mp4"))
	if err != nil || got != cur {
		t.Fatalf("got %q, %v; want no-op", got, err)
	}
}

// TestRenameSecondRecordingDedupes: two distinct recordings of one event end as X.mp4 + X-2.mp4,
// and both stay put on every later pass.
func TestRenameSecondRecordingDedupes(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "X.mp4")
	a := filepath.Join(dir, "2026-12-25 03-58-17.mp4")
	b := filepath.Join(dir, "2026-12-25 05-10-00.mp4")
	touch(t, a)
	touch(t, b)
	for pass := 0; pass < 3; pass++ {
		for _, f := range dirNames(t, dir) {
			if _, err := commitRename(filepath.Join(dir, f), target); err != nil {
				t.Fatalf("pass %d %s: %v", pass, f, err)
			}
		}
		if got := dirNames(t, dir); !eqStrs(got, []string{"X-2.mp4", "X.mp4"}) {
			t.Fatalf("pass %d: %v", pass, got)
		}
	}
}

// TestRenameIncidentConverges: regression for 2026-12-25. N leftover copies in the watch dir all
// resolve to the same target; repeated sweeps used to play musical chairs with the -N suffixes
// forever (44k runs in 4.5 h). After the first pass the name set must be stable and the count
// unchanged.
func TestRenameIncidentConverges(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "2026-12-25_venue_event.mp4")
	for _, n := range []string{"event.mp4", "event-2.mp4", "event-3.mp4", "event-4.mp4", "event-5.mp4",
		"event-6.mp4", "2026-12-25 03-58-17.mp4"} {
		touch(t, filepath.Join(dir, n))
	}
	const files = 7
	var first []string
	for pass := 0; pass < 5; pass++ {
		for _, f := range dirNames(t, dir) {
			if _, err := commitRename(filepath.Join(dir, f), target); err != nil {
				t.Fatalf("pass %d %s: %v", pass, f, err)
			}
		}
		got := dirNames(t, dir)
		if len(got) != files {
			t.Fatalf("pass %d: %d files, want %d: %v", pass, len(got), files, got)
		}
		if pass == 0 {
			first = got
			continue
		}
		if !eqStrs(got, first) {
			t.Fatalf("pass %d names changed: %v -> %v", pass, first, got)
		}
	}
}

// noEventAPI answers the event lookup with no events, so rename-from-event resolves to the
// {YYYY-MM-DD}_no-event_no-event{ext} fallback name.
func noEventAPI(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/auth/me") {
			_, _ = io.WriteString(w, `{"id":"u1"}`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// namedFile writes dir/name with a fixed old mtime (2026-12-01 UTC), so the template date is known
// and the busy gate's settle window is long past.
func namedFile(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	touch(t, p)
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestBuildRenameAlreadyNamedNoProposal: the preview agrees with commit - an already-named file
// proposes itself and offers no manual gate.
func TestBuildRenameAlreadyNamedNoProposal(t *testing.T) {
	m := newTestSvc(t)
	m.SetBackgroundCredentials(noEventAPI(t), "tok")
	src := namedFile(t, t.TempDir(), "2026-12-01_no-event_no-event-2.wav")
	proposal, proposed, skip, err := m.buildRename(context.Background(), &runContext{currentPath: src}, Action{Type: ActionRename})
	if err != nil || skip != "" {
		t.Fatalf("buildRename: skip=%q err=%v", skip, err)
	}
	if proposal != nil || proposed != src {
		t.Fatalf("proposal=%v proposed=%q, want nil + %q", proposal, proposed, src)
	}
}

// TestAlreadyNamedRenameThenDeleteKeepsOriginal: a no-op rename relocated nothing, so the survivor
// gate must treat it like a skip - a following delete (reachable via the Save/remotectl bypass, or
// [trim(skipped), rename, delete]) must not erase the only copy.
func TestAlreadyNamedRenameThenDeleteKeepsOriginal(t *testing.T) {
	dir := t.TempDir()
	m := newTrimSvc(t, 0, 0, 100) // trim finds no silence → skips
	m.SetBackgroundCredentials(noEventAPI(t), "tok")
	src := namedFile(t, dir, "2026-12-01_no-event_no-event.wav")
	for name, acts := range map[string][]Action{
		"rename,delete":      {{Type: ActionRename}, {Type: ActionDelete}},
		"trim,rename,delete": {{Type: ActionTrimSilence}, {Type: ActionRename}, {Type: ActionDelete}},
	} {
		a, err := m.Save(Automation{Label: name, WatchDir: dir, Actions: acts})
		if err != nil {
			t.Fatalf("%s save: %v", name, err)
		}
		run, err := m.RunManual(context.Background(), a.ID, src)
		if err != nil {
			t.Fatalf("%s run: %v", name, err)
		}
		if _, err := os.Stat(src); err != nil {
			t.Fatalf("%s: only copy erased: %v (%+v)", name, err, run.Steps)
		}
		last := run.Steps[len(run.Steps)-1]
		if last.Type != ActionDelete || last.Error == "" {
			t.Fatalf("%s: delete must refuse: %+v", name, run.Steps)
		}
	}
}
