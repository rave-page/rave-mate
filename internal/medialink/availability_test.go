package medialink

import (
	"context"
	"strings"
	"testing"
	"time"
)

// An unavailable source (capture device unplugged) stays advertised WITH its reason; an offer is
// refused with it (never opened -> no encode child), and the requester records the reason so the
// receive layer can show it (incident 2026-12-03 defect 4: 0 frames forever, no error anywhere).
func TestUnavailableSourceRefusedWithReason(t *testing.T) {
	h := &hub{}
	secrets := fakeSecrets{key: testKey()}
	rmB := New(Options{Self: "B", Bus: &busView{h, "B"}, Secrets: secrets, Ports: []int{0}, AdvertHost: "127.0.0.1"})
	rmA := New(Options{Self: "A", Bus: &busView{h, "A"}, Secrets: secrets, Ports: []int{0}, AdvertHost: "127.0.0.1"})
	rmB.RegisterSource(SourceDesc{ID: "webcam", Name: "Webcam C920", Kind: KindAudio, Codec: CodecPCMS16},
		func(context.Context, Offer) (Source, error) {
			t.Error("unavailable source must never be opened")
			return nil, context.Canceled
		})
	rmA.RegisterSink(SinkDesc{ID: "spk", Kind: KindAudio}, func(context.Context, Answer) (Sink, error) {
		return &collectSink{done: make(chan struct{})}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := rmB.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer rmB.Stop()
	if err := rmA.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer rmA.Stop()
	const why = `capture device not delivering (device "HD Pro Webcam C920" not connected)`
	rmB.SetSourceAvailability("webcam", why)
	waitFor(t, 2*time.Second, func() bool {
		adv, ok := rmA.RemoteAdverts()["B"]
		return ok && len(adv.Sources) == 1 && adv.Sources[0].Unavailable == why
	})
	sess, err := rmA.Offer("B", "webcam", "spk", CodecPCMS16)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { _, ok := rmA.Rejection(sess); return ok })
	if got, _ := rmA.Rejection(sess); !strings.Contains(got, "not connected") {
		t.Fatalf("rejection reason not carried: %q", got)
	}
	if len(rmA.Stats()) != 0 || len(rmB.Stats()) != 0 {
		t.Fatal("no route may come up for an unavailable source")
	}
	// Recovery: available again re-advertises without the reason.
	rmB.SetSourceAvailability("webcam", "")
	waitFor(t, 2*time.Second, func() bool {
		adv := rmA.RemoteAdverts()["B"]
		return len(adv.Sources) == 1 && adv.Sources[0].Unavailable == ""
	})
}

// The rejection memo is bounded (drop-oldest).
func TestRejectionMemoBounded(t *testing.T) {
	rm := &RouteManager{}
	for i := 0; i < rejectedMax+10; i++ {
		rm.noteRejection(string(rune('a'+i%26))+strings.Repeat("x", i), "r")
	}
	if len(rm.rejected) != rejectedMax {
		t.Fatalf("rejections=%d want cap %d", len(rm.rejected), rejectedMax)
	}
}
