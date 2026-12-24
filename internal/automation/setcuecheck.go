package automation

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"time"

	"rave.page/mate/internal/setcue"
)

// BookingCheck is a local comparison, never a data source. One random nonce per
// request avoids stable fingerprints across invocations. These digests check
// equality within the local request only.
type BookingCheck struct {
	Nonce []byte
	Slots []checkSlot
}
type checkSlot struct {
	Start, End      int64
	Event, Filename []byte
}

func (q BookingCheck) digest(s string) []byte {
	d := sha256.Sum256(append(bytes.Clone(q.Nonce), s...))
	return d[:]
}

func (q BookingCheck) eventDigest(e setcue.Event) []byte {
	b, _ := json.Marshal(e) // Event contains only strings and integers.
	return q.digest(string(b))
}

const exampleRecording = "recording.wav"

// PrepareBookingCheck runs only in the CLI. Keep source titles out of the
// control request and keep both the request and all digests out of logs.
func PrepareBookingCheck(r io.Reader, now time.Time) (BookingCheck, error) {
	events, err := setcue.UpcomingProjection(r, now)
	if err != nil {
		return BookingCheck{}, err
	}
	q := BookingCheck{Nonce: make([]byte, 32)}
	if _, err := rand.Read(q.Nonce); err != nil {
		return BookingCheck{}, err
	}
	for _, e := range events {
		end := e.Start + 4*3600
		if e.End != nil {
			end = *e.End
		}
		name := renameTarget(exampleRecording, time.Unix(e.Start, 0), Action{}, slotEvent(e))
		q.Slots = append(q.Slots, checkSlot{Start: e.Start, End: end, Event: q.eventDigest(e), Filename: q.digest(name)})
	}
	return q, nil
}

// BookingReport is deliberately restricted to counts and booleans. Each slot
// is sampled at its start, midpoint, end, and (filenames only) one minute later.
type BookingReport struct {
	PageConfigured, PageLoaded, PageFailed bool
	AccountOnly, RecorderEnabled           bool
	RenameActions, EnabledRenameActions    int
	Slots                                  []SlotReport
}
type SlotReport struct {
	Peer, Local, Exact, RecorderTitles                   int
	DefaultFiles, PageOverrides                          int
	PotentialPageOverrides, PotentialConfiguredOverrides int
	ConfiguredFiles, ConfiguredPageOverrides             int
}

// CheckContext is populated by the local daemon only, never from a caller's request.
type CheckContext struct {
	APIBase         string
	AccountToken    func() string
	RecorderEnabled bool
	RecorderTitle   func(time.Time) string
}

func (q BookingCheck) valid() bool {
	if len(q.Nonce) != 32 || len(q.Slots) > 256 {
		return false
	}
	for _, s := range q.Slots {
		if s.Start < 946684800 || s.End <= s.Start || s.End >= 4102459200 || s.End-s.Start > 86400 || len(s.Event) != 32 || len(s.Filename) != 32 {
			return false
		}
	}
	return true
}

// CheckBookings runs inside the existing daemon. It never writes a file or
// starts an automation. Only the normal, unparameterized rave.page event list
// may be requested, once for the whole batch, using the existing credentials.
func (m *Service) CheckBookings(ctx context.Context, q BookingCheck, local CheckContext) (BookingReport, error) {
	result := BookingReport{Slots: []SlotReport{}, RecorderEnabled: local.RecorderEnabled}
	if m == nil || m.bookings == nil || !q.valid() {
		return result, errors.New("booking check unavailable or invalid")
	}
	var actions []Action
	for _, a := range m.List() {
		for _, act := range a.Actions {
			if act.Type != ActionRename {
				continue
			}
			result.RenameActions++
			if a.Enabled {
				if len(actions) >= 128 {
					return result, errors.New("too many rename actions")
				}
				actions = append(actions, act)
			}
		}
	}
	result.EnabledRenameActions = len(actions)
	var events, potential []rawEvent
	base, token := m.bgCreds()
	result.PageConfigured = base != "" && token != ""
	if len(q.Slots) > 0 && local.APIBase != "" {
		if !result.PageConfigured && local.AccountToken != nil {
			token = local.AccountToken()
			result.AccountOnly = token != ""
		}
		if result.PageConfigured && strings.TrimRight(base, "/") != strings.TrimRight(local.APIBase, "/") {
			// A check must never direct credentials to a Studio-supplied host.
			result.PageFailed = true
		} else if result.PageConfigured || result.AccountOnly {
			list, err := fetchUserEvents(ctx, local.APIBase, token)
			result.PageLoaded = err == nil
			result.PageFailed = err != nil
			if result.PageConfigured {
				events = list
			} else {
				potential = list
			}
		}
	}
	eng := m.engine()
	for _, s := range q.Slots {
		var row SlotReport
		for i, sec := range []int64{s.Start, s.Start + (s.End-s.Start)/2, s.End, s.End + 60} {
			at := time.Unix(sec, 0)
			if i < 3 {
				slot, origin := m.bookings.Match(at, 0)
				if origin == "local" {
					row.Local++
				} else if origin == "peer" {
					row.Peer++
				}
				if origin != "" && bytes.Equal(q.eventDigest(slot), s.Event) {
					row.Exact++
					if local.RecorderTitle != nil && slot.Title != "" && local.RecorderTitle(at) == slot.Title {
						row.RecorderTitles++
					}
				}
			}
			if ok, page := q.checkFile(eng, events, s, at, Action{}); page {
				row.PageOverrides++
			} else if ok {
				row.DefaultFiles++
			}
			if pickMatchingEvent(potential, at.UnixMilli(), defaultBufferMinutes) != nil {
				row.PotentialPageOverrides++
			}
			// Enabled rename actions may select a different slot with a custom buffer.
			// Check the actual template on a typical file mtime one minute after the set.
			if i == 3 {
				for _, act := range actions {
					buffer := act.BufferMinutes
					if buffer == 0 {
						buffer = defaultBufferMinutes
					}
					if pickMatchingEvent(potential, at.UnixMilli(), buffer) != nil {
						row.PotentialConfiguredOverrides++
					}
					if ok, page := q.checkFile(eng, events, s, at, act); page {
						row.ConfiguredPageOverrides++
					} else if ok {
						row.ConfiguredFiles++
					}
				}
			}
		}
		result.Slots = append(result.Slots, row)
	}
	return result, nil
}

func (q BookingCheck) checkFile(eng engine, events []rawEvent, s checkSlot, at time.Time, act Action) (ok, page bool) {
	event, selected := eng.matchWithEvents(events, at.UnixMilli(), act.BufferMinutes)
	if event == nil || event.ID != "" {
		return false, event != nil
	}
	if !bytes.Equal(q.eventDigest(selected), s.Event) {
		return false, false
	}
	name := renameTarget(exampleRecording, at, act, event)
	if act.Template == "" && !bytes.Equal(q.digest(name), s.Filename) {
		return false, false
	}
	slug := slugify(event.Title, "")
	usesTitle := act.Template == "" || strings.Contains(act.Template, "{eventSlug}")
	return usesTitle && slug != "" && len(name) <= 255 && filepath.Base(name) == name && strings.Contains(name, slug), false
}
