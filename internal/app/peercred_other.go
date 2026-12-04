//go:build !linux

package app

import (
	"errors"
	"net"
)

// sameUserPeer: ATTACH is Linux-only; refuse elsewhere.
func sameUserPeer(net.Conn) error { return errors.New("attach is Linux-only") }
