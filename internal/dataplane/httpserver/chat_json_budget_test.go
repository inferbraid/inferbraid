package httpserver_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func chatJSONRequest(ctx context.Context, t *testing.T, gw *httptest.Server) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gw.URL+"/gateway/v1/chat/completions", strings.NewReader(`{"model":"model-a"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "chat.example.test"
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestChatJSONBudget(t *testing.T) {
	const limit = 4 << 20
	for _, known := range []bool{true, false} {
		t.Run(fmt.Sprintf("known=%t", known), func(t *testing.T) {
			sizes := []int{limit - 1, limit, limit + 1, 8192, limit + 65536, 128}
			var calls atomic.Int32
			var peer atomic.Value
			health := pipeline.NewPoolHealth(pipeline.PoolHealthOptions{
				FailureThreshold: 1, Cooldown: 100 * time.Millisecond, HalfOpenProbes: 1, SuccessesToRecover: 1,
			})
			payload := func(size int) string {
				const suffix = `","usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`
				const prefix = `{"text":"`
				return prefix + strings.Repeat("x", size-len(prefix)-len(suffix)) + suffix
			}
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := int(calls.Add(1)) - 1
				if i >= len(sizes) {
					t.Error("unexpected replay")
					return
				}
				if i == 0 {
					peer.Store(r.RemoteAddr)
				} else if peer.Load() != r.RemoteAddr {
					t.Error("upstream connection was not reused")
				}
				// Only the large probe should occupy the sole half-open slot.
				// Later requests must run with the pool fully recovered.
				if available := health.Available("pool-a"); available != (sizes[i] != limit+1) {
					t.Errorf("in-flight size=%d pool available=%t", sizes[i], available)
				}
				body := payload(sizes[i])
				w.Header().Set("Content-Type", "application/json")
				if known {
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				}
				w.(http.Flusher).Flush()
				if len(body) == 8192 {
					_, _ = io.WriteString(w, body[:4096])
					w.(http.Flusher).Flush()
					select {
					case <-time.After(850 * time.Millisecond):
					case <-r.Context().Done():
						return
					}
					body = body[4096:]
				}
				_, _ = io.WriteString(w, body)
			}))
			defer up.Close()
			obs := &recordingObserver{events: make(chan plugin.Event, 32)}
			// An allowlisted loopback hostname exercises the reusable transport.
			// Literal IP targets use per-attempt address pinning.
			s := sseTerminalServer(t, strings.Replace(up.URL, "127.0.0.1", "localhost", 1), &leaseRecorder{}, obs)
			s.Client = transport.NewHTTPClientWithOptions(transport.Options{AllowedHosts: []string{"localhost"}, AllowLoopback: true})
			s.Pipeline.Health = health
			s.FirstContentTimeout = 300 * time.Millisecond
			s.RequestTimeout = 5 * time.Second
			gw := httptest.NewServer(s.Handler())
			defer gw.Close()
			for i, size := range sizes {
				if size == limit+1 {
					plan, ok := s.Plan.Load()
					if !ok {
						t.Fatal("missing Chat plan")
					}
					decision, err := s.Pipeline.Decide(t.Context(), pipeline.DecisionRequest{
						Plan: plan, Entry: plan.EntryMatches[0], Route: plan.AuthorizedRoutes[0], RequestID: "trip-chat-pool",
					})
					if err != nil {
						t.Fatal(err)
					}
					decision.RecordTransportFailure()
					if err := decision.Finish(t.Context(), plugin.FinishReasonFailed); err != nil {
						t.Fatal(err)
					}
					if health.Available("pool-a") {
						t.Fatal("transport failure did not open circuit")
					}
					deadline := time.Now().Add(2 * time.Second)
					for !health.Available("pool-a") {
						if time.Now().After(deadline) {
							t.Fatal("pool never became eligible for a half-open probe")
						}
						time.Sleep(5 * time.Millisecond)
					}
				}
				var reused atomic.Bool
				ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused.Store(info.Reused) }})
				resp, err := gw.Client().Do(chatJSONRequest(ctx, t, gw))
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil || resp.StatusCode != 200 || string(body) != payload(size) || calls.Load() != int32(i+1) || reused.Load() != (i > 0) {
					t.Fatalf("size=%d status=%d bytes=%d calls=%d reused=%t err=%v", size, resp.StatusCode, len(body), calls.Load(), reused.Load(), err)
				}
				events := awaitTerminalEvents(t, obs, "request.completed", "usage")
				want := "reported"
				if size > limit {
					want = "missing"
				}
				if got := events["request.completed"].Payload["usageAvailability"]; got != want {
					t.Fatalf("size=%d usage=%v", size, got)
				}
			}
		})
	}
}

