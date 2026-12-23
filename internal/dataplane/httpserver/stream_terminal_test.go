package httpserver_test

import (
	"bufio"
	"context"

	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type leaseRecorder struct {
	mu       sync.Mutex
	releases int
	reasons  []plugin.FinishReason
}

func (r *leaseRecorder) Close(context.Context) error { return nil }

func (r *leaseRecorder) RequestAdmit(_ context.Context, in plugin.RequestAdmitInput) (plugin.AdmitResult, error) {
	return plugin.AdmitResult{Lease: &plugin.Lease{
		ID: "req-lease", Scope: plugin.LeaseScopeRequest,
		IdempotencyKey: in.IdempotencyKey, ExpiresAt: time.Now().Add(time.Minute),
	}}, nil
}

func (r *leaseRecorder) RenewLease(_ context.Context, lease plugin.Lease, _ string) (plugin.Lease, error) {
	return lease, nil
}

func (r *leaseRecorder) ReleaseLease(context.Context, plugin.Lease, string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releases++
	return nil
}

func (r *leaseRecorder) OnFinish(_ context.Context, _ plugin.Lease, reason plugin.FinishReason) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reasons = append(r.reasons, reason)
	return nil
}

func (r *leaseRecorder) snapshot() (int, []plugin.FinishReason) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.releases, append([]plugin.FinishReason(nil), r.reasons...)
}

func sseTerminalServer(t *testing.T, upstreamURL string, admit *leaseRecorder, observer plugin.Observer) *httpserver.Server {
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
		Pools: []planv1.BackendPool{{
			ID: "pool-a", Kind: "self_hosted", UpstreamAuth: "none",
			StaticEndpoints: []planv1.StaticEndpoint{{
				ID: "endpoint-a", Generation: "generation-a", Address: upstreamURL, Selectable: true,
			}},
		}},
		Stages: []planv1.Stage{
			{MountID: "auth", Scope: "entry/chat", Category: "auth", Stage: plugin.StageAuthenticate},
			{MountID: "entry-chat-observer-0", Scope: "entry/chat", Category: "observer", Stage: plugin.StageConsumeEvents},
			{MountID: "admit", Scope: "route/chat/model-a", Category: "l1", Stage: plugin.StageRequestAdmit},
		},
	})
	runner := pipeline.New()
	runner.Authenticators = map[string]plugin.Authenticator{"auth": allowingAuth{}}
	runner.RequestAdmittors = map[string]plugin.RequestAdmittor{"admit": admit}
	return httpserver.NewWithOptions(runner, httpserver.Options{
		Plan: holder, PlanRequired: true, Listener: "data",
		Client: transport.NewHTTPClientWithOptions(transport.Options{
			AllowLoopback: true, RequestTimeout: 5 * time.Second,
		}),
		Observers: map[string]plugin.Observer{"entry-chat-observer-0": observer},
	})
}

