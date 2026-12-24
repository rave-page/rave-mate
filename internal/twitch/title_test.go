package twitch

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/setcue"
	"rave.page/mate/internal/store"
)

const slots = `{"version":1,"events":[
	{"title":"Orbit","start":1800000000,"end":1800003600,"status":"accepted","booker":"private"},
	{"title":"Cloud","start":1800003600,"status":"listed"}]}`

func titleSource(t *testing.T) *setcue.Source {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	s := setcue.New()
	s.Receive("desktop", []byte(slots))
	return s
}

func TestBookingPreview(t *testing.T) {
	a := NewTitleAutomation(titleSource(t), nil)
	before := time.Unix(1799999999, 0)
	p := config.TitlePreset{
		Template: "{genre} {event} {date_utc} {start_utc}-{end_utc} {status} {source}",
		Vars:     map[string]string{"genre": "House", "event": "old"},
	}
	got, start := a.resolve(p, before, true)
	if got.Err != nil || !got.Upcoming || got.Source != "peer" || start != 1800000000 || got.Title != "House Orbit 2027-01-15 08:00-09:00 accepted peer" {
		t.Fatalf("preview = %+v", got)
	}
	if p.Vars["event"] != "old" || len(p.Vars) != 2 {
		t.Fatal("original preset mutated")
	}
	if got, _ := a.resolve(p, before, false); got.Err != ErrMissingVar || got.Preset.Vars["event"] != "" {
		t.Fatal("future or stale booking used for automatic title")
	}
	if got, _ := a.resolve(p, time.Unix(1800003700, 0), true); got.Err != ErrMissingVar || got.Preset.Vars["event"] != "Cloud" {
		t.Fatal("undefined end must never be invented")
	}
	p.Template = "{title}/{booking} {date} {time} {start}-{end} {zone} {time_utc}"
	at := time.Unix(1800000000, 0)
	got, _ = a.resolve(p, at, true)
	want := "Orbit/Orbit " + at.Format("2006-01-02 15:04 15:04-") + at.Add(time.Hour).Format("15:04 MST") + " 08:00"
	if got.Title != want || got.Upcoming || got.Err != nil || BookingVar("booker") {
		t.Fatalf("got %+v want %q", got, want)
	}
	var noService *TitleAutomation
	if got := noService.Preview(config.TitlePreset{Template: "Live"}); got.Title != "Live" || got.Err != nil {
		t.Fatal(got)
	}
}

func TestValidateTitle(t *testing.T) {
	for _, tc := range []struct {
		template, value string
		want            error
	}{
		{"  ", "", ErrInvalidTitle},
		{"{genre}", "", ErrMissingVar},
		{"{event}", "  ", ErrMissingVar},
		{"bad {", "", ErrInvalidTitle},
		{"a\nb", "", ErrInvalidTitle},
		{"{event}", "{private}", ErrInvalidTitle},
		{strings.Repeat("♫", 141), "", ErrTitleTooLong},
		{strings.Repeat("♫", 140), "", nil},
	} {
		p := config.TitlePreset{Template: tc.template, Vars: map[string]string{"event": tc.value, "private": "secret"}}
		if _, err := ValidateTitle(p); err != tc.want {
			t.Errorf("%q: got %v want %v", tc.template, err, tc.want)
		}
	}
	if got := ResolveTemplate("{event}", map[string]string{"event": "{private}", "private": "secret"}); got != "{private}" {
		t.Fatal("nested substitution")
	}
}

