package app

import (
	"strings"
	"testing"

	"rave.page/mate/internal/config"
)

func TestCutCapFlags(t *testing.T) {
	for _, tc := range []struct {
		in         string
		rest       string
		kbps, fps  capArg
		wantErrSub string
	}{
		{in: "VRC Sender", rest: "VRC Sender"},
		{in: "VRC --kbps 8000", rest: "VRC", kbps: capArg{set: true, v: 8000}},
		{in: "VRC --fps=30 --kbps none", rest: "VRC", kbps: capArg{set: true}, fps: capArg{set: true, v: 30}},
		{in: "my cam --kbps=0", rest: "my cam", kbps: capArg{set: true}},
		{in: "VRC --fps", wantErrSub: "needs a value"},
		{in: "VRC --kbps fast", wantErrSub: "positive number or none"},
		{in: "VRC --kbps -5", wantErrSub: "positive number or none"},
	} {
		rest, k, f, err := cutCapFlags(tc.in)
		if tc.wantErrSub != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Errorf("%q: err %v, want %q", tc.in, err, tc.wantErrSub)
			}
			continue
		}
		if err != nil || rest != tc.rest || k != tc.kbps || f != tc.fps {
			t.Errorf("%q: rest=%q k=%+v f=%+v err=%v", tc.in, rest, k, f, err)
		}
	}
}

func TestResolveRemembered(t *testing.T) {
	list := []config.RememberedReceive{
		{Peer: "aaaa1111", SourceID: "spout:VRCSender1", Name: "VRCSender1"},
		{Peer: "aaaa1111", SourceID: "webcam:cam", Name: "Logitech C920"},
		{Peer: "bbbb2222", SourceID: "spout:VRCSender1", Name: "VRCSender1"},
	}
	r, err := resolveRemembered(list, nil, "aaaa", "c920")
	if err != nil || r.SourceID != "webcam:cam" {
		t.Fatalf("substring: %+v %v", r, err)
	}
	r, err = resolveRemembered(list, nil, "bbbb2222", "vrcsender1")
	if err != nil || r.Peer != "bbbb2222" {
		t.Fatalf("name: %+v %v", r, err)
	}
	if _, err := resolveRemembered(list, nil, "cccc", "x"); err == nil {
		t.Fatal("unknown peer resolved")
	}
	if _, err := resolveRemembered(list, nil, "aaaa", "nope"); err == nil {
		t.Fatal("unknown source resolved")
	}
}

// Route commands accept the peer NAME (locally stored nickname of a trusted remembered peer),
// case-insensitively, besides the full id and an id prefix (`ctl route-ndi sus webcam on` failed).
func TestResolveRoutePeerByName(t *testing.T) {
	list := []config.RememberedReceive{
		{Peer: "8f3a01c2d4e5", SourceID: "webcam:c920", Name: "HD Pro Webcam C920"},
		{Peer: "77aa00bb11cc", SourceID: "spout:VRCSender1", Name: "VRCSender1"},
		{Peer: "77ab99887766", SourceID: "spout:Arena", Name: "Arena"},
	}
	peers := map[string]routePeer{"8f3a01c2d4e5": {Name: "sus", State: "connected"},
		"77aa00bb11cc": {Name: "lil-biatch", State: "connected"}, "77ab99887766": {Name: "lil-biatch-2", State: "paired"}}
	for _, tc := range []struct{ peer, src, want string }{
		{"sus", "webcam", "8f3a01c2d4e5"},
		{"SUS", "webcam", "8f3a01c2d4e5"},            // name, case-insensitive
		{"8F3A01C2D4E5", "webcam", "8f3a01c2d4e5"},   // full id, case-insensitive
		{"8f3a", "webcam", "8f3a01c2d4e5"},           // id prefix
		{"lil-biatch", "vrcsender1", "77aa00bb11cc"}, // exact name beats the "lil-biatch-2" substring
		{"biatch-2", "arena", "77ab99887766"},        // unambiguous name substring
	} {
		r, err := resolveRemembered(list, peers, tc.peer, tc.src)
		if err != nil || r.Peer != tc.want {
			t.Errorf("%q: got %q err %v, want %q", tc.peer, r.Peer, err, tc.want)
		}
	}
	_, err := resolveRemembered(list, peers, "77a", "x") // prefix of two peers, neither owns "x"
	if err == nil || !strings.Contains(err.Error(), "ambiguous") || !strings.Contains(err.Error(), `"lil-biatch" (connected)`) || !strings.Contains(err.Error(), `"lil-biatch-2" (paired)`) {
		t.Fatalf("ambiguous prefix: %v", err)
	}
	if _, err := resolveRemembered(list, peers, "ghost", "x"); err == nil || !strings.Contains(err.Error(), "no received source from a peer matching") {
		t.Fatalf("miss: %v", err)
	}
}

