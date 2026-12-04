//go:build linux

package app

import (
	"fmt"
	"net"
	"os"
)

// sameUserPeer reports the ctl peer is a process of this service's uid (procNetUID).
func sameUserPeer(conn net.Conn) error {
	client, ok1 := conn.RemoteAddr().(*net.TCPAddr)
	server, ok2 := conn.LocalAddr().(*net.TCPAddr)
	if !ok1 || !ok2 {
		return fmt.Errorf("not a TCP peer")
	}
	dump, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		return err
	}
	uid, err := procNetUID(string(dump), client, server)
	if err != nil {
		return err
	}
	if uid != os.Getuid() {
		return fmt.Errorf("caller uid %d is not the service uid %d", uid, os.Getuid())
	}
	return nil
}
