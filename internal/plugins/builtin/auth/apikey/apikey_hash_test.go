package apikey_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/apikey"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const (
	testSalt = "0102030405060708090a0b0c0d0e0f10"
	testHash = "9a02b6a2e77b1b8b9a3d5a1e1e0f6b1d4d4f7a01ae1c05c5f9d7b1c0a2a6e3f1"
)

func TestHashedCallerKeyVerifiesWithoutPlaintext(t *testing.T) {
	t.Parallel()
	// The stored hash is SHA-256(salt || caller-key); build it here so the test
	// never hardcodes a real credential.
	secret := "caller-secret"
	salt, err := hex.DecodeString(testSalt)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.New()
	_, _ = sum.Write(salt)
	_, _ = sum.Write([]byte(secret))
	valid := hex.EncodeToString(sum.Sum(nil))

	configWithDigest := `{
		"header":"X-Caller-Key",
		"keyHashes":{"key-v1":{"salt":"` + testSalt + `","hash":"` + valid + `","subject":"alice","allowedModels":["demo"]}}
	}`
	inst, err := (apikey.Factory{}).Create(context.Background(), []byte(configWithDigest))
	if err != nil {
		t.Fatal(err)
	}
	auth := inst.(plugin.Authenticator)
	res, err := auth.Authenticate(context.Background(), plugin.AuthInput{
		Headers: map[string]string{"x-caller-key": "Bearer " + secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rejected || res.Subject.ID != "alice" {
		t.Fatalf("valid hashed key was rejected: %+v", res)
	}
	if res.AllowedModels == nil || len(*res.AllowedModels) != 1 || (*res.AllowedModels)[0] != "demo" {
		t.Fatalf("allowedModels was not preserved: %#v", res.AllowedModels)
	}

	for _, token := range []string{"wrong-secret", ""} {
		res, err = auth.Authenticate(context.Background(), plugin.AuthInput{
			Headers: map[string]string{"X-Caller-Key": token},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Rejected {
			t.Fatalf("token %q must be rejected", token)
		}
	}
}

func TestHashedAndLegacyKeysCoexist(t *testing.T) {
	t.Parallel()
	secret := "legacy-secret"
	salt, err := hex.DecodeString(testSalt)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.New()
	_, _ = sum.Write(salt)
	_, _ = sum.Write([]byte("hashed-secret"))
	inst, err := (apikey.Factory{}).Create(context.Background(), []byte(`{
		"keys":{"`+secret+`":"legacy-user"},
		"keyHashes":{"key-v1":{"salt":"`+testSalt+`","hash":"`+hex.EncodeToString(sum.Sum(nil))+`","subject":"hashed-user"}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	auth := inst.(plugin.Authenticator)
	for _, tt := range []struct {
		token   string
		subject string
	}{
		{"legacy-secret", "legacy-user"},
		{"hashed-secret", "hashed-user"},
	} {
		res, err := auth.Authenticate(context.Background(), plugin.AuthInput{
			Headers: map[string]string{"Authorization": "Bearer " + tt.token},
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.Rejected || res.Subject.ID != tt.subject {
			t.Fatalf("token %s: unexpected result %+v", tt.token, res)
		}
	}
}

func TestCreateRejectsInvalidHashMaterial(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{"keyHashes":{"key-v1":{"salt":"zz","hash":"` + testHash + `","subject":"alice"}}}`,
		`{"keyHashes":{"key-v1":{"salt":"` + testSalt + `","hash":"abcd","subject":"alice"}}}`,
		`{"keyHashes":{"key-v1":{"salt":"` + testSalt + `","hash":"` + testHash + `"}}}`,
		`{"keyHashes":{"key-v1":{"salt":"` + testSalt + `","hash":"` + testHash + `","subject":"alice","algorithm":"md5"}}}`,
	} {
		if _, err := (apikey.Factory{}).Create(context.Background(), []byte(raw)); err == nil {
			t.Fatalf("expected rejection for %s", raw)
		}
	}
}

func TestCallerAuthFieldsForOutboundIsolation(t *testing.T) {
	t.Parallel()
	fields := apikey.CallerAuthFields([]byte(`{"header":"X-Caller-Key"}`))
	if len(fields) != 2 || fields[0] != "X-Caller-Key" || fields[1] != "Cookie" {
		t.Fatalf("unexpected caller auth fields: %#v", fields)
	}
	if got := apikey.AuthHeader(nil); got != "Authorization" {
		t.Fatalf("default header = %q, want Authorization", got)
	}
	cookies := apikey.CallerAuthFields([]byte(`{"header":"cookie"}`))
	if len(cookies) != 1 {
		t.Fatalf("Cookie must not be duplicated: %#v", cookies)
	}
}
