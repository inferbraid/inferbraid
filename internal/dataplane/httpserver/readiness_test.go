package httpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/failover"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestFormalRequestHasNoSynchronousAccessLineAndUsesEntryObserver(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)
	}))
	t.Cleanup(upstream.Close)

	observer := &recordingObserver{events: make(chan plugin.Event, 8)}
	var access bytes.Buffer
	server := readinessServer(t, readinessOptions{
		upstream:  upstream.URL,
		observer:  observer,
		accessLog: &access,
	})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost,
		"http://chat.example.test/gateway/v1/chat/completions", strings.NewReader(`{"model":"model-a"}`))
	req.Header.Set("X-Request-Id", "caller-secret-id")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if access.Len() != 0 {
		t.Fatalf("formal path wrote access line: %s", access.String())
	}
	if err := server.WaitObservers(t.Context()); err != nil {
		t.Fatal(err)
	}

	var types []string
	var usageEvent plugin.Event
	deadline := time.Now().Add(2 * time.Second)
	for len(types) < 2 && time.Now().Before(deadline) {
		select {
		case event := <-observer.events:
			types = append(types, event.Type)
			if event.Type == "usage" {
				usageEvent = event
			}
		case <-time.After(10 * time.Millisecond):
		}
	}
	if !contains(types, "request.completed") || !contains(types, "usage") {
		t.Fatalf("event types = %v", types)
	}
	raw, _ := json.Marshal(usageEvent.Payload)
	for _, forbidden := range []string{"caller-secret-id", "/v1/chat/completions", "chat.example.test"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("raw field leaked: %s", raw)
		}
	}
	usage, ok := usageEvent.Payload["usage"].(meta.Usage)
	if !ok || usage.Availability != meta.UsageReported || usage.InputTokens == nil || *usage.InputTokens != 0 {
		t.Fatalf("usage = %#v", usageEvent.Payload["usage"])
	}
	if visible, ok := usageEvent.Payload["clientVisible"].(bool); !ok || !visible {
		t.Fatalf("clientVisible = %#v", usageEvent.Payload["clientVisible"])
	}
}

func TestFailoverOnlyAfterProvenNotSent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		maxAttempts int
		replayBytes int64
		failMode    string
		wantBackup  int64
		wantStatus  int
	}{
		{name: "normal_zero_weight_backup", maxAttempts: 2, replayBytes: 4096, failMode: "", wantBackup: 0, wantStatus: 200},
		{name: "not_sent_backup_once", maxAttempts: 2, replayBytes: 4096, failMode: "connect", wantBackup: 1, wantStatus: 200},
		{name: "sent_is_not_replayed", maxAttempts: 2, replayBytes: 4096, failMode: "sent", wantBackup: 0, wantStatus: 502},
		{name: "oversized_body_is_not_replayed", maxAttempts: 2, replayBytes: 1, failMode: "connect", wantBackup: 0, wantStatus: 502},
		{name: "budget_exhausted", maxAttempts: 1, replayBytes: 4096, failMode: "connect", wantBackup: 0, wantStatus: 502},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			failMode := tt.failMode
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if failMode == "sent" {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err == nil {
						_ = conn.Close()
					}
					return
				}
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			primaryURL := primary.URL
			if failMode == "connect" {
				// Close the listener so the real pinned *http.Transport fails
				// during TCP connect and proves upstream_not_sent.
				primary.Close()
			} else {
				t.Cleanup(primary.Close)
			}
			var backupCalls atomic.Int64
			backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				backupCalls.Add(1)
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			t.Cleanup(backup.Close)
			server := failoverServer(t, primaryURL, backup.URL, tt.maxAttempts)
			server.MaxReplayBufferBytes = tt.replayBytes
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, chatRequest())
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
			}
			if got := backupCalls.Load(); got != tt.wantBackup {
				t.Fatalf("backup calls = %d, want %d", got, tt.wantBackup)
			}
		})
	}
}

func TestUseGuardFailsClosedBeforeUpstream(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)

	opt := readinessOptions{upstream: upstream.URL, useGuard: rejectingUseGuard{}}
	server := readinessServer(t, opt)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, chatRequest())
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream calls = %d", calls.Load())
	}

	required := readinessServer(t, readinessOptions{upstream: upstream.URL, guardRequired: true})
	rec = httptest.NewRecorder()
	required.Handler().ServeHTTP(rec, chatRequest())
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing guard status = %d", rec.Code)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream calls = %d", calls.Load())
	}
}

func TestOverloadReturns429WithoutUpstreamCall(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		close(started)
		<-release
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(func() {
		closeRelease()
		upstream.Close()
	})
	opt := readinessOptions{upstream: upstream.URL}
	opt.MaxConcurrent = 1
	opt.QueueSlots = 0
	server := readinessServer(t, opt)
	done := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, chatRequest())
		done <- rec.Code
	}()
	<-started
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, chatRequest())
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("overload status = %d", rec.Code)
	}
	closeRelease()
	if code := <-done; code != http.StatusOK {
		t.Fatalf("admitted status = %d", code)
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d", calls.Load())
	}
}

type readinessOptions struct {
	operation     string
	caps          map[string]string
	upstream      string
	observer      plugin.Observer
	accessLog     io.Writer
	MaxConcurrent int
	QueueSlots    int
	useGuard      httpserver.UseGuard
	guardRequired bool
}

