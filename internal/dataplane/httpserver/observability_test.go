package httpserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/accesslog"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestGatewayObserverSaturationDoesNotDelayInference(t *testing.T) {
	t.Parallel()
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)
	}))
	t.Cleanup(upstream.Close)

	var observerCalls atomic.Int64
	unblock := make(chan struct{})
	release := sync.OnceFunc(func() { close(unblock) })
	observer := observerFunc(func(context.Context, plugin.Event) {
		observerCalls.Add(1)
		<-unblock // Deliberately ignore cancellation; no extra worker should start.
	})
	server := readinessServer(t, readinessOptions{upstream: upstream.URL, observer: observer})
	var fast atomic.Int64
	server.HostObservers = []plugin.Observer{observerFunc(func(context.Context, plugin.Event) { fast.Add(1) })}
	t.Cleanup(func() {
		release()
		waitForObserverDeliveries(t, server)
	})

	const requests = 40
	done := make(chan int, 1)
	go func() {
		for range requests {
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, chatRequest())
			if rec.Code != http.StatusOK {
				done <- rec.Code
				return
			}
		}
		done <- http.StatusOK
	}()
	if status := receiveObserverTest(t, done); status != http.StatusOK || upstreamCalls.Load() != requests {
		t.Fatalf("status = %d, upstream calls = %d, want 200 and %d", status, upstreamCalls.Load(), requests)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := server.WaitObservers(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("wait with pending deliveries and canceled context = %v", err)
	}

	release()
	waitForObserverDeliveries(t, server)
	if fast.Load() != requests {
		t.Fatalf("fast observer received %d", fast.Load())
	}
	if got := observerCalls.Load(); got != 32 {
		t.Fatalf("observer calls = %d, want 32 of %d deliveries", got, requests*2)
	}
	if got := server.DroppedObserverDeliveries(); got != requests*2-32 {
		t.Errorf("host drops = %d, want %d", got, requests*2-32)
	}
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, chatRequest())
	waitForObserverDeliveries(t, server)
	if rec.Code != http.StatusOK || observerCalls.Load() != 34 || upstreamCalls.Load() != requests+1 {
		t.Fatalf("delivery did not recover: status = %d, observer calls = %d, upstream calls = %d",
			rec.Code, observerCalls.Load(), upstreamCalls.Load())
	}
	if got := server.DroppedObserverDeliveries(); got != requests*2-32 {
		t.Errorf("host drops after recovery = %d, want %d", got, requests*2-32)
	}
}

func TestGatewayObserverRedactsRequestContextAndStateError(t *testing.T) {
	t.Parallel()
	type privateContextKey struct{}
	const secret = "private-observer-test-value"
	type observation struct {
		event    plugin.Event
		value    any
		call     plugin.CallContext
		deadline bool
	}
	observed := make(chan observation, 1)
	observer := observerFunc(func(ctx context.Context, event plugin.Event) {
		_, deadline := ctx.Deadline()
		call, _ := plugin.CallFrom(ctx)
		observed <- observation{event: event, value: ctx.Value(privateContextKey{}), call: call, deadline: deadline}
	})
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		upstreamCalls.Add(1)
	}))
	t.Cleanup(upstream.Close)
	server := readinessServer(t, readinessOptions{upstream: upstream.URL, observer: observer})
	applied, _ := server.Plan.Load()
	applied.AuthorizedRoutes[0].OperationID = "openai.responses"
	server.Plan.Store(applied)
	server.StateStore = rejectingStateStore{err: errors.New(secret)}

	ctx := context.WithValue(t.Context(), privateContextKey{}, secret)
	ctx = plugin.WithCall(ctx, plugin.CallContext{CallID: secret, RequestID: secret})
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://chat.example.test/gateway/v1/responses?private="+secret,
		strings.NewReader(`{"model":"model-a","previous_response_id":"`+secret+`"}`))
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("X-Request-Id", secret)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || upstreamCalls.Load() != 0 {
		t.Fatalf("status = %d upstream calls = %d", rec.Code, upstreamCalls.Load())
	}

	got := receiveObserverTest(t, observed)
	if got.value != nil || got.call.CallID == secret || got.call.RequestID == secret || !got.deadline {
		t.Errorf("observer context inherited request values or missed deadline: %+v", got)
	}
	event := got.event
	if event.Type != "request.failed" || event.RequestID == "" || event.RequestID == secret ||
		got.call.RequestID != event.RequestID || got.call.Mode != plugin.CallModeLive {
		t.Errorf("unexpected event identity: %+v", event)
	}
	if event.Payload["result"] != "state_ref_rejected" || event.Payload["failureKind"] != "state_ref_rejected" ||
		event.Payload["status"] != http.StatusBadRequest || event.Payload["hostRequestId"] != event.RequestID {
		t.Errorf("unexpected safe payload: %+v", event.Payload)
	}
	for _, field := range []string{"headers", "body", "query", "previousResponseId"} {
		if _, ok := event.Payload[field]; ok {
			t.Errorf("unexpected observer field %q", field)
		}
	}
}

