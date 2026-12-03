package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/medialink"
	"rave.page/mate/internal/mediaroute"
	"rave.page/mate/internal/testcard"
)

// fakeRecv is a minimal ReceiveControl for the resume-layer tests.
type fakeRecv struct {
	avail  []mediaroute.RemoteSource
	recvs  []mediaroute.Receive
	starts int
	held   bool             // StartReceive answers a pre-offer VRAM hold
	refuse string           // sender refuses every offer with this reason
	clock  func() time.Time // Since source (nil = time.Now)
	// DestinationControl calls (stop != forget).
	stopped, paused, released []string
}

func (f *fakeRecv) PauseReceive(sess string)         { f.paused = append(f.paused, sess); f.drop(sess) }
func (f *fakeRecv) ReleaseDestination(sender string) { f.released = append(f.released, sender) }
func (f *fakeRecv) drop(sess string) {
	out := f.recvs[:0]
	for _, r := range f.recvs {
		if r.Session != sess {
			out = append(out, r)
		}
	}
	f.recvs = out
}

func (f *fakeRecv) Start(context.Context)                         {}
func (f *fakeRecv) RemoteVideoSources() []mediaroute.RemoteSource { return f.avail }
func (f *fakeRecv) Receives() []mediaroute.Receive                { return f.recvs }
func (f *fakeRecv) StopReceive(sess string)                       { f.stopped = append(f.stopped, sess); f.drop(sess) }
func (f *fakeRecv) FrameShot(string, int, int, int, [4]int) (mediaroute.FrameShot, error) {
	return mediaroute.FrameShot{}, nil
}
func (f *fakeRecv) Testcard(string, int, int, int) (testcard.Report, error) {
	return testcard.Report{}, nil
}
func (f *fakeRecv) StartReceive(peer, src string) (string, error) {
	f.starts++
	if f.held {
		return "", errors.New(`mediaroute: held: "VRC": VRAM budget refuses the receive - no offer sent |hold={"sender":"rave-mate link VRC","since":"2026-11-13T20:00:00Z","freeMB":140,"needMB":226,"requiredMB":290,"policy":"balanced","reason":"insufficient VRAM","nextRetry":"2026-11-13T20:00:02Z"}`)
	}
	// Models an in-flight offer: a receive entry exists immediately (Since now), not yet live/up. A
	// refusing sender (f.refuse) answers at once: the receive carries the reason.
	sess := "sess"
	if f.starts > 1 {
		sess = fmt.Sprintf("sess%d", f.starts)
	}
	since := time.Now()
	if f.clock != nil {
		since = f.clock()
	}
	f.recvs = append(f.recvs, mediaroute.Receive{Session: sess, Peer: peer, SourceID: src, Since: since, Refused: f.refuse})
	return sess, nil
}

func newRR(f *fakeRecv, remembered ...config.RememberedReceive) *rememberingReceives {
	cfg := &config.Config{}
	cfg.Features.MediaLink.RememberedReceives = remembered
	return &rememberingReceives{ReceiveControl: f, log: logbus.New(64), cfg: cfg, save: func() {}}
}

func srcAvail(peer, id string) mediaroute.RemoteSource {
	return mediaroute.RemoteSource{Peer: peer, Desc: medialink.SourceDesc{ID: id, Name: id, Kind: medialink.KindVideo, Width: 1920, Height: 1080}}
}

// A remembered source that is advertised but has NO live route is re-offered immediately (no 30s wait).
func TestReconcileReoffersDeadSourceImmediately(t *testing.T) {
	f := &fakeRecv{avail: []mediaroute.RemoteSource{srcAvail("p1", "cam")}}
	rr := newRR(f, config.RememberedReceive{Peer: "p1", SourceID: "cam"})
	rr.reconcile()
	if f.starts != 1 {
		t.Fatalf("dead source not re-offered immediately: starts=%d want 1", f.starts)
	}
	// Route came up (Active): no further re-offer while live.
	f.recvs[0].Active = true
	rr.reconcile()
	if f.starts != 1 {
		t.Fatalf("re-offered a LIVE route: starts=%d want 1", f.starts)
	}
}

