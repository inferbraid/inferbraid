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
	"testing/synctest"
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
	const first = `data: {"choices":[{"delta":{"content":"first"}}]}` + "\n\n"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, first)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		if hijacker, ok := w.(http.Hijacker); ok {
			if conn, _, err := hijacker.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	}))
	t.Cleanup(upstream.Close)

	server := configuredServer(t, upstream.URL, allowingAuth{})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "http://chat.example.test/gateway/v1/chat/completions",
		strings.NewReader(`{"model":"model-a","stream":true}`))
	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if got, ok := recover().(error); !ok || !errors.Is(got, http.ErrAbortHandler) {
				t.Fatalf("expected transport abort, got %v", got)
			}
		}()
		server.Handler().ServeHTTP(rec, req)
	}()

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != first {
		t.Fatalf("body was rewritten after commit: %q", rec.Body.String())
	}
}

func TestConfiguredTimeoutBeforeCommitReturns504(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		upstream.Close()
	})

	server := configuredServer(t, upstream.URL, allowingAuth{})
	server.FirstContentTimeout = 20 * time.Millisecond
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
			Capabilities:        map[string]string{"operation": "openai.chat", "pathRewrite": "/v1=/vendor", "streaming": "true"},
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

func TestCanceledQueueNeverPins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		block := make(chan struct{})
		var calls atomic.Int32
		handler := httpserver.NewWithOptions(nil, httpserver.Options{MaxConcurrent: 1, QueueSlots: 1,
			Pin: func(bool) (*plan.PinnedPlan, func(), error) {
				calls.Add(1)
				<-block
				return nil, nil, context.Canceled
			},
		}).Handler()
		serve := func(ctx context.Context) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", nil))
			if w.Code != http.StatusServiceUnavailable {
				t.Errorf("status %d", w.Code)
			}
		}
		go serve(t.Context())
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		go serve(ctx)
		synctest.Wait()
		cancel()
		synctest.Wait()
		close(block)
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatalf("pins=%d", calls.Load())
		}
	})
}
