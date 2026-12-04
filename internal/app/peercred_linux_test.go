//go:build linux

package app

import (
	"net"
	"testing"
)

// TestSameUserPeerLoopback: a real loopback connection from this process is the service's own uid.
func TestSameUserPeerLoopback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err == nil {
			defer func() { _ = c.Close() }()
			buf := make([]byte, 1)
			_, _ = c.Read(buf)
		}
	}()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := sameUserPeer(conn); err != nil {
		t.Fatalf("same-uid loopback peer refused: %v", err)
	}
}
