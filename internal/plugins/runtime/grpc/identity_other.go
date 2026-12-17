//go:build !linux

package grpccarrier

import (
	"fmt"
	"net"
)

// verifyUDSPeer is unavailable outside Linux: SO_PEERCRED has no portable
// equivalent. Returning an error makes gRPC dialing fail, so a mount that
// requires peer identity is rejected instead of running unauthenticated.
func verifyUDSPeer(_ net.Conn, _ Endpoint) (PeerIdentity, error) {
	return PeerIdentity{}, fmt.Errorf("grpccarrier: unix socket peer identity verification is not supported on this platform (linux required)")
}
