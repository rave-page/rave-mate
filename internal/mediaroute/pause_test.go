package mediaroute

import (
	"context"
	"testing"
	"time"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/medialink"
)

// startOpen starts a receive of peerB/spout:OBS and opens its sink (route up).
func startOpen(t *testing.T, m *Manager, fr *fakeRouter) (string, medialink.Sink) {
	t.Helper()
	sess, err := m.StartReceive("peerB", "spout:OBS")
	if err != nil {
		t.Fatal(err)
	}
	fr.mu.Lock()
	var open medialink.SinkOpen
	for _, o := range fr.sinks {
		open = o
	}
	fr.mu.Unlock()
	s, err := open(context.Background(), medialink.Answer{})
	if err != nil {
		t.Fatal(err)
	}
	return sess, s
}

func pauseManager(sf *sinkFactory, now *time.Time) (*Manager, *fakeRouter) {
	fr := newFakeRouter()
	fr.adverts["peerB"] = advertWith(medialink.SourceDesc{ID: "spout:OBS", Name: "OBS", Kind: medialink.KindVideo,
		Width: 8, Height: 4, FPS: 60}, "hevc_nvenc")
	m := New(Options{Log: logbus.New(16), Router: fr,
		Cfg:      func() config.MediaLinkFeature { return config.MediaLinkFeature{} }, // spawn snapshot knows nothing
		OpenSink: sf.open})
	m.now = func() time.Time { return *now }
	return m, fr
}

// Explicit stop of a remembered receive PAUSES: the destination sender is parked as claimed (survives
// the idle TTL, Resolume stays bound) even though the cfg spawn snapshot does not list it.
func TestPauseReceiveKeepsDestination(t *testing.T) {
	sf := &sinkFactory{}
	now := time.Unix(8_000_000, 0)
	m, _ := pauseManager(sf, &now)
	sess, s := startOpen(t, m, m.router.(*fakeRouter))
	m.PauseReceive(sess)
	_ = s.Close() // route teardown parks
	now = now.Add(3 * parkTTL)
	m.reapParked()
	m.mu.Lock()
	p, parked := m.parked[linkPrefix+"OBS"]
	m.mu.Unlock()
	if !parked || !p.claimed || sf.sinks[0].closed != 0 {
		t.Fatalf("paused destination must stay parked+claimed past the TTL: parked=%v closed=%d", parked, sf.sinks[0].closed)
	}
	// Resume reuses the SAME sender (one Resolume follow).
	_, s2 := startOpen(t, m, m.router.(*fakeRouter))
	if sf.opens != 1 {
		t.Fatalf("resume must reuse the kept sender: opens=%d", sf.opens)
	}
	_ = s2.Close()
}

// Forget = ReleaseDestination: a parked destination is destroyed and never re-claimed this process,
// even though the stale spawn snapshot still lists it.
func TestReleaseDestinationDestroysAndBlocksClaim(t *testing.T) {
	sf := &sinkFactory{shared: true}
	cfg := &config.MediaLinkFeature{RememberedReceives: []config.RememberedReceive{
		{Peer: "dead", SourceID: "spout:VRCSender1", Name: "VRCSender1", W: 64, H: 48, FPS: 60}}}
	allow, now := true, time.Unix(9_000_000, 0)
	m := claimManager(sf, cfg, &allow, &now)
	m.claimRemembered()
	if sf.opens != 1 {
		t.Fatalf("claim: opens=%d", sf.opens)
	}
	m.ReleaseDestination("VRCSender1") // bare name accepted
	if sf.sinks[0].closed != 1 {
		t.Fatalf("released destination must be destroyed: closed=%d", sf.sinks[0].closed)
	}
	now = now.Add(2 * claimRetry)
	m.claimRemembered()
	if sf.opens != 1 {
		t.Fatalf("released destination re-claimed from the stale snapshot: opens=%d", sf.opens)
	}
}

