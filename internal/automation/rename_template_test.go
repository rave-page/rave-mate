package automation

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// eventAPI serves one booked event at the namedFile mtime with regex-special title + venue.
func eventAPI(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/auth/me") {
			_, _ = io.WriteString(w, `{"id":"u1"}`)
			return
		}
		_, _ = io.WriteString(w, `[{"id":"ev1","title":"D.J. (live)+[set]*?","starts_at":"2026-12-01T11:00:00Z",`+
			`"ends_at":"2026-12-01T15:00:00Z","venue_name":"Club ^$|.* (x)"}]`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// renamePass runs rename-from-event once over every non-sidecar file in dir (one sweep, as
// sweepEntries filters) and returns how many files it actually renamed.
func renamePass(t *testing.T, e engine, dir string, act Action) int {
	t.Helper()
	moved := 0
	for _, f := range dirNames(t, dir) {
		p := filepath.Join(dir, f)
		if isSidecar(Match{}, p) {
			continue
		}
		out, err := runStep(context.Background(), e, act, dir, p, p, survivors{})
		if err != nil {
			t.Fatalf("rename %s: %v", f, err)
		}
		if out != p {
			moved++
		}
	}
	return moved
}

var templateCases = []struct{ name, tmpl string }{
	{"default", ""},
	{"date_orig", "{YYYY-MM-DD}_{originalBasename}{ext}"},
	{"orig_event", "{originalBasename}_{eventSlug}{ext}"},
	{"every token", "{YYYY-MM-DD}_{venueSlug}_{eventSlug}_{originalBasename}{ext}"},
	{"regex literals", "[{YYYY-MM-DD}] (+{eventSlug}*)^$|{originalBasename}.?{ext}"},
	{"orig twice", "{originalBasename}~{YYYY-MM-DD}~{originalBasename}{ext}"},
	{"ext mid-name", "{originalBasename}{ext}_{eventSlug}"},
	{"leading ext", "{ext}_{originalBasename}"},
	{"orig only", "{originalBasename}{ext}"},
}

// TestRenameTemplateConverges: for any template, pass 1 renames, passes 2..5 rename nothing and
// the name set + count stay fixed. Several raw files incl. OBS names and pre-dated names.
func TestRenameTemplateConverges(t *testing.T) {
	for _, api := range []struct {
		name string
		url  func(*testing.T) string
	}{{"no event", noEventAPI}, {"event", eventAPI}} {
		for _, tc := range templateCases {
			t.Run(api.name+"/"+tc.name, func(t *testing.T) {
				m := newTestSvc(t)
				m.SetBackgroundCredentials(api.url(t), "tok")
				dir := t.TempDir()
				raw := []string{"2026-12-25 03-58-17.mp4", "2026-12-01 03-58-17.mp4", "2026-12-25_X.mp4", "set (b).wav", "plain.mkv"}
				for _, n := range raw {
					namedFile(t, dir, n)
				}
				act := Action{Type: ActionRename, Template: tc.tmpl}
				e := m.engine()
				renamePass(t, e, dir, act)
				first := dirNames(t, dir)
				if len(first) != len(raw) {
					t.Fatalf("pass 1: %d files, want %d: %v", len(first), len(raw), first)
				}
				if api.name == "event" && (tc.tmpl == "" || strings.Contains(tc.tmpl, "{eventSlug}")) &&
					!strings.Contains(first[0], "D.J.-live-set") {
					t.Fatalf("event not matched: %v", first)
				}
				for pass := 2; pass <= 5; pass++ {
					if n := renamePass(t, e, dir, act); n != 0 {
						t.Fatalf("pass %d renamed %d: %v -> %v", pass, n, first, dirNames(t, dir))
					}
				}
			})
		}
	}
}

// TestRenameOrigTemplateRenamesOnce: a raw OBS name is renamed exactly once, a differently dated
// product is a different product (renamed once), and the outputs then stay.
func TestRenameOrigTemplateRenamesOnce(t *testing.T) {
	m := newTestSvc(t)
	m.SetBackgroundCredentials(noEventAPI(t), "tok")
	dir := t.TempDir()
	namedFile(t, dir, "2026-12-25 03-58-17.mp4")
	namedFile(t, dir, "2026-12-25_X.mp4")
	act := Action{Type: ActionRename, Template: "{YYYY-MM-DD}_{originalBasename}{ext}"}
	if n := renamePass(t, m.engine(), dir, act); n != 2 {
		t.Fatalf("pass 1 renamed %d, want 2", n)
	}
	want := []string{"2026-12-01_2026-12-25-03-58-17.mp4", "2026-12-01_2026-12-25_X.mp4"}
	if got := dirNames(t, dir); !eqStrs(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if n := renamePass(t, m.engine(), dir, act); n != 0 {
		t.Fatalf("pass 2 renamed %d", n)
	}
}

// TestRenameTruncatedProductStable: a name cut at sanitizeBasename's cap is still recognized.
func TestRenameTruncatedProductStable(t *testing.T) {
	m := newTestSvc(t)
	m.SetBackgroundCredentials(noEventAPI(t), "tok")
	dir := t.TempDir()
	namedFile(t, dir, strings.Repeat("a", 195)+".mp4")
	act := Action{Type: ActionRename, Template: "{YYYY-MM-DD}_{originalBasename}{ext}"}
	if n := renamePass(t, m.engine(), dir, act); n != 1 {
		t.Fatalf("pass 1 renamed %d", n)
	}
	for pass := 2; pass <= 4; pass++ {
		if n := renamePass(t, m.engine(), dir, act); n != 0 {
			t.Fatalf("pass %d renamed %d: %v", pass, n, dirNames(t, dir))
		}
	}
}

func TestIsTemplateProduct(t *testing.T) {
	v := renameVals{date: "2026-12-01", venue: "Club-.", event: "D.J.-live-set", ext: ".mp4"}
	cases := []struct {
		tmpl, name string
		want       bool
	}{
		{"{YYYY-MM-DD}_{originalBasename}{ext}", "2026-12-01_X.mp4", true},
		{"{YYYY-MM-DD}_{originalBasename}{ext}", "2026-12-01_X-2.mp4", true},
		{"{YYYY-MM-DD}_{originalBasename}{ext}", "2026-12-01_X-17.mp4", true},
		{"{YYYY-MM-DD}_{originalBasename}{ext}", "2026-12-01 03-58-17.mp4", false},
		{"{YYYY-MM-DD}_{originalBasename}{ext}", "2026-12-02_X.mp4", false},
		{"{YYYY-MM-DD}_{originalBasename}{ext}", "2026-12-01_.mp4", false},
		{"{YYYY-MM-DD}_{originalBasename}{ext}", "2026-12-01_-x.mp4", false},
		{"{originalBasename}_{eventSlug}{ext}", "X_D.J.-live-set.mp4", true},
		{"{originalBasename}_{eventSlug}{ext}", "X_DxJx-live-set.mp4", false}, // '.' is literal
		{"{originalBasename}_{eventSlug}{ext}", "X_D.J.-live-set-3.mp4", true},
		{"{YYYY-MM-DD}_{venueSlug}_{eventSlug}{ext}", "2026-12-01_Club-._D.J.-live-set.mp4", true},
		{"{YYYY-MM-DD}_{venueSlug}_{eventSlug}{ext}", "2026-12-01_Club-x_D.J.-live-set.mp4", false},
		{"[{YYYY-MM-DD}] (+{eventSlug}*){originalBasename}{ext}", "2026-12-01-D.J.-live-set-X.mp4", true},
		{"{originalBasename}{ext}", "anything_safe.mp4", true},
		{"{originalBasename}{ext}", "has space.mp4", false},
	}
	for _, tc := range cases {
		v.tmpl = tc.tmpl
		if got := isTemplateProduct(tc.name, v); got != tc.want {
			t.Errorf("%q / %q = %v, want %v (segs %+v)", tc.tmpl, tc.name, got, tc.want, templateSegs(v))
		}
	}
}

// TestRenameKeepsMtime pins the stability claim: a same-dir rename keeps mtime, so date/event
// values recompute identically on the next pass.
func TestRenameKeepsMtime(t *testing.T) {
	dir := t.TempDir()
	src := namedFile(t, dir, "a.mp4")
	out, err := commitRename(src, filepath.Join(dir, "b.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("mtime changed: %v", fi.ModTime())
	}
}
