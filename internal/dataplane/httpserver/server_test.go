package httpserver_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestConfiguredChatRejectsInvalidKeyWithoutUpstreamCall(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	t.Cleanup(upstream.Close)

	server := configuredServer(t, upstream.URL, rejectingAuth{})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "http://chat.example.test/gateway/v1/chat/completions",
		strings.NewReader(`{"model":"model-a"}`))
	req.Header.Set("Authorization", "Bearer invalid")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream calls = %d", calls.Load())
	}
}

func TestConfiguredChatModelErrors(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(upstream.Close)
	server := configuredServer(t, upstream.URL, allowingAuth{})

	tests := []struct {
		name string
		body string
		code int
	}{
		{name: "missing", body: `{}`, code: http.StatusBadRequest},
		{name: "unknown", body: `{"model":"unknown"}`, code: http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "http://chat.example.test/gateway/v1/chat/completions",
				strings.NewReader(tt.body))
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)
			if rec.Code != tt.code {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestConfiguredChatIsolatesCallerCredentialsAndRewritesPath(t *testing.T) {
	t.Parallel()
	var gotPath string
	var gotHeaders http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)

	server := configuredServer(t, upstream.URL, allowingAuth{credentialHeaders: []string{"openai-beta"}})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "http://chat.example.test/gateway/v1/chat/completions",
		strings.NewReader(`{"model":"model-a"}`))
	req.Header.Set("Authorization", "Bearer caller")
	req.Header.Set("X-Api-Key", "caller-secret")
	req.Header.Set("Cookie", "session=caller-secret")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("OpenAI-Beta", "caller-auth-secret")
	req.Header.Set("X-Request-ID", "caller-request-id")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotPath != "/vendor/chat/completions" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotHeaders.Get("Authorization") != "Bearer upstream" {
		t.Fatalf("authorization = %q", gotHeaders.Get("Authorization"))
	}
	if gotHeaders.Get("Content-Type") != "application/json" {
		t.Fatalf("content type = %q", gotHeaders.Get("Content-Type"))
	}
	if requestID := gotHeaders.Get("X-Request-ID"); requestID == "" || requestID == "caller-request-id" {
		t.Fatalf("x-request-id was not host-generated: %q", requestID)
	}
	for _, name := range []string{"X-Api-Key", "Cookie", "OpenAI-Beta"} {
		if value := gotHeaders.Get(name); value != "" {
			t.Errorf("%s leaked upstream: %q", name, value)
		}
	}
}

func TestPlanRequiredRefusesAbsentPlan(t *testing.T) {
	t.Parallel()
	server := httpserver.NewWithOptions(nil, httpserver.Options{PlanRequired: true})
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/chat/completions", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestConfiguredStreamDoesNotRewriteAfterCommit(t *testing.T) {
	t.Parallel()
	server := configuredServer(t, "https://192.0.2.1", allowingAuth{})
	server.Client.Client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       &errorAfterFirstRead{data: []byte("data: first\n\n")},
		}, nil
	})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "http://chat.example.test/gateway/v1/chat/completions",
		strings.NewReader(`{"model":"model-a"}`))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "data: first\n\n" {
		t.Fatalf("body was rewritten after commit: %q", rec.Body.String())
	}
}

func TestConfiguredTimeoutBeforeCommitReturns504(t *testing.T) {
	t.Parallel()
	server := configuredServer(t, "https://192.0.2.1", allowingAuth{})
	server.FirstContentTimeout = 10 * time.Millisecond
	body := &blockingBody{closed: make(chan struct{})}
	server.Client.Client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       body,
		}, nil
	})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "http://chat.example.test/gateway/v1/chat/completions",
		strings.NewReader(`{"model":"model-a"}`))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("content type = %q", rec.Header().Get("Content-Type"))
	}
}

func configuredServer(t *testing.T, upstream string, auth plugin.Authenticator) *httpserver.Server {
	t.Helper()
	holder := &plan.Holder{}
	holder.Store(planv1.Plan{
		EntryMatches: []planv1.EntryMatch{{
			EntryID: "chat", Listener: "data", Host: "chat.example.test",
			PathPrefix: "/gateway", MatchMode: "by_model", AuthMode: "public", AuthMountID: "auth",
		}},
		AuthorizedRoutes: []planv1.AuthorizedRoute{{
			EntryID: "chat", RouteKey: "model-a", OperationID: "openai.chat",
			PoolTargets: []planv1.PoolTarget{{PoolID: "pool-a", Weight: 1}},
		}},
		Pools: []planv1.BackendPool{{ //nolint:gosec // fake credential identifiers for a local test
			ID: "pool-a", Kind: "self_hosted", UpstreamAuth: "credential",
			CredentialVersionID: "credential-a",
			Capabilities:        map[string]string{"operation": "openai.chat", "pathRewrite": "/v1=/vendor"},
			StaticEndpoints: []planv1.StaticEndpoint{{
				ID: "endpoint-a", Generation: "generation-a", Address: upstream, Selectable: true,
			}},
		}},
		Stages: []planv1.Stage{{
			MountID: "auth", Category: "auth", Stage: plugin.StageAuthenticate,
			PluginName: "test-auth-extension",
		}},
	})
	runner := pipeline.New()
	runner.Authenticators = map[string]plugin.Authenticator{"auth": auth}
	client := transport.NewHTTPClientWithOptions(transport.Options{
		RequestTimeout: time.Second,
		AllowLoopback:  true,
	})
	return httpserver.NewWithOptions(runner, httpserver.Options{
		Plan: holder, PlanRequired: true, Client: client,
		Credentials: map[string]transport.Credential{
			"credential-a": {Header: "Authorization", Value: "Bearer upstream"},
		},
	})
}

type allowingAuth struct{ credentialHeaders []string }

func (allowingAuth) Close(context.Context) error { return nil }
func (a allowingAuth) Authenticate(context.Context, plugin.AuthInput) (plugin.AuthResult, error) {
	return plugin.AuthResult{
		Subject: meta.Subject{ID: "caller", AuthDomain: "test"}, CredentialHeaders: a.credentialHeaders,
	}, nil
}

type rejectingAuth struct{}

func (rejectingAuth) Close(context.Context) error { return nil }
func (rejectingAuth) Authenticate(context.Context, plugin.AuthInput) (plugin.AuthResult, error) {
	return plugin.AuthResult{Rejected: true, RejectCode: "invalid_key"}, nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type errorAfterFirstRead struct {
	data []byte
	read bool
}

func (r *errorAfterFirstRead) Read(buffer []byte) (int, error) {
	if r.read {
		return 0, errors.New("upstream stream failed")
	}
	r.read = true
	return copy(buffer, r.data), nil
}

func (*errorAfterFirstRead) Close() error { return nil }

type blockingBody struct {
	closed chan struct{}
}

func (b *blockingBody) Read([]byte) (int, error) {
	<-b.closed
	return 0, io.EOF
}

func (b *blockingBody) Close() error {
	select {
	case <-b.closed:
	default:
		close(b.closed)
	}
	return nil
}
