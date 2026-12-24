package automation

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rave.page/mate/internal/setcue"
)

func TestSetcueLookupPreviewAndRename(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	m := newTestSvc(t)
	if _, err := m.ListEvents(t.Context(), "2026-01-01T00:00:00Z", 5, true); err == nil {
		t.Fatal("missing source and credentials")
	}
	feed := setcue.New()
	m.SetBookings(feed)
	feed.Receive("peer", []byte(`{"version":1,"events":[{"title":"Late / Shift","start":1800000000,"end":1800003600,"status":"accepted"}]}`))
	ctx := t.Context()
	at := time.Unix(1800001200, 0).UTC()
	stamp := at.Format(time.RFC3339)
	events, err := m.ListEvents(ctx, stamp, 5, true)
	if err != nil || len(events) != 1 || events[0].Title != "Late / Shift" || events[0].ID != "" {
		t.Fatalf("offline match %v %v", events, err)
	}
	if remote, _ := m.ListEvents(ctx, stamp, 5, false); len(remote) != 0 {
		t.Fatal("account relay queried a private booking")
	}
	if all, _ := m.ListEvents(ctx, "", 0, true); len(all) != 0 {
		t.Fatal("private feed in broad event list")
	}
	src := filepath.Join(home, "recording.wav")
	if err := os.WriteFile(src, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(src, at, at); err != nil {
		t.Fatal(err)
	}
	act := Action{Type: ActionRename, Template: "{YYYY-MM-DD}_{eventSlug}{ext}"}
	proposal, proposed, skip, err := m.buildRename(ctx, &runContext{currentPath: src}, act)
	if err != nil || skip != "" || filepath.Base(proposed) != at.Format("2006-01-02")+"_Late-Shift.wav" {
		t.Fatalf("preview %q %q %v", proposed, skip, err)
	}
	if matched, _ := proposal.(map[string]any)["matchedEvent"].(*MatchedEvent); matched != nil {
		t.Fatal("sent private booking metadata on the shared preview stream")
	}
	got, err := runStep(ctx, m.engine(), act, home, src, src, survivors{})
	if err != nil || got != proposed {
		t.Fatalf("run %q %v", got, err)
	}
	if _, err := os.Stat(got); err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.String(), "Late") {
			t.Error("slot uploaded")
		}
		if r.URL.Path == "/auth/me" {
			_, _ = w.Write([]byte(`{"id":"test"}`))
			return
		}
		_, _ = w.Write([]byte(`[{"id":"rave-page-id","title":"Official","starts_at":"` + stamp + `"}]`))
	}))
	defer api.Close()
	m.SetBackgroundCredentials(api.URL, "fixture")
	if ev, err := m.ListEvents(ctx, stamp, 5, true); err != nil || len(ev) != 1 || ev[0].Title != "Official" {
		t.Fatalf("rave.page precedence %v %v", ev, err)
	}
	if _, ev, _, err := m.engine().planRename(ctx, act, got); err != nil || ev == nil || ev.ID != "rave-page-id" {
		t.Fatalf("rename precedence %v %v", ev, err)
	}
	api.Close()
	if ev, err := m.ListEvents(ctx, stamp, 5, true); err != nil || len(ev) != 1 || ev[0].Title != "Late / Shift" {
		t.Fatalf("offline API fallback %v %v", ev, err)
	}
	feed.Connections(nil)
	if _, err := m.ListEvents(ctx, stamp, 5, true); err == nil {
		t.Fatal("suppressed unrelated API failure")
	}
}
