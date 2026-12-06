package app

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"os"

	"github.com/inferbraid/inferbraid/internal/control/credentials"
)

func loadServerTLSConfig(certFile, keyFile, caFile string) (*tls.Config, error) {
	if certFile == "" || keyFile == "" || caFile == "" {
		return nil, fmt.Errorf("TLS certificate, key, and CA files are required")
	}
	reload := func() (*tls.Config, error) {
		certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, fmt.Errorf("load server certificate: %w", err)
		}
		pool, err := loadCertPool(caFile)
		if err != nil {
			return nil, err
		}
		return &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{certificate},
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    pool,
		}, nil
	}
	initial, err := reload()
	if err != nil {
		return nil, err
	}
	initial.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		return reload()
	}
	return initial, nil
}

func loadClientTLSConfig(certFile, keyFile, caFile, serverName string) (*tls.Config, error) {
	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load client certificate: %w", err)
	}
	pool, err := loadCertPool(caFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		ServerName:   serverName,
		RootCAs:      pool,
		Certificates: []tls.Certificate{certificate},
	}, nil
}

func loadCertPool(path string) (*x509.CertPool, error) {
	payload, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read trusted CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(payload) {
		return nil, fmt.Errorf("trusted CA file contains no certificates")
	}
	return pool, nil
}

func certificateFingerprint(r *tls.ConnectionState) string {
	if r == nil || len(r.PeerCertificates) == 0 {
		return ""
	}
	sum := sha256.Sum256(r.PeerCertificates[0].Raw)
	return hex.EncodeToString(sum[:])
}

func validateServiceCertificate(opt ServeOptions, controlPlane bool) error {
	if opt.ServiceID == "" {
		return fmt.Errorf("service identity is required")
	}
	payload, err := os.ReadFile(opt.TLSCertFile)
	if err != nil {
		return fmt.Errorf("read service certificate: %w", err)
	}
	block, _ := pem.Decode(payload)
	if block == nil || block.Type != "CERTIFICATE" {
		return fmt.Errorf("service certificate is invalid")
	}
	certificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return fmt.Errorf("parse service certificate: %w", err)
	}
	if certificate.NotAfter.Before(certificate.NotBefore) {
		return fmt.Errorf("service certificate validity is invalid")
	}
	if opt.Production && !controlPlane {
		identity, ok := dataPlanePeerIdentity(peerIdentity(certificate))
		if !ok || identity.InstanceID != opt.ServiceID || identity.ReleaseGroup != opt.ReleaseGroup {
			return fmt.Errorf("data-plane TLS certificate requires a URI SAN matching spiffe://%s/dp/<release-group>/<service-id>", peerTrustDomain)
		}
	}
	return nil
}

type derivedKeyProvider struct {
	master []byte
}

func loadWrappingKeyProvider(path string) (credentials.KeyProvider, error) {
	if path == "" {
		return nil, fmt.Errorf("wrapping key file is required in control-plane mode")
	}
	master, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read wrapping key: %w", err)
	}
	if len(master) < 32 {
		clear(master)
		return nil, fmt.Errorf("wrapping key must contain at least 32 bytes")
	}
	return &derivedKeyProvider{master: append([]byte(nil), master...)}, nil
}

func (p *derivedKeyProvider) CurrentKey(
	_ context.Context,
	scope credentials.Scope,
) (credentials.WrappingKey, error) {
	return p.key(scope), nil
}

func (p *derivedKeyProvider) LookupKey(
	_ context.Context,
	scope credentials.Scope,
	id string,
) (credentials.WrappingKey, error) {
	key := p.key(scope)
	if id != key.ID {
		clear(key.Material)
		return credentials.WrappingKey{}, credentials.ErrKeyUnavailable
	}
	return key, nil
}

func (p *derivedKeyProvider) key(scope credentials.Scope) credentials.WrappingKey {
	sum := sha256.New()
	_, _ = sum.Write([]byte("inferbraid/wrapping-key/v1/"))
	_, _ = sum.Write([]byte(scope.String()))
	_, _ = sum.Write(p.master)
	return credentials.WrappingKey{
		ID:       "file-v1-" + scope.String(),
		Material: sum.Sum(nil),
	}
}