// A route that came up then DIED (EverUp, not Active, not GC'd) is re-offered fast - not counted as
// live (the 33s bug) and not mistaken for an in-flight offer (it already came up once).
func TestReconcileReoffersDeadRouteThatCameUp(t *testing.T) {
	f := &fakeRecv{
		avail: []mediaroute.RemoteSource{srcAvail("p1", "cam")},
		recvs: []mediaroute.Receive{{Session: "old", Peer: "p1", SourceID: "cam",
			Active: false, EverUp: true, Since: time.Now()}}, // died (came up once), still recent
	}
	rr := newRR(f, config.RememberedReceive{Peer: "p1", SourceID: "cam"})
	rr.reconcile()
	if f.starts != 1 {
		t.Fatalf("died route not re-offered: starts=%d want 1", f.starts)
	}
}

// Core start-up race fix: an IN-FLIGHT offer (receive present, not yet live, within the establish
// grace) blocks a SECOND offer - a burst of near-simultaneous triggers yields exactly one route.
func TestReconcileNoSecondOfferWhileInFlight(t *testing.T) {
	f := &fakeRecv{avail: []mediaroute.RemoteSource{srcAvail("p1", "cam")}}
	rr := newRR(f, config.RememberedReceive{Peer: "p1", SourceID: "cam"})
	rr.reconcile() // first trigger: offers (starts=1), leaves an in-flight receive
	if f.starts != 1 {
		t.Fatalf("first trigger did not offer: starts=%d", f.starts)
	}
	for i := 0; i < 5; i++ { // more triggers while still establishing
		rr.reconcile()
	}
	if f.starts != 1 {
		t.Fatalf("in-flight offer did not dedup a second offer: starts=%d want 1 (double-offer race)", f.starts)
	}
	// Once up, still exactly one (no re-offer while live).
	f.recvs[0].Active = true
	rr.reconcile()
	if f.starts != 1 {
		t.Fatalf("re-offered a live route: starts=%d", f.starts)
	}
}

// A remembered source NOT yet advertised is not re-offered and burns no backoff step.
func TestReconcileWaitsForAvailability(t *testing.T) {
	f := &fakeRecv{} // nothing advertised
	rr := newRR(f, config.RememberedReceive{Peer: "p1", SourceID: "cam"})
	rr.reconcile()
	if f.starts != 0 {
		t.Fatalf("re-offered an unavailable source: starts=%d want 0", f.starts)
	}
	b := rr.backoffFor("p1\x00cam")
	if !b.next.IsZero() {
		t.Fatal("unavailable source advanced the backoff (should wait, not back off)")
	}
}

// Backoff doubles from the base and is capped; a stable live route resets it.
func TestReoffBackoffBoundedAndResets(t *testing.T) {
	rr := &rememberingReceives{}
	b := rr.backoffFor("k")
	now := time.Unix(1000, 0)
	var last time.Duration
	for i := 0; i < 12; i++ {
		rr.armBackoff(b, now)
		if b.interval > reoffCap {
			t.Fatalf("backoff interval %v exceeded cap %v", b.interval, reoffCap)
		}
		last = b.interval
	}
	if last != reoffCap {
		t.Fatalf("backoff did not reach the cap: %v want %v", last, reoffCap)
	}
	// A route live < reoffResetStable does not reset; >= does.
	b2 := rr.backoffFor("k2")
	rr.armBackoff(b2, now)
	rr.noteLive(b2, now)                         // liveSince = now
	rr.noteLive(b2, now.Add(reoffResetStable-1)) // not stable long enough
	if b2.interval == reoffBase {
		t.Fatal("backoff reset before the route was stable")
	}
	rr.noteLive(b2, now.Add(reoffResetStable+1)) // stable → reset
	if b2.interval != reoffBase || !b2.next.IsZero() {
		t.Fatalf("stable live route did not reset backoff: interval=%v next=%v", b2.interval, b2.next)
	}
}

