package app

import (
	"bufio"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// The ctl channel is TCP on 127.0.0.1 (lockAddr): reachable by EVERY local user, unauthenticated.
// That is the existing trust model for ctl. ATTACH is the one command that makes the service spawn
// a process on behalf of the caller, so it additionally requires the caller's socket to belong to
// the service's own uid - looked up in /proc/net/tcp (kernel-reported socket owner; no client
// cooperation, nothing to forge). See peercred_linux.go.

// procNetUID finds the uid owning the socket whose local end is client and remote end is server in
// a /proc/net/tcp dump (the CLIENT's view of the connection the service accepted). IPv4 only -
// lockAddr is 127.0.0.1; anything else is "not found" (fail closed).
func procNetUID(dump string, client, server *net.TCPAddr) (int, error) {
	want := func(a *net.TCPAddr) (string, error) {
		ip4 := a.IP.To4()
		if ip4 == nil {
			return "", fmt.Errorf("non-IPv4 address %s", a)
		}
		// /proc/net/tcp: address = 32-bit word in host (little-endian) byte order, port big-endian hex.
		return fmt.Sprintf("%02X%02X%02X%02X:%04X", ip4[3], ip4[2], ip4[1], ip4[0], a.Port), nil
	}
	lc, err := want(client)
	if err != nil {
		return -1, err
	}
	rs, err := want(server)
	if err != nil {
		return -1, err
	}
	sc := bufio.NewScanner(strings.NewReader(dump))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		// sl local rem st tx:rx tr:when retrnsmt uid ...
		if len(f) < 8 || f[1] != lc || f[2] != rs {
			continue
		}
		uid, err := strconv.Atoi(f[7])
		if err != nil {
			return -1, fmt.Errorf("uid field %q", f[7])
		}
		return uid, nil
	}
	return -1, fmt.Errorf("socket %s→%s not in /proc/net/tcp", client, server)
}
