package httpserver_test

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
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
	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/internal/dataplane/revocations"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type leaseRecorder struct {
	mu        sync.Mutex
	releases  int
	reasons   []plugin.FinishReason
	loseLease chan struct{}
}

func (r *leaseRecorder) Close(context.Context) error { return nil }

func (r *leaseRecorder) RequestAdmit(_ context.Context, in plugin.RequestAdmitInput) (plugin.AdmitResult, error) {
	ttl := time.Minute
	if r.loseLease != nil {
		ttl = 2 * time.Second
	}
	return plugin.AdmitResult{Lease: &plugin.Lease{
		ID: "req-lease", Scope: plugin.LeaseScopeRequest,
		IdempotencyKey: in.IdempotencyKey, ExpiresAt: time.Now().Add(ttl),
	}}, nil
}

func (r *leaseRecorder) RenewLease(ctx context.Context, lease plugin.Lease, _ string) (plugin.Lease, error) {
	if r.loseLease != nil {
		select {
		case <-r.loseLease:
			return plugin.Lease{}, errors.New("renewal rejected")
		case <-ctx.Done():
			return plugin.Lease{}, ctx.Err()
		}
	}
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
			Capabilities: map[string]string{"streaming": "true"}, ID: "pool-a", Kind: "self_hosted", UpstreamAuth: "none",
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
		hostCause    error
	}{
		{
			name: "client_cancel", mode: "client_cancel", stream: true,
			wantReason: plugin.FinishReasonCanceled, wantType: "request.failed",
			wantFailure: "client_canceled", wantVisible: false,
			wantUsageStr: "partial",
		},
		{
			name: "hard_revocation", mode: "host_cancel", stream: true, hostCause: revocations.ErrRevoked,
			wantReason: plugin.FinishReasonCanceled, wantType: "request.failed",
			wantFailure: "version_revoked", wantUsageStr: "partial",
		}, {
			name: "authorization_expiry", mode: "host_cancel", stream: true, hostCause: attempt.ErrAuthorizationExpired,
			wantReason: plugin.FinishReasonCanceled, wantType: "request.failed",
			wantFailure: "authorization_expired", wantUsageStr: "partial",
		}, {
			name: "lost_lease", mode: "lease", stream: true,
			wantReason: plugin.FinishReasonTimeout, wantType: "request.failed",
			wantFailure: "lease_unavailable", wantUsageStr: "partial",
		}, {
			name: "upstream_abort", mode: "abort", stream: true,
			wantReason: plugin.FinishReasonFailed, wantType: "request.failed",
			wantFailure: "stream_aborted", wantVisible: false,
			wantUsageStr: "partial",
		},
		{
			name: "missing_done", mode: "missing_done", stream: true,
			wantReason: plugin.FinishReasonFailed, wantType: "request.failed",
			wantFailure: "stream_aborted", wantUsageStr: "reported",
		}, {
			name: "error_after_content", mode: "error", stream: true,
			wantReason: plugin.FinishReasonFailed, wantType: "request.failed",
			wantFailure: "stream_aborted", wantUsageStr: "partial",
		}, {
			name: "invalid_gzip", mode: "invalid_gzip", stream: true, status: 502,
			wantReason: plugin.FinishReasonFailed, wantType: "request.failed",
			wantFailure: "transport_failed", wantUsageStr: "missing",
		}, {
			name: "unsupported_encoding", mode: "encoded", stream: true, status: 502,
			wantReason: plugin.FinishReasonFailed, wantType: "request.failed",
			wantFailure: "transport_failed", wantUsageStr: "missing",
		}, {
			name: "empty_stream", mode: "empty", stream: true, status: 502,
			wantReason: plugin.FinishReasonFailed, wantType: "request.failed",
			wantFailure: "transport_failed", wantUsageStr: "missing",
		}, {
			name: "timeout_before_content", mode: "heartbeat", stream: true, status: 504,
			wantReason: plugin.FinishReasonTimeout, wantType: "request.failed",
			wantFailure: "upstream_timeout", wantUsageStr: "missing",
		}, {
			name: "timeout", mode: "timeout", stream: true, wantReason: plugin.FinishReasonTimeout, wantType: "request.failed", wantFailure: "upstream_timeout", wantUsageStr: "partial",
		}, {
			name: "truncated_json", mode: "truncated", status: 502, wantReason: plugin.FinishReasonFailed, wantType: "request.failed", wantFailure: "transport_failed", wantUsageStr: "reported",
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
			canceled := make(chan struct{}, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if !tc.stream {
					w.Header().Set("Content-Type", "application/json")
					if tc.mode == "truncated" {
						w.Header().Set("Content-Length", "1024")
					}
					if tc.status != 0 && tc.mode != "truncated" {
						w.WriteHeader(tc.status)
					}
					_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if tc.mode == "invalid_gzip" || tc.mode == "encoded" {
					encoding := "gzip"
					if tc.mode == "encoded" {
						encoding = "br"
					}
					w.Header().Set("Content-Encoding", encoding)
					_, _ = io.WriteString(w, chatChunk+"data: [DONE]\n\n")
					return
				}
				w.WriteHeader(http.StatusOK)
				flusher, _ := w.(http.Flusher)
				switch tc.mode {
				case "empty":
					_, _ = io.WriteString(w, ": [DONE]\n\n")
					return
				case "heartbeat":
					_, _ = io.WriteString(w, ": ping\n\n")
					flusher.Flush()
					<-r.Context().Done()
					canceled <- struct{}{}
					return
				case "missing_done":
					// net/http supplies Content-Length for this short response.
					_, _ = io.WriteString(w, chatChunk+chatUsage)
					return
				}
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
				case "client_cancel", "timeout", "host_cancel", "lease":
					<-r.Context().Done()
					canceled <- struct{}{}
				case "error":
					_, _ = io.WriteString(w, `data: {"error":{"message":"interrupted"}}`+"\n\ndata: [DONE]\n\n")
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
			if tc.mode == "lease" {
				admit.loseLease = make(chan struct{})
			}
			observer := &recordingObserver{events: make(chan plugin.Event, 8)}
			server := sseTerminalServer(t, upstream.URL, admit, observer)
			if tc.mode == "timeout" {
				server.StreamIdleTimeout = 100 * time.Millisecond
			}
			if tc.mode == "heartbeat" {
				server.FirstContentTimeout = 150 * time.Millisecond
			}
			handler := server.Handler()
			stop := make(chan context.CancelCauseFunc, 1)
			if tc.hostCause != nil {
				handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					ctx, cancel := context.WithCancelCause(r.Context())
					defer cancel(nil)
					stop <- cancel
					ctx = attempt.WithSendWindow(ctx, time.Millisecond, func() bool { return true })
					server.Handler().ServeHTTP(w, r.WithContext(ctx))
				})
			}
			gateway := httptest.NewServer(handler)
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
			reader := bufio.NewReader(resp.Body)
			hostAbort := tc.hostCause != nil || tc.mode == "lease"
			if tc.mode == "client_cancel" || hostAbort {
				if line, err := reader.ReadString('\n'); err != nil || !strings.HasPrefix(line, "data: ") {
					t.Fatalf("first chunk=%q err=%v", line, err)
				}
				switch {
				case tc.hostCause != nil:
					(<-stop)(tc.hostCause)
				case tc.mode == "lease":
					close(admit.loseLease)
				default:
					cancel()
				}
			}
			data, readErr := io.ReadAll(reader)
			_ = resp.Body.Close()
			if tc.stream {
				switch {
				case tc.mode == "client_cancel":
					if !errors.Is(readErr, context.Canceled) {
						t.Fatalf("cancel read error = %v", readErr)
					}
				case hostAbort:
					if !errors.Is(readErr, io.ErrUnexpectedEOF) || strings.TrimSpace(string(data)) != "" {
						t.Fatalf("host interrupted stream tail=%q err=%v", data, readErr)
					}
				case tc.wantFailure == "stream_aborted" || tc.mode == "timeout":
					if !errors.Is(readErr, io.ErrUnexpectedEOF) || !strings.HasPrefix(string(data), "data: ") ||
						strings.Contains(string(data), "data: [DONE]") || strings.Contains(string(data), "error") {
						t.Fatalf("interrupted stream = %q, err = %v", data, readErr)
					}
				case readErr != nil:
					t.Fatalf("read error = %v", readErr)
				case tc.status != 0 && !strings.Contains(string(data), `"upstream_failed"`):
					t.Fatalf("pre-commit error = %s", data)
				case tc.wantVisible && !strings.HasSuffix(string(data), "data: [DONE]\n\n"):
					t.Fatalf("missing terminal: %s", data)
				}
			}
			if tc.mode == "client_cancel" || tc.mode == "timeout" || tc.mode == "heartbeat" || hostAbort {
				select {
				case <-canceled:
				case <-time.After(2 * time.Second):
					t.Fatal("upstream body still open")
				}
			}
			if err := server.WaitObservers(t.Context()); err != nil {
				t.Fatal(err)
			}

			wantEvents := []string{tc.wantType, "usage"}
			if hostAbort {
				wantEvents = append(wantEvents, "stream.aborted")
			}
			events := awaitTerminalEvents(t, observer, wantEvents...)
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

const (
	chatChunk = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"model-a","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}],"usage":null}` + "\r\n\r\n" +
		`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"model-a","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":null}` + "\r\n\r\n"
	chatUsage = `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"model-a","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}` + "\r\n\r\n"
)

func TestChatGzipUsageAndTerminal(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			want := `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"model-a","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`
			if stream {
				want = "event: message\r\n" + chatChunk + chatUsage + "event: message\r\ndata: [DONE]\r\n\r\n"
			}
			var calls atomic.Int32
			closed := make(chan struct{}, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Header.Get("Accept-Encoding") != "gzip" {
					t.Error("gzip was not negotiated")
				}
				w.Header().Set("Content-Type", "application/json")
				if stream {
					w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				}
				w.Header().Set("Content-Encoding", "gzip")
				gz := gzip.NewWriter(w)
				defer gz.Close()
				_, _ = io.WriteString(gz, want)
				if stream {
					// Leave both gzip and HTTP open past the terminal frame.
					_ = gz.Flush()
					w.(http.Flusher).Flush()
					<-r.Context().Done()
					closed <- struct{}{}
				}
			}))
			defer upstream.Close()
			obs := &recordingObserver{events: make(chan plugin.Event, 16)}
			s := sseTerminalServer(t, upstream.URL, &leaseRecorder{}, obs)
			s.StreamIdleTimeout = 500 * time.Millisecond
			gw := httptest.NewServer(s.Handler())
			defer gw.Close()
			body := fmt.Sprintf(`{"model":"model-a","messages":[{"role":"user","content":"hi"}],"stream":%t}`, stream)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, gw.URL+"/gateway/v1/chat/completions", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "chat.example.test"
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept-Encoding", "gzip")
			resp, err := gw.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Encoding") != "" || string(data) != want || calls.Load() != 1 {
				t.Fatalf("status=%d body=%q headers=%v err=%v calls=%d", resp.StatusCode, data, resp.Header, err, calls.Load())
			}
			if stream {
				select {
				case <-closed:
				case <-time.After(2 * time.Second):
					t.Fatal("upstream body still open after [DONE]")
				}
			}
			events := awaitTerminalEvents(t, obs, "request.completed", "usage")
			u := events["usage"].Payload["usage"].(meta.Usage)
			if u.Availability != meta.UsageReported || u.TotalTokens == nil || *u.TotalTokens != 3 {
				t.Fatalf("usage = %+v", u)
			}
		})
	}
}

func TestChatBoundedStreamUsage(t *testing.T) {
	c := nativeCase{"openai.chat", "/v1/chat/completions", `{"model":"model-a","messages":[{"role":"user","content":"hi"}],"stream":true}`}
	c.run(t, "event: error\ndata: {}\n\n", true, 502)
	c.run(t, "data: broken\n\ndata: [DONE]\n\n", true, 502)
	c.run(t, "data: "+strings.Repeat("x", 1<<20), true, 502)
	padding := strings.Repeat(`data: {"choices":[{"delta":{"content":"`+strings.Repeat("x", 128<<10)+`"}}]}`+"\n\n", 33)
	u := c.run(t, padding+chatChunk+chatUsage+"data: [DONE]\n\n", true, 200)
	if u.Availability != meta.UsageReported || u.TotalTokens == nil || *u.TotalTokens != 3 {
		t.Fatalf("usage after 4 MiB = %+v", u)
	}
}