func TestGatewayObserverTerminalSubjectAndEndpointAreHostIdentities(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	t.Cleanup(upstream.Close)
	observer := &recordingObserver{events: make(chan plugin.Event, 4)}
	server := readinessServer(t, readinessOptions{upstream: upstream.URL, observer: observer})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"http://chat.example.test/gateway/v1/chat/completions", strings.NewReader(`{"model":"model-a"}`))
	req.Header.Set("Authorization", "Bearer caller-supplied-secret")
	req.Header.Set("X-Request-Id", "caller-supplied-secret")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	waitForObserverDeliveries(t, server)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var terminal plugin.Event
	for len(observer.events) > 0 {
		if event := <-observer.events; event.Type == "request.completed" {
			terminal = event
		}
	}
	if terminal.Type == "" {
		t.Fatal("no terminal event")
	}
	if _, ok := terminal.Payload["subject"]; ok {
		t.Errorf("subject = %#v, want no subject on mounted observers", terminal.Payload["subject"])
	}
	if terminal.Payload["endpointId"] != "endpoint-a" {
		t.Errorf("endpointId = %#v, want the selected endpoint", terminal.Payload["endpointId"])
	}
	if got, ok := terminal.Payload["tsUnixMs"].(int64); !ok || got <= 0 {
		t.Errorf("tsUnixMs = %#v, want request completion time", terminal.Payload["tsUnixMs"])
	}
	encoded, err := json.Marshal(terminal.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "caller-supplied-secret") ||
		strings.Contains(string(encoded), "/v1/chat/completions") ||
		strings.Contains(string(encoded), "chat.example.test") {
		t.Fatalf("terminal payload leaked request context: %s", encoded)
	}
}

func TestGatewayObserverDropsOversizedProjection(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	t.Cleanup(upstream.Close)
	observer := &recordingObserver{events: make(chan plugin.Event, 2)}
	other := &recordingObserver{events: make(chan plugin.Event, 2)}
	server := readinessServer(t, readinessOptions{upstream: upstream.URL, observer: observer})
	applied, _ := server.Plan.Load()
	routeKey := strings.Repeat("x", 1024)
	applied.AuthorizedRoutes[0].RouteKey = routeKey
	stage := applied.Stages[1]
	stage.MountID = "other"
	applied.Stages = append(applied.Stages, stage)
	server.Plan.Store(applied)
	server.Observers[stage.MountID] = other

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://chat.example.test/gateway/v1/chat/completions",
		strings.NewReader(`{"model":"`+routeKey+`"}`))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	waitForObserverDeliveries(t, server)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	// An oversized allowlisted field drops the whole event for every mount;
	// no truncated version of it may reach an observer.
	for _, mount := range []*recordingObserver{observer, other} {
		if len(mount.events) != 0 {
			t.Fatalf("observer received %d events, want the oversized projection dropped", len(mount.events))
		}
	}
	if got := server.DroppedObserverDeliveries(); got != 4 {
		t.Errorf("host drops = %d, want one per mount for the usage and terminal events", got)
	}
}

