// Package httpserver exposes the data-plane inference listener skeleton.
package httpserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/nativejson"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/internal/dataplane/proxy"
	"github.com/inferbraid/inferbraid/internal/dataplane/revocations"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/anthropicmessages"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/gemini"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaichat"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaiembeddings"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaireponses"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/rerank"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// UseCheck is the minimal host-owned view needed to gate one credential use.
// It never carries caller-supplied headers or request bodies.
type UseCheck struct {
	RequestID           string
	CredentialVersionID string
	Namespace           string
	EntryID             string
	RouteKey            string
	SubjectID           string
	PoolID              string
	EndpointID          string
}

// UseGuard is injected by the host and backed by the DP-local revocation view.
// An error means fail closed: the upstream request must not be sent.
type UseGuard interface {
	CheckUse(context.Context, UseCheck) error
}

type attemptUseTracker interface {
	TrackUse(context.Context, UseCheck) (context.Context, func())
}

// Options configures optional data-plane HTTP server behavior.
type Options struct {
	Attribution          *attribution.Buffer
	Plan                 *plan.Holder
	Pin                  func(allowDemo bool) (*plan.PinnedPlan, func(), error)
	PlanRequired         bool
	Listener             string
	Upstream             string // optional base URL for local/demo reverse proxy
	Client               *transport.HTTPClient
	Credentials          map[string]transport.Credential
	MaxBodyBytes         int64
	MaxReplayBufferBytes int64
	// ConnectTimeout bounds target dialing when the server owns the client.
	ConnectTimeout time.Duration
	// FirstContentTimeout bounds the first useful JSON or SSE content.
	FirstContentTimeout time.Duration
	// StreamIdleTimeout bounds SSE gaps after content has started.
	StreamIdleTimeout time.Duration
	// RequestTimeout is the hard whole-request budget, including SSE streams.
	RequestTimeout time.Duration
	// MaxConcurrent and QueueSlots bound admitted work. Zero disables the
	// limiter; QueueSlots is additional waiting capacity, not concurrency.
	MaxConcurrent int
	QueueSlots    int
	MaxQueueWait  time.Duration
	// PoolHealthOptions configures temporary avoidance of faulty pools.
	PoolHealthOptions pipeline.PoolHealthOptions
	// Observers are host-wired, entry-bound observers keyed by compiled mount ID.
	// The process wiring supplies these from the pinned runtime.
	Observers map[string]plugin.Observer
	// HostObservers are process-owned observers (for example telemetry@builtin)
	// that are not selected through Entry publish mounts.
	HostObservers []plugin.Observer
	// UseGuard gates each credential use against the DP-local revocation view.
	UseGuard UseGuard
	// UseGuardRequired fails closed when no guard is wired. Process wiring
	// must enable this once the local revocation view is available.
	UseGuardRequired bool
	// StateStore is an ownership hook for Responses contract tests. Core
	// deployments only publish stateless Responses routes without this store.
	StateStore protocol.StateStore
	// PlanRegistry validates L2 Pick plan types before dispatch (P-06 / I-03).
	PlanRegistry *plans.Registry
	// PlanExecutors registers optional host-side executors for non-default
	// execution plan types (for example, future disaggregated PD plugins).
	PlanExecutors map[string]PlanExecutor
	// AccessLog is deprecated. Formal requests no longer write synchronous
	// access lines; events go only to entry-bound observers.
	AccessLog io.Writer
}

// Server is the data-plane HTTP front door.
type Server struct {
	Attribution          *attribution.Buffer
	Pipeline             *pipeline.Runner
	Plan                 *plan.Holder
	pin                  func(allowDemo bool) (*plan.PinnedPlan, func(), error)
	PlanRequired         bool
	Listener             string
	Upstream             string
	Client               *transport.HTTPClient
	Credentials          map[string]transport.Credential
	MaxBodyBytes         int64
	MaxReplayBufferBytes int64
	FirstContentTimeout  time.Duration
	StreamIdleTimeout    time.Duration
	RequestTimeout       time.Duration
	MaxConcurrent        int
	QueueSlots           int
	Observers            map[string]plugin.Observer
	HostObservers        []plugin.Observer
	UseGuard             UseGuard
	UseGuardRequired     bool
	StateStore           protocol.StateStore
	PlanRegistry         *plans.Registry
	AccessLog            io.Writer
	Mux                  *http.ServeMux

	health           *pipeline.PoolHealth
	slots            chan struct{}
	waiters          chan struct{}
	maxQueueWait     time.Duration
	observerDelivery observerDelivery
	planExecutors    *planExecutorRegistry
}

// Runtime holds the immutable request dependencies published with an execution plan.
type Runtime struct {
	Runner      *pipeline.Runner
	Credentials map[string]transport.Credential
	// Observers are pinned with the plan revision so old in-flight requests
	// keep using the same observer instances during rotation.
	Observers map[string]plugin.Observer
	UseGuard  UseGuard
	// ProtocolUses gates inline built-in protocol work by the compiled mount ID.
	ProtocolUses map[string]func(context.Context) error

	chatOptions      map[string]openaichat.RequestOptions
	protocolBindings map[inlineProtocolBinding]func(context.Context) error
}

// New constructs a data-plane HTTP server.
func New(p *pipeline.Runner) *Server {
	return NewWithOptions(p, Options{})
}