func TestAutomaticBookingTitle(t *testing.T) {
	s := titleSource(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "titles.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	a := NewTitleAutomation(s, st)
	p := config.TitlePreset{ID: "p", Template: "{genre} {event}", GameName: "Music", Vars: map[string]string{"genre": "DJ", "event": "wrong"}}
	view := ViewerInfo{Live: true, StreamID: "one", Broadcaster: "account"}
	var writes []string
	apply := func(ctx context.Context, id string, preset config.TitlePreset) error {
		if _, ok := ctx.Deadline(); !ok || id != "account" || preset.GameName != "Music" || len(preset.Vars) != 0 {
			t.Fatal("missing deadline or leaked private variables")
		}
		writes = append(writes, preset.Template)
		return nil
	}
	claim := func(string) string { return "" }
	check := func(at int64, status string, n int) {
		t.Helper()
		got := a.step(t.Context(), time.Unix(at, 0), p, view, a.revision, claim, apply)
		if got != status || len(writes) != n {
			t.Fatalf("%d: status %s writes %v", at, got, writes)
		}
	}
	view.Live = false
	check(1800000001, "waiting", 0)
	view.Live = true
	check(1799999999, "no_booking", 0)
	check(1800000001, "applied", 1)
	view.Title = "Edited by hand"
	check(1800000002, "applied", 1)
	s.Connections(nil)
	check(1800000003, "no_booking", 1)
	s.Receive("desktop", []byte(slots))
	check(1800000004, "applied", 1)
	a = NewTitleAutomation(s, st)
	check(1800000005, "applied", 1)
	check(1800003601, "applied", 2)
	check(1800003602, "applied", 2)
	view.StreamID = "two"
	check(1800003603, "applied", 3)
	view.StreamID = "three"
	view.Title, view.GameName = "DJ Cloud", "Music"
	check(1800003604, "applied", 3)
	if strings.Join(writes, ",") != "DJ Orbit,DJ Cloud,DJ Cloud" {
		t.Fatal(writes)
	}
	raw, err := st.ListJSON(store.BucketTwitch)
	if err != nil || len(raw) != 1 || strings.Contains(string(raw[0]), "Cloud") {
		t.Fatal("bad checkpoint")
	}
}

func TestAutomaticTitleConsentAndBoundedFailures(t *testing.T) {
	a := NewTitleAutomation(nil, nil)
	f := config.TwitchFeature{Enabled: true, Presets: []config.TitlePreset{{Template: "Live {genre}", Vars: map[string]string{"genre": "Techno"}}}}
	view := ViewerInfo{Live: true, Broadcaster: "user", StreamID: "stream"}
	a.Configure(f)
	a.Observe(view)
	if a.view.Live || a.Status() != "" {
		t.Fatal("opt-in required")
	}
	if !f.SelectAutoTitle(0, "user") {
		t.Fatal("arm")
	}
	a.Configure(f)
	f.Presets[0].Vars["genre"] = "changed"
	other := view
	other.Broadcaster = "different"
	a.Observe(other)
	if a.view.Live {
		t.Fatal("different account")
	}
	a.Observe(view)
	now := time.Now()
	n := 0
	apply := func(_ context.Context, _ string, p config.TitlePreset) error {
		n++
		if p.Template != "Live Techno" {
			t.Error(p.Template)
		}
		return errors.New("offline")
	}
	for i := range 10 {
		got := a.step(t.Context(), now.Add(time.Duration(i)*15*time.Second), a.preset, a.view, a.revision, func(string) string { return "" }, apply)
		if got != "failed" || (i == 1 && n != 1) {
			t.Fatalf("step %d status %s writes %d", i, got, n)
		}
	}
	if n != 2 {
		t.Fatalf("unbounded writes %d", n)
	}
	view.StreamID = "another"
	a.step(t.Context(), now, a.preset, view, a.revision, func(string) string { return "" }, apply)
	view.Title = "Manual edit"
	a.step(t.Context(), now.Add(time.Minute), a.preset, view, a.revision, func(string) string { return "" }, apply)
	if n != 3 {
		t.Fatal("retry overwrote a manual edit")
	}
	f.SelectAutoTitle(-1)
	a.Configure(f)
	a.Observe(view)
	if a.view.Live || a.Status() != "" {
		t.Fatal("still active after disable")
	}
}

func TestTitleWorkerAndHandoff(t *testing.T) {
	a := NewTitleAutomation(nil, nil)
	f := config.TwitchFeature{Enabled: true, Presets: []config.TitlePreset{{Template: "Live"}}}
	f.SelectAutoTitle(0, "user")
	a.Configure(f)
	view := ViewerInfo{Live: true, Broadcaster: "user", StreamID: "stream"}
	apply := func(context.Context, string, config.TitlePreset) error {
		t.Fatal("duplicate send after handoff")
		return nil
	}
	for _, owner := range []string{"peer_active", ""} {
		got := a.step(t.Context(), time.Now(), a.preset, view, a.revision, func(string) string { return owner }, apply)
		if got != "applied" && got != "peer_active" {
			t.Fatal(got)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.Run(ctx, func(string) string { return "" }, func(_ context.Context, b string, p config.TitlePreset) error {
			if b != "user" || p.Template != "Live" {
				t.Error("wrong target")
			}
			cancel()
			return nil
		})
	}()
	view.StreamID = "next"
	a.Observe(view)
	<-done
	if ctx.Err() != context.Canceled || a.Status() != "applied" {
		t.Fatal("worker missed new stream")
	}
}
