package app

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"rave.page/mate/internal/api"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/session"
	"rave.page/mate/internal/stream"
)

// nowPlayingTitle builds the auto-live title from the merged master deck ("artist - title"); "" when
// nothing is playing (driver falls back to "Live set").
func nowPlayingTitle(m *session.Merger) string {
	if m == nil {
		return ""
	}
	ov := m.Snapshot().BuildOverlay(time.Now(), session.NowPlayingStaleAfter)
	for _, d := range ov.Decks {
		if d.Deck != ov.Master.Deck {
			continue
		}
		t := strings.TrimSpace(d.Artist)
		if t != "" && strings.TrimSpace(d.Title) != "" {
			t += " - "
		}
		return strings.TrimSpace(t + strings.TrimSpace(d.Title))
	}
	return ""
}

// lateNotify forwards toasts to a frontend bound after the driver starts (nil until then: dropped).
type lateNotify struct {
	mu sync.Mutex
	fn func(title, body string)
}

func (l *lateNotify) set(fn func(title, body string)) {
	l.mu.Lock()
	l.fn = fn
	l.mu.Unlock()
}

func (l *lateNotify) notify(title, body string) {
	l.mu.Lock()
	fn := l.fn
	l.mu.Unlock()
	if fn != nil {
		fn(title, body)
	}
}

// livePublisher is the seam over the stream publisher the auto-live driver reconciles. StreamProxy
// satisfies it; a fake backs the unit test.
type livePublisher interface {
	Start(ctx context.Context, args stream.StartArgs) (stream.Status, error)
	End(ctx context.Context) (stream.Status, error)
}

// autoLiveInputs are the per-tick reconcile inputs (read fresh each sample).
type autoLiveInputs struct {
	signedIn func() bool
	paused   func() bool   // StreamBridge.PauseLiveSignal
	token    func() string // publish auth
	title    func() string // now-playing "artist - title"; "" ⇒ default
}

// Start-failure backoff: base doubles per consecutive failure, capped. Replaces the old retry on
// every 3 s sampler tick (1091 x 401 "Token expired" in 57 min on 2026-12-03).
const (
	autoLiveBackoffBase = 15 * time.Second
	autoLiveBackoffMax  = 5 * time.Minute
)

// autoLiveDriver reconciles the live now-playing broadcast to the OBS-stream signal: publish while a
// stream is live on this machine (signed in + not paused), end when it stops, pause, or sign-out.
// No manual control. Single-caller (driven from watchStreaming's tick) - not goroutine-safe.
type autoLiveDriver struct {
	pub    livePublisher
	log    *logbus.Bus
	notify func() // one-shot "sign in to broadcast" nudge; nil-safe
	// refresh renews the user access token once after a 401 (auth.Manager.RefreshAccess, stale =
	// the rejected token); nil = no refresh.
	refresh func(ctx context.Context, stale string) (string, error)
	// authNotify: ONE "sign in again to go live" toast when refresh cannot recover; nil-safe.
	authNotify func()
	now        func() time.Time // nil => time.Now

	live   bool // a stream we started is (believed) up
	warned bool // sign-in nudge throttle (reset on sign-in)

	// Start-failure state (reset on success, stream stop, or a new token = re-sign-in).
	fails     int
	nextTry   time.Time
	failClass string // last logged class; same class is not re-logged
	failToken string // token in use at the last failure
	authToast bool   // authNotify fired for failToken
}

// tick reconciles one sample. streaming = OBS stream live here; signedIn/paused gate publishing.
// Only acts on a state change (want≠live), so repeated ticks are no-ops. A failed Start stays
// not-live and retries after an exponential backoff; a 401 refreshes the token once first.
func (d *autoLiveDriver) tick(ctx context.Context, streaming, signedIn, paused bool, token, title string) {
	want := streaming && signedIn && !paused
	switch {
	case want && !d.live:
		d.tryStart(ctx, token, title)
	case !want && d.live:
		if _, err := d.pub.End(ctx); err != nil && d.log != nil {
			d.log.Warn("autolive", "auto end failed (reaper cleans up)", map[string]any{"error": err.Error()})
		}
		d.live = false
		if d.log != nil {
			d.log.Info("autolive", "auto end (OBS stream stopped / paused)", nil)
		}
	case !want:
		d.resetFailures(false) // stream stopped: next go-live tries at once
	}
	// Streaming but signed out (and not paused): nudge once until sign-in.
	switch {
	case streaming && !paused && !signedIn && !d.warned:
		d.warned = true
		if d.log != nil {
			d.log.Info("autolive", "OBS streaming but signed out - sign in to broadcast now-playing", nil)
		}
		if d.notify != nil {
			d.notify()
		}
	case signedIn:
		d.warned = false
	}
}

