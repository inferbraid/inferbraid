package grpccarrier

// PeerIdentity is the authenticated remote identity for one connection.
// The platform-specific verifier lives in identity_linux.go and
// identity_other.go; other platforms reject UDS mounts explicitly.
type PeerIdentity struct {
	Transport Transport
	UID       uint32
	GID       uint32
	PID       int32
	// TLSPeerSANs are DNS/URI names from the peer certificate when using mTLS.
	TLSPeerSANs []string
}