// NewWithOptions constructs a data-plane HTTP server with optional plan gating.
func NewWithOptions(p *pipeline.Runner, opt Options) *Server {
	if p == nil {
		p = pipeline.New()
	}
	s := &Server{
		Pipeline:             p,
		Plan:                 opt.Plan,
		pin:                  opt.Pin,
		PlanRequired:         opt.PlanRequired,
		Listener:             opt.Listener,
		Upstream:             strings.TrimRight(opt.Upstream, "/"),
		Client:               opt.Client,
		Credentials:          opt.Credentials,
		MaxBodyBytes:         opt.MaxBodyBytes,
		MaxReplayBufferBytes: opt.MaxReplayBufferBytes,
		FirstContentTimeout:  opt.FirstContentTimeout,
		StreamIdleTimeout:    opt.StreamIdleTimeout,
		RequestTimeout:       opt.RequestTimeout,
		MaxConcurrent:        opt.MaxConcurrent,
		QueueSlots:           opt.QueueSlots,
		Observers:            opt.Observers,
		Attribution:          opt.Attribution,
		HostObservers:        opt.HostObservers,
		UseGuard:             opt.UseGuard,
		UseGuardRequired:     opt.UseGuardRequired,
		StateStore:           opt.StateStore,
		PlanRegistry:         opt.PlanRegistry,
		planExecutors:        newPlanExecutorRegistry(opt.PlanExecutors),
		AccessLog:            opt.AccessLog,
		Mux:                  http.NewServeMux(),
	}
	if s.PlanRegistry == nil {
		s.PlanRegistry = plans.DefaultRegistry()
	}
	if s.Listener == "" {
		s.Listener = "data"
	}
	if s.MaxBodyBytes <= 0 {
		s.MaxBodyBytes = 4 << 20
	}
	if s.MaxReplayBufferBytes <= 0 {
		s.MaxReplayBufferBytes = 256 << 10
	}
	if s.Client == nil {
		s.Client = transport.NewHTTPClientWithOptions(transport.Options{
			ConnectTimeout: opt.ConnectTimeout,
			RequestTimeout: s.RequestTimeout,
		})
	} else {
		s.Client = s.Client.WithConnectTimeout(opt.ConnectTimeout)
	}
	if s.MaxConcurrent > 0 {
		s.slots = make(chan struct{}, s.MaxConcurrent)
		if s.QueueSlots > 0 {
			s.waiters = make(chan struct{}, s.QueueSlots)
		}
	}
	s.maxQueueWait = opt.MaxQueueWait
	s.health = pipeline.NewPoolHealth(opt.PoolHealthOptions)
	if s.Pipeline != nil {
		s.Pipeline.Health = s.health
	}
	s.Mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	s.Mux.HandleFunc("/", s.handleProxy)
	return s
}

// Handler returns the HTTP handler. Access logging is not part of this path;
// request events are delivered only to observers bound to the matched entry.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", newHostRequestID())
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			s.Mux.ServeHTTP(w, r)
			return
		}
		release, status := s.admit(r.Context())
		if status != 0 {
			writeJSON(w, status, map[string]string{"error": "overloaded", "reason": "admission_queue_full"})
			return
		}
		if release != nil {
			defer release()
		}
		if release == nil || !attempt.CanSend(r.Context()) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "request_not_admitted", "reason": "request_not_admitted"})
			return
		}
		s.Mux.ServeHTTP(w, r)
	})
}

func (s *Server) admit(ctx context.Context) (release func(), status int) {
	if s.slots == nil {
		return func() {}, 0
	}
	select {
	case s.slots <- struct{}{}:
		return func() { <-s.slots }, 0
	default:
	}
	if s.waiters == nil {
		return nil, http.StatusTooManyRequests
	}
	select {
	case s.waiters <- struct{}{}:
	default:
		return nil, http.StatusTooManyRequests
	}
	defer func() { <-s.waiters }()
	var timer <-chan time.Time
	if s.maxQueueWait > 0 {
		t := time.NewTimer(s.maxQueueWait)
		defer t.Stop()
		timer = t.C
	}
	select {
	case s.slots <- struct{}{}:
		return func() { <-s.slots }, 0
	case <-ctx.Done():
		return nil, 0
	case <-timer:
		return nil, http.StatusTooManyRequests
	}
}

