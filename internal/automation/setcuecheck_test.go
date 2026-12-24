package automation

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rave.page/mate/internal/setcue"
)

const reference = `{"version":1,"events":[
 {"title":"Night / Shift","start":1800000000,"end":1800003600,"status":"listed"},
 {"title":"Old","start":1600000000,"status":"accepted"},
 {"title":"No","start":1800007200,"status":"declined"}]}`

func TestBookingCheck(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	now := time.Unix(1700000000, 0)
	prepare := func(raw string) BookingCheck {
		q, err := PrepareBookingCheck(strings.NewReader(raw), now)
		if err != nil || len(q.Slots) != 1 {
			t.Fatal("missing valid reference")
		}
		return q
	}
	q := prepare(reference)
	other := prepare(reference)
	payload, err := json.Marshal(q)
	if err != nil || bytes.Contains(payload, []byte("Night")) || bytes.Contains(payload, []byte("listed")) || bytes.Equal(q.Slots[0].Event, other.Slots[0].Event) {
		t.Fatal("unblinded reference")
	}
	svc := newTestSvc(t)
	feed := setcue.New()
	svc.SetBookings(feed)
	local := CheckContext{RecorderTitle: feed.Title, RecorderEnabled: true}
	report := func(q BookingCheck) BookingReport {
		result, err := svc.CheckBookings(t.Context(), q, local)
		if err != nil || len(result.Slots) != 1 {
			t.Fatal("missing report")
		}
		return result
	}
	if report(q).Slots[0] != (SlotReport{}) {
		t.Fatal("check used the supplied reference as live data")
	}
	feed.Receive("peer", []byte(reference))
	svc.autosOK = true
	svc.autosCache = []Automation{
		{Enabled: true, Actions: []Action{{Type: ActionRename, Template: "{eventSlug}{ext}"}, {Type: ActionRename, Template: "{originalBasename}{ext}"}}},
		{Enabled: false, Actions: []Action{{Type: ActionRename}}},
	}
	r := report(q)
	if r.PageConfigured || r.RenameActions != 3 || r.EnabledRenameActions != 2 || r.Slots[0] != (SlotReport{Peer: 3, Exact: 3, RecorderTitles: 3, DefaultFiles: 4, ConfiguredFiles: 1}) {
		t.Fatalf("unexpected report %+v", r)
	}
	for _, raw := range []string{strings.Replace(reference, "listed", "accepted", 1), strings.Replace(reference, "Night", "Later", 1), strings.Replace(reference, "1800003600", "1800003500", 1)} {
		if row := report(prepare(raw)).Slots[0]; row.Exact != 0 || row.ConfiguredFiles != 0 || row.DefaultFiles != 0 {
			t.Fatal("mismatched reference counted")
		}
	}
	var lookups atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.ContentLength != 0 {
			t.Error("unexpected write")
		}
		switch r.URL.Path {
		case "/auth/me":
			_, _ = w.Write([]byte(`{"id":"fixture"}`))
		case "/events/":
			lookups.Add(1)
			if len(r.URL.Query()) != 2 || r.URL.Query().Get("involved_user_id") != "fixture" || r.URL.Query().Get("limit") != "200" {
				t.Error("unexpected lookup fields")
			}
			stamp := time.Unix(1800000000, 0).UTC().Format(time.RFC3339)
			_, _ = w.Write([]byte(`[{"id":"official","title":"Official","starts_at":"` + stamp + `"}]`))
		default:
			t.Error("unexpected destination")
		}
	}))
	t.Cleanup(server.Close)
	local.APIBase = server.URL
	local.AccountToken = func() string { return "fixture" }
	empty := BookingCheck{Nonce: q.Nonce}
	if _, err := svc.CheckBookings(t.Context(), empty, local); err != nil || lookups.Load() != 0 {
		t.Fatal("empty references must not query the account")
	}
	r = report(q)
	if !r.AccountOnly || r.PageConfigured || !r.PageLoaded || r.Slots[0].PageOverrides != 0 || r.Slots[0].PotentialPageOverrides != 4 || r.Slots[0].PotentialConfiguredOverrides != 2 || r.Slots[0].DefaultFiles != 4 || r.Slots[0].ConfiguredFiles != 1 || lookups.Load() != 1 {
		t.Fatal("account-only lookup affected actual naming")
	}
	svc.SetBackgroundCredentials("https://ignored.invalid", "fixture")
	if r = report(q); !r.PageFailed || r.AccountOnly || lookups.Load() != 1 {
		t.Fatal("unexpected Studio host")
	}
	svc.SetBackgroundCredentials(server.URL, "test")
	r = report(q)
	if !r.PageConfigured || !r.PageLoaded || r.PageFailed || r.AccountOnly || r.Slots[0].PotentialPageOverrides != 0 || r.Slots[0].PageOverrides != 4 || r.Slots[0].ConfiguredPageOverrides != 2 || r.Slots[0].DefaultFiles != 0 || lookups.Load() != 2 {
		t.Fatal("official match or single-fetch contract failed")
	}
	server.Close()
	if r = report(q); !r.PageFailed || r.PageLoaded || r.Slots[0].DefaultFiles != 4 {
		t.Fatal("failed lookup did not surface separately")
	}
	feed.Connections(nil)
	if report(q).Slots[0] != (SlotReport{}) {
		t.Fatal("stale peer slot matched")
	}
}

func TestBookingCheckLimits(t *testing.T) {
	for _, raw := range []string{"garbage", strings.Repeat(" ", (512<<10)+1) + reference, `{"version":2,"events":[]}`} {
		if _, err := PrepareBookingCheck(strings.NewReader(raw), time.Now()); err == nil {
			t.Fatal("invalid input")
		}
	}
	if (BookingCheck{}).valid() || (BookingCheck{Nonce: make([]byte, 32), Slots: make([]checkSlot, 257)}).valid() {
		t.Fatal("invalid request")
	}
}
