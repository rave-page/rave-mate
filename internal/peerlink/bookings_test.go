package peerlink

import "testing"

func TestBookingChannelRequiresCurrentEncryptedPair(t *testing.T) {
	for _, tt := range []struct {
		trusted, current bool
		status           Status
		mode             LinkEnc
		want             bool
	}{
		{true, true, StatusConnected, LinkEncrypted, true},
		{true, false, StatusConnected, LinkEncrypted, false},
		{true, true, StatusConnected, LinkAuthYouOff, false},
		{true, true, StatusAwaitSAS, LinkEncrypted, false},
		{false, true, StatusConnected, LinkEncrypted, false},
	} {
		delivered := false
		cs := &connState{res: &Result{PeerNodeID: "node"}, info: ConnInfo{NodeID: "node", Trusted: tt.trusted, Status: tt.status, EncStatus: tt.mode}}
		m := &Manager{conns: map[string]*connState{}, onData: func(_, _ string, _ []byte) { delivered = true }}
		if tt.current {
			m.conns["node"] = cs
		}
		m.dispatchData(cs, map[string]any{"ch": ChanBookings, "data": "sample"})
		if delivered != tt.want {
			t.Fatalf("%+v delivered=%t", tt, delivered)
		}
	}
}