func (s *Server) handleProxy(w http.ResponseWriter, r *http.Request) {
	if s.pin != nil {
		pinned, release, err := s.pin(!s.PlanRequired && s.Upstream != "")
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"error": "request_not_admitted", "reason": "request_not_admitted",
			})
			return
		}
		defer release()
		if pinned != nil {
			runtime, ok := pinned.Runtime().(*Runtime)
			if !ok {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "plan_runtime_unavailable"})
				return
			}
			s.handleConfigured(w, r, pinned, runtime)
			return
		}
	} else if pinned, ok := s.Plan.PinForRequest(); ok {
		defer pinned.Release()
		s.handleConfigured(w, r, pinned, &Runtime{Runner: s.Pipeline, Credentials: s.Credentials})
		return
	} else if s.PlanRequired {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "plan_not_applied", "reason": "plan_not_applied",
		})
		return
	}
	if s.Upstream != "" {
		target, err := url.JoinPath(s.Upstream, r.URL.EscapedPath())
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		if q := r.URL.RawQuery; q != "" {
			target += "?" + q
		}
		tracked := &commitWriter{ResponseWriter: w}
		if _, err := proxy.Forward(r.Context(), s.Client, tracked, r, target); err != nil && !tracked.committed {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		}
		return
	}
	res, err := s.Pipeline.Run(r.Context(), &pipeline.Request{
		ID:     w.Header().Get("X-Request-Id"),
		Path:   r.URL.Path,
		Method: r.Method,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	payload := map[string]any{
		"message": res.Message,
		"stages":  res.Stages,
	}
	if res.SendState != "" {
		payload["send_state"] = res.SendState
	}
	writeJSON(w, res.StatusCode, payload)
}

func (s *Server) handleConfigured(w http.ResponseWriter, r *http.Request, pinned *plan.PinnedPlan, runtime *Runtime) {
	requestCtx, releaseUses := pluginruntime.WithPluginUseTracking(r.Context())
	defer releaseUses()
	r = r.WithContext(requestCtx)
	applied := pinned.Plan()
	start := time.Now()
	writer := &eventWriter{ResponseWriter: w, status: http.StatusOK}
	w = writer

	entry, ok := pipeline.MatchEntry(applied.EntryMatches, s.Listener, r.Host, r.URL.Path)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "entry_not_found"})
		return
	}
	requestID := w.Header().Get("X-Request-Id")
	var facts *attribution.Trace
	if s.Attribution != nil {
		facts = &attribution.Trace{Pins: applied.PluginVersions, Buffer: s.Attribution, Base: attribution.Record{Namespace: entry.Namespace, ReleaseGroup: applied.ReleaseGroup, Revision: applied.Revision, Digest: applied.Digest, InstanceID: pinned.InstanceID, SessionGeneration: pinned.SessionGeneration, RequestID: requestID}}
		facts.Stage(planv1.Stage{}, 0, "matched", "")
	}
	observers := runtime.Observers
	if observers == nil {
		observers = s.Observers
	}
	mounts := observerMounts(applied, entry, observers)
	var hostSubject string
	trace := &requestTrace{releaseGroup: applied.ReleaseGroup}
	emit := func(event observerEvent) {
		event.facts = facts
		if facts != nil {
			if event.id == "" {
				event.id = newHostRequestID()
			}
			rec := facts.Base
			rec.EventID, rec.EventType, rec.AttemptID = event.id, event.kind, event.attemptID
			rec.FailureKind = event.failureKind
			rec.Phase, rec.Result, rec.PoolID, rec.EndpointID = "event", event.result, event.poolID, event.endpointID
			facts.Publish(rec)
		}
		s.emitObservers(pinned, mounts, event)
	}
	emitRequest := func(eventType, result, failureKind, poolID string, attempts int) {
		event := observerEvent{
			kind: eventType, requestID: requestID, namespace: entry.Namespace, entryID: entry.EntryID,
			listener: s.Listener, status: writer.status, durationMs: time.Since(start).Milliseconds(),
			tsUnixMs: time.Now().UTC().UnixMilli(),
			result:   result, failureKind: failureKind, poolID: poolID, attempts: attempts,
		}
		event = enrichTerminalEvent(event, trace, eventType)
		// Only host telemetry may correlate a terminal event with its caller.
		event.facts = facts
		if facts != nil {
			event.id = newHostRequestID()
		}
		emit(event)
		if eventType == requestCompleted || eventType == requestFailed {
			s.emitHostObservers(pinned, event, hostSubject)
		}
	}

	authResult, err := runtime.Runner.AuthenticateTracked(r.Context(), facts, applied.Stages, entry, r.Header, firstQueryValues(r.URL.Query()))
	if writeRevokedResponse(r.Context(), w) {
		emitRequest(requestFailed, "version_revoked", "version_revoked", "", 0)
		return
	}
	if err != nil {
		writeKernelError(w, err)
		emitRequest(requestFailed, "auth_failed", "auth_failed", "", 0)
		return
	}
	hostSubject = authResult.Subject.ID
	if err := runtime.trackProtocolUse(r.Context(), applied.Stages, entryProtocolBinding(entry), facts, 0); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "protocol_unavailable"})
		emitRequest(requestFailed, "protocol_unavailable", "protocol_unavailable", "", 0)
		return
	}
	requestPath := stripEntryPrefix(r.URL.Path, entry.PathPrefix)
	operationID := identifyOperation(r.Method, requestPath)
	if operationID == "openai.models" {
		s.handleModelsList(w, applied, entry, authResult.AllowedModels)
		emitRequest(requestCompleted, "completed", "", "", 0)
		return
	}
	if operationID == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "operation_not_found"})
		emitRequest(requestFailed, "operation_not_found", "operation_not_found", "", 0)
		return
	}

	body, err := readBoundedBody(r.Body, s.MaxBodyBytes)
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body_too_large"})
		emitRequest(requestFailed, "body_too_large", "body_too_large", "", 0)
		return
	}
	replayable := int64(len(body)) <= s.MaxReplayBufferBytes

	routeKey, previousResponseID, err := extractRouteKey(entry.MatchMode, requestPath, body)
	var generationStream bool
	if operationID == gemini.Operation {
		routeKey, generationStream, _ = gemini.ParsePath(requestPath)
		if (!generationStream && r.URL.RawQuery != "") || (generationStream && r.URL.RawQuery != "alt=sse") || gemini.Validate(body) != nil {
			err = errors.New("invalid_generation_request")
		}
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		emitRequest(requestFailed, "invalid_request", "invalid_request", "", 0)
		return
	}
	if strings.TrimSpace(routeKey) == "" && entry.MatchMode != "passthrough" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "model_required"})
		emitRequest(requestFailed, "model_required", "model_required", "", 0)
		return
	}
	if entry.MatchMode == "passthrough" && routeKey == "" {
		routeKey = "*"
	}
	route, err := pipeline.AuthorizeRouteInNamespace(applied.AuthorizedRoutes, entry.Namespace, entry.EntryID, routeKey, operationID, authResult.AllowedModels)
	if err != nil {
		writeKernelError(w, err)
		emitRequest(requestFailed, "route_not_found", "route_not_found", "", 0)
		return
	}
	trace.routeKey = route.RouteKey
	trace.operationID = operationID

	var chat openaichat.Request
	if operationID == "openai.chat" {
		chat, err = openaichat.ParseRequest(body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_chat"})
			emitRequest(requestFailed, "invalid_request", "invalid_request", "", 0)
			return
		}
	}
	if (generationStream || chat.Stream) && !slices.Contains(route.RequiredCapabilities, "streaming") {
		route.RequiredCapabilities = append(append([]string(nil), route.RequiredCapabilities...), "streaming")
	}
	var newStream func() *nativejson.Stream
	var transformJSON func([]byte) ([]byte, error)
	var validateJSON func([]byte) error
	if operationID == "openai.chat" && !chat.Stream {
		validateJSON = openaichat.ValidateResponse
	}
	if operationID == gemini.Operation {
		if generationStream {
			newStream = gemini.NewStream
		} else {
			transformJSON = gemini.ValidateResponse
		}
	}
	if operationID == "anthropic.messages" {
		required, validationErr := anthropicmessages.NativeCapabilities(body, r.Header)
		if validationErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_messages"})
			emitRequest(requestFailed, "invalid_request", "invalid_request", "", 0)
			return
		}
		route.RequiredCapabilities = append(append([]string(nil), route.RequiredCapabilities...), required...)
		if slices.Contains(required, "streaming") {
			newStream = anthropicmessages.NewStream
		} else {
			transformJSON = anthropicmessages.ValidateResponse
		}
	}
	if operationID == "rerank.v1" {
		var validationErr error
		transformJSON, validationErr = rerank.ResponseValidator(body)
		if validationErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_rerank"})
			emitRequest(requestFailed, "invalid_request", "invalid_request", "", 0)
			return
		}
	}
	if operationID == "openai.embeddings" {
		count, validationErr := openaiembeddings.BatchSize(body)
		if validationErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_embeddings"})
			emitRequest(requestFailed, "invalid_request", "invalid_request", "", 0)
			return
		}
		transformJSON = func(raw []byte) ([]byte, error) { return openaiembeddings.OrderResponse(raw, count, routeKey) }
	}
	if previousResponseID != "" && operationID == "openai.responses" {
		decision := protocol.ValidateInputRef(r.Context(), s.StateStore, protocol.StateRef{
			OpaqueID: previousResponseID, Domain: "responses", OwnerID: "gateway",
			Generation: "1", AuthScope: protocol.AuthScope{
				Namespace: entry.Namespace, RouteKey: routeKey, SubjectID: authResult.Subject.ID,
				Domain: "responses",
			},
		}, protocol.AuthScope{
			Namespace: entry.Namespace, RouteKey: routeKey, SubjectID: authResult.Subject.ID,
			Domain: "responses",
		})
		if !decision.OK || !decision.UpstreamIntent {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "state_ref_rejected", "reason": decision.Reason,
			})
			emitRequest(requestFailed, "state_ref_rejected", stateObserverFailureKind(decision.Reason), "", 0)
			return
		}
	}

	if operationID == "openai.responses" {
		required, validationErr := openaireponses.StatelessCapabilities(body)
		if slices.Contains(required, "streaming") {
			newStream = openaireponses.NewStream
		} else {
			transformJSON = openaireponses.ValidateResponse
		}
		if validationErr != nil || r.URL.RawQuery != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "stateless_responses_only"})
			emitRequest(requestFailed, "invalid_request", "invalid_request", "", 0)
			return
		}
		route.RequiredCapabilities = append(append([]string(nil), route.RequiredCapabilities...), required...)
	}
	if attempt.Guarded(r.Context()) && !attempt.CanSend(r.Context()) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "request_not_admitted"})
		emitRequest(requestFailed, "not_admitted", "authorization_expired", "", 0)
		return
	}
	decision, err := runtime.Runner.Decide(r.Context(), pipeline.DecisionRequest{
		Trace: facts, Plan: applied, Entry: entry, Route: route,
		Meta: meta.RequestMeta{
			OperationID: operationID, RouteKey: route.RouteKey,
			RequiredCaps: append([]string(nil), route.RequiredCapabilities...),
		},
		Subject: authResult.Subject, Attrs: authResult.Attrs, RequestID: requestID,
		Affinity: sessionDigest(r.Header, authResult.CredentialHeaders, entry.Namespace, authResult.Subject.ID, routeKey),
	})
	if err != nil {
		if writeRevokedResponse(r.Context(), w) {
			emitRequest(requestFailed, "version_revoked", "version_revoked", "", 0)
			return
		}
		writeKernelError(w, err)
		failureKind := pipeline.RoutingFailureReason(err)
		if failureKind == "" {
			failureKind = "no_eligible_target"
		}
		emitRequest(requestFailed, "not_admitted", failureKind, "", 0)
		return
	}
	finishReason := plugin.FinishReasonFailed
	defer func() {
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
		defer cancel()
		_ = decision.Finish(finishCtx, finishReason)
	}()

	resultLabel := "upstream_failed"
	failureKind := ""
	poolID := ""
	attempts := 0
	defer func() {
		if resultLabel == "completed" {
			emitRequest(requestCompleted, resultLabel, "", poolID, attempts)
			return
		}
		emitRequest(requestFailed, resultLabel, failureKind, poolID, attempts)
	}()

	client := s.Client
	if s.RequestTimeout > 0 {
		client = client.WithRequestTimeout(s.RequestTimeout)
	}
	var leaseCtx context.Context
	var proxyResult proxy.Result
	var proxyErr error
	var emitCapturedUsage func()
	for {
		if err := r.Context().Err(); err != nil {
			finishReason, failureKind, resultLabel = plugin.FinishReasonCanceled, "client_canceled", "client_canceled"
			if writeRevokedResponse(r.Context(), w) {
				failureKind, resultLabel = "version_revoked", "version_revoked"
			}
			return
		}
		if facts != nil {
			rec := facts.Base
			rec.AttemptID = fmt.Sprintf("%s/attempt/%d", requestID, decision.Attempt+1)
			rec.EndpointGeneration = decision.Endpoint.Generation
			rec.Phase, rec.PoolID, rec.EndpointID = "target_selected", decision.Pool.ID, decision.Endpoint.ID
			facts.Publish(rec)
		}
		validatedPlan, authorizedEndpoints, planExecutor, planErrCode, planErrReason := s.validateDecisionPlan(decision)
		if planErrCode != "" {
			failureKind, resultLabel = planErrCode, planErrCode
			payload := map[string]string{
				"error":    planErrCode,
				"planType": decision.PlanType,
			}
			if planErrReason != "" {
				payload["reason"] = planErrReason
			}
			writeJSON(w, http.StatusServiceUnavailable, payload)
			return
		}
		if err := runtime.trackProtocolUse(r.Context(), applied.Stages, poolProtocolBinding(decision.Pool), facts, decision.Attempt+1); err != nil {
			failureKind, resultLabel = "protocol_unavailable", "protocol_unavailable"
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "protocol_unavailable"})
			return
		}
		decisionBody := body
		if operationID == "openai.chat" {
			opts, configErr := runtime.poolChatOptions(applied.Stages, decision.Pool.ProtocolMountID)
			if configErr != nil {
				failureKind, resultLabel = "protocol_unavailable", "protocol_unavailable"
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "protocol_unavailable"})
				return
			}
			decisionBody, err = chat.UpstreamBody(decision.Pool.UpstreamModel, opts)
		} else if operationID != gemini.Operation && decision.Pool.UpstreamModel != "" {
			decisionBody, err = replaceJSONModel(body, decision.Pool.UpstreamModel)
		}
		if err != nil {
			failureKind, resultLabel = "invalid_json", "invalid_request"
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
			return
		}
		var upstreamURL string
		if planExecutor == nil {
			targetPath, prefix := r.URL.Path, entry.PathPrefix
			if operationID == gemini.Operation {
				targetPath, err = gemini.Target(requestPath, decision.Pool.UpstreamModel)
				if err != nil {
					failureKind, resultLabel = "invalid_target", "invalid_target"
					writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "invalid_target"})
					return
				}
				prefix = "/"
			}
			upstreamURL, err = buildTargetURL(decision.Endpoint.Address, prefix, targetPath, r.URL.RawQuery, decision.Pool.Capabilities["pathRewrite"])
			if err != nil {
				failureKind, resultLabel = "invalid_target", "invalid_target"
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "invalid_target"})
				return
			}
		}
		guard := runtime.UseGuard
		if guard == nil {
			guard = s.UseGuard
		}
		if guard == nil && s.UseGuardRequired {
			failureKind, resultLabel = "use_guard_unavailable", "use_guard_unavailable"
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "use_guard_unavailable"})
			return
		}
		check := UseCheck{
			RequestID: requestID, CredentialVersionID: decision.Pool.CredentialVersionID,
			Namespace: entry.Namespace, EntryID: entry.EntryID, RouteKey: route.RouteKey,
			SubjectID: authResult.Subject.ID, PoolID: decision.Pool.ID, EndpointID: decision.Endpoint.ID,
		}
		if guard != nil {
			if planExecutor != nil && len(validatedPlan.Targets) > 0 {
				for _, target := range validatedPlan.Targets {
					targetCheck := check
					targetCheck.EndpointID = target.EndpointID
					if err = guard.CheckUse(r.Context(), targetCheck); err != nil {
						failureKind, resultLabel = "credential_revoked", "credential_revoked"
						writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "credential_revoked"})
						return
					}
				}
			} else if err = guard.CheckUse(r.Context(), check); err != nil {
				failureKind, resultLabel = "credential_revoked", "credential_revoked"
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "credential_revoked"})
				return
			}
		}
		credential, err := credentialFor(decision.Pool, runtime.Credentials)
		if err != nil {
			failureKind, resultLabel = "credential_unavailable", "credential_unavailable"
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		leaseCtx = decision.MaintainLeases(r.Context())
		if !attempt.CanSend(leaseCtx) {
			finishReason, failureKind, resultLabel = plugin.FinishReasonTimeout, "lease_unavailable", "lease_unavailable"
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "lease_unavailable"})
			return
		}
		attemptCtx, releaseAttempt := leaseCtx, func() {}
		if tracker, ok := guard.(attemptUseTracker); ok && check.CredentialVersionID != "" {
			attemptCtx, releaseAttempt = tracker.TrackUse(leaseCtx, check)
		}
		outbound := r.Clone(attemptCtx)
		outbound.Header.Set("X-Request-Id", requestID)
		if operationID != "anthropic.messages" {
			outbound.Header.Del("Anthropic-Version")
		}
		var validation *nativejson.Stream
		var validateFrame func(string) (bool, error)
		if newStream != nil {
			validation = newStream()
		} else if chat.Stream && planExecutor == nil {
			validation = openaichat.NewStream()
		}
		if validation != nil {
			validation.Usage.Availability = meta.UsageMissing
			validateFrame = validation.Frame
		}
		outbound.Body = io.NopCloser(bytes.NewReader(decisionBody))
		outbound.ContentLength = int64(len(decisionBody))
		outbound.GetBody = nil
		attemptID := fmt.Sprintf("%s/attempt/%d", requestID, decision.Attempt+1)
		attemptNo := decision.Attempt + 1
		var usagePayload []byte
		var usageStream, usageSeen bool
		usageSink := func(payload []byte, stream bool) {
			usagePayload, usageStream, usageSeen = payload, stream, true
		}
		emitCapturedUsage = func() {
			if !usageSeen {
				return
			}
			usage := meta.Usage{Availability: meta.UsageNotApplicable}
			switch operationID {
			case gemini.Operation:
				usage = gemini.Usage(usagePayload, usageStream)
			case "openai.embeddings":
				usage = openaiembeddings.Usage(usagePayload)
			case "openai.chat":
				usage, _ = meta.ParseOpenAIChatUsage(usagePayload, usageStream)
			case "openai.responses":
				usage, _ = meta.ParseOpenAIResponsesUsage(usagePayload, usageStream)
			case "anthropic.messages":
				usage, _ = meta.ParseAnthropicMessagesUsage(usagePayload, usageStream)
			}
			if validation != nil && usageStream && proxyResult.StatusCode >= 200 && proxyResult.StatusCode < 300 {
				usage = validation.Usage
			}
			trace.captureUsage(usage)
			emitUsage(emit, requestID, attemptID, entry, route, decision.Pool.ID, resultLabel, usage)
		}
		var unbind func()
		if attempt.Guarded(attemptCtx) {
			unbind = proxy.BindAttemptWrites(attemptCtx, w)
		}
		if planExecutor != nil {
			proxyResult, proxyErr = planExecutor.Execute(attemptCtx, PlanExecutionRequest{
				RequestID: requestID, AttemptID: attemptID, Attempt: attemptNo,
				Entry: entry, Route: route, Pool: decision.Pool, Decision: decision,
				Validated: validatedPlan, AuthorizedEndpoints: authorizedEndpoints,
				Body: decisionBody, Request: outbound, ResponseWriter: w,
				Client: client, Credential: credential, CallerAuthFields: authResult.CredentialHeaders,
				Revalidate: func(endpointID, generation string) bool {
					ep, ok := authorizedEndpoints[endpointID]
					if !ok || ep.Generation != generation {
						return false
					}
					if guard != nil {
						targetCheck := check
						targetCheck.EndpointID = endpointID
						if guard.CheckUse(attemptCtx, targetCheck) != nil {
							return false
						}
					}
					if decision.Pool.DiscoveryBindingID != "" {
						return runtime.Runner.RecheckPoolEndpoint(
							applied.ReleaseGroup, decision.Pool, endpointID, generation, ep.Address,
						)
					}
					return staticEndpointAuthorized(decision.Pool, endpointID, generation, ep.Address)
				},
				UsageSink: usageSink, FirstContentTimeout: s.FirstContentTimeout,
				StreamIdleTimeout: s.StreamIdleTimeout, TotalTimeout: s.RequestTimeout, Replayable: replayable,
			})
		} else {
			proxyResult, proxyErr = proxy.ForwardAttempt(attemptCtx, client, w, outbound, proxy.AttemptOptions{
				TargetURL: upstreamURL, TargetID: decision.Endpoint.ID, TargetGeneration: decision.Endpoint.Generation,
				RequireHTTPS: decision.Pool.Kind == "external",
				Revalidate: func(endpointID, generation string) bool {
					if guard != nil && guard.CheckUse(attemptCtx, check) != nil {
						return false
					}
					if decision.Pool.DiscoveryBindingID != "" {
						return runtime.Runner.RecheckPoolEndpoint(
							applied.ReleaseGroup, decision.Pool, endpointID, generation, decision.Endpoint.Address,
						)
					}
					return staticEndpointAuthorized(decision.Pool, endpointID, generation, decision.Endpoint.Address)
				},
				Credential: credential, FirstContentTimeout: s.FirstContentTimeout,
				CallerAuthFields: authResult.CredentialHeaders, HostRequestID: requestID,
				StreamIdleTimeout: s.StreamIdleTimeout, Replayable: replayable,
				TotalTimeout: s.RequestTimeout, UsageSink: usageSink, TransformJSON: transformJSON, ValidateFrame: validateFrame,
				ValidateJSON: validateJSON,
			})
		}
		if unbind != nil {
			unbind()
		}
		if facts != nil {
			record := facts.Base
			record.AttemptID, record.PoolID, record.EndpointID = attemptID, decision.Pool.ID, decision.Endpoint.ID
			record.Phase, record.Result = "send", string(proxyResult.Evidence.State)
			facts.Publish(record)
		}
		revoked := errors.Is(context.Cause(attemptCtx), revocations.ErrRevoked)
		releaseAttempt()
		poolID, attempts = decision.Pool.ID, attemptNo
		if revoked && !proxyResult.Committed {
			finishReason, failureKind, resultLabel = plugin.FinishReasonCanceled, "version_revoked", "version_revoked"
			trace.recordFailure(decision.Pool.ID, failureKind)
			trace.endpointID = decision.Endpoint.ID
			emitAttemptFailure(emit, requestID, attemptID, entry, route, decision.Pool.ID, failureKind)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "version_revoked"})
			return
		}
		// Commitment forbids replay, but does not establish a successful
		// completion. Keep the actual HTTP status and any captured usage even
		// when the transport or protocol reports a late error.
		if proxyResult.Committed || proxyErr == nil {
			trace.endpointID = decision.Endpoint.ID
			if proxyResult.Stream && proxyResult.FirstContentLatency > 0 {
				trace.captureFirstToken(proxyResult.FirstContentLatency.Milliseconds(), true)
				emitFirstToken(emit, requestID, attemptID, entry, route, decision.Pool.ID, proxyResult.FirstContentLatency)
			}
			// A disconnect may surface as a write error while sending a
			// buffered JSON prefix, before the next upstream read.
			clientDisconnected := validateJSON != nil && proxyErr != nil && errors.Is(r.Context().Err(), context.Canceled)
			hostCanceled := false
			switch {
			case errors.Is(context.Cause(leaseCtx), attempt.ErrAuthorizationExpired):
				finishReason, failureKind, hostCanceled = plugin.FinishReasonCanceled, "authorization_expired", true
			case revoked:
				finishReason, failureKind, hostCanceled = plugin.FinishReasonCanceled, "version_revoked", true
			case errors.Is(context.Cause(leaseCtx), pipeline.ErrLeaseUnavailable), errors.Is(context.Cause(leaseCtx), attempt.ErrLeaseLost):
				finishReason, failureKind, hostCanceled = plugin.FinishReasonTimeout, "lease_unavailable", true
			case errors.Is(proxyErr, context.Canceled) || clientDisconnected:
				finishReason, failureKind = plugin.FinishReasonCanceled, "client_canceled"
			case errors.Is(proxyErr, context.DeadlineExceeded):
				finishReason, failureKind = plugin.FinishReasonTimeout, "upstream_timeout"
			case proxyResult.StatusCode >= 500:
				finishReason, failureKind = plugin.FinishReasonFailed, "upstream_http_error"
			case proxyResult.StatusCode >= 400:
				finishReason, failureKind = plugin.FinishReasonFailed, "business_rejected"
			case proxyErr != nil || proxyResult.StreamAborted:
				finishReason, failureKind = plugin.FinishReasonFailed, classifyFailure(proxyResult, proxyErr)
			default:
				decision.RecordSuccess()
				finishReason, resultLabel = plugin.FinishReasonCompleted, "completed"
				emitCapturedUsage()
				return
			}
			resultLabel = failureKind
			trace.recordFailure(decision.Pool.ID, failureKind)
			emitAttemptFailure(emit, requestID, attemptID, entry, route, decision.Pool.ID, failureKind)
			// The proxy cannot tell a caller disconnect from a host cancellation.
			// Only the latter needs an explicit reset of a still-open client stream.
			hostAbort := hostCanceled && proxyResult.Committed && proxyResult.Stream
			if proxyResult.StreamAborted || hostAbort {
				emit(attemptEvent(streamAborted, requestID, attemptID, entry, route, decision.Pool.ID))
			}
			emitCapturedUsage()
			// Once a large JSON response has been committed, normal return
			// would turn a truncated chunked body into a clean downstream EOF.
			jsonAbort := validateJSON != nil && planExecutor == nil && proxyResult.Committed && proxyErr != nil
			if jsonAbort || hostAbort || (validation != nil && proxyResult.StreamAborted) {
				panic(http.ErrAbortHandler)
			}
			return
		}
		kind := classifyFailure(proxyResult, proxyErr)
		if errors.Is(context.Cause(leaseCtx), attempt.ErrAuthorizationExpired) {
			kind = "authorization_expired"
		}
		if errors.Is(context.Cause(leaseCtx), attempt.ErrLeaseLost) {
			kind = "lease_unavailable"
		}
		failureKind, resultLabel = kind, "upstream_failed"
		switch {
		case errors.Is(proxyErr, context.Canceled):
			finishReason = plugin.FinishReasonCanceled
		case errors.Is(proxyErr, context.DeadlineExceeded):
			finishReason = plugin.FinishReasonTimeout
		}
		trace.recordFailure(decision.Pool.ID, kind)
		trace.endpointID = decision.Endpoint.ID
		emitAttemptFailure(emit, requestID, attemptID, entry, route, decision.Pool.ID, kind)
		if !proxyResult.BusinessRejected && !errors.Is(proxyErr, context.Canceled) {
			decision.RecordTransportFailure()
		}

		policy := attempt.ReplayPolicy{
			MaxReplayBytes: s.MaxReplayBufferBytes, ReplayBytes: int64(len(decisionBody)),
			RemainingAttempts:   decision.AttemptBudget - attemptNo,
			WithinDeadline:      attempt.CanSend(leaseCtx),
			DownstreamCommitted: proxyResult.Committed,
		}
		if !attempt.CanReplay(proxyResult.Evidence, policy) {
			break
		}
		next, failoverErr := runtime.Runner.Failover(r.Context(), decision, kind)
		if failoverErr != nil {
			break
		}
		decision = next
	}

	emitCapturedUsage()
	if writeRevokedResponse(r.Context(), w) {
		finishReason, failureKind, resultLabel = plugin.FinishReasonCanceled, "version_revoked", "version_revoked"
		return
	}
	status := http.StatusBadGateway
	switch {
	case errors.Is(proxyErr, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
	case resultEvidenceRejected(proxyResult) || errors.Is(proxyErr, attempt.ErrTargetRejected) ||
		errors.Is(context.Cause(leaseCtx), pipeline.ErrLeaseUnavailable) || !attempt.CanSend(leaseCtx):
		status = http.StatusServiceUnavailable
	case proxyResult.BusinessRejected && proxyResult.StatusCode > 0:
		status = proxyResult.StatusCode
	}
	writeJSON(w, status, map[string]any{
		"error":                    "upstream_failed",
		"send_state":               proxyResult.Evidence.State,
		"upstream_not_sent_reason": proxyResult.Evidence.NotSentReason,
	})
}

