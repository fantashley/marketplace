//go:build !linux

package main

import (
	"errors"
	"net"
)

// SO_PEERCRED is Linux-only, so the admin socket isn't available elsewhere;
// main refuses to start with ADMIN_SOCKET set.
const peerCredSupported = false

func peerCredUID(net.Conn) (uint32, error) {
	return 0, errors.New("peer credentials are only supported on Linux")
}
