package app

import (
	"testing"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/webcam"
)

// Linux reports no UVC props: the stop intent must still persist, saving only on change.
func TestPersistWebcamStopIntentWithoutProps(t *testing.T) {
	var cfg config.Config
	saves := 0
	save := func() { saves++ }
	log := logbus.New(16)
	local := func(stopped bool) []webcam.Instance {
		return []webcam.Instance{
			{Node: "peer", Local: false, Status: webcam.Status{ID: "peer", Stopped: !stopped}},
			{Node: "me", Local: true, Status: webcam.Status{ID: "me", Device: "cam", Stopped: stopped}},
		}
	}

	persistWebcamState(local(true), &cfg, save, log)
	if !cfg.Features.Webcam.Stopped || saves != 1 {
		t.Fatalf("stop: Stopped=%v saves=%d, want true/1", cfg.Features.Webcam.Stopped, saves)
	}
	persistWebcamState(local(true), &cfg, save, log)
	if saves != 1 {
		t.Fatalf("unchanged tick saved (saves=%d)", saves)
	}
	persistWebcamState(local(false), &cfg, save, log)
	if cfg.Features.Webcam.Stopped || saves != 2 {
		t.Fatalf("start: Stopped=%v saves=%d, want false/2", cfg.Features.Webcam.Stopped, saves)
	}
	persistWebcamState(nil, &cfg, save, log) // absent local status: no change
	persistWebcamState([]webcam.Instance{{Local: true}}, &cfg, save, log)
	if saves != 2 {
		t.Fatalf("absent/empty local status saved (saves=%d)", saves)
	}
}