func TestGatewayObserverIsolatesPayloadAndUsage(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":0}}`)
	}))
	t.Cleanup(upstream.Close)
	mutated := make(chan struct{})
	mutator := observerFunc(func(_ context.Context, event plugin.Event) {
		if event.Type == "usage" {
			event.Payload["poolId"] = "mutated-pool"
			*event.Payload["usage"].(meta.Usage).InputTokens = 99
			close(mutated)
		}
	})
	observed := make(chan plugin.Event, 1)
	other := observerFunc(func(ctx context.Context, event plugin.Event) {
		if event.Type != "usage" {
			return
		}
		select {
		case <-mutated:
			observed <- event
		case <-ctx.Done():
		}
	})
	server := readinessServer(t, readinessOptions{upstream: upstream.URL, observer: mutator})
	applied, _ := server.Plan.Load()
	stage := applied.Stages[1]
	stage.MountID = "other"
	applied.Stages = append(applied.Stages, stage)
	server.Plan.Store(applied)
	server.Observers[stage.MountID] = other
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, chatRequest())
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	event := receiveObserverTest(t, observed)
	usage := event.Payload["usage"].(meta.Usage)
	if event.Payload["poolId"] != "pool-a" || event.Payload["routeKey"] != "model-a" ||
		usage.Availability != meta.UsagePartial || usage.InputTokens == nil || *usage.InputTokens != 0 ||
		usage.OutputTokens != nil || usage.TotalTokens != nil || usage.Semantics != "cumulative" {
		t.Errorf("payload shared across observers or usage lost: %+v, usage = %+v", event.Payload, usage)
	}
}

func TestGatewayObserverPreservesMissingAndNotApplicableUsage(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/responses" {
			_, _ = io.WriteString(w, `{"object":"response","status":"completed","output":[]}`)
			return
		}
		if r.URL.Path == "/v1/messages" {
			_, _ = io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"ok"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	t.Cleanup(upstream.Close)
	for _, tt := range []struct {
		path, operationID string
		availability      meta.UsageAvailability
		clientVisible     bool
	}{
		{"/v1/chat/completions", "openai.chat", meta.UsageMissing, true},
		{"/v1/responses", "openai.responses", meta.UsageMissing, true},
		{"/v1/messages", "anthropic.messages", meta.UsageMissing, true},
	} {
		t.Run(tt.operationID, func(t *testing.T) {
			observer := &recordingObserver{events: make(chan plugin.Event, 2)}
			server := readinessServer(t, readinessOptions{upstream: upstream.URL, observer: observer})
			applied, _ := server.Plan.Load()
			applied.AuthorizedRoutes[0].OperationID = tt.operationID
			server.Plan.Store(applied)
			body := `{"model":"model-a","messages":[{"role":"user","content":"ok"}],"max_tokens":1}`
			if tt.operationID == "openai.responses" {
				body = `{"model":"model-a","input":"ok","store":false}`
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://chat.example.test/gateway"+tt.path, strings.NewReader(body))
			req.Header.Set("Anthropic-Version", "2023-06-01")
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, req)
			waitForObserverDeliveries(t, server)
			if rec.Code != http.StatusOK || len(observer.events) != 2 {
				t.Fatalf("status = %d, observer events = %d", rec.Code, len(observer.events))
			}
			var evt plugin.Event
			for range 2 {
				if got := <-observer.events; got.Type == "usage" {
					evt = got
				}
			}
			usage, ok := evt.Payload["usage"].(meta.Usage)
			if !ok || usage != (meta.Usage{Availability: tt.availability}) ||
				evt.Payload["clientVisible"] != tt.clientVisible {
				t.Errorf("unexpected usage: %+v", evt.Payload)
			}
		})
	}
}