func (d *autoLiveDriver) clock() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func (d *autoLiveDriver) tryStart(ctx context.Context, token, title string) {
	prior := d.fails
	if d.fails > 0 {
		if token != d.failToken {
			d.resetFailures(true) // re-signed in / refreshed elsewhere: try now
		} else if d.clock().Before(d.nextTry) {
			return
		}
	}
	if title == "" {
		title = "Live set"
	}
	start := func(tok string) error {
		_, err := d.pub.Start(ctx, stream.StartArgs{Title: title, UserToken: tok})
		return err
	}
	err := start(token)
	authDead := false
	if err != nil && isUnauthorized(err) {
		authDead = true
		if d.refresh != nil {
			if fresh, rerr := d.refresh(ctx, token); rerr == nil && fresh != "" {
				token = fresh
				err = start(fresh) // exactly one retry with the refreshed token
				authDead = err != nil && isUnauthorized(err)
			} else if rerr != nil {
				err = fmt.Errorf("%w (token refresh: %v)", err, rerr)
			}
		}
	}
	if err != nil {
		d.recordFailure(err, token, authDead)
		return
	}
	if prior > 0 && d.log != nil {
		d.log.Info("autolive", "auto go-live recovered", map[string]any{"failedAttempts": prior})
	}
	d.resetFailures(true)
	d.live = true
	if d.log != nil {
		d.log.Info("autolive", "auto go-live (OBS stream detected)", map[string]any{"title": title})
	}
}

// recordFailure arms the backoff and logs once per failure class (not per attempt).
func (d *autoLiveDriver) recordFailure(err error, token string, authDead bool) {
	d.fails++
	wait := autoLiveBackoffMax
	if d.fails <= 16 {
		if w := autoLiveBackoffBase << (d.fails - 1); w < autoLiveBackoffMax {
			wait = w
		}
	}
	d.nextTry = d.clock().Add(wait)
	if token != d.failToken {
		d.authToast = false // new session failing: it gets its own (single) toast
	}
	d.failToken = token
	class := failureClass(err, authDead)
	if class != d.failClass {
		d.failClass = class
		if d.log != nil {
			d.log.Warn("autolive", "auto go-live failed", map[string]any{"error": err.Error(), "retryIn": wait.String(), "class": class})
		}
	}
	if authDead && !d.authToast {
		d.authToast = true
		if d.authNotify != nil {
			d.authNotify()
		}
	}
}

// resetFailures clears the backoff; rearmToast also re-arms the auth toast (success / new token).
func (d *autoLiveDriver) resetFailures(rearmToast bool) {
	if d.fails == 0 && d.failClass == "" {
		return
	}
	d.fails, d.nextTry, d.failClass = 0, time.Time{}, ""
	if rearmToast {
		d.authToast = false
		d.failToken = ""
	}
}

// failureClass buckets an error for log dedup: auth, http-<code>, or other.
func failureClass(err error, authDead bool) string {
	if authDead {
		return "auth"
	}
	if c := api.StatusCode(err); c != 0 {
		return fmt.Sprintf("http-%d", c)
	}
	if c := ipcStatus(err); c != 0 {
		return fmt.Sprintf("http-%d", c)
	}
	return "other"
}

// isUnauthorized: a 401 either as *api.StatusError (in-proc) or as its text after the stream
// child's IPC hop (featurehost flattens errors to strings: "/streams -> 401: {...}").
func isUnauthorized(err error) bool {
	return api.StatusCode(err) == http.StatusUnauthorized || ipcStatus(err) == http.StatusUnauthorized
}

// ipcStatus parses the "<path> -> <code>:" prefix api.decode writes; 0 when absent.
func ipcStatus(err error) int {
	msg := err.Error()
	i := strings.Index(msg, " -> ")
	if i < 0 {
		return 0
	}
	rest := msg[i+4:]
	j := strings.IndexByte(rest, ':')
	if j != 3 {
		return 0
	}
	c, cerr := strconv.Atoi(rest[:3])
	if cerr != nil {
		return 0
	}
	return c
}
