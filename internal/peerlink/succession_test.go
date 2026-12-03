package peerlink

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"rave.page/mate/internal/peers"
)

// A re-dial expecting a KNOWN node id that is answered by another identity aborts BEFORE auth: the
// responder never registers a link (incident 2026-12-03: the dead identity's re-dial landed on the new
// identity of the reinstalled box; completing the handshake there replaced its live link).
func TestHandshakeAbortsOnExpectedIDMismatch(t *testing.T) {
	mA, _ := mkPairMgr(t, "A")
	mB, _ := mkPairMgr(t, "B")
	a, b := newPipe()
	errA := make(chan error, 1)
	errB := make(chan error, 1)
	go func() { errA <- mA.runHandshake(a, roleInitiator, "dead", "pipeB", "deadbeefdeadbeef") }()
	go func() { errB <- mB.runHandshake(b, roleResponder, "A", "pipeA", "") }()
	var mm *PeerMismatchError
	select {
	case err := <-errA:
		if !errors.As(err, &mm) || mm.Expected != "deadbeefdeadbeef" || mm.Got != mB.id.NodeID {
			t.Fatalf("initiator: want PeerMismatchError, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("initiator did not abort")
	}
	select {
	case err := <-errB:
		if err == nil {
			t.Fatal("responder completed a handshake the initiator aborted")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("responder did not fail")
	}
	mB.mu.Lock()
	n := len(mB.conns)
	mB.mu.Unlock()
	if n != 0 {
		t.Fatalf("responder registered %d link(s) for an aborted handshake", n)
	}
}

// trustPeer stores a trusted remembered peer.
func trustPeer(t *testing.T, ps *peers.Store, node, addr string) {
	t.Helper()
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	if err := ps.Save(peers.Peer{NodeID: node, IdentityPub: pub, Trusted: true, DialAddress: addr, LastAddress: addr}); err != nil {
		t.Fatal(err)
	}
}

// Succession is recorded only for a TRUSTED claimed id that holds a connected link from the SAME host;
// while it does, the old identity is not re-dialed; when the old id connects again it is cleared.
func TestSuccessionGatesRedial(t *testing.T) {
	m, ps := mkPairMgr(t, "R")
	trustPeer(t, ps, "old", "192.168.120.3:47631")
	trustPeer(t, ps, "new", "192.168.120.3:47631")
	// Untrusted claim / not connected / other host: no succession.
	if m.noteSuccession("old", "stranger", "192.168.120.3:47631") {
		t.Fatal("untrusted claimed id recorded")
	}
	if m.noteSuccession("old", "new", "192.168.120.3:47631") {
		t.Fatal("not-connected successor recorded")
	}
	m.mu.Lock()
	m.conns["new"] = &connState{info: ConnInfo{NodeID: "new", Address: "192.168.120.9", Status: StatusConnected}}
	m.mu.Unlock()
	if m.noteSuccession("old", "new", "192.168.120.3:47631") {
		t.Fatal("successor on another host recorded")
	}
	m.mu.Lock()
	m.conns["new"].info.Address = "192.168.120.3" // inbound link: host only
	m.mu.Unlock()
	if !m.noteSuccession("old", "new", "192.168.120.3:47631") {
		t.Fatal("trusted, connected, same-host successor not recorded")
	}
	if s, ok := m.Successor("old"); !ok || s != "new" {
		t.Fatalf("Successor = %q %v", s, ok)
	}
	m.started = time.Now().Add(-time.Hour)
	m.redialDue(time.Now())
	m.mu.Lock()
	dialing := m.dialing["old"]
	m.mu.Unlock()
	if dialing {
		t.Fatal("superseded identity re-dialed while its successor is connected")
	}
	// Successor drops: re-dial resumes (dual-boot box back on the old OS).
	m.mu.Lock()
	m.conns["new"].info.Status = StatusClosed
	sup := m.supersededLocked("old")
	m.mu.Unlock()
	if sup {
		t.Fatal("superseded while the successor is not connected")
	}
}
