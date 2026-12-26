package grpccarrier

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"time"
)

// Transport selects how the host reaches an external plugin process.
type Transport string

const (
	TransportTCP Transport = "tcp"
	TransportUDS Transport = "uds"
)

// Endpoint pins one immutable plugin version to one dial target.
// A newer version must use a distinct VersionID (and typically a distinct
// address). Cleanup calls for leases created by this endpoint always address
// this VersionID so a replacement cannot finish old-version cleanup.
type Endpoint struct {
	singleUse bool
	verify    func(PeerIdentity) error
	Transport Transport `json:"transport"`
	Address   string    `json:"address"`
	// VersionID is the immutable plugin name@version this dialer is bound to.
	VersionID string `json:"versionId"`
	// ExpectedPeerUID, when >0, requires the UDS peer credential UID to match.
	ExpectedPeerUID uint32 `json:"expectedPeerUid,omitempty"`
	// ExpectedPeerGID, when >0, requires the UDS peer credential GID to match.
	ExpectedPeerGID uint32 `json:"expectedPeerGid,omitempty"`
	// ServerName overrides TLS ServerName for mTLS verification.
	ServerName string `json:"serverName,omitempty"`
}

// Limits bound every external call independently of host mount limits.
type Limits struct {
	MaxRecvMsgBytes int           `json:"maxRecvMsgBytes"`
	MaxSendMsgBytes int           `json:"maxSendMsgBytes"`
	MaxConcurrency  int           `json:"maxConcurrency"`
	DialTimeout     time.Duration `json:"dialTimeout"`
	DefaultDeadline time.Duration `json:"defaultDeadline"`
}

func (l Limits) normalized() Limits {
	if l.MaxRecvMsgBytes <= 0 {
		l.MaxRecvMsgBytes = 4 << 20
	}
	if l.MaxSendMsgBytes <= 0 {
		l.MaxSendMsgBytes = 4 << 20
	}
	if l.MaxConcurrency <= 0 {
		l.MaxConcurrency = 32
	}
	if l.DialTimeout <= 0 {
		l.DialTimeout = 5 * time.Second
	}
	if l.DefaultDeadline <= 0 {
		l.DefaultDeadline = 2 * time.Second
	}
	return l
}

// TLSConfig holds PEM material for TCP mTLS. Empty ClientCert disables client auth.
type TLSConfig struct {
	CACertPEM     []byte `json:"caCertPem,omitempty"`
	ClientCertPEM []byte `json:"clientCertPem,omitempty"`
	ClientKeyPEM  []byte `json:"clientKeyPem,omitempty"`
	ServerName    string `json:"serverName,omitempty"`
	// InsecureSkipVerify is for local fixtures only.
	InsecureSkipVerify bool `json:"insecureSkipVerify,omitempty"`
}

func (t TLSConfig) clientTLS(serverName string) (*tls.Config, error) {
	if len(t.CACertPEM) == 0 && len(t.ClientCertPEM) == 0 && !t.InsecureSkipVerify {
		return nil, fmt.Errorf("grpccarrier: TCP transport requires mTLS material or explicit insecure fixture mode")
	}
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: t.InsecureSkipVerify, //nolint:gosec // fixture-only escape hatch
	}
	if serverName != "" {
		cfg.ServerName = serverName
	} else if t.ServerName != "" {
		cfg.ServerName = t.ServerName
	}
	if len(t.CACertPEM) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(t.CACertPEM) {
			return nil, fmt.Errorf("grpccarrier: invalid CA certificate PEM")
		}
		cfg.RootCAs = pool
	}
	if len(t.ClientCertPEM) > 0 {
		cert, err := tls.X509KeyPair(t.ClientCertPEM, t.ClientKeyPEM)
		if err != nil {
			return nil, fmt.Errorf("grpccarrier: client certificate: %w", err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}

// FactoryConfig warms one external plugin version.
type FactoryConfig struct {
	Manifest pluginManifest `json:"manifest"`
	Endpoint Endpoint       `json:"endpoint"`
	TLS      TLSConfig      `json:"tls"`
	Limits   Limits         `json:"limits"`
	// HostCapabilities are checked against requiredCapabilities during warmup.
	HostCapabilities map[string]string `json:"hostCapabilities,omitempty"`
	// ReadOnlyPermissions restricts Shadow/Explain external trials.
	ReadOnlyPermissions []string `json:"readOnlyPermissions,omitempty"`
}

// pluginManifest is the JSON shape embedded in carrier config.
type pluginManifest struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	ImplementationID     string            `json:"implementationId,omitempty"`
	Category             string            `json:"category"`
	Stages               []string          `json:"stages"`
	RequiredCapabilities []string          `json:"requiredCapabilities,omitempty"`
	OptionalCapabilities []string          `json:"optionalCapabilities,omitempty"`
	ContractVersion      string            `json:"contractVersion,omitempty"`
	CarrierVersion       string            `json:"carrierVersion,omitempty"`
	ConfigSchema         string            `json:"configSchema,omitempty"`
	Permissions          []string          `json:"permissions,omitempty"`
	SupportsShadow       bool              `json:"supportsShadow,omitempty"`
	SupportsExplain      bool              `json:"supportsExplain,omitempty"`
	Labels               map[string]string `json:"labels,omitempty"`
}