func readinessServer(t *testing.T, opt readinessOptions) *httpserver.Server {
	t.Helper()
	if opt.operation == "" {
		opt.operation = "openai.chat"
	}
	holder := &plan.Holder{}
	observerMount := "entry-chat-observer-0"
	stages := []planv1.Stage{
		{MountID: "auth", Scope: "entry/chat", Category: "auth", Stage: plugin.StageAuthenticate},
	}
	if opt.observer != nil {
		stages = append(stages, planv1.Stage{
			MountID: observerMount, Scope: "entry/chat", Category: "observer", Stage: plugin.StageConsumeEvents,
		})
	}
	holder.Store(planv1.Plan{
		EntryMatches: []planv1.EntryMatch{{
			EntryID: "chat", Listener: "data", Host: "chat.example.test",
			PathPrefix: "/gateway", MatchMode: "by_model", AuthMode: "public", AuthMountID: "auth",
		}},
		AuthorizedRoutes: []planv1.AuthorizedRoute{{
			EntryID: "chat", RouteKey: "model-a", OperationID: opt.operation,
			PoolTargets: []planv1.PoolTarget{{PoolID: "pool-a", Weight: 1}},
		}},
		Pools: []planv1.BackendPool{{
			ID: "pool-a", Capabilities: opt.caps, Kind: "self_hosted", UpstreamAuth: "none",
			StaticEndpoints: []planv1.StaticEndpoint{{
				ID: "endpoint-a", Generation: "generation-a", Address: opt.upstream, Selectable: true,
			}},
		}},
		Stages: stages,
	})
	runner := pipeline.New()
	runner.Authenticators = map[string]plugin.Authenticator{"auth": allowingAuth{}}
	observers := map[string]plugin.Observer{}
	if opt.observer != nil {
		observers[observerMount] = opt.observer
	}
	return httpserver.NewWithOptions(runner, httpserver.Options{
		Plan: holder, PlanRequired: true, Listener: "data",
		Client: transport.NewHTTPClientWithOptions(transport.Options{
			AllowLoopback: true, RequestTimeout: time.Second,
		}),
		Observers: observers, AccessLog: opt.accessLog,
		MaxConcurrent: opt.MaxConcurrent, QueueSlots: opt.QueueSlots,
		UseGuard: opt.useGuard, UseGuardRequired: opt.guardRequired,
	})
}

func failoverServer(t *testing.T, primary, backup string, maxAttempts int) *httpserver.Server {
	t.Helper()
	config, err := json.Marshal(map[string]any{
		"order": []string{"pool-a", "pool-b"}, "retryOn": []string{"upstream_not_sent"}, "maxAttempts": maxAttempts,
	})
	if err != nil {
		t.Fatal(err)
	}
	holder := &plan.Holder{}
	holder.Store(planv1.Plan{
		EntryMatches: []planv1.EntryMatch{{
			EntryID: "chat", Listener: "data", Host: "chat.example.test",
			PathPrefix: "/gateway", MatchMode: "by_model", AuthMode: "public", AuthMountID: "auth",
		}},
		AuthorizedRoutes: []planv1.AuthorizedRoute{{
			EntryID: "chat", RouteKey: "model-a", OperationID: "openai.chat",
			PoolTargets: []planv1.PoolTarget{{PoolID: "pool-a", Weight: 1}, {PoolID: "pool-b", Weight: 0}},
		}},
		Pools: []planv1.BackendPool{
			{ID: "pool-a", Kind: "self_hosted", UpstreamAuth: "none", StaticEndpoints: []planv1.StaticEndpoint{{
				ID: "a-1", Generation: "g1", Address: primary, Selectable: true,
			}}},
			{ID: "pool-b", Kind: "self_hosted", UpstreamAuth: "none", StaticEndpoints: []planv1.StaticEndpoint{{
				ID: "b-1", Generation: "g1", Address: backup, Selectable: true,
			}}},
		},
		Stages: []planv1.Stage{
			{MountID: "auth", Scope: "entry/chat", Category: "auth", Stage: plugin.StageAuthenticate},
			{MountID: "failover", Scope: "route/chat/model-a", Category: "l1", Stage: plugin.StageFailover, Config: config},
		},
	})
	runner := pipeline.New()
	runner.Authenticators = map[string]plugin.Authenticator{"auth": allowingAuth{}}
	client := transportpkg()
	instance, err := (failover.Factory{}).Create(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	runner.L1Failovers = map[string]plugin.L1FailOverer{"failover": instance.(plugin.L1FailOverer)}
	return httpserver.NewWithOptions(runner, httpserver.Options{
		Plan: holder, PlanRequired: true, Listener: "data", Client: client,
	})
}

func transportpkg() *transport.HTTPClient {
	return transport.NewHTTPClientWithOptions(transport.Options{
		AllowLoopback: true, RequestTimeout: time.Second,
	})
}

func chatRequest() *http.Request {
	return httptest.NewRequestWithContext(context.Background(), http.MethodPost,
		"http://chat.example.test/gateway/v1/chat/completions", strings.NewReader(`{"model":"model-a"}`))
}

type rejectingUseGuard struct{}

func (rejectingUseGuard) CheckUse(context.Context, httpserver.UseCheck) error {
	return errors.New("revoked")
}

type recordingObserver struct {
	events chan plugin.Event
}

func (o *recordingObserver) Close(context.Context) error { return nil }
func (o *recordingObserver) ConsumeEvents(_ context.Context, batch plugin.EventBatch) (plugin.EventAck, error) {
	for _, event := range batch.Events {
		select {
		case o.events <- event:
		default:
		}
	}
	return plugin.EventAck{Accepted: len(batch.Events)}, nil
}

func contains(values []string, want string) bool {
	return slices.Contains(values, want)
}
