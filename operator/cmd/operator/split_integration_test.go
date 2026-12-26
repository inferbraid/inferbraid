package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Each run uses a private CA and sole, role-specific client URI SANs.
func splitIdentities(t *testing.T, dir, group string) (cp, dp []string, client *http.Client) {
	t.Helper()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	issue := func(serial int64, name, role string, parent *x509.Certificate, signer ed25519.PrivateKey) (string, string, *x509.Certificate, ed25519.PrivateKey) {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature}
		switch {
		case parent == nil:
			cert.IsCA = true
			cert.KeyUsage |= x509.KeyUsageCertSign
			parent, signer = cert, key
		case role == "":
			cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
			cert.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		default:
			cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
			cert.URIs = []*url.URL{{Scheme: "spiffe", Host: "inferbraid.com", Path: "/" + role}}
		}
		der, err := x509.CreateCertificate(rand.Reader, cert, parent, pub, signer)
		if err != nil {
			t.Fatal(err)
		}
		path := write(name+".crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
		if cert.IsCA {
			return path, "", cert, key
		}
		secret, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return path, write(name+".key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret})), nil, nil
	}
	ca, _, root, signer := issue(1, "ca", "", nil, nil)
	flags := func(serial int64, name, role string) []string {
		cert, key, _, _ := issue(serial, name, role, root, signer)
		return []string{"--tls-ca=" + ca, "--tls-cert=" + cert, "--tls-key=" + key}
	}
	cp = flags(2, "cp", "")
	dp = flags(3, "dp", "dp/"+group+"/dp-1")
	wrapping := make([]byte, 32)
	if _, err := rand.Read(wrapping); err != nil {
		t.Fatal(err)
	}
	cp = append(cp, "--wrapping-key-file="+write("wrap.key", wrapping))
	cert, key, _, _ := issue(4, "operator", "operator", root, signer)
	client, err := controlPlaneHTTPClient(config{tlsCAFile: ca, tlsCertFile: cert, tlsKeyFile: key})
	if err != nil {
		t.Fatal(err)
	}
	return cp, dp, client
}
