package automation

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// debounceDelay waits for writes to settle before dispatching (file may still be copying). Var so
// tests can shrink it.
var debounceDelay = 2 * time.Second

// maxBusyPaths caps the paths held in busy-retry at once. Past it a busy path is dropped (Warn) and
// left to the next schedule sweep - the sweep applies the same gate.
const maxBusyPaths = 256

// partialSuffixes mark in-progress writes; skip until the final rename lands.
var partialSuffixes = []string{".tmp", ".part", ".crdownload", ".download", ".filepart"}

// Watcher fans fsnotify Create/Write events for watched dirs out to the automations
// watching each dir, debounced per-path. Concurrency-safe.
type Watcher struct {
	log    Logger
	onFile func(automationID, path string)
	fsw    *fsnotify.Watcher

	mu   sync.Mutex
	dirs map[string][]string // watched dir → automation IDs
	// timers: one pending debounce OR busy-retry timer per path, never both (same map entry).
	// Bounded by the distinct paths with events in watched dirs; an entry is removed when its timer
	// fires, and a busy path re-arms at most one timer per busyRetryDelay until it is free, gone, or
	// the watcher stops.
	timers map[string]*time.Timer
	// busy: paths currently in busy-retry (log once per path, cap maxBusyPaths). Cleared on
	// dispatch, vanish, unwatched dir, or Stop.
	busy    map[string]struct{}
	stopped bool
	live    func() (string, bool) // live-session gate; nil = never live

	done chan struct{}
}

// NewWatcher creates the fsnotify watcher + starts the event loop. Caller must Stop.
func NewWatcher(log Logger, onFile func(automationID, path string)) (*Watcher, error) {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	w := &Watcher{
		log:    log,
		onFile: onFile,
		fsw:    fsw,
		dirs:   map[string][]string{},
		timers: map[string]*time.Timer{},
		busy:   map[string]struct{}{},
		done:   make(chan struct{}),
	}
	go w.loop()
	return w, nil
}

// SetLive installs the live-session gate: while it reports live, a settled path is deferred through
// the busy-retry timers (same cap/policy) instead of dispatched.
func (w *Watcher) SetLive(fn func() (string, bool)) {
	w.mu.Lock()
	w.live = fn
	w.mu.Unlock()
}

// Set reconciles the watched dir set to the enabled automations.
func (w *Watcher) Set(automations []Automation) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}

	// build desired dir → IDs from enabled automations with a WatchDir
	desired := map[string][]string{}
	for _, a := range automations {
		if !a.Enabled || a.WatchDir == "" {
			continue
		}
		dir := filepath.Clean(a.WatchDir)
		desired[dir] = append(desired[dir], a.ID)
	}

	// remove dirs no longer wanted
	for dir := range w.dirs {
		if _, ok := desired[dir]; !ok {
			if err := w.fsw.Remove(dir); err != nil {
				w.log.Warn(source, "watch remove failed", map[string]any{"dir": dir, "error": err.Error()})
			} else {
				w.log.Info(source, "watch removed", map[string]any{"dir": dir})
			}
		}
	}

	// add newly wanted dirs
	for dir, ids := range desired {
		if _, ok := w.dirs[dir]; !ok {
			if err := w.fsw.Add(dir); err != nil {
				w.log.Warn(source, "watch add failed", map[string]any{"dir": dir, "error": err.Error()})
				delete(desired, dir) // not actually watched; don't track it
				continue
			}
			w.log.Info(source, "watch added", map[string]any{"dir": dir, "automations": len(ids)})
		}
	}

	w.dirs = desired
}

// Stop closes the fsnotify watcher, stops timers, ends the loop. Idempotent.
func (w *Watcher) Stop() {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return
	}
	w.stopped = true
	for p, t := range w.timers {
		t.Stop()
		delete(w.timers, p)
	}
	clear(w.busy)
	err := w.fsw.Close()
	w.mu.Unlock()

	if err != nil {
		w.log.Warn(source, "watcher close failed", map[string]any{"error": err.Error()})
	}
	<-w.done
}

