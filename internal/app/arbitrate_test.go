package app

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDecide(t *testing.T) {
	cases := []struct {
		holder holderKind
		launch launchKind
		dflt   bool // takeoverByDefault (Windows)
		attach bool // holder reported ui=attach (Linux service that can open its window)
		want   arbitration
	}{
		// Linux/macOS (no default takeover) - the 2026-12-03 sus matrix.
		{holderNone, launchWindowed, false, false, arbRun},
		{holderNone, launchService, false, false, arbRun},
		{holderNone, launchTakeover, false, false, arbRun},
		{holderService, launchWindowed, false, false, arbHint}, // the incident: service must survive a bare launch
		{holderService, launchService, false, false, arbStandby},
		{holderService, launchTakeover, false, false, arbTakeover},
		{holderWindowed, launchWindowed, false, false, arbShow},
		{holderWindowed, launchService, false, false, arbStandby}, // was exit 1 → 462 systemd restarts
		{holderWindowed, launchTakeover, false, false, arbShow},   // never steal from a windowed holder
		{holderUnknown, launchWindowed, false, false, arbRefuse},
		{holderUnknown, launchService, false, false, arbStandby},
		{holderUnknown, launchTakeover, false, false, arbRefuse},
		// Windows keeps the legacy default takeover of the SYSTEM SCM service.
		{holderService, launchWindowed, true, false, arbTakeover},
		{holderService, launchService, true, false, arbStandby},
		{holderWindowed, launchWindowed, true, false, arbShow},
		{holderWindowed, launchService, true, false, arbStandby},
		// Linux attach (2026-12-04): a service that can open its window does so for a bare launch.
		{holderService, launchWindowed, false, true, arbAttach},
		{holderService, launchTakeover, false, true, arbTakeover}, // --takeover unchanged
		{holderService, launchService, false, true, arbStandby},
		{holderWindowed, launchWindowed, false, true, arbShow},
		{holderNone, launchWindowed, false, true, arbRun},
		{holderUnknown, launchWindowed, false, true, arbRefuse},
		{holderService, launchWindowed, true, true, arbTakeover}, // Windows default wins (never reports attach)
	}
	for _, c := range cases {
		if got := decide(c.holder, c.launch, c.dflt, c.attach); got != c.want {
			t.Errorf("decide(holder=%d, launch=%d, default=%v, attach=%v) = %d, want %d", c.holder, c.launch, c.dflt, c.attach, got, c.want)
		}
	}
}

func TestClassifyHolder(t *testing.T) {
	cases := []struct {
		st   string
		err  error
		want holderKind
	}{
		{"rave-mate service | api=x | signed_in=true", nil, holderService},
		{"rave-mate windowed | api=x", nil, holderWindowed},
		{"", errNoDaemon, holderNone},
		{"", errors.New("i/o timeout"), holderUnknown},
		{"HTTP/1.1 400 Bad Request", nil, holderUnknown},
	}
	for _, c := range cases {
		if got := classifyHolder(c.st, c.err); got != c.want {
			t.Errorf("classifyHolder(%q, %v) = %d, want %d", c.st, c.err, got, c.want)
		}
	}
}

func TestLaunchOf(t *testing.T) {
	defer SetTakeover(false)
	SetTakeover(false)
	if launchOf(true) != launchService || launchOf(false) != launchWindowed {
		t.Fatal("plain launches misclassified")
	}
	SetTakeover(true)
	if launchOf(false) != launchTakeover || launchOf(true) != launchService {
		t.Fatal("--takeover: windowed → takeover; --service wins over --takeover")
	}
}

func TestServiceHint(t *testing.T) {
	h := serviceHint("systemctl --user stop rave-mate.service", "")
	for _, want := range []string{"rave-mate ctl status", "systemctl --user stop rave-mate.service", "--takeover"} {
		if !strings.Contains(h, want) {
			t.Errorf("hint missing %q:\n%s", want, h)
		}
	}
	if strings.Contains(serviceHint("", ""), "stop:") {
		t.Error("empty stop hint must drop the stop line")
	}
	if strings.Contains(h, "no window:") {
		t.Error("no reason given - no reason line")
	}
	if w := serviceHint("", "libwebkitgtk-6.0.so.4: cannot open shared object file"); !strings.Contains(w, "no window: libwebkitgtk-6.0.so.4") {
		t.Errorf("hint must carry the attach failure reason: %s", w)
	}
}

// TestStandbyStopsCleanly: a waiting service exits clean (no primary, no error) when its
// supervisor stops it - systemd sees exit 0 on stop, never a failure loop.
func TestStandbyStopsCleanly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var out bytes.Buffer
	done := make(chan struct{})
	var primary bool
	var err error
	go func() {
		_, primary, err = standby(ctx, &out, "rave-mate windowed | api=x")
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("standby ignored ctx cancel")
	}
	if primary || err != nil {
		t.Fatalf("standby on stop: primary=%v err=%v, want false/nil", primary, err)
	}
	if !strings.Contains(out.String(), "standby") {
		t.Fatalf("standby must say so on stderr: %q", out.String())
	}
}
