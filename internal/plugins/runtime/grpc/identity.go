package grpccarrier

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// PeerIdentity is the authenticated remote identity for one connection.
type PeerIdentity struct {
	Transport Transport
	UID       uint32
	GID       uint32
	PID       int32
	// TLSPeerSANs are DNS/URI names from the peer certificate when using mTLS.
	TLSPeerSANs []string
}

func verifyUDSPeer(conn net.Conn, endpoint Endpoint) (PeerIdentity, error) {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds peer is not a unix connection")
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds syscall conn: %w", err)
	}
	var (
		cred  *unix.Ucred
		opErr error
	)
	ctrlErr := raw.Control(func(fd uintptr) {
		cred, opErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if ctrlErr != nil {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds peercred control: %w", ctrlErr)
	}
	if opErr != nil {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds peercred: %w", opErr)
	}
	if cred == nil {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds peercred missing")
	}
	if endpoint.ExpectedPeerUID > 0 && cred.Uid != endpoint.ExpectedPeerUID {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds peer uid %d does not match expected %d", cred.Uid, endpoint.ExpectedPeerUID)
	}
	if endpoint.ExpectedPeerGID > 0 && cred.Gid != endpoint.ExpectedPeerGID {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds peer gid %d does not match expected %d", cred.Gid, endpoint.ExpectedPeerGID)
	}
	return PeerIdentity{
		Transport: TransportUDS,
		UID:       cred.Uid,
		GID:       cred.Gid,
		PID:       cred.Pid,
	}, nil
}
