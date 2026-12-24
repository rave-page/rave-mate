package app

import (
	"testing"

	"rave.page/mate/internal/eventbus"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/peerfed"
)

func TestTitleClaim(t *testing.T) {
	log := logbus.New(64)
	a, b := eventbus.New(log, "a"), eventbus.New(log, "b")
	aClaim := titleClaim(a, "a", func() []peerfed.Peer { return []peerfed.Peer{{NodeID: "b"}} })
	bClaim := titleClaim(b, "b", func() []peerfed.Peer { return []peerfed.Peer{{NodeID: "a"}} })
	if aClaim("first") != "waiting" || bClaim("first") != "waiting" {
		t.Fatal("no election grace period")
	}
	a.SetTransport(func(raw []byte) { b.Inbound("a", raw) }, nil)
	b.SetTransport(func(raw []byte) { a.Inbound("b", raw) }, nil)
	if aClaim("first") != "" || bClaim("first") != "peer_active" {
		t.Fatal("simultaneous claims must pick one sender")
	}
	aClaim("")
	if bClaim("second") != "waiting" || bClaim("second") != "" {
		t.Fatal("new stream not acquired")
	}
	if aClaim("second") != "peer_active" {
		t.Fatal("late joiner took over another owner's stream")
	}
	if aClaim("third") != "waiting" || aClaim("third") != "" {
		t.Fatal("other stream blocked")
	}
}
