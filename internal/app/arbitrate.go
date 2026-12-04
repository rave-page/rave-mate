package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"rave.page/mate/internal/service"
	"rave.page/mate/internal/sysnotify"
)

// Single-instance arbitration: what a second launch does when the slot is held. Pure decision
// (decide) + glue (arbitrate). 2026-12-03 incident (sus): a desktop launch QUIT the headless
// systemd service (clean exit 0 → Restart=on-failure never revived it) and the set ran with no
// sender. See .devnotes/LINUX_SERVICE_TAKEOVER_2026-12-04.md.

// launchKind is how this process was started.
type launchKind int

const (
	launchWindowed launchKind = iota // bare `rave-mate` (desktop launcher, guardian relaunch)
	launchService                    // --service / --headless (systemd, launchd, SCM)
	launchTakeover                   // --takeover: windowed, explicitly displaces a headless service
)

// holderKind is what currently holds the instance slot, per its STATUS reply.
type holderKind int

const (
	holderNone     holderKind = iota // slot freed between acquire and STATUS
	holderService                    // headless --service instance
	holderWindowed                   // tray/window instance
	holderUnknown                    // slot held, STATUS unanswered/unparsed
)

// arbitration is the second launch's action.
type arbitration int

const (
	arbRun      arbitration = iota // re-acquire the (now free) slot and run
	arbShow                        // ask the holder to show its window; exit 0
	arbHint                        // headless holder kept: print ctl/stop hint; exit 0
	arbTakeover                    // QUIT the headless holder, wait for the slot, run
	arbStandby                     // service launch: wait for the slot, then run (never exit/loop)
	arbRefuse                      // unknown holder: forward SHOW, exit non-zero
	arbAttach                      // headless holder opens ITS window on this session (Linux); exit 0
)

// takeoverByDefault: a bare launch displaces a headless service only on Windows, where the SCM
// service runs as SYSTEM with its own config and the GUI exe (-H windowsgui) has no stderr for a
// hint. Linux/macOS services are user-scoped (same config) - displacing them gains nothing.
var takeoverByDefault = runtime.GOOS == "windows"

// classifyHolder maps the holder's STATUS reply (rave-mate <mode> | ...) to a holderKind.
func classifyHolder(status string, err error) holderKind {
	switch {
	case errors.Is(err, errNoDaemon):
		return holderNone
	case err != nil:
		return holderUnknown
	case strings.HasPrefix(status, "rave-mate service"):
		return holderService
	case strings.HasPrefix(status, "rave-mate "):
		return holderWindowed
	}
	return holderUnknown
}

// decide is the arbitration table. Invariants: a windowed holder is never displaced; a service
// holder is displaced only by an explicit takeover (or the Windows default); a service launch
// never exits while the slot is held - it waits, so a supervisor never crash-loops and the
// service resumes the moment the holder exits. canAttach = the service holder reported it can open
// a window itself (STATUS ui token, Linux only): then a bare launch attaches instead of hinting.
func decide(h holderKind, l launchKind, takeoverDefault, canAttach bool) arbitration {
	if h == holderNone {
		return arbRun
	}
	if l == launchService {
		return arbStandby
	}
	switch h {
	case holderService:
		if l == launchTakeover || takeoverDefault {
			return arbTakeover
		}
		if canAttach {
			return arbAttach
		}
		return arbHint
	case holderWindowed:
		return arbShow
	}
	return arbRefuse
}

// arbitrate resolves a held slot for this launch. Returns (inst, true) to run as primary,
// (nil, false, nil) for a clean exit 0, or an error for exit 1.
func arbitrate(parent context.Context, l launchKind) (*instance, bool, error) {
	st, serr := Send("STATUS")
	canAttach, why := false, ""
	if attachSupported {
		canAttach, why = parseUIToken(st)
	}
	switch decide(classifyHolder(st, serr), l, takeoverByDefault, canAttach) {
	case arbRun:
		if inst, ok := acquireWithRetry(2 * time.Second); ok {
			return inst, true, nil
		}
	case arbTakeover:
		_, _ = Send("QUIT")
		if inst, ok := acquireWithRetry(20 * time.Second); ok {
			return inst, true, nil
		}
	case arbStandby:
		return standby(parent, os.Stderr, st)
	case arbShow:
		// Linux webview holder (ui token): a closed window is reopened on THIS launch's session.
		if canAttach {
			if reply, err := requestAttach(os.Getenv); err == nil && reply == "ok" {
				fmt.Fprintln(os.Stderr, "rave-mate: already running - showing its window.")
				return nil, false, nil
			}
		}
		_ = forward(showMsg)
		fmt.Fprintln(os.Stderr, "rave-mate: already running - showing its window.")
		return nil, false, nil
	case arbAttach:
		reply, err := requestAttach(os.Getenv)
		if err == nil && reply == "ok" {
			fmt.Fprintln(os.Stderr, "rave-mate: opened the running service's window.")
			return nil, false, nil
		}
		why = reply
		if err != nil {
			why = err.Error()
		}
		fallthrough
	case arbHint:
		fmt.Fprint(os.Stderr, serviceHint(service.StopHint(), why))
		body := "Left running (no window). Control: rave-mate ctl status. Window instead: rave-mate --takeover"
		if why != "" {
			body = "No window: " + why + ". " + body
		}
		_ = sysnotify.Send("rave-mate runs as a background service", body)
		return nil, false, nil
	}
	_ = forward(showMsg)
	return nil, false, fmt.Errorf("another rave-mate instance is already running")
}

// serviceHint is the stderr message for a bare launch that left a headless service running; why =
// the reason it could not open its own window ("" = none given).
func serviceHint(stop, why string) string {
	var b strings.Builder
	b.WriteString("rave-mate: a headless rave-mate service is already running - left running (no window).\n")
	if why != "" {
		b.WriteString("  no window: " + why + "\n")
	}
	b.WriteString("  status:   rave-mate ctl status\n")
	b.WriteString("  logs:     rave-mate ctl logs -n 200\n")
	b.WriteString("  control:  rave-mate ctl <cmd>   (peers, routes, media-sources, ...)\n")
	if stop != "" {
		b.WriteString("  stop:     " + stop + "\n")
	}
	b.WriteString("  window:   rave-mate --takeover   (stops the service; it does not come back on its own)\n")
	return b.String()
}

// standbyPoll is how often a waiting service retries the slot.
const standbyPoll = 2 * time.Second

// standby blocks a service launch until the slot frees (then runs as primary) or the supervisor
// stops it (SIGTERM / SCM ctx → clean exit 0). Replaces "exit 1": under systemd Restart=on-failure
// that was a restart every RestartSec for as long as the holder lived (462× on 2026-12-03), and
// exit 0 instead would leave the unit dead once a windowed holder quits.
func standby(parent context.Context, w io.Writer, holder string) (*instance, bool, error) {
	ctx, cancel := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if holder == "" {
		holder = "unknown process on the instance port"
	}
	fmt.Fprintf(w, "rave-mate: instance slot held by [%s] - service on standby, starts when it exits.\n", holder)
	t := time.NewTicker(standbyPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, false, nil
		case <-t.C:
			if inst, ok := acquire(); ok {
				fmt.Fprintln(w, "rave-mate: instance slot free - service starting.")
				return inst, true, nil
			}
		}
	}
}
