package setcue

import (
	"errors"
	"io"
	"time"
)

// UpcomingProjection validates an operator-supplied reference in memory only. It
// never populates Source, so a check cannot supply the slots it is testing for.
func UpcomingProjection(r io.Reader, now time.Time) ([]Event, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, errors.New("cannot read reference")
	}
	events := decode(raw)
	if events == nil {
		return nil, errors.New("invalid or oversized Setcue reference")
	}
	upcoming := events[:0]
	for _, e := range events {
		if e.Start > now.Unix() {
			upcoming = append(upcoming, e)
		}
	}
	return upcoming, nil
}