// ReleaseDestination on a LIVE route closes it with destroy semantics (no park).
func TestReleaseDestinationLiveRouteDestroys(t *testing.T) {
	sf := &sinkFactory{}
	now := time.Unix(10_000_000, 0)
	m, fr := pauseManager(sf, &now)
	_, s := startOpen(t, m, fr)
	m.ReleaseDestination(SenderName("OBS"))
	_ = s.Close()
	m.mu.Lock()
	np, nr := len(m.parked), len(m.receives)
	m.mu.Unlock()
	if sf.sinks[0].closed != 1 || np != 0 || nr != 0 {
		t.Fatalf("live release: closed=%d parked=%d receives=%d", sf.sinks[0].closed, np, nr)
	}
}

// A stale remembered receive (superseded identity, or peer unseen > RememberedStaleAfter) gets NO
// destination at start: the 2026-12-03 permanent blank "rave-mate link VRCSender1" in Resolume.
func TestClaimSkipsStaleRemembered(t *testing.T) {
	now := time.Unix(11_000_000, 0)
	cases := []struct {
		name  string
		r     config.RememberedReceive
		claim bool
	}{
		{"legacy untracked", config.RememberedReceive{}, true},
		{"fresh", config.RememberedReceive{LastSeen: now.Add(-time.Hour).Unix()}, true},
		{"unseen 22d", config.RememberedReceive{LastSeen: now.Add(-22 * 24 * time.Hour).Unix()}, false},
		{"superseded", config.RememberedReceive{LastSeen: now.Unix(), SupersededBy: "cze9"}, false},
		{"paused keeps its destination", config.RememberedReceive{Paused: true, LastSeen: now.Unix()}, true},
	}
	for _, c := range cases {
		sf := &sinkFactory{shared: true}
		r := c.r
		r.Peer, r.SourceID, r.Name, r.W, r.H, r.FPS = "f949", "spout:VRCSender1", "VRCSender1", 64, 48, 60
		cfg := &config.MediaLinkFeature{RememberedReceives: []config.RememberedReceive{r}}
		allow, at := true, now
		m := claimManager(sf, cfg, &allow, &at)
		m.claimRemembered()
		if got := sf.opens == 1; got != c.claim {
			t.Errorf("%s: claimed=%v want %v", c.name, got, c.claim)
		}
	}
}

// One remembered source -> one destination: a peer-side rename keeps the pinned sender name, both via
// the remembered Dest (across restarts) and the in-process pin (rename inside one session).
func TestRenamedSourceKeepsDestination(t *testing.T) {
	renamed := medialink.SourceDesc{ID: "pw:spout2pw.VRChat.VRCSender1", Name: "Spout2PW (VRChat): VRCSender1",
		Kind: medialink.KindVideo, Width: 8, Height: 4, FPS: 60}
	// (a) remembered pin from config.
	fr := newFakeRouter()
	fr.adverts["cze9"] = advertWith(renamed, "hevc_vaapi")
	cfg := config.MediaLinkFeature{RememberedReceives: []config.RememberedReceive{
		{Peer: "cze9", SourceID: renamed.ID, Name: renamed.Name, Dest: "VRCSender1"}}}
	m := New(Options{Log: logbus.New(16), Router: fr, Cfg: func() config.MediaLinkFeature { return cfg }, OpenSink: (&sinkFactory{}).open})
	sess, err := m.StartReceive("cze9", renamed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rc := m.Receives(); len(rc) != 1 || rc[0].Sender() != "rave-mate link VRCSender1" || rc[0].Name != renamed.Name {
		t.Fatalf("remembered Dest not honoured: %+v", rc)
	}
	m.StopReceive(sess)
	// (b) in-process pin: first name wins after a rename.
	fr2 := newFakeRouter()
	orig := renamed
	orig.Name = "VRCSender1"
	fr2.adverts["cze9"] = advertWith(orig, "hevc_vaapi")
	m2 := New(Options{Log: logbus.New(16), Router: fr2, Cfg: func() config.MediaLinkFeature { return config.MediaLinkFeature{} }, OpenSink: (&sinkFactory{}).open})
	s1, err := m2.StartReceive("cze9", orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	m2.StopReceive(s1)
	fr2.adverts["cze9"] = advertWith(renamed, "hevc_vaapi")
	if _, err := m2.StartReceive("cze9", orig.ID); err != nil {
		t.Fatal(err)
	}
	if rc := m2.Receives(); len(rc) != 1 || rc[0].Sender() != "rave-mate link VRCSender1" {
		t.Fatalf("rename opened a second destination: %+v", rc)
	}
}