func TestGatewayObserverMatchesCompiledNamespace(t *testing.T) {
	t.Parallel()
	defaultObserver := &recordingObserver{events: make(chan plugin.Event, 1)}
	teamObserver := &recordingObserver{events: make(chan plugin.Event, 1)}
	server := readinessServer(t, readinessOptions{observer: defaultObserver})
	applied, _ := server.Plan.Load()
	applied.EntryMatches[0].Namespace = "team"
	teamMount := applied.Stages[1]
	teamMount.MountID = "team-observer"
	server.Attribution = attribution.New(32)
	teamMount.PluginName = "receiver"
	teamMount.PluginVersion = "version-b"
	teamMount.Namespace = "team"
	teamMount.Scope = "team/entry/chat"
	applied.Stages = append(applied.Stages, teamMount)
	server.Plan.Store(applied)
	server.Observers[teamMount.MountID] = teamObserver

	if status := gatewayModelsStatus(t.Context(), server); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	waitForObserverDeliveries(t, server)
	var phases []string
	for len(server.Attribution.Records()) > 0 {
		r := <-server.Attribution.Records()
		if r.Namespace != "team" || r.Version != "" {
			t.Fatalf("cross-domain or inferred version: %+v", r)
		}
		if r.ReceiverMount != "" {
			if r.ReceiverMount != teamMount.MountID || r.ReceiverVersion != "version-b" || r.EventID == "" {
				t.Fatalf("receiver: %+v", r)
			}
			phases = append(phases, r.Phase)
		}
	}
	if strings.Join(phases, ",") != "selected,dispatch,dispatch_result" {
		t.Fatalf("phases: %v", phases)
	}
	if len(defaultObserver.events) != 0 || len(teamObserver.events) != 1 {
		t.Fatalf("observer deliveries: default = %d, team = %d", len(defaultObserver.events), len(teamObserver.events))
	}
}

func TestGatewayObserverRetainsRuntimeDuringPlanRotationAndClear(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	finishOld := make(chan struct{})
	releaseOld := sync.OnceFunc(func() { close(finishOld) })
	oldReclaimed := make(chan struct{})
	nextStarted := make(chan struct{})
	finishNext := make(chan struct{})
	releaseNext := sync.OnceFunc(func() { close(finishNext) })
	nextReclaimed := make(chan struct{})
	old := observerFunc(func(_ context.Context, _ plugin.Event) {
		close(started)
		<-finishOld
	})
	base := readinessServer(t, readinessOptions{observer: old})
	holder := base.Plan
	applied, _ := holder.Load()
	applied.Revision = "old"
	holder.StoreRuntime(applied, &httpserver.Runtime{Runner: base.Pipeline, Observers: base.Observers}, func() { close(oldReclaimed) })
	server := httpserver.NewWithOptions(base.Pipeline, httpserver.Options{
		PlanRequired: true,
		Pin: func(bool) (*plan.PinnedPlan, func(), error) {
			pinned, ok := holder.PinForRequest()
			if !ok {
				return nil, nil, errors.New("no plan")
			}
			return pinned, pinned.Release, nil
		},
	})
	t.Cleanup(func() {
		releaseOld()
		releaseNext()
		waitForObserverDeliveries(t, server)
	})
	if status := gatewayModelsStatus(t.Context(), server); status != http.StatusOK {
		t.Fatalf("status with old plan = %d", status)
	}
	receiveObserverTest(t, started)
	if got := holder.ActivePins(); got != 0 {
		t.Errorf("active inference pins = %d, want 0", got)
	}

	next := observerFunc(func(_ context.Context, _ plugin.Event) {
		close(nextStarted)
		<-finishNext
	})
	applied.Revision = "next"
	holder.StoreRuntime(applied, &httpserver.Runtime{
		Runner: base.Pipeline, Observers: map[string]plugin.Observer{applied.Stages[1].MountID: next},
	}, func() { close(nextReclaimed) })
	if status := gatewayModelsStatus(t.Context(), server); status != http.StatusOK {
		t.Fatalf("status with new plan = %d", status)
	}
	receiveObserverTest(t, nextStarted)
	holder.Clear()
	select {
	case <-oldReclaimed:
		t.Error("old observer runtime reclaimed while delivery was in flight")
	case <-nextReclaimed:
		t.Error("current observer runtime reclaimed while delivery was in flight")
	default:
	}
	releaseOld()
	receiveObserverTest(t, oldReclaimed)
	releaseNext()
	waitForObserverDeliveries(t, server)
	receiveObserverTest(t, nextReclaimed)
}

