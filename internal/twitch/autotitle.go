package twitch

import (
	"context"
	"maps"
	"sync"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/setcue"
	"rave.page/mate/internal/store"
)

// TitleAutomation consumes only local Twitch viewer polls. No extra API polling or timers.
type TitleAutomation struct {
	bookings *setcue.Source
	store    *store.Store
	wake     chan struct{} // one pending signal, latest poll wins

	mu       sync.Mutex
	account  string
	preset   config.TitlePreset
	view     ViewerInfo
	status   string
	revision uint64

	// Run serializes all writes. A peer lease gap or restart must not undo manual edits.
	last       titleKey
	failed     titleKey
	priorTitle string
	retryAt    time.Time
}

type titleKey struct {
	Stream string
	Start  int64
}

// NewTitleAutomation restores a single local stream/slot checkpoint, without title text.
func NewTitleAutomation(bookings *setcue.Source, st *store.Store) *TitleAutomation {
	a := &TitleAutomation{bookings: bookings, store: st, wake: make(chan struct{}, 1)}
	if _, err := st.GetJSON(store.BucketTwitch, "title", &a.last); err != nil {
		a.last = titleKey{}
	}
	return a
}

// Configure snapshots a selection on the config owner's thread. Require a new live poll after edits.
func (a *TitleAutomation) Configure(f config.TwitchFeature) {
	if a == nil {
		return
	}
	var p config.TitlePreset
	if i := f.AutoTitleIndex(); f.Enabled && i >= 0 {
		p = f.Presets[i]
		p.Vars = maps.Clone(p.Vars)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.preset.ID == p.ID && a.preset.Template == p.Template && a.preset.GameName == p.GameName &&
		a.account == f.AutoTitleBroadcaster && maps.Equal(a.preset.Vars, p.Vars) {
		return // unrelated edits must not release an active stream's claim
	}
	a.preset = p
	a.account = f.AutoTitleBroadcaster
	a.status = ""
	if p.ID != "" {
		a.status = "waiting"
	}
	a.signal(ViewerInfo{Broadcaster: a.account}) // wait for a fresh poll before any write
}

// Observe offers a fresh local poll, or the zero value on disconnect.
func (a *TitleAutomation) Observe(view ViewerInfo) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.preset.ID != "" {
		if view.Broadcaster != a.account {
			view = ViewerInfo{}
		}
		a.signal(view)
	}
}

func (a *TitleAutomation) signal(view ViewerInfo) {
	a.view = view
	a.revision++
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// Status reports the latest safe UI state without backend errors or title text.
func (a *TitleAutomation) Status() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

type titleApply func(context.Context, string, config.TitlePreset) error

// Run handles one local poll at a time. Claim returns a wait reason or "" for the elected PC.
func (a *TitleAutomation) Run(ctx context.Context, claim func(string) string, apply titleApply) {
	defer claim("")
	var handled uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.wake:
			a.mu.Lock()
			p, v, rev := a.preset, a.view, a.revision
			a.mu.Unlock()
			if rev == handled {
				continue // another signal arrived between wake and snapshot
			}
			handled = rev
			status := a.step(ctx, time.Now(), p, v, rev, claim, apply)
			a.mu.Lock()
			if a.revision == rev {
				a.status = status
			}
			a.mu.Unlock()
		}
	}
}

func (a *TitleAutomation) step(ctx context.Context, now time.Time, p config.TitlePreset, v ViewerInfo, rev uint64, claim func(string) string, apply titleApply) string {
	if p.ID == "" || !v.Live || v.StreamID == "" || v.Broadcaster == "" {
		claim("")
		if p.ID == "" {
			return ""
		}
		if v.Broadcaster == "" {
			return "local_required"
		}
		return "waiting"
	}
	reason := claim(v.StreamID)
	if reason == "waiting" {
		return reason
	}
	result, start := a.resolve(p, now, false)
	if result.Err != nil {
		if result.Source == "" {
			for _, key := range TemplateVars(p.Template) {
				if BookingVar(key) {
					return "no_booking"
				}
			}
		}
		return "invalid"
	}
	key := titleKey{Stream: v.StreamID, Start: start}
	if a.last.Stream == key.Stream && a.last.Start >= start {
		if reason != "" {
			return reason
		}
		return "applied"
	}
	// Remember delegated slots too. A brief peer outage must not replay the title.
	if reason == "" && (v.Title != result.Title || (p.GameName != "" && v.GameName != p.GameName)) {
		// At most one retry on a subsequent fresh poll, never a repeated overwrite.
		if a.failed == key && (a.retryAt.IsZero() || now.Before(a.retryAt) || v.Title != a.priorTitle) {
			return "failed"
		}
		a.mu.Lock()
		current := rev == a.revision
		a.mu.Unlock()
		if !current || ctx.Err() != nil {
			return "waiting"
		}
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		// Send only the final title and optional category to the local feature child.
		rendered := config.TitlePreset{Template: result.Title, GameName: p.GameName}
		if err := apply(callCtx, v.Broadcaster, rendered); err != nil {
			if a.failed == key {
				a.retryAt = time.Time{}
			} else {
				a.failed, a.retryAt, a.priorTitle = key, now.Add(30*time.Second), v.Title
			}
			return "failed"
		}
	}
	a.last = key
	a.priorTitle = ""
	if err := a.store.PutJSON(store.BucketTwitch, "title", key); err != nil {
		return "failed"
	}
	if reason != "" {
		return reason
	}
	return "applied"
}
