package forwardauth_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/forwardauth"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type stubHTTP struct {
	status  int
	headers http.Header
	sawAuth string
}

func (s *stubHTTP) Do(req *http.Request) (*http.Response, error) {
	s.sawAuth = req.Header.Get("Authorization")
	return &http.Response{
		StatusCode: s.status,
		Header:     s.headers.Clone(),
		Body:       io.NopCloser(strings.NewReader("")),
	}, nil
}

func TestForwardAuthTrustedMappingOnly(t *testing.T) {
	t.Parallel()
	client := &stubHTTP{
		status: http.StatusOK,
		headers: http.Header{
			"X-Auth-Subject": []string{"bob"},
			"X-Auth-Role":    []string{"ops"},
			"X-Evil":         []string{"should-not-map"},
			"X-Auth-Models":  []string{""},
		},
	}
	inst, err := (forwardauth.Factory{HTTP: client}).Create(context.Background(), []byte(`{
		"url":"https://auth.example.com/verify",
		"forwardHeaders":["Authorization"],
		"mapping":{
			"subjectHeader":"X-Auth-Subject",
			"attrHeaders":{"X-Auth-Role":"role"},
			"allowedModelsHeader":"X-Auth-Models"
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.Authenticator).Authenticate(context.Background(), plugin.AuthInput{
		Headers: map[string]string{"Authorization": "Bearer caller-token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if client.sawAuth != "Bearer caller-token" {
		t.Fatalf("expected forwarded auth header, got %q", client.sawAuth)
	}
	if res.Rejected || res.Subject.ID != "bob" || res.Attrs["role"] != "ops" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if _, ok := res.Attrs["X-Evil"]; ok {
		t.Fatal("unmapped header must not become trusted attr")
	}
	if res.AllowedModels == nil || len(*res.AllowedModels) != 0 {
		t.Fatalf("explicit empty models header must grant none, got %#v", res.AllowedModels)
	}
}

func TestCallerAuthFieldsIncludesForwardedHeadersAndCookie(t *testing.T) {
	t.Parallel()
	fields := forwardauth.CallerAuthFields([]byte(`{
		"forwardHeaders":["Authorization","X-Forwarded-Token","authorization"]
	}`))
	if len(fields) != 3 ||
		fields[0] != "Authorization" ||
		fields[1] != "X-Forwarded-Token" ||
		fields[2] != "Cookie" {
		t.Fatalf("fields = %#v", fields)
	}
}

func TestForwardAuthRejectStatus(t *testing.T) {
	t.Parallel()
	client := &stubHTTP{status: http.StatusUnauthorized, headers: http.Header{}}
	inst, err := (forwardauth.Factory{HTTP: client}).Create(context.Background(), []byte(`{
		"url":"https://auth.example.com/verify",
		"mapping":{"subjectHeader":"X-Auth-Subject"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.Authenticator).Authenticate(context.Background(), plugin.AuthInput{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Rejected {
		t.Fatal("expected rejection")
	}
}

func TestForwardAuthRequiresHostHTTP(t *testing.T) {
	t.Parallel()
	if _, err := (forwardauth.Factory{}).Create(context.Background(), []byte(`{
		"url":"https://auth.example.com/verify",
		"mapping":{"subjectHeader":"X-Auth-Subject"}
	}`)); err == nil {
		t.Fatal("expected missing host http error")
	}
}
