package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/inferbraid/inferbraid/operator/internal/kubeclient"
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

func testGrants() kubeclient.SecretGrants {
	return kubeclient.SecretGrants{"key": {Name: "token", Key: "value"}}
}

func TestDenyMissingOrAmbiguousIdentity(t *testing.T) {
	if _, err := readToken(""); err == nil {
		t.Fatal("missing identity accepted")
	}
	path := filepath.Join(t.TempDir(), "token")
	for _, value := range []string{"  ", "one\ntwo"} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readToken(path); err == nil {
			t.Fatal("invalid token accepted")
		}
	}
	grants := make(kubeclient.SecretGrants)
	if err := grants.Add("key=token:value"); err != nil {
		t.Fatal(err)
	}
	for _, binding := range []string{"key=other:value", "other=token:*", "other=ns/token:value", "other=inferbraid-operator-control-plane-identity:token", "other=token:"} {
		if grants.Add(binding) == nil {
			t.Fatalf("accepted %s", binding)
		}
	}
}
