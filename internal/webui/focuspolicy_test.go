package webui

import (
	"encoding/json"
	"testing"

	"rave.page/mate/internal/logbus"
)

// Background shows never foreground; only user-initiated ones do (2026-12-03 focus steal).
func TestShowModeActivatesOnlyOnUserRequest(t *testing.T) {
	if sw, fg := showMode(false); fg || sw == swShow {
		t.Fatalf("background show = (%d, fg %v); want no activation", sw, fg)
	}
	if sw, fg := showMode(true); !fg || sw != swShow {
		t.Fatalf("user show = (%d, fg %v); want SW_SHOW + foreground", sw, fg)
	}
}

func TestLaunchActivates(t *testing.T) {
	for _, c := range []struct {
		hidden, bg, want bool
	}{
		{false, false, true}, // user double-click
		{false, true, false}, // update / GPU / guardian relaunch
		{true, false, false}, // tray-only start
		{true, true, false},
	} {
		if got := launchActivates(c.hidden, c.bg); got != c.want {
			t.Errorf("launchActivates(hidden=%v, bg=%v) = %v, want %v", c.hidden, c.bg, got, c.want)
		}
	}
}

// The wire default must be "no activate": the Zig child treats an absent field as false.
func TestProcShowWire(t *testing.T) {
	b, _ := json.Marshal(procShow{})
	if string(b) != "{}" {
		t.Fatalf("background show wire = %s, want {}", b)
	}
	b, _ = json.Marshal(procShow{Activate: true})
	if string(b) != `{"activate":true}` {
		t.Fatalf("user show wire = %s", b)
	}
}

// shows drains the direct lane and returns every show frame's wire bytes.
func shows(s *procShell) []string {
	var out []string
	for {
		select {
		case f := <-s.dir:
			if f.ev == procEvShow {
				b, _ := json.Marshal(f.data)
				out = append(out, string(b))
			}
		default:
			return out
		}
	}
}

// procShell end to end: launch show per launch kind; close-to-tray keeps a respawn hidden; a
// user show un-hides + activates.
func TestProcShellShowPolicy(t *testing.T) {
	newS := func(bg bool) *procShell {
		return &procShell{bgLaunch: bg, dir: make(chan procFrame, 16), log: logbus.New(8)}
	}

	s := newS(true)
	s.onChildReady()
	if got := shows(s); len(got) != 0 {
		t.Fatalf("background relaunch sent show %v; want none (child reveals no-activate)", got)
	}
	s = newS(false)
	s.onChildReady()
	if got := shows(s); len(got) != 1 || got[0] != `{"activate":true}` {
		t.Fatalf("user launch shows = %v; want one activating show", got)
	}
	s.onChildReady() // respawn (gen 2)
	if got := shows(s); len(got) != 0 {
		t.Fatalf("child respawn sent show %v; want none", got)
	}

	s.evWin(json.RawMessage(`{"hidden":true}`))
	if ini := s.initParams().(procInit); !ini.StartHidden {
		t.Fatal("respawn after close-to-tray must start hidden")
	}
	s.show(true)
	if ini := s.initParams().(procInit); ini.StartHidden {
		t.Fatal("user show must clear hidden")
	}
	if got := shows(s); len(got) != 1 || got[0] != `{"activate":true}` {
		t.Fatalf("user show = %v", got)
	}
	s.show(false)
	if got := shows(s); len(got) != 1 || got[0] != `{}` {
		t.Fatalf("background show = %v; want {}", got)
	}
}
