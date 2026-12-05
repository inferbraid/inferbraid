package jwt_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	jwtauth "github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/jwt"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestJWTAuthenticateValidAndExpired(t *testing.T) {
	t.Parallel()
	secret := "test-secret"
	now := time.Unix(1_700_000_000, 0).UTC()
	factory := jwtauth.Factory{Clock: func() time.Time { return now }}
	inst, err := factory.Create(context.Background(), []byte(`{
		"issuer":"https://issuer.example.com",
		"audience":"inferbraid",
		"algorithm":"HS256",
		"hmacSecret":"test-secret",
		"attrClaims":{"role":"role"},
		"allowedModelsClaim":"models"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	auth := inst.(plugin.Authenticator)

	valid := signHS256(t, secret, map[string]any{
		"iss":    "https://issuer.example.com",
		"aud":    "inferbraid",
		"sub":    "alice",
		"exp":    float64(now.Add(time.Hour).Unix()),
		"role":   "admin",
		"models": []any{"gpt", "embed"},
	})
	res, err := auth.Authenticate(context.Background(), plugin.AuthInput{
		Headers: map[string]string{"Authorization": "Bearer " + valid},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rejected || res.Subject.ID != "alice" || res.Attrs["role"] != "admin" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.AllowedModels == nil || len(*res.AllowedModels) != 2 {
		t.Fatalf("expected models, got %#v", res.AllowedModels)
	}

	expired := signHS256(t, secret, map[string]any{
		"iss": "https://issuer.example.com",
		"aud": "inferbraid",
		"sub": "alice",
		"exp": float64(now.Add(-time.Minute).Unix()),
	})
	res, err = auth.Authenticate(context.Background(), plugin.AuthInput{
		Headers: map[string]string{"Authorization": "Bearer " + expired},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Rejected {
		t.Fatal("expired token must be rejected")
	}

	badIss := signHS256(t, secret, map[string]any{
		"iss": "https://other.example.com",
		"aud": "inferbraid",
		"sub": "alice",
		"exp": float64(now.Add(time.Hour).Unix()),
	})
	res, err = auth.Authenticate(context.Background(), plugin.AuthInput{
		Headers: map[string]string{"Authorization": "Bearer " + badIss},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Rejected {
		t.Fatal("issuer mismatch must be rejected")
	}
}

func TestJWTEmptyModelsClaim(t *testing.T) {
	t.Parallel()
	secret := "s"
	now := time.Unix(1_700_000_000, 0).UTC()
	inst, err := (jwtauth.Factory{Clock: func() time.Time { return now }}).Create(context.Background(), []byte(`{
		"issuer":"iss","audience":"aud","algorithm":"HS256","hmacSecret":"s","allowedModelsClaim":"models"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	token := signHS256(t, secret, map[string]any{
		"iss": "iss", "aud": "aud", "sub": "u", "exp": float64(now.Add(time.Hour).Unix()), "models": []any{},
	})
	res, err := inst.(plugin.Authenticator).Authenticate(context.Background(), plugin.AuthInput{
		Headers: map[string]string{"Authorization": token},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.AllowedModels == nil || len(*res.AllowedModels) != 0 {
		t.Fatalf("empty models must be explicit empty slice, got %#v", res.AllowedModels)
	}
}

func TestCallerAuthFieldsIncludesConfiguredHeaderAndCookie(t *testing.T) {
	t.Parallel()
	fields := jwtauth.CallerAuthFields([]byte(`{"header":"X-JWT"}`))
	if len(fields) != 2 || fields[0] != "X-JWT" || fields[1] != "Cookie" {
		t.Fatalf("fields = %#v", fields)
	}
}

func signHS256(t *testing.T, secret string, claims map[string]any) string {
	t.Helper()
	header, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	enc := func(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
	signing := enc(header) + "." + enc(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(signing))
	return signing + "." + enc(mac.Sum(nil))
}
