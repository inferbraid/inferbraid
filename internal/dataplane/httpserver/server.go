// Package httpserver exposes the data-plane inference listener skeleton.
package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/internal/dataplane/proxy"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Options configures optional data-plane HTTP server behavior.
type Options struct {
	Plan                 *plan.Holder
	Pin                  func(allowDemo bool) (*plan.PinnedPlan, func(), error)
	PlanRequired         bool
	Listener             string
	Upstream             string // optional base URL for local/demo reverse proxy
	Client               *transport.HTTPClient
	Credentials          map[string]transport.Credential
	MaxBodyBytes         int64
	MaxReplayBufferBytes int64
	FirstContentTimeout  time.Duration
	StreamIdleTimeout    time.Duration
	// StateStore is the optional P-03 Responses ownership hook (I-03 wiring).
	StateStore protocol.StateStore
	// PlanRegistry validates L2 Pick plan types before dispatch (P-06 / I-03).
	PlanRegistry *plans.Registry
}

// Server is the data-plane HTTP front door.
type Server struct {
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
	StateStore           protocol.StateStore
	PlanRegistry         *plans.Registry
	Mux                  *http.ServeMux
}

// Runtime holds the immutable request dependencies published with an execution plan.
type Runtime struct {
	Runner      *pipeline.Runner
	Credentials map[string]transport.Credential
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
		StateStore:           opt.StateStore,
		PlanRegistry:         opt.PlanRegistry,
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
		s.Client = transport.NewHTTPClient(0)
	}
	s.Mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	s.Mux.HandleFunc("/", s.handleProxy)
	return s
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler { return s.Mux }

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
			s.handleConfigured(w, r, pinned.Plan(), runtime)
			return
		}
	} else if pinned, ok := s.Plan.PinForRequest(); ok {
		defer pinned.Release()
		s.handleConfigured(w, r, pinned.Plan(), &Runtime{Runner: s.Pipeline, Credentials: s.Credentials})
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
		ID:     r.Header.Get("X-Request-Id"),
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

func (s *Server) handleConfigured(w http.ResponseWriter, r *http.Request, applied planv1.Plan, runtime *Runtime) {
	entry, ok := pipeline.MatchEntry(applied.EntryMatches, s.Listener, r.Host, r.URL.Path)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "entry_not_found"})
		return
	}

	authResult, err := runtime.Runner.Authenticate(r.Context(), entry.AuthMountID, r.Header, firstQueryValues(r.URL.Query()))
	if err != nil {
		writeKernelError(w, err)
		return
	}

	requestPath := stripEntryPrefix(r.URL.Path, entry.PathPrefix)
	operationID := identifyOperation(r.Method, requestPath)
	if operationID == "openai.models" {
		s.handleModelsList(w, applied, entry, authResult.AllowedModels)
		return
	}
	if operationID == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "operation_not_found"})
		return
	}

	body, err := readBoundedBody(r.Body, s.MaxBodyBytes)
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body_too_large"})
		return
	}
	replayable := int64(len(body)) <= s.MaxReplayBufferBytes

	routeKey, previousResponseID, err := extractRouteKey(entry.MatchMode, requestPath, body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if strings.TrimSpace(routeKey) == "" && entry.MatchMode != "passthrough" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "model_required"})
		return
	}
	if entry.MatchMode == "passthrough" && routeKey == "" {
		routeKey = "*"
	}
	route, err := pipeline.AuthorizeRoute(applied.AuthorizedRoutes, entry.EntryID, routeKey, operationID, authResult.AllowedModels)
	if err != nil {
		writeKernelError(w, err)
		return
	}

	if previousResponseID != "" {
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
			return
		}
	}

	decision, err := runtime.Runner.Decide(r.Context(), pipeline.DecisionRequest{
		Plan: applied, Entry: entry, Route: route,
		Meta: meta.RequestMeta{
			OperationID: operationID, RouteKey: route.RouteKey,
			RequiredCaps: append([]string(nil), route.RequiredCapabilities...),
		},
		Subject: authResult.Subject, Attrs: authResult.Attrs,
		RequestID: r.Header.Get("X-Request-Id"),
	})
	if err != nil {
		writeKernelError(w, err)
		return
	}
	finishReason := plugin.FinishReasonFailed
	defer func() {
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
		defer cancel()
		_ = decision.Finish(finishCtx, finishReason)
	}()

	if decision.PlanType != "" {
		if err := s.PlanRegistry.Require(decision.PlanType); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"error": "unregistered_plan_type", "planType": decision.PlanType,
			})
			return
		}
		if decision.PlanType == plans.PlanPrefillDecodeV1 {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"error":  "pd_dispatch_requires_host_transport",
				"reason": "prefill-decode plans are validated but executed via pdexec host transport",
			})
			return
		}
	}

	if decision.Pool.UpstreamModel != "" {
		body, err = replaceJSONModel(body, decision.Pool.UpstreamModel)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
			return
		}
	}
	upstreamURL, err := buildTargetURL(decision.Endpoint.Address, entry.PathPrefix, r.URL.Path, r.URL.RawQuery, decision.Pool.Capabilities["pathRewrite"])
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "invalid_target"})
		return
	}
	var credential *transport.Credential
	if decision.Pool.CredentialVersionID != "" {
		value, found := runtime.Credentials[decision.Pool.CredentialVersionID]
		if !found {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "credential_unavailable"})
			return
		}
		credential = &value
	} else if decision.Pool.UpstreamAuth != "none" && decision.Pool.Kind == "external" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "upstream_auth_unspecified"})
		return
	}

	leaseCtx := decision.MaintainLeases(r.Context())
	if errors.Is(context.Cause(leaseCtx), pipeline.ErrLeaseUnavailable) {
		finishReason = plugin.FinishReasonTimeout
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "lease_unavailable"})
		return
	}
	outbound := r.Clone(leaseCtx)
	outbound.Body = io.NopCloser(bytes.NewReader(body))
	outbound.ContentLength = int64(len(body))
	outbound.GetBody = nil
	result, proxyErr := proxy.ForwardAttempt(leaseCtx, s.Client, w, outbound, proxy.AttemptOptions{
		TargetURL: upstreamURL, TargetID: decision.Endpoint.ID, TargetGeneration: decision.Endpoint.Generation,
		RequireHTTPS: decision.Pool.Kind == "external",
		Revalidate: func(endpointID, generation string) bool {
			return staticEndpointAuthorized(decision.Pool, endpointID, generation, decision.Endpoint.Address)
		},
		Credential: credential, FirstContentTimeout: s.FirstContentTimeout,
		StreamIdleTimeout: s.StreamIdleTimeout, Replayable: replayable,
	})
	switch {
	case proxyErr == nil:
		finishReason = plugin.FinishReasonCompleted
	case errors.Is(context.Cause(leaseCtx), pipeline.ErrLeaseUnavailable):
		finishReason = plugin.FinishReasonTimeout
	case errors.Is(proxyErr, context.Canceled):
		finishReason = plugin.FinishReasonCanceled
	case errors.Is(proxyErr, context.DeadlineExceeded):
		finishReason = plugin.FinishReasonTimeout
	}
	if proxyErr == nil || result.Committed {
		return
	}
	status := http.StatusBadGateway
	if errors.Is(proxyErr, context.DeadlineExceeded) {
		status = http.StatusGatewayTimeout
	} else if errors.Is(proxyErr, attempt.ErrTargetRejected) ||
		errors.Is(context.Cause(leaseCtx), pipeline.ErrLeaseUnavailable) {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]any{
		"error":                    "upstream_failed",
		"send_state":               result.Evidence.State,
		"upstream_not_sent_reason": result.Evidence.NotSentReason,
	})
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

func identifyOperation(method, requestPath string) string {
	switch {
	case method == http.MethodGet && requestPath == "/v1/models":
		return "openai.models"
	case method == http.MethodPost && requestPath == "/v1/chat/completions":
		return "openai.chat"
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
	var value map[string]any
	if err := json.Unmarshal(body, &value); err != nil {
		return nil, err
	}
	value["model"] = model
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
	writeJSON(w, code, map[string]string{"error": http.StatusText(code)})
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