func writeRevokedResponse(ctx context.Context, w http.ResponseWriter) bool {
	if !errors.Is(context.Cause(ctx), revocations.ErrRevoked) {
		return false
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "version_revoked"})
	return true
}

func credentialFor(pool planv1.BackendPool, credentials map[string]transport.Credential) (*transport.Credential, error) {
	if pool.CredentialVersionID != "" {
		value, found := credentials[pool.CredentialVersionID]
		if !found {
			return nil, errors.New("credential_unavailable")
		}
		return &value, nil
	}
	if pool.UpstreamAuth != "none" && pool.Kind == "external" {
		return nil, errors.New("upstream_auth_unspecified")
	}
	return nil, nil
}

func classifyFailure(result proxy.Result, err error) string {
	if errors.Is(err, openaireponses.ErrIncomplete) {
		return "upstream_incomplete"
	}
	if result.BusinessRejected {
		return "business_rejected"
	}
	if errors.Is(err, context.Canceled) {
		return "client_canceled"
	}
	if result.Evidence.State == plugin.SendStateNotSent {
		return "upstream_not_sent"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "upstream_timeout"
	}
	if result.StreamAborted {
		return "stream_aborted"
	}
	return "transport_failed"
}

func resultEvidenceRejected(result proxy.Result) bool {
	return result.Evidence.NotSentReason == attempt.NotSentTargetRejected ||
		result.Evidence.NotSentReason == attempt.NotSentAddressDenied ||
		result.Evidence.NotSentReason == attempt.NotSentTargetChanged
}