// A VRAM-held source (pre-offer refusal) is re-checked on the short fixed cadence, never pushed into
// the exponential backoff (it sent nothing to the source PC), and offers as soon as it is admitted.
func TestReconcileHeldRechecksWithoutBackoff(t *testing.T) {
	f := &fakeRecv{avail: []mediaroute.RemoteSource{srcAvail("p1", "vrc")}, held: true}
	rr := newRR(f, config.RememberedReceive{Peer: "p1", SourceID: "vrc"})
	rr.reconcile()
	b := rr.backoff["p1\x00vrc"]
	if f.starts != 1 || b.interval != reoffBase || time.Until(b.next) > reoffHeldRecheck {
		t.Fatalf("held: starts=%d interval=%v next in %v", f.starts, b.interval, time.Until(b.next))
	}
	if hs := rr.Holds(); len(hs) != 1 || hs[0].FreeMB != 140 || hs[0].RequiredMB != 290 || hs[0].Policy != "balanced" {
		t.Fatalf("hold numbers not surfaced daemon-side: %+v", hs)
	}
	rr.reconcile() // inside the recheck window: no call at all
	if f.starts != 1 {
		t.Fatalf("held recheck hammered: starts=%d", f.starts)
	}
	b.next = time.Time{}
	f.held = false
	rr.reconcile()
	if f.starts != 2 || len(f.recvs) != 1 {
		t.Fatalf("admitted source not offered: starts=%d recvs=%d", f.starts, len(f.recvs))
	}
	if hs := rr.Holds(); len(hs) != 0 {
		t.Fatalf("admitted source must clear its hold: %+v", hs)
	}
}

// A remembered source deep in backoff (peer link was down) is re-offered as soon as its peer link
// comes back up - a link flap must not cost up to reoffCap of black screen.
func TestReconcileResumesOnPeerReconnect(t *testing.T) {
	f := &fakeRecv{avail: []mediaroute.RemoteSource{srcAvail("p1", "vrc")}}
	rr := newRR(f, config.RememberedReceive{Peer: "p1", SourceID: "vrc"})
	up := true
	rr.peerUp = func(string) bool { return up }
	rr.reconcile() // initial offer
	b := rr.backoff["p1\x00vrc"]
	b.next, b.interval = time.Now().Add(time.Hour), reoffCap // deep backoff from repeated failures
	f.recvs = nil                                            // route died with the link
	up = false
	rr.reconcile()
	if f.starts != 1 {
		t.Fatalf("offered while backing off: %d", f.starts)
	}
	up = true // link flap recovered
	rr.reconcile()
	if f.starts != 2 {
		t.Fatalf("not re-offered on peer reconnect: starts=%d", f.starts)
	}
}

// Explicit stop of a remembered receive PAUSES (defect 3, 2026-12-03): entry kept with Paused, route
// paused via PauseReceive (destination kept), never auto-reactivated; resume re-offers at once.
func TestStopPausesNotForgets(t *testing.T) {
	f := &fakeRecv{avail: []mediaroute.RemoteSource{srcAvail("p1", "vrc")}}
	rr := newRR(f, config.RememberedReceive{Peer: "p1", SourceID: "vrc", Name: "Spout2PW (VRChat): VRCSender1"})
	rr.reconcile() // offers
	rr.StopReceive("sess")
	if len(f.paused) != 1 || len(f.stopped) != 0 || len(f.released) != 0 {
		t.Fatalf("stop must pause (keep destination): paused=%v stopped=%v released=%v", f.paused, f.stopped, f.released)
	}
	got, ok := rr.cfg.Features.MediaLink.FindReceive("p1", "vrc")
	if !ok || !got.Paused {
		t.Fatalf("stop must keep the entry paused: %+v ok=%v", got, ok)
	}
	for i := 0; i < 3; i++ {
		rr.reconcile()
	}
	if f.starts != 1 {
		t.Fatalf("paused entry auto-reactivated: starts=%d", f.starts)
	}
	if err := rr.ResumeReceive("p1", "vrc"); err != nil {
		t.Fatal(err)
	}
	rr.reconcile()
	if f.starts != 2 {
		t.Fatalf("resume must re-offer at once: starts=%d", f.starts)
	}
}

// An explicit start of a paused entry resumes it (UI "receive" on a paused source).
func TestExplicitStartResumesPaused(t *testing.T) {
	f := &fakeRecv{avail: []mediaroute.RemoteSource{srcAvail("p1", "vrc")}}
	rr := newRR(f, config.RememberedReceive{Peer: "p1", SourceID: "vrc", Paused: true})
	if _, err := rr.StartReceive("p1", "vrc"); err != nil {
		t.Fatal(err)
	}
	if got, _ := rr.cfg.Features.MediaLink.FindReceive("p1", "vrc"); got.Paused {
		t.Fatal("explicit start must clear Paused")
	}
}