type observerFunc func(context.Context, plugin.Event)

func (observerFunc) Close(context.Context) error { return nil }
func (f observerFunc) ConsumeEvents(ctx context.Context, batch plugin.EventBatch) (plugin.EventAck, error) {
	for _, event := range batch.Events {
		f(ctx, event)
	}
	return plugin.EventAck{Accepted: len(batch.Events)}, nil
}

type rejectingStateStore struct {
	protocol.StateStore
	err error
}

func (s rejectingStateStore) ValidateInput(context.Context, protocol.StateRef, protocol.AuthScope) error {
	return s.err
}

func gatewayModelsStatus(ctx context.Context, s *httpserver.Server) int {
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://chat.example.test/gateway/v1/models", nil))
	return rec.Code
}

func receiveObserverTest[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for gateway or observer")
		var zero T
		return zero
	}
}

func waitForObserverDeliveries(t *testing.T, s *httpserver.Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.WaitObservers(ctx); err != nil {
		t.Fatal(err)
	}
}

type domainAuth struct {
	allowingAuth
	domain string
}

func (a domainAuth) Authenticate(context.Context, plugin.AuthInput) (plugin.AuthResult, error) {
	return plugin.AuthResult{Subject: meta.Subject{ID: "principal-" + a.domain, AuthDomain: a.domain}, Attrs: meta.Attrs{"tier": "gold", "private": "secret-" + a.domain}, CredentialHeaders: []string{"Authorization"}}, nil
}