func newHostRequestID() string {
	buffer := make([]byte, 16)
	_, _ = rand.Read(buffer)
	return hex.EncodeToString(buffer)
}

func (s *Server) handleModelsList(
	w http.ResponseWriter,
	applied planv1.Plan,
	entry planv1.EntryMatch,
	allowed *[]string,
) {
	catalog := make([]protocol.ModelInfo, 0)
	seen := make(map[string]struct{})
	for _, route := range applied.AuthorizedRoutes {
		if route.EntryID != entry.EntryID {
			continue
		}
		if _, ok := seen[route.RouteKey]; ok {
			continue
		}
		seen[route.RouteKey] = struct{}{}
		catalog = append(catalog, protocol.ModelInfo{ID: route.RouteKey})
	}
	body, upstreamFetch, err := protocol.EncodeModelsList(protocol.ModelsListRequest{
		Catalog: catalog, AllowedModels: allowed,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "models_encode_failed"})
		return
	}
	if upstreamFetch {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "models_must_not_fetch_upstream"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func extractRouteKey(matchMode, requestPath string, body []byte) (routeKey, previousResponseID string, err error) {
	switch matchMode {
	case "by_path", "passthrough":
		routeKey = requestPath
		if matchMode == "passthrough" {
			routeKey = "*"
		}
		if len(body) == 0 {
			return routeKey, "", nil
		}
		var payload map[string]any
		if unmarshalErr := json.Unmarshal(body, &payload); unmarshalErr != nil {
			return "", "", errors.New("invalid_json")
		}
		if model, ok := payload["model"].(string); ok && strings.TrimSpace(model) != "" {
			routeKey = model
		}
		if previous, ok := payload["previous_response_id"].(string); ok {
			previousResponseID = previous
		}
		return routeKey, previousResponseID, nil
	default:
		var payload struct {
			Model              string `json:"model"`
			PreviousResponseID string `json:"previous_response_id"`
		}
		if unmarshalErr := json.Unmarshal(body, &payload); unmarshalErr != nil {
			return "", "", errors.New("invalid_json")
		}
		return payload.Model, payload.PreviousResponseID, nil
	}
}

func staticEndpointAuthorized(pool planv1.BackendPool, endpointID, generation, address string) bool {
	for _, endpoint := range pool.StaticEndpoints {
		if endpoint.ID == endpointID {
			return endpoint.Generation == generation && endpoint.Address == address && endpoint.Selectable
		}
	}
	return false
}

// sessionDigest scopes an optional hint to the authenticated principal and route.
func sessionDigest(headers http.Header, credentials []string, namespace, subject, route string) string {
	const key = "X-InferBraid-Session"
	if subject == "" || len(headers.Values(key)) != 1 {
		return ""
	}
	for _, field := range credentials {
		if strings.EqualFold(strings.TrimSpace(field), key) {
			return ""
		}
	}
	value := headers.Get(key)
	if value == "" || len(value) > 128 {
		return ""
	}
	for _, ch := range value {
		if ch < 33 || ch > 126 {
			return ""
		}
	}
	raw, _ := json.Marshal([4]string{namespace, subject, route, value})
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func identifyOperation(method, requestPath string) string {
	if _, _, ok := gemini.ParsePath(requestPath); ok && method == http.MethodPost {
		return gemini.Operation
	}
	switch {
	case method == http.MethodGet && requestPath == "/v1/models":
		return "openai.models"
	case method == http.MethodPost && requestPath == "/v1/chat/completions":
		return "openai.chat"
	case method == http.MethodPost && requestPath == "/v1/rerank":
		return "rerank.v1"
	case method == http.MethodPost && requestPath == "/v1/embeddings":
		return "openai.embeddings"
	case method == http.MethodPost && requestPath == "/v1/responses":
		return "openai.responses"
	case method == http.MethodPost && requestPath == "/v1/messages":
		return "anthropic.messages"
	default:
		return ""
	}
}

func readBoundedBody(body io.ReadCloser, limit int64) ([]byte, error) {
	if body == nil {
		return nil, nil
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("request body exceeds limit")
	}
	return data, nil
}

func stripEntryPrefix(requestPath, prefix string) string {
	prefix = path.Clean("/" + strings.TrimPrefix(prefix, "/"))
	requestPath = path.Clean("/" + strings.TrimPrefix(requestPath, "/"))
	if prefix == "/" {
		return requestPath
	}
	rest := strings.TrimPrefix(requestPath, prefix)
	if rest == "" {
		return "/"
	}
	return "/" + strings.TrimPrefix(rest, "/")
}

func buildTargetURL(baseURL, entryPrefix, requestPath, rawQuery, rewrite string) (string, error) {
	target, err := url.Parse(baseURL)
	if err != nil || target.Scheme == "" || target.Host == "" {
		return "", errors.New("invalid target URL")
	}
	upstreamPath := stripEntryPrefix(requestPath, entryPrefix)
	if rewrite != "" {
		parts := strings.SplitN(rewrite, "=", 2)
		if len(parts) != 2 {
			return "", errors.New("invalid path rewrite")
		}
		from := path.Clean("/" + strings.TrimPrefix(parts[0], "/"))
		to := path.Clean("/" + strings.TrimPrefix(parts[1], "/"))
		if upstreamPath == from || strings.HasPrefix(upstreamPath, from+"/") {
			upstreamPath = to + strings.TrimPrefix(upstreamPath, from)
		}
	}
	target.Path = singleJoiningSlash(target.Path, upstreamPath)
	target.RawPath = ""
	target.RawQuery = rawQuery
	target.Fragment = ""
	return target.String(), nil
}

func singleJoiningSlash(left, right string) string {
	return strings.TrimRight(left, "/") + "/" + strings.TrimLeft(right, "/")
}

func replaceJSONModel(body []byte, model string) ([]byte, error) {
	var value map[string]json.RawMessage
	if err := json.Unmarshal(body, &value); err != nil {
		return nil, err
	}
	value["model"], _ = json.Marshal(model)
	return json.Marshal(value)
}

func firstQueryValues(values url.Values) map[string]string {
	result := make(map[string]string, len(values))
	for key := range values {
		result[key] = values.Get(key)
	}
	return result
}

func writeKernelError(w http.ResponseWriter, err error) {
	code := pipeline.StatusCode(err)
	body := map[string]string{"error": http.StatusText(code)}
	if reason := pipeline.RoutingFailureReason(err); reason != "" {
		body["reason"] = reason
	}
	writeJSON(w, code, body)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type commitWriter struct {
	http.ResponseWriter
	committed bool
}

func (w *commitWriter) WriteHeader(code int) {
	w.committed = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *commitWriter) Write(data []byte) (int, error) {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}