func TestChatJSONDeadlines(t *testing.T) {
	for _, mode := range []string{"slow-tail", "first", "total", "cancel", "abort", "late-timeout", "late-cancel"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			started := make(chan struct{})
			stopped := make(chan struct{})
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) != 1 {
					t.Error("replay")
					return
				}
				defer close(stopped)
				w.Header().Set("Content-Type", "application/json")
				w.(http.Flusher).Flush()
				if mode != "first" {
					n := 4096
					if mode == "abort" || strings.HasPrefix(mode, "late-") {
						n = (4 << 20) + 32768
					}
					_, _ = io.WriteString(w, `{"x":"`+strings.Repeat("x", n-6))
					w.(http.Flusher).Flush()
				}
				close(started)
				switch mode {
				case "slow-tail":
					select {
					case <-time.After(850 * time.Millisecond):
						_, _ = io.WriteString(w, `"}`)
					case <-r.Context().Done():
					}
				case "abort":
					panic(http.ErrAbortHandler)
				default:
					<-r.Context().Done()
				}
			}))
			defer up.Close()
			obs := &recordingObserver{events: make(chan plugin.Event, 32)}
			s := sseTerminalServer(t, up.URL, &leaseRecorder{}, obs)
			s.FirstContentTimeout = 300 * time.Millisecond
			s.RequestTimeout = 5 * time.Second
			if mode == "total" || mode == "late-timeout" {
				s.RequestTimeout = 800 * time.Millisecond
			}
			gw := httptest.NewServer(s.Handler())
			defer gw.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "cancel" {
				go func() {
					select {
					case <-started:
						cancel()
					case <-ctx.Done():
					}
				}()
			}
			resp, err := gw.Client().Do(chatJSONRequest(ctx, t, gw))
			var data []byte
			status := 0
			if err == nil {
				status = resp.StatusCode
				if mode == "late-cancel" {
					cancel()
				}
				data, err = io.ReadAll(resp.Body)
				_ = resp.Body.Close()
			}
			terminal, kind := "request.failed", "upstream_timeout"
			switch mode {
			case "slow-tail":
				terminal, kind = "request.completed", ""
				if err != nil || status != 200 || len(data) != 4098 {
					t.Fatalf("slow tail status=%d bytes=%d err=%v", status, len(data), err)
				}
			case "cancel", "late-cancel":
				kind = "client_canceled"
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancel %v", err)
				}
			case "abort", "late-timeout":
				if mode == "abort" {
					kind = "transport_failed"
				}
				if status != 200 || !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("late failure status=%d bytes=%d err=%v", status, len(data), err)
				}
			default:
				if status != 504 || err != nil {
					t.Fatalf("status=%d err=%v", status, err)
				}
			}
			select {
			case <-stopped:
			case <-time.After(2 * time.Second):
				t.Fatal("upstream still active")
			}
			types := []string{terminal}
			if mode != "cancel" {
				types = append(types, "usage")
			}
			events := awaitTerminalEvents(t, obs, types...)
			if strings.HasPrefix(mode, "late-") || mode == "abort" {
				if events[terminal].Payload["usageAvailability"] != "missing" || events["usage"].Payload["clientVisible"] != false {
					t.Fatalf("late failure events %+v", events)
				}
			}
			if calls.Load() != 1 || kind != "" && events[terminal].Payload["failureKind"] != kind {
				t.Fatalf("calls %d terminal %+v", calls.Load(), events[terminal])
			}
		})
	}
}

// Three legal responses over the validation budget must not trip the default
// circuit breaker or suppress the next ordinary request.
func TestChatLargeJSONKeepsPoolHealthy(t *testing.T) {
	const prefix = `{"choices":[{"message":{"role":"assistant","content":"`
	const suffix = `"}}]}`
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		size := (4 << 20) + 1
		if calls.Add(1) == 4 {
			size = 8192
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, prefix+strings.Repeat("x", size-len(prefix)-len(suffix))+suffix)
	}))
	defer up.Close()
	obs := &recordingObserver{events: make(chan plugin.Event, 32)}
	s := sseTerminalServer(t, up.URL, &leaseRecorder{}, obs)
	s.Pipeline.Health = pipeline.NewPoolHealth(pipeline.PoolHealthOptions{})
	for i, size := range []int{4194305, 4194305, 4194305, 8192} {
		rec := sendChat(t, s, `{"model":"model-a"}`)
		if rec.Code != http.StatusOK || rec.Body.Len() != size || calls.Load() != int32(i+1) {
			t.Errorf("request %d status=%d bytes=%d cumulative calls=%d", i+1, rec.Code, rec.Body.Len(), calls.Load())
			continue
		}
		events := awaitTerminalEvents(t, obs, "request.completed", "usage")
		if attempts := events["request.completed"].Payload["attempts"]; attempts != 1 {
			t.Fatalf("attempts=%v", attempts)
		}
	}
}
