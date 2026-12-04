package mediaroute

import (
	"testing"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/medialink"
)

// rejRouter adds the medialink rejection memo to the fake router.
type rejRouter struct {
	*fakeRouter
	why map[string]string
}

func (r *rejRouter) Rejection(s string) (string, bool) { w, ok := r.why[s]; return w, ok }

// A LIVE route whose frame counter does not move for noSignalAfter reports "no signal" (defect 4:
// published 0 / outFps 0.0 forever looked healthy); progress clears it. A non-live receive carries the
// sender's refusal reason.
func TestNoSignalAndRefusedReported(t *testing.T) {
	fr := newFakeRouter()
	fr.adverts["cze9"] = advertWith(medialink.SourceDesc{ID: "webcam", Name: "Webcam C920", Kind: medialink.KindVideo,
		Width: 1280, Height: 720, FPS: 30}, "h264_vaapi")
	rr := &rejRouter{fakeRouter: fr, why: map[string]string{}}
	now := time.Unix(12_000_000, 0)
	m := New(Options{Log: logbus.New(16), Router: rr, Cfg: func() config.MediaLinkFeature { return config.MediaLinkFeature{} },
		OpenSink: (&sinkFactory{}).open})
	m.now = func() time.Time { return now }
	sess, err := m.StartReceive("cze9", "webcam")
	if err != nil {
		t.Fatal(err)
	}
	// Not live + refused.
	rr.why[sess] = "source unavailable on the sender: capture device not delivering"
	if rc := m.Receives(); len(rc) != 1 || rc[0].Refused == "" || rc[0].NoSignal != "" {
		t.Fatalf("refusal not surfaced: %+v", rc)
	}
	// Live, 0 frames.
	fr.mu.Lock()
	fr.stats = []medialink.RouteStat{{Session: sess, Direction: "recv", Frames: 0}}
	fr.mu.Unlock()
	m.trackSignal(fr.Stats())
	now = now.Add(noSignalAfter - time.Second)
	m.trackSignal(fr.Stats())
	if rc := m.Receives(); rc[0].NoSignal != "" {
		t.Fatalf("no-signal reported before the bound: %+v", rc[0])
	}
	now = now.Add(2 * time.Second)
	m.trackSignal(fr.Stats())
	if rc := m.Receives(); rc[0].NoSignal == "" || rc[0].Refused != "" {
		t.Fatalf("no-signal not reported: %+v", rc[0])
	}
	// Native path counts Published, not Frames: progress there clears it.
	fr.mu.Lock()
	fr.stats[0].NativeRX = &medialink.NativeRXStats{Published: 5}
	fr.mu.Unlock()
	m.trackSignal(fr.Stats())
	if rc := m.Receives(); rc[0].NoSignal != "" {
		t.Fatalf("progress must clear no-signal: %+v", rc[0])
	}
}
