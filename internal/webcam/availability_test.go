package webcam

import (
	"testing"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/medialink"
)

func TestUnavailableReason(t *testing.T) {
	cases := []struct {
		s    capStats
		want bool
	}{
		{capStats{SrcUp: true}, false},
		{capStats{}, false}, // starting: no error yet
		{capStats{LastErr: `device "HD Pro Webcam C920" not connected`}, true},
		{capStats{SrcUp: true, LastErr: "stale"}, false},
	}
	for i, c := range cases {
		if got := unavailableReason(c.s) != ""; got != c.want {
			t.Errorf("case %d: unavailable=%v want %v", i, got, c.want)
		}
	}
}

type availRouter struct{ reasons []string }

func (r *availRouter) RegisterSource(medialink.SourceDesc, medialink.SourceOpen) {}
func (r *availRouter) UnregisterSource(string)                                   {}
func (r *availRouter) SetSourceAvailability(_, reason string)                    { r.reasons = append(r.reasons, reason) }

// The running camera's availability is pushed to the router on change only (status cadence).
func TestSyncAvailabilityOnChange(t *testing.T) {
	m := New(logbus.New(16), nil, "self", "host", func() config.WebcamFeature { return config.WebcamFeature{} })
	r := &availRouter{}
	m.SetRouter(r)
	st := capStats{SrcUp: true}
	m.running, m.capStat = true, func() capStats { return st }
	m.syncAvailability()
	st = capStats{LastErr: "device not connected"}
	m.syncAvailability()
	m.syncAvailability()
	st = capStats{SrcUp: true}
	m.syncAvailability()
	if len(r.reasons) != 2 || r.reasons[0] == "" || r.reasons[1] != "" {
		t.Fatalf("pushes=%q want [unavailable, available]", r.reasons)
	}
}
