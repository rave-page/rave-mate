package twitch

import (
	"errors"
	"maps"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/setcue"
)

var (
	ErrMissingVar   = errors.New("twitch: fill in all title variables")
	ErrInvalidTitle = errors.New("twitch: use a non-empty, single-line title without unresolved braces")
	ErrTitleTooLong = errors.New("twitch: stream title exceeds 140 characters")
)

// ValidateTitle renders a fully populated preset under the same constraints as the preview.
func ValidateTitle(p config.TitlePreset) (string, error) {
	for _, key := range TemplateVars(p.Template) {
		if strings.TrimSpace(p.Vars[key]) == "" {
			return "", ErrMissingVar
		}
	}
	title := strings.TrimSpace(ResolveTemplate(p.Template, p.Vars))
	switch {
	case title == "" || !utf8.ValidString(title) || strings.ContainsAny(title, "{}") || strings.IndexFunc(title, unicode.IsControl) >= 0:
		return "", ErrInvalidTitle
	case utf8.RuneCountInString(title) > 140:
		return "", ErrTitleTooLong
	default:
		return title, nil
	}
}

// TitlePreview is a detached editor copy. Auto-filled values never enter the stored preset.
type TitlePreview struct {
	Preset   config.TitlePreset
	Title    string
	Source   string
	Upcoming bool
	Err      error
}

// BookingVar reports whether a variable comes from Setcue.
func BookingVar(key string) bool {
	_, ok := bookingValue(key, setcue.Event{}, "")
	return ok
}

func bookingValue(key string, slot setcue.Event, origin string) (string, bool) {
	start := time.Unix(slot.Start, 0)
	switch key {
	case "event", "booking", "title":
		return slot.Title, true
	case "source":
		return origin, true
	case "status":
		return slot.Status, true
	case "zone":
		return start.Format("MST"), true
	case "date", "date_utc", "time", "time_utc", "start", "start_utc", "end", "end_utc":
		value := start
		if strings.HasPrefix(key, "end") {
			if slot.End == nil {
				return "", true
			}
			value = time.Unix(*slot.End, 0)
		}
		if strings.HasSuffix(key, "_utc") {
			value = value.UTC()
		}
		if strings.HasPrefix(key, "date") {
			return value.Format("2006-01-02"), true
		}
		return value.Format("15:04"), true
	default:
		return "", false
	}
}

// Preview uses the active or next slot, even before sign-in or going live.
func (a *TitleAutomation) Preview(p config.TitlePreset) TitlePreview {
	result, _ := a.resolve(p, time.Now(), true)
	return result
}

// resolve returns the slot start for deduplication (zero for a static preset).
func (a *TitleAutomation) resolve(p config.TitlePreset, now time.Time, preview bool) (TitlePreview, int64) {
	p.Vars = maps.Clone(p.Vars)
	if p.Vars == nil {
		p.Vars = make(map[string]string)
	}
	var slot setcue.Event
	var origin string
	lookup := false
	for _, key := range TemplateVars(p.Template) {
		if !BookingVar(key) {
			continue
		}
		if !lookup && a != nil {
			if preview {
				slot, origin = a.bookings.CurrentOrNext(now)
			} else {
				slot, origin = a.bookings.Match(now, 0)
			}
			lookup = true
		}
		// Old last-used values can name a different booking. Never fall back to them.
		delete(p.Vars, key)
		if origin != "" {
			p.Vars[key], _ = bookingValue(key, slot, origin)
		}
	}
	title, err := ValidateTitle(p)
	return TitlePreview{Preset: p, Title: title, Source: origin, Upcoming: slot.Start > now.Unix(), Err: err}, slot.Start
}
