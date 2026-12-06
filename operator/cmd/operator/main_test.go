package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadTokenTrimsProjectedSecretWhitespace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("operator-token\n"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	got, err := readToken(path)
	if err != nil {
		t.Fatalf("readToken() error: %v", err)
	}
	if got != "operator-token" {
		t.Fatalf("readToken() = %q", got)
	}
}

func TestControlPlaneHTTPClientRequiresCompleteClientIdentity(t *testing.T) {
	_, err := controlPlaneHTTPClient(config{tlsCertFile: "client.crt"})
	if err == nil {
		t.Fatal("controlPlaneHTTPClient() accepted certificate without key")
	}
}
