//go:build linux

package tray

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"rave.page/mate/internal/sysexec"
)

// Linux tray: the Zig tray host (`rave-shell --tray <icon>`, lintray.zig) owns the D-Bus
// StatusNotifierItem + menu; this side owns the menu MODEL and every action. Protocol: one JSON
// line per menu to the host's stdin; `activate` / `click <id>` / `about` / `registered` /
// `error <why>` lines back. The host needs only the session bus (no display), so it lives for the
// whole service, window or not. A dead host is respawned with capped backoff; a box with no tray
// host (no StatusNotifierWatcher) just never shows the icon.

const (
	iconSize     = 64
	pollInterval = 3 * time.Second  // model re-push when state changed behind the menu's back
	backoffMin   = 2 * time.Second  // host respawn backoff, doubled up to backoffMax
	backoffMax   = 60 * time.Second //
	hostLineMax  = 512              // one host stdout line; longer = not ours
)

type linuxTray struct {
	opt Options

	mu      sync.Mutex
	tip     string         // tooltip override ("" = opt.Tooltip)
	stdin   io.WriteCloser // live host's stdin; nil between hosts
	cmd     *exec.Cmd
	actions map[int]func() // ids of the LAST pushed model
	last    string         // last pushed line (dedup)
	stopped bool
	stopCh  chan struct{}
}

var (
	curMu sync.Mutex
	cur   *linuxTray
)

// Start launches the tray host and keeps it running until stop. No HostExe = no tray (no-op).
func Start(opt Options) (stop func(), err error) {
	if opt.HostExe == "" {
		return func() {}, nil
	}
	if _, err := os.Stat(opt.HostExe); err != nil {
		return func() {}, err
	}
	t := &linuxTray{opt: opt, stopCh: make(chan struct{})}
	curMu.Lock()
	cur = t
	curMu.Unlock()
	go t.supervise()
	return t.stop, nil
}

// SetTooltip overrides the tray tooltip ("" restores the default).
func SetTooltip(tip string) {
	curMu.Lock()
	t := cur
	curMu.Unlock()
	if t == nil {
		return
	}
	t.mu.Lock()
	t.tip = tip
	t.mu.Unlock()
	t.push()
}

func (t *linuxTray) stop() {
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		return
	}
	t.stopped = true
	close(t.stopCh)
	cmd := t.cmd
	t.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	curMu.Lock()
	if cur == t {
		cur = nil
	}
	curMu.Unlock()
}

func (t *linuxTray) isStopped() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stopped
}

// supervise runs one host after another until stop.
func (t *linuxTray) supervise() {
	backoff := backoffMin
	icon := t.writeIcon()
	for !t.isStopped() {
		started := time.Now()
		t.runHost(icon)
		if time.Since(started) > backoffMax {
			backoff = backoffMin
		}
		select {
		case <-t.stopCh:
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, backoffMax)
	}
}

// writeIcon stages the icon file for the host ("" = none: the host falls back to the theme name).
func (t *linuxTray) writeIcon() string {
	px := iconARGB(t.opt.IconPNG, iconSize)
	if px == nil {
		return ""
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	dir := filepath.Join(base, "rave-mate")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	p := filepath.Join(dir, "tray-icon.argb")
	if err := os.WriteFile(p, px, 0o644); err != nil {
		return ""
	}
	return p
}

// runHost runs one host process to its end.
func (t *linuxTray) runHost(icon string) {
	args := []string{"--tray"}
	if icon != "" {
		args = append(args, icon)
	}
	cmd := exec.Command(t.opt.HostExe, args...)
	sysexec.Hide(cmd) // own group + dies with the daemon (stdin EOF covers the rest)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		return
	}
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return
	}
	t.cmd, t.stdin, t.last = cmd, stdin, ""
	t.mu.Unlock()
	t.push()

	done := make(chan struct{})
	go func() { // slow poll: state changed outside the menu (window toggle, peer command, config)
		tk := time.NewTicker(pollInterval)
		defer tk.Stop()
		for {
			select {
			case <-done:
				return
			case <-tk.C:
				t.push()
			}
		}
	}()
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, hostLineMax), hostLineMax)
	for sc.Scan() {
		t.onLine(strings.TrimSpace(sc.Text()))
	}
	close(done)
	t.mu.Lock()
	t.cmd, t.stdin = nil, nil
	t.mu.Unlock()
	_ = stdin.Close()
	_ = cmd.Wait()
}

// onLine handles one host event. Callbacks run off this reader.
func (t *linuxTray) onLine(line string) {
	switch {
	case line == "activate":
		if t.opt.OnShow != nil {
			go t.opt.OnShow()
		}
	case line == "about":
		t.push()
	case strings.HasPrefix(line, "click "):
		id, err := strconv.Atoi(strings.TrimPrefix(line, "click "))
		if err != nil {
			return
		}
		t.mu.Lock()
		fn := t.actions[id]
		t.mu.Unlock()
		if fn != nil {
			go func() {
				fn()
				t.push() // the click usually changed what the menu shows
			}()
		}
	}
}

// push sends the current menu to the host when it differs from the last one sent.
func (t *linuxTray) push() {
	nodes, actions := build(t.opt) // outside the lock: Items() may block briefly
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stdin == nil {
		return
	}
	line, err := encodeModel(or(t.tip, t.opt.Tooltip), nodes)
	if err != nil {
		return
	}
	// ids are positional, so the map always follows the model; an unchanged line still takes the
	// fresh closures (they may capture state the labels do not show)
	t.actions = actions
	if line == t.last {
		return
	}
	if _, err := io.WriteString(t.stdin, line+"\n"); err == nil {
		t.last = line
	}
}

// encodeModel renders the host's menu line.
func encodeModel(tip string, nodes []node) (string, error) {
	if nodes == nil {
		nodes = []node{}
	}
	raw, err := json.Marshal(struct {
		Tip   string `json:"tip"`
		Items []node `json:"items"`
	}{tip, nodes})
	if err != nil {
		return "", err
	}
	if len(raw) > 60<<10 { // host line cap 64 KiB
		return "", errors.New("tray menu too large")
	}
	return string(raw), nil
}
