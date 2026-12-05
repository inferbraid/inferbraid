package testutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestCertificates contains a local CA and mutually authenticated leaf certs.
type TestCertificates struct {
	CA     []byte
	CAPool *x509.CertPool
	Server tls.Certificate
	Client tls.Certificate
	CAPath string
	// CertPath and KeyPath are aliases for the server certificate paths.
	CertPath       string
	KeyPath        string
	ServerCertPath string
	ServerKeyPath  string
	ClientCertPath string
	ClientKeyPath  string
	caTemplate     *x509.Certificate
	caKey          *ecdsa.PrivateKey
}

// NewTestCertificates creates short-lived certificates for localhost tests.
func NewTestCertificates(t testing.TB) *TestCertificates {
	t.Helper()
	now := time.Now().UTC()
	caKey := newTestKey(t)
	caTemplate := &x509.Certificate{
		SerialNumber:          newSerial(t),
		Subject:               pkix.Name{CommonName: "InferBraid test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create test CA: %v", err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("append test CA")
	}

	server, serverPEM, serverKeyPEM := newLeafCertificate(t, caTemplate, caKey, now, true)
	client, clientPEM, clientKeyPEM := newLeafCertificate(t, caTemplate, caKey, now, false)

	dir := t.TempDir()
	caPath := writePrivateTestFile(t, dir, "ca.pem", caPEM)
	certPath := writePrivateTestFile(t, dir, "server.pem", serverPEM)
	keyPath := writePrivateTestFile(t, dir, "server-key.pem", serverKeyPEM)
	clientCertPath := writePrivateTestFile(t, dir, "client.pem", clientPEM)
	clientKeyPath := writePrivateTestFile(t, dir, "client-key.pem", clientKeyPEM)
	return &TestCertificates{
		CA:             caPEM,
		CAPool:         pool,
		Server:         server,
		Client:         client,
		CAPath:         caPath,
		CertPath:       certPath,
		KeyPath:        keyPath,
		ServerCertPath: certPath,
		ServerKeyPath:  keyPath,
		ClientCertPath: clientCertPath,
		ClientKeyPath:  clientKeyPath,
		caTemplate:     caTemplate,
		caKey:          caKey,
	}
}

// ClientTLSConfigWithURIs issues a separate client certificate under this test CA.
func (c *TestCertificates) ClientTLSConfigWithURIs(t testing.TB, identities ...string) *tls.Config {
	t.Helper()
	certificate, _, _ := c.clientWithURIs(t, identities...)
	cfg := c.ClientTLSConfig()
	cfg.Certificates = []tls.Certificate{certificate}
	return cfg
}

// ClientFilesWithURI writes one client identity's certificate and key for
// tests that start the service from its normal file configuration.
func (c *TestCertificates) ClientFilesWithURI(t testing.TB, identity string) (certPath, keyPath string) {
	t.Helper()
	_, cert, key := c.clientWithURIs(t, identity)
	dir := t.TempDir()
	return writePrivateTestFile(t, dir, "client.pem", cert), writePrivateTestFile(t, dir, "client.key", key)
}

func (c *TestCertificates) clientWithURIs(t testing.TB, identities ...string) (cert tls.Certificate, certPEM, keyPEM []byte) {
	t.Helper()
	uris := make([]*url.URL, 0, len(identities))
	for _, identity := range identities {
		uri, err := url.Parse(identity)
		if err != nil {
			t.Fatal(err)
		}
		uris = append(uris, uri)
	}
	return newLeafCertificate(t, c.caTemplate, c.caKey, time.Now(), false, uris...)
}

// ServerTLSConfig returns a mutual-TLS server configuration.
func (c *TestCertificates) ServerTLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{c.Server},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    c.CAPool,
	}
}

// ClientTLSConfig returns a localhost mutual-TLS client configuration.
func (c *TestCertificates) ClientTLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		ServerName:   "localhost",
		RootCAs:      c.CAPool,
		Certificates: []tls.Certificate{c.Client},
	}
}

func newLeafCertificate(
	t testing.TB,
	ca *x509.Certificate,
	caKey *ecdsa.PrivateKey,
	now time.Time,
	server bool,
	uris ...*url.URL,
) (result tls.Certificate, certBytes, keyPEMBytes []byte) {
	t.Helper()
	key := newTestKey(t)
	template := &x509.Certificate{
		SerialNumber: newSerial(t),
		Subject:      pkix.Name{CommonName: "InferBraid test client"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:         uris,
	}
	if server {
		template.Subject.CommonName = "localhost"
		template.DNSNames = []string{"localhost"}
		template.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create test leaf certificate: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyBytes, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal test private key: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyBytes})
	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("parse test key pair: %v", err)
	}
	return certificate, certPEM, keyPEM
}

func newTestKey(t testing.TB) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate test key: %v", err)
	}
	return key
}

func newSerial(t testing.TB) *big.Int {
	t.Helper()
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		t.Fatalf("generate certificate serial: %v", err)
	}
	return serial
}

func writePrivateTestFile(t testing.TB, dir, name string, content []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("write test certificate: %v", err)
	}
	return path
}
