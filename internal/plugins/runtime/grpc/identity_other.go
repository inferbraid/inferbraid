//go:build !linux

package grpccarrier

import (
	"errors"
	"net"
)

var errPeerIdentityUnsupported = errors.New("grpccarrier: unix socket peer identity verification is not supported on this platform (linux required)")

// verifyUDSPeer is unavailable outside Linux: SO_PEERCRED has no portable
// equivalent. Returning an error makes gRPC dialing fail, so a mount that
// requires peer identity is rejected instead of running unauthenticated.
func verifyUDSPeer(_ net.Conn, _ Endpoint) (PeerIdentity, error) {
	return PeerIdentity{}, errPeerIdentityUnsupported
}

func protected(string, bool) error                 { return errPeerIdentityUnsupported }
func (Installation) verifyPeer(PeerIdentity) error { return errPeerIdentityUnsupported }