// Forget is the separate explicit action: entry removed, destination released.
func TestForgetReleasesDestination(t *testing.T) {
	f := &fakeRecv{avail: []mediaroute.RemoteSource{srcAvail("p1", "vrc")}}
	rr := newRR(f, config.RememberedReceive{Peer: "p1", SourceID: "vrc", Name: "VRCSender1"})
	if err := rr.ForgetReceive("p1", "vrc"); err != nil {
		t.Fatal(err)
	}
	if _, ok := rr.cfg.Features.MediaLink.FindReceive("p1", "vrc"); ok {
		t.Fatal("forget must remove the entry")
	}
	if len(f.released) != 1 || f.released[0] != "rave-mate link VRCSender1" {
		t.Fatalf("forget must release the destination: %v", f.released)
	}
	if err := rr.ForgetReceive("p1", "vrc"); err == nil {
		t.Fatal("forget of an unknown entry must error")
	}
}

// Identity succession (defects 1+2): an unreachable remembered peer whose address is answered by
// another paired node is marked superseded (persisted) and its destination released ONCE; the entry is
// kept; the old identity returning clears it. lastSeen is stamped while the peer is up.
func TestSupersededReleasesDestinationOnce(t *testing.T) {
	f := &fakeRecv{}
	rr := newRR(f,
		config.RememberedReceive{Peer: "f949", SourceID: "spout:VRCSender1", Name: "VRCSender1", W: 3840, H: 2160},
		config.RememberedReceive{Peer: "cze9", SourceID: "webcam", Name: "Webcam HD Pro Webcam C920"})
	now := time.Unix(2_000_000_000, 0)
	rr.clock = func() time.Time { return now }
	up := map[string]bool{"cze9": true}
	rr.peerUp = func(n string) bool { return up[n] }
	succ := map[string]string{}
	rr.successor = func(n string) (string, bool) { s, ok := succ[n]; return s, ok }

	rr.reconcile()
	ml := &rr.cfg.Features.MediaLink
	if r, _ := ml.FindReceive("cze9", "webcam"); r.LastSeen != now.Unix() {
		t.Fatalf("up peer not stamped: %+v", r)
	}
	if len(f.released) != 0 {
		t.Fatal("released without a successor")
	}
	succ["f949"] = "cze9"
	for i := 0; i < 3; i++ {
		now = now.Add(time.Second)
		rr.reconcile()
	}
	if r, ok := ml.FindReceive("f949", "spout:VRCSender1"); !ok || r.SupersededBy != "cze9" || !r.Stale(now) {
		t.Fatalf("superseded entry: %+v ok=%v", r, ok)
	}
	if len(f.released) != 1 || f.released[0] != "rave-mate link VRCSender1" {
		t.Fatalf("destination must be released exactly once: %v", f.released)
	}
	// The old identity returns (dual boot): superseded cleared, entry intact.
	up["f949"] = true
	rr.reconcile()
	if r, _ := ml.FindReceive("f949", "spout:VRCSender1"); r.SupersededBy != "" {
		t.Fatalf("returning peer must clear SupersededBy: %+v", r)
	}
}

// One clear state per remembered entry (defect 5), table-driven.
func TestReceiveStateTable(t *testing.T) {
	now := time.Now()
	avail := func(unavail string) []mediaroute.RemoteSource {
		s := srcAvail("p1", "cam")
		s.Desc.Unavailable = unavail
		return []mediaroute.RemoteSource{s}
	}
	cases := []struct {
		name   string
		entry  config.RememberedReceive
		up     bool
		avail  []mediaroute.RemoteSource
		recvs  []mediaroute.Receive
		state  string
		offers int
	}{
		{"paused", config.RememberedReceive{Paused: true}, true, avail(""), nil, StatePaused, 0},
		{"superseded", config.RememberedReceive{SupersededBy: "cze9"}, false, nil, nil, StateSuperseded, 0},
		{"peer down", config.RememberedReceive{}, false, nil, nil, StateWaitingPeer, 0},
		{"peer up, no source", config.RememberedReceive{}, true, nil, nil, StateNoSource, 0},
		{"source unavailable", config.RememberedReceive{}, true, avail("capture device not delivering"), nil, StateUnavailable, 0},
		{"offer", config.RememberedReceive{}, true, avail(""), nil, StateOffering, 1},
		{"live", config.RememberedReceive{}, true, avail(""), []mediaroute.Receive{{Session: "s", Peer: "p1", SourceID: "cam", Active: true, EverUp: true, Since: now}}, StateLive, 0},
		{"no signal", config.RememberedReceive{}, true, avail(""), []mediaroute.Receive{{Session: "s", Peer: "p1", SourceID: "cam", Active: true, EverUp: true, Since: now, NoSignal: "0 frames for 12s"}}, StateNoSignal, 0},
	}
	for _, c := range cases {
		f := &fakeRecv{avail: c.avail, recvs: c.recvs}
		e := c.entry
		e.Peer, e.SourceID, e.Name = "p1", "cam", "cam"
		rr := newRR(f, e)
		up := c.up
		rr.peerUp = func(string) bool { return up }
		rr.clock = func() time.Time { return now }
		rr.reconcile()
		st := rr.ReceiveStates()
		if len(st) != 1 || st[0].State != c.state || f.starts != c.offers {
			t.Errorf("%s: states=%+v starts=%d want %q/%d", c.name, st, f.starts, c.state, c.offers)
		}
	}
}

