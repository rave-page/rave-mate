// Package setcue reads a private booking projection and mirrors it to paired desktops.
package setcue

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxBytes  = 512 << 10
	maxEvents = 256
	maxPeers  = 16
	heartbeat = time.Minute
	expiry    = 3 * heartbeat
)

// Event contains only fields needed to identify a recording.
type Event struct {
	Title  string `json:"title"`
	Start  int64  `json:"start"`
	End    *int64 `json:"end"`
	Status string `json:"status"`
}

type snapshot struct {
	Version int     `json:"version"`
	Events  []Event `json:"events"`
}

type remote struct {
	events []Event
	until  time.Time
}

// Source keeps one latest snapshot (≤512 KiB, 256 slots) per origin.
// Drop new peers beyond 16. Remote slots never enter the outbound snapshot.
type Source struct {
	path  string
	wake  chan struct{}
	mu    sync.RWMutex
	local []Event
	peers map[string]remote
}

// New opens the current user's Setcue feed. A missing file means no local bookings.
func New() *Source {
	s := &Source{wake: make(chan struct{}, 1), peers: make(map[string]remote)}
	if home, err := os.UserHomeDir(); err == nil {
		s.path = filepath.Join(home, ".local", "share", "setcue", "rave-mate.json")
	}
	s.refresh()
	return s
}

func decode(raw []byte) []Event {
	var d snapshot
	if len(raw) > maxBytes || json.Unmarshal(raw, &d) != nil || d.Version != 1 || len(d.Events) > maxEvents {
		return nil
	}
	out := d.Events[:0]
	for _, e := range d.Events {
		e.Title = strings.TrimSpace(e.Title)
		if (e.Status != "accepted" && e.Status != "listed") || e.Title == "" || utf8.RuneCountInString(e.Title) > 120 || strings.IndexFunc(e.Title, unicode.IsControl) >= 0 ||
			e.Start < 946684800 || e.Start >= 4102444800 || e.End != nil && (*e.End <= e.Start || *e.End-e.Start > 86400 || *e.End >= 4102444800) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func read(path string) []Event {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxBytes {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil
	}
	return decode(raw)
}

func (s *Source) refresh() []byte {
	events := read(s.path)
	if len(events) == 0 {
		events = []Event{}
	}
	s.mu.Lock()
	s.local = events
	s.mu.Unlock()
	// Re-encode the allowlisted projection, never forward file bytes.
	raw, err := json.Marshal(snapshot{Version: 1, Events: events})
	if err != nil || len(raw) > maxBytes {
		return nil
	}
	return raw
}

// Run polls the atomic projection off the recorder path and refreshes peer leases.
func (s *Source) Run(ctx context.Context, send func([]byte)) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	var prior []byte
	var next time.Time
	for {
		data := s.refresh()
		if !bytes.Equal(data, prior) || time.Now().After(next) {
			send(data)
			prior = data
			next = time.Now().Add(heartbeat)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.wake:
			next = time.Time{}
		}
	}
}

// Connections drops disconnected peers and coalesces changes into one pending refresh.
func (s *Source) Connections(connected map[string]bool) {
	s.mu.Lock()
	for id := range s.peers {
		if !connected[id] {
			delete(s.peers, id)
		}
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Receive replaces an authenticated peer's lease. An empty snapshot revokes it.
func (s *Source) Receive(id string, payload []byte) {
	events := decode(payload)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, p := range s.peers {
		if key == id || !now.Before(p.until) {
			delete(s.peers, key)
		}
	}
	if len(events) > 0 && len(s.peers) < maxPeers {
		s.peers[id] = remote{events: events, until: now.Add(expiry)}
	}
}

// Match prefers a slot in progress, then local ownership, confirmation and nearest start.
// Unknown ends use the same four-hour window as rename-from-event.
func (s *Source) Match(at time.Time, bufferMinutes int) (Event, string) {
	return s.match(at, bufferMinutes, false)
}

// CurrentOrNext previews the active slot or the earliest future one across all valid leases.
func (s *Source) CurrentOrNext(at time.Time) (Event, string) {
	return s.match(at, 0, true)
}

func (s *Source) match(at time.Time, bufferMinutes int, preview bool) (Event, string) {
	if s == nil {
		return Event{}, ""
	}
	clock := time.Now()
	when := at.UnixMilli()
	padding := int64(max(0, bufferMinutes)) * 60000
	var best Event
	var source string
	var rank int
	var distance int64
	consider := func(events []Event, origin string) {
		for _, e := range events {
			start, end := e.Start*1000, (e.Start+4*3600)*1000
			if e.End != nil {
				end = *e.End * 1000
			}
			if (!preview && when < start-padding) || when > end+padding {
				continue
			}
			score := 0
			if when >= start && when <= end {
				score += 4
			}
			if origin == "local" {
				score += 2
			}
			if e.Status == "accepted" {
				score++
			}
			diff := max(when-start, start-when)
			better := score > rank || score == rank && (diff < distance || diff == distance && e.Title < best.Title)
			if preview && when < start && when < best.Start*1000 && diff != distance {
				better = diff < distance
			}
			if source == "" || better {
				best, source, rank, distance = e, origin, score, diff
			}
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	consider(s.local, "local")
	for _, p := range s.peers {
		if clock.Before(p.until) {
			consider(p.events, "peer")
		}
	}
	return best, source
}

// Title returns a default recorder name for the current slot, or empty.
func (s *Source) Title(at time.Time) string {
	e, _ := s.Match(at, 0)
	return e.Title
}
