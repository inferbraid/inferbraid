package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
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

// Snapshot the stopped, test-owned authority before reopening the target.
// Keep the checkpoint and witness outside the target directory.
func offlineWitness(t *testing.T, ctx context.Context, binary, dir, group string) []string {
	t.Helper()
	private := t.TempDir()
	if err := os.Chmod(private, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) string {
		path := filepath.Join(private, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, suffix := range []string{"", "-wal", "-journal"} {
		data, err := os.ReadFile(filepath.Join(dir, "local.db"+suffix))
		if suffix != "" && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		write("authority.db"+suffix, data)
	}
	source := write("source", []byte("sqlite://"+filepath.Join(private, "authority.db")))
	generation := rand.Text()
	point := filepath.Join(private, "point")
	socket := filepath.Join(private, "s")
	command := func(args ...string) *exec.Cmd {
		base := []string{"recovery", "--source-file", source, "--release-group", group,
			"--generation", generation, "--checkpoint", point, "--tls-ca", filepath.Join(dir, "ca.crt")}
		// #nosec G702 -- Same opt-in Core binary as the test CP.
		cmd := exec.CommandContext(ctx, binary, append(base, args...)...)
		cmd.Stderr = os.Stderr
		return cmd
	}
	if err := command("--action", "checkpoint").Run(); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	witness := command("--action", "witness", "--socket", socket)
	if err := witness.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- witness.Wait() }()
	t.Cleanup(func() {
		if err := <-done; err != nil {
			t.Errorf("witness: %v", err)
		}
	})
	waitFor(t, func() bool {
		info, err := os.Lstat(socket)
		return err == nil && info.Mode()&os.ModeSocket != 0
	})
	return []string{"--recovery-generation", generation, "--recovery-socket", socket}
}

func checkCPReady(t *testing.T, ctx context.Context, client *http.Client, endpoint string, want int) {
	t.Helper()
	waitFor(t, func() bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/readyz", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("CP readiness = %d, want %d", resp.StatusCode, want)
		}
		if want == http.StatusServiceUnavailable {
			var body struct{ Error string }
			if json.NewDecoder(resp.Body).Decode(&body) != nil || body.Error != "recovery_required" {
				t.Fatal("expected recovery_required")
			}
		}
		return true
	})
}