func TestGatewayProjectionMatrix(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":0}}`)
	}))
	defer upstream.Close()
	for _, domain := range []string{"alpha", "beta"} {
		for _, mode := range []string{"off", "host", "mount", "host+mount"} {
			t.Run(domain+"/"+mode, func(t *testing.T) {
				var logs, asyncLog strings.Builder
				var logger plugin.Instance
				opts := readinessOptions{upstream: upstream.URL, accessLog: &logs}
				mounts := []*recordingObserver{{events: make(chan plugin.Event, 4)}, {events: make(chan plugin.Event, 4)}}
				mounted := strings.Contains(mode, "mount")
				if mounted {
					opts.observer = mounts[0]
				}
				s := readinessServer(t, opts)
				s.Pipeline.Authenticators["auth"] = domainAuth{domain: domain}
				if mounted {
					applied, _ := s.Plan.Load()
					stage := applied.Stages[1]
					stage.MountID = "second"
					applied.Stages = append(applied.Stages, stage)
					s.Plan.Store(applied)
					s.Observers[stage.MountID] = mounts[1]
					var err error
					logger, err = (accesslog.Factory{Writer: &asyncLog}).Create(t.Context(), nil)
					if err != nil {
						t.Fatal(err)
					}
					stage.MountID = "access"
					applied.Stages = append(applied.Stages, stage)
					s.Plan.Store(applied)
					s.Observers[stage.MountID] = logger.(plugin.Observer)
				}
				host := &recordingObserver{events: make(chan plugin.Event, 2)}
				hosted := strings.Contains(mode, "host")
				if hosted {
					s.HostObservers = []plugin.Observer{host}
				}
				before := calls.Load()
				secret := "secret-" + domain
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://chat.example.test/gateway/v1/chat/completions", strings.NewReader(`{"model":"model-a","messages":[{"role":"user","content":"`+secret+`"}]}`))
				req.Header.Set("Authorization", "Bearer "+secret)
				req.Header.Set("X-Private", secret)
				req.Header.Set("X-Request-ID", secret)
				req.Header.Set("tier", "forged")
				rec := httptest.NewRecorder()
				s.Handler().ServeHTTP(rec, req)
				waitForObserverDeliveries(t, s)
				if rec.Code != 200 || calls.Load() != before+1 || logs.Len() != 0 {
					t.Fatalf("status=%d calls=%d logs=%d", rec.Code, calls.Load()-before, logs.Len())
				}
				check := func(data string) {
					t.Helper()
					for _, marker := range []string{"principal-", "secret-", "forged", "gold"} {
						if strings.Contains(data, marker) {
							t.Fatalf("private marker %s in public output", marker)
						}
					}
				}
				if mounted {
					if err := logger.Close(t.Context()); err != nil || asyncLog.Len() == 0 {
						t.Fatalf("async log: %v", err)
					}
				}
				check(logs.String() + asyncLog.String() + rec.Body.String())
				if hosted {
					event := receiveObserverTest(t, host.events)
					if event.Payload["subject"] != "principal-"+domain || event.Payload["inputTokens"] != int64(0) {
						t.Fatalf("host correlation or usage missing: %v", event)
					}
					delete(event.Payload, "subject")
					raw, err := json.Marshal(event)
					if err != nil {
						t.Fatal(err)
					}
					check(string(raw))
				}
				if len(host.events) != 0 {
					t.Fatal("unexpected host delivery")
				}
				for _, mount := range mounts {
					if mounted {
						if len(mount.events) != 2 {
							t.Fatalf("deliveries=%d", len(mount.events))
						}
						for len(mount.events) > 0 {
							event := <-mount.events
							raw, err := json.Marshal(event)
							if err != nil {
								t.Fatal(err)
							}
							check(string(raw))
							if event.Type == "request.completed" && event.Payload["inputTokens"] != int64(0) {
								t.Fatal("lost explicit zero")
							}
						}
					} else if len(mount.events) != 0 {
						t.Fatal("unexpected mount delivery")
					}
				}
			})
		}
	}
}

func TestHostIDWithLossAndSpoofedHeaders(t *testing.T) {
	ids := make(chan string, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ids <- r.Header.Get("X-Request-ID")
		w.Header().Add("X-Request-ID", "forged-upstream")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	defer upstream.Close()
	s := readinessServer(t, readinessOptions{upstream: upstream.URL})
	for _, buffer := range []*attribution.Buffer{nil, attribution.New(1)} {
		s.Attribution = buffer
		for _, path := range []string{"/unmatched", "/gateway/v1/chat/completions"} {
			req := httptest.NewRequestWithContext(t.Context(), "POST", "http://chat.example.test"+path, strings.NewReader(`{"model":"model-a"}`))
			req.Header.Set("X-Request-ID", "forged-client")
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			resp := w.Result()
			resp.Body.Close()
			values := resp.Header.Values("X-Request-ID")
			if len(values) != 1 || len(values[0]) != 32 {
				t.Fatalf("IDs %v", values)
			}
			if path == "/unmatched" {
				if resp.StatusCode != 404 || len(ids) != 0 || buffer != nil && len(buffer.Records()) != 0 {
					t.Fatal("unmatched request leaked")
				}
			} else if resp.StatusCode != 200 || len(ids) != 1 || <-ids != values[0] {
				t.Fatalf("status %d ID mismatch", resp.StatusCode)
			}
		}
	}
	if s.Attribution.Dropped() == 0 {
		t.Fatal("expected bounded loss")
	}
}