// Identity confusion guard: a token that matches one peer by id prefix and ANOTHER by name is
// ambiguous even when only one of them owns the source; names come only from trusted remembered
// peers (an unpaired remote's advertised name is never in routePeers).
func TestResolveRoutePeerIDPrefixVersusName(t *testing.T) {
	list := []config.RememberedReceive{
		{Peer: "abc123", SourceID: "webcam", Name: "Webcam"},
		{Peer: "zzz999", SourceID: "spout:X", Name: "X"},
	}
	peers := map[string]routePeer{"abc123": {Name: "studio"}, "zzz999": {Name: "ab"}}
	_, err := resolveRemembered(list, peers, "ab", "webcam") // id prefix of abc123, name of zzz999
	if err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("id-prefix vs name must be ambiguous: %v", err)
	}
	if r, err := resolveRemembered(list, peers, "abc123", "webcam"); err != nil || r.Peer != "abc123" {
		t.Fatalf("exact id wins: %+v %v", r, err)
	}
	if _, err := resolveRemembered(list, map[string]routePeer{"abc123": {State: "discovered"}}, "studio", "webcam"); err == nil {
		t.Fatal("a peer without a trusted local name must not resolve by name")
	}
}

// The set-PC case 2026-12-15: `ctl peers` lists "sus" (cze9Zwhb…, connected) and "SUS" (f949Bdt5…,
// paired, stale identity, same IP). Both hold a "webcam" entry, f949's superseded by cze9. The name
// ties case-insensitively; narrowing to non-superseded owners resolves to cze9. A source neither
// holds stays ambiguous with id prefix + name + state listed.
func TestResolveRoutePeerSetPCSusTwins(t *testing.T) {
	const live, stale = "cze9ZwhbT-3MCn00g02_6xvRiGUJUYFhBljPV4hlJiU", "f949Bdt5zxjwBJk88WnlInBntUki9APBNigTQ5e033o"
	list := []config.RememberedReceive{
		{Peer: live, SourceID: "pw:spout2pw.VRChat.VRCSender1", Name: "Spout2PW (VRChat): VRCSender1"},
		{Peer: live, SourceID: "webcam", Name: "Webcam HD Pro Webcam C920"},
		{Peer: stale, SourceID: "spout:VRCSender1", Name: "VRCSender1", SupersededBy: live},
		{Peer: stale, SourceID: "webcam", Name: "Webcam HD Pro Webcam C920", SupersededBy: live},
	}
	peers := map[string]routePeer{live: {Name: "sus", State: "connected"}, stale: {Name: "SUS", State: "paired"}}
	for _, tok := range []string{"sus", "SUS"} {
		r, err := resolveRemembered(list, peers, tok, "webcam")
		if err != nil || r.Peer != live {
			t.Fatalf("route-ndi %s webcam: %+v %v", tok, r, err)
		}
	}
	if r, err := resolveRemembered(list, peers, "f949", "webcam"); err != nil || r.Peer != stale {
		t.Fatalf("stale identity by id prefix: %+v %v", r, err)
	}
	_, err := resolveRemembered(list, peers, "sus", "arena")
	if err == nil || !strings.Contains(err.Error(), `cze9ZwhbT-3M… "sus" (connected)`) || !strings.Contains(err.Error(), `f949Bdt5zxjw… "SUS" (paired)`) {
		t.Fatalf("no owner: %v", err)
	}
}

// RouteCap end to end over the remembering wrapper: persists to config, pushes live to the plane,
// keeps the unspecified axis, refuses an unreceived source and out-of-range values.
func TestRouteCapCtl(t *testing.T) {
	f := &capRecv{}
	rr := newRR(&f.fakeRecv, config.RememberedReceive{Peer: "aaaa1111", SourceID: "spout:VRC", Name: "VRC"})
	rr.ReceiveControl = f // the capping wrapper, not its embedded fake
	c := &appControl{cfg: rr.cfg, mediaRoutes: rr}
	if out := c.RouteCap("aaaa", "VRC --kbps 8000 --fps 30"); !strings.Contains(out, "maxKbps=8000 maxFps=30") {
		t.Fatalf("set: %s", out)
	}
	if k, fp := rr.cfg.Features.MediaLink.SourceCaps("aaaa1111", "spout:VRC"); k != 8000 || fp != 30 {
		t.Fatalf("not persisted: %d/%d", k, fp)
	}
	if f.k != 8000 || f.f != 30 {
		t.Fatalf("not pushed live: %d/%d", f.k, f.f)
	}
	if out := c.RouteCap("aaaa", "VRC --fps none"); !strings.Contains(out, "maxKbps=8000 maxFps=none") {
		t.Fatalf("fps clear must keep kbps: %s", out)
	}
	if out := c.RouteCap("aaaa", "VRC"); out != "caps aaaa1111 spout:VRC: maxKbps=8000 maxFps=none" {
		t.Fatalf("show: %q", out)
	}
	if out := c.RouteCap("aaaa", "VRC --kbps 50"); !strings.HasPrefix(out, "error: caps out of range") {
		t.Fatalf("range: %s", out)
	}
	if out := c.RouteCap("zzzz", "VRC --kbps 8000"); !strings.HasPrefix(out, "error:") {
		t.Fatalf("unknown peer: %s", out)
	}
}

// capRecv is a fakeRecv that also takes live per-source caps.
type capRecv struct {
	fakeRecv
	k, f int
}

func (c *capRecv) SetSourceCaps(_, _ string, k, f int) error { c.k, c.f = k, f; return nil }
