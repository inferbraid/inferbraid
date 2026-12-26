package grpccarrier

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

func dial(ctx context.Context, endpoint Endpoint, tlsCfg TLSConfig, limits Limits, defaults ...grpc.DialOption) (*grpc.ClientConn, PeerIdentity, error) {
	if endpoint.VersionID == "" {
		return nil, PeerIdentity{}, fmt.Errorf("grpccarrier: endpoint versionId is required")
	}
	if endpoint.Address == "" {
		return nil, PeerIdentity{}, fmt.Errorf("grpccarrier: endpoint address is required")
	}
	limits = limits.normalized()

	dialCtx, cancel := context.WithTimeout(ctx, limits.DialTimeout)
	defer cancel()

	opts := []grpc.DialOption{
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(limits.MaxRecvMsgBytes),
			grpc.MaxCallSendMsgSize(limits.MaxSendMsgBytes),
		),
		grpc.WithAuthority(endpoint.VersionID),
	}

	opts = append(defaults, opts...)
	switch endpoint.Transport {
	case TransportUDS, "unix":
		endpoint.Transport = TransportUDS
		var peerMu sync.Mutex
		var peer PeerIdentity
		var peerReady bool
		var connected atomic.Bool
		// Idle teardown would strand an otherwise healthy single-use transport.
		// Real disconnects still require a new, fully verified Prepare.
		if endpoint.singleUse {
			opts = append(opts, grpc.WithIdleTimeout(0))
		}
		opts = append(opts,
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
				if endpoint.singleUse && !connected.CompareAndSwap(false, true) {
					return nil, fmt.Errorf("plugin transport lost, Prepare required")
				}
				var d net.Dialer
				conn, err := d.DialContext(ctx, "unix", addr)
				if err != nil {
					return nil, err
				}
				identity, err := verifyUDSPeer(conn, endpoint)
				if err == nil && endpoint.verify != nil {
					err = endpoint.verify(identity)
				}
				if err != nil {
					_ = conn.Close()
					return nil, err
				}
				peerMu.Lock()
				if !peerReady {
					peer = identity
					peerReady = true
				}
				peerMu.Unlock()
				return conn, nil
			}),
		)
		conn, err := grpc.DialContext(dialCtx, endpoint.Address, opts...) //nolint:staticcheck // DialContext kept for peercred dialer
		if err != nil {
			return nil, PeerIdentity{}, fmt.Errorf("grpccarrier: dial uds %s: %w", endpoint.Address, err)
		}
		peerMu.Lock()
		out := peer
		peerMu.Unlock()
		return conn, out, nil

	case TransportTCP, "":
		endpoint.Transport = TransportTCP
		tlsClient, err := tlsCfg.clientTLS(endpoint.ServerName)
		if err != nil {
			return nil, PeerIdentity{}, err
		}
		opts = append(opts, grpc.WithTransportCredentials(credentials.NewTLS(tlsClient)))
		conn, err := grpc.DialContext(dialCtx, endpoint.Address, opts...) //nolint:staticcheck // DialContext kept for TLS dialer
		if err != nil {
			return nil, PeerIdentity{}, fmt.Errorf("grpccarrier: dial tcp %s: %w", endpoint.Address, err)
		}
		return conn, PeerIdentity{Transport: TransportTCP}, nil

	default:
		return nil, PeerIdentity{}, fmt.Errorf("grpccarrier: unsupported transport %q", endpoint.Transport)
	}
}

func withDeadline(parent context.Context, fallback time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := parent.Deadline(); ok {
		return context.WithCancel(parent)
	}
	if fallback <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, fallback)
}