// A sender that refuses every offer is retried on a growing, capped backoff - not every 9 s forever
// (incident 2026-12-03: "receive offered" + "auto-reactivated" every 9 s with no route up).
func TestRefusedOffersBackOffBounded(t *testing.T) {
	now := time.Now()
	f := &fakeRecv{avail: []mediaroute.RemoteSource{srcAvail("p1", "cam")}, refuse: "video encoders not ready on the sender",
		clock: func() time.Time { return now }}
	rr := newRR(f, config.RememberedReceive{Peer: "p1", SourceID: "cam", Name: "cam"})
	rr.clock = func() time.Time { return now }
	var at []time.Duration
	start := now
	for i := 0; i < 300; i++ { // 5 min of 1 s ticks
		before := f.starts
		rr.reconcile()
		if f.starts != before {
			at = append(at, now.Sub(start))
		}
		now = now.Add(time.Second)
	}
	if len(at) > 9 {
		t.Fatalf("refused source offered %d times in 5 min (want bounded backoff): %v", len(at), at)
	}
	last := at[len(at)-1] - at[len(at)-2]
	if last < reoffRefusedCap || last > reoffRefusedCap+2*time.Second {
		t.Fatalf("backoff not at its cap: last gap %v (offers at %v)", last, at)
	}
	if st := rr.ReceiveStates(); st[0].State != StateRefused || st[0].Reason == "" || st[0].NextTry.IsZero() {
		t.Fatalf("state: %+v", st)
	}
}

// A flapping peer link resets the backoff at most once per reoffFlapGuard.
func TestReconnectResetFlapGuard(t *testing.T) {
	now := time.Now()
	f := &fakeRecv{}
	rr := newRR(f, config.RememberedReceive{Peer: "p1", SourceID: "cam"})
	rr.clock = func() time.Time { return now }
	up := true
	rr.peerUp = func(string) bool { return up }
	rr.reconcile()
	b := rr.backoffFor("p1\x00cam")
	flap := func() {
		b.next, b.interval = now.Add(time.Hour), reoffCap
		up = false
		rr.reconcile()
		now = now.Add(time.Second)
		up = true
		rr.reconcile()
		now = now.Add(time.Second)
	}
	flap()
	if b.interval != reoffBase {
		t.Fatal("first reconnect must reset")
	}
	flap()
	if b.interval == reoffBase {
		t.Fatal("second reconnect inside the flap guard must not reset")
	}
}

func TestFormatReceiveStates(t *testing.T) {
	now := time.Unix(2_000_000_000, 0)
	out := formatReceiveStates([]ReceiveState{
		{Peer: "f949abcdef", SourceID: "spout:VRCSender1", Sender: "rave-mate link VRCSender1", State: StateSuperseded, Reason: "address now answered by paired node cze9", Since: now},
		{Peer: "cze9abcdef", SourceID: "webcam", Sender: "rave-mate link Webcam", State: StateRefused, Reason: "source unavailable on the sender: x", Since: now, NextTry: now.Add(20 * time.Second)},
	}, now)
	for _, want := range []string{"remembered receives:", "superseded: address now answered", "route-forget removes", "offer refused: source unavailable", "next try in 20s"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