func awaitTerminalEvents(t *testing.T, observer *recordingObserver, types ...string) map[string]plugin.Event {
	t.Helper()
	got := map[string]plugin.Event{}
	want := map[string]bool{}
	for _, typ := range types {
		want[typ] = true
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(got) < len(want) && time.Now().Before(deadline) {
		select {
		case event := <-observer.events:
			if event.Type == "request.failed" || event.Type == "request.completed" {
				if !want[event.Type] {
					t.Fatalf("unexpected terminal event %s", event.Type)
				}
			}
			if want[event.Type] {
				if _, seen := got[event.Type]; seen {
					t.Fatalf("duplicate event %s", event.Type)
				}
				got[event.Type] = event
			}
		case <-time.After(10 * time.Millisecond):
		}
	}
	if len(got) < len(want) {
		t.Fatalf("terminal events = %v, want %v", got, types)
	}
	return got
}

func TestCommittedTerminalStateAndUsage(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mode         string
		stream       bool
		status       int
		wantReason   plugin.FinishReason
		wantType     string
		wantFailure  string
		wantVisible  bool
		wantUsageStr string
	}{
		{
			name: "client_cancel", mode: "client_cancel", stream: true,
			wantReason: plugin.FinishReasonCanceled, wantType: "request.failed",
			wantFailure: "client_canceled", wantVisible: false,
			wantUsageStr: "partial",
		},
		{
			name: "upstream_abort", mode: "abort", stream: true,
			wantReason: plugin.FinishReasonFailed, wantType: "request.failed",
			wantFailure: "stream_aborted", wantVisible: false,
			wantUsageStr: "partial",
		},
		{
			name: "timeout", mode: "timeout", stream: true, wantReason: plugin.FinishReasonTimeout, wantType: "request.failed", wantFailure: "upstream_timeout", wantUsageStr: "partial",
		}, {
			name: "truncated_json", mode: "truncated", wantReason: plugin.FinishReasonFailed, wantType: "request.failed", wantFailure: "transport_failed", wantUsageStr: "reported",
		}, {
			name: "upstream_429", status: 429, wantReason: plugin.FinishReasonFailed, wantType: "request.failed", wantFailure: "business_rejected", wantUsageStr: "reported",
		}, {
			name: "upstream_503", status: 503, wantReason: plugin.FinishReasonFailed, wantType: "request.failed", wantFailure: "upstream_http_error", wantUsageStr: "reported",
		}, {
			name: "normal_sse", mode: "normal", stream: true,
			wantReason: plugin.FinishReasonCompleted, wantType: "request.completed",
			wantVisible: true, wantUsageStr: "reported",
		},
		{
			name: "normal_json", mode: "normal", stream: false,
			wantReason: plugin.FinishReasonCompleted, wantType: "request.completed",
			wantVisible: true, wantUsageStr: "reported",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if !tc.stream {
					w.Header().Set("Content-Type", "application/json")
					if tc.mode == "truncated" {
						w.Header().Set("Content-Length", "1024")
					}
					if tc.status != 0 {
						w.WriteHeader(tc.status)
					}
					_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				flusher, _ := w.(http.Flusher)
				// A usage-bearing frame arrives before any interruption.
				firstUsage := `{"prompt_tokens":4}`
				if tc.mode == "normal" {
					firstUsage = `{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}`
				}
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":"+firstUsage+"}\n\n")
				if flusher != nil {
					flusher.Flush()
				}
				switch tc.mode {
				case "client_cancel", "timeout":
					<-r.Context().Done()
				case "abort":
					conn, _, err := w.(http.Hijacker).Hijack()
					if err == nil {
						_ = conn.Close()
					}
				case "normal":
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"!\",\"finish_reason\":\"stop\"}}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2,\"total_tokens\":3}}\n\n")
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
					if flusher != nil {
						flusher.Flush()
					}
				}
			}))
			t.Cleanup(upstream.Close)
			admit := &leaseRecorder{}
			observer := &recordingObserver{events: make(chan plugin.Event, 8)}
			server := sseTerminalServer(t, upstream.URL, admit, observer)
			if tc.mode == "timeout" {
				server.StreamIdleTimeout = 100 * time.Millisecond
			}
			gateway := httptest.NewServer(server.Handler())
			t.Cleanup(gateway.Close)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			body := fmt.Sprintf(`{"model":"model-a","messages":[{"role":"user","content":"hi"}],"stream":%t}`, tc.stream)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, gateway.URL+"/gateway/v1/chat/completions", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "chat.example.test"
			req.Header.Set("Content-Type", "application/json")
			resp, err := gateway.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if tc.mode == "client_cancel" {
				reader := bufio.NewReader(resp.Body)
				if _, err := reader.ReadString('\n'); err != nil {
					t.Fatal(err)
				}
				cancel()
			}
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err := server.WaitObservers(t.Context()); err != nil {
				t.Fatal(err)
			}

			events := awaitTerminalEvents(t, observer, tc.wantType, "usage")
			terminal := events[tc.wantType]
			wantStatus := tc.status
			if wantStatus == 0 {
				wantStatus = 200
			}
			if resp.StatusCode != wantStatus || terminal.Payload["status"] != wantStatus || terminal.Payload["attempts"] != 1 {
				t.Fatalf("status %d terminal %+v", resp.StatusCode, terminal)
			}
			if terminal.RequestID == "" || terminal.RequestID != events["usage"].RequestID || terminal.Payload["result"] != events["usage"].Payload["result"] || terminal.Payload["usageAvailability"] != tc.wantUsageStr {
				t.Fatalf("terminal/usage mismatch: %+v", events)
			}
			if tc.wantFailure != "" && terminal.Payload["attemptFailures"] == nil {
				t.Fatal("missing attempt failure log")
			}
			if tc.wantFailure != "" && terminal.Payload["failureKind"] != tc.wantFailure {
				t.Fatalf("failureKind = %#v, want %s", terminal.Payload["failureKind"], tc.wantFailure)
			}
			usageEvent := events["usage"]
			usage, ok := usageEvent.Payload["usage"].(meta.Usage)
			if !ok {
				t.Fatalf("usage = %#v", usageEvent.Payload["usage"])
			}
			if string(usage.Availability) != tc.wantUsageStr {
				t.Fatalf("usage availability = %q, want %q", usage.Availability, tc.wantUsageStr)
			}
			if tc.wantUsageStr == "partial" && (usage.InputTokens == nil || *usage.InputTokens != 4 || usage.OutputTokens != nil || usage.TotalTokens != nil) {
				t.Fatalf("unexpected partial usage: %+v", usage)
			}
			if tc.wantUsageStr == "reported" && (usage.TotalTokens == nil || *usage.TotalTokens != 3) {
				t.Fatalf("unexpected reported usage: %+v", usage)
			}
			if visible, ok := usageEvent.Payload["clientVisible"].(bool); !ok || visible != tc.wantVisible {
				t.Fatalf("clientVisible = %#v, want %t", usageEvent.Payload["clientVisible"], tc.wantVisible)
			}
			deadline := time.Now().Add(2 * time.Second)
			var releases int
			var reasons []plugin.FinishReason
			for time.Now().Before(deadline) {
				releases, reasons = admit.snapshot()
				if len(reasons) == 1 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if releases != 1 || len(reasons) != 1 || reasons[0] != tc.wantReason {
				t.Fatalf("releases=%d reasons=%v, want 1 release and [%s]", releases, reasons, tc.wantReason)
			}
			if calls.Load() != 1 {
				t.Fatalf("upstream calls = %d, want 1 (no resend)", calls.Load())
			}
		})
	}
}