// loop drains fsnotify channels until the watcher is closed. recover-guarded.
func (w *Watcher) loop() {
	defer close(w.done)
	defer func() {
		if r := recover(); r != nil {
			w.log.Warn(source, "watcher loop panic", map[string]any{"panic": r})
		}
	}()
	for {
		select {
		case ev, ok := <-w.fsw.Events:
			if !ok {
				return
			}
			w.onEvent(ev)
		case err, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
			if err != nil {
				w.log.Warn(source, "watcher error", map[string]any{"error": err.Error()})
			}
		}
	}
}

// onEvent debounces Create/Write events for plausible files.
func (w *Watcher) onEvent(ev fsnotify.Event) {
	if !ev.Op.Has(fsnotify.Create) && !ev.Op.Has(fsnotify.Write) {
		return
	}
	if isPartial(ev.Name) {
		return
	}
	// quick non-file reject (event may race deletion; the debounce re-stats)
	if fi, err := os.Stat(ev.Name); err == nil && fi.IsDir() {
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	path := ev.Name
	if t := w.timers[path]; t != nil {
		t.Reset(debounceDelay)
		return
	}
	w.timers[path] = time.AfterFunc(debounceDelay, func() { w.dispatch(path) })
}

// dispatch fires after a path settles: stat, then fan out to watching automations.
func (w *Watcher) dispatch(path string) {
	defer func() {
		if r := recover(); r != nil {
			w.log.Warn(source, "dispatch panic", map[string]any{"path": path, "panic": r})
		}
	}()

	w.mu.Lock()
	delete(w.timers, path)
	stopped := w.stopped
	ids := append([]string(nil), w.dirs[filepath.Dir(path)]...)
	live := w.live
	w.mu.Unlock()

	if stopped || len(ids) == 0 {
		w.unbusy(path)
		return
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() { // vanished or a directory
		w.unbusy(path)
		return
	}
	// A recording/stream is live: no unattended chain starts - re-check later instead.
	if live != nil {
		if reason, on := live(); on {
			w.retryBusy(path, "session live ("+reason+"), will retry")
			return
		}
	}
	// Still being written (OBS mid-recording): never start a chain on it - re-check later instead.
	if fileBusy(path) {
		w.retryBusy(path, "file busy (still being written), will retry")
		return
	}
	w.unbusy(path)
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	for _, id := range ids {
		w.log.Info(source, "file dispatched", map[string]any{"automation": id, "path": abs})
		w.onFile(id, abs)
	}
}

// retryBusy re-arms path's timer with busyRetryDelay (deferral for a busy file or a live session). A
// fresh fsnotify event that already armed a debounce wins (it dispatches sooner and re-checks
// itself). Logs msg once per path.
func (w *Watcher) retryBusy(path, msg string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	if _, ok := w.timers[path]; ok {
		return
	}
	if _, ok := w.busy[path]; !ok {
		if len(w.busy) >= maxBusyPaths {
			w.log.Warn(source, "file busy, retry cap reached - left to the next sweep", map[string]any{"path": path})
			return
		}
		w.busy[path] = struct{}{}
		w.log.Info(source, msg, map[string]any{
			"path": path, "retryIn": busyRetryDelay.String(),
		})
	}
	w.timers[path] = time.AfterFunc(busyRetryDelay, func() { w.dispatch(path) })
}

func (w *Watcher) unbusy(path string) {
	w.mu.Lock()
	delete(w.busy, path)
	w.mu.Unlock()
}

// isPartial reports whether name is a dotfile or in-progress-write temp file.
func isPartial(name string) bool {
	base := filepath.Base(name)
	if strings.HasPrefix(base, ".") {
		return true
	}
	lower := strings.ToLower(base)
	for _, s := range partialSuffixes {
		if strings.HasSuffix(lower, s) {
			return true
		}
	}
	return false
}
