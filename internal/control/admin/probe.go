package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

const (
	probeOriginControlPlane = "control-plane"
	probeMaxBodyBytes       = 2 << 20
	probeModelsLimit        = 512
	probeMaxModelIDBytes    = 256
	probeMinTimeoutMs       = 500
	probeMaxTimeoutMs       = 10000
	// An absent timeoutMs keeps the previous host-bound default (500 ms).
	probeDefaultTimeout = 500 * time.Millisecond
	// probeLimiterSweepInterval amortizes pruning of idle actors across calls.
	probeLimiterSweepInterval = 64
)

// probeModelIDPattern is the allowlisted model id character set. It excludes
// whitespace, control characters, quotes, and free-form text.
var probeModelIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:/@+-]+$`)

// OpenedCredential is decrypted credential material that must be destroyed after use.
type OpenedCredential interface {
	Material() []byte
	Destroy()
}

// CredentialVersionOpener opens one immutable credential version for diagnostics.
type CredentialVersionOpener interface {
	OpenVersion(context.Context, string) (OpenedCredential, error)
}

var probeLimiter = newProbeRateLimiter(20, time.Minute)

type probeRateLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	byActor map[string][]time.Time
	calls   uint64
}

func newProbeRateLimiter(limit int, window time.Duration) *probeRateLimiter {
	return &probeRateLimiter{limit: limit, window: window, byActor: make(map[string][]time.Time)}
}

func (l *probeRateLimiter) allow(actor string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	l.calls++
	if l.calls%probeLimiterSweepInterval == 0 {
		l.prune(cutoff)
	}
	history := l.byActor[actor]
	filtered := history[:0]
	for _, at := range history {
		if at.After(cutoff) {
			filtered = append(filtered, at)
		}
	}
	if len(filtered) >= l.limit {
		l.byActor[actor] = filtered
		return false
	}
	l.byActor[actor] = append(filtered, now)
	return true
}

// prune removes actors whose entire history has aged out of the window. It is
// called under the limiter lock, so byActor cannot grow without bound as new
// subjects keep probing over time.
func (l *probeRateLimiter) prune(cutoff time.Time) {
	for actor, history := range l.byActor {
		if len(history) == 0 || !history[len(history)-1].After(cutoff) {
			delete(l.byActor, actor)
		}
	}
}

func (s *Server) handleProbeUpstream(w http.ResponseWriter, r *http.Request) {
	namespace := normalizedNamespace(r.PathValue("ns"))
	grant, ok := s.authorize(w, r, adminv1.PermissionDiagnosticsProbe, namespace, "")
	if !ok {
		return
	}
	if !probeLimiter.allow(grant.Subject, time.Now().UTC()) {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorUnavailable, Message: "probe rate limit exceeded",
			Status: http.StatusTooManyRequests,
		})
		return
	}
	var request adminv1.ProbeUpstreamRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	timeout, timeoutErr := probeTimeout(request.TimeoutMs)
	if timeoutErr != nil {
		writeAPIError(w, timeoutErr)
		return
	}
	if request.PoolName != "" && !grant.Permissions[adminv1.PermissionPoolRead] {
		denied(w)
		return
	}
	spec, endpoint, err := s.resolveProbeTarget(r.Context(), namespace, request)
	if err != nil {
		if apiErr, ok := errors.AsType[*adminv1.APIError](err); ok {
			writeAPIError(w, apiErr)
			return
		}
		writeAPIError(w, invalidArgumentError("invalid probe target"))
		return
	}
	if shouldAttachCredential(spec, request) {
		if !grant.Permissions[adminv1.PermissionCredentialRead] {
			writeAPIError(w, &adminv1.APIError{
				Code: adminv1.ErrorForbidden, Message: "permission or resource scope denied", Status: http.StatusForbidden,
			})
			return
		}
	}
	if s.ProbeHTTP == nil {
		writeAPIError(w, unavailableError("upstream probe client is not configured"))
		return
	}
	response := probeUpstream(r.Context(), s, namespace, spec, endpoint, request, timeout)
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) resolveProbeTarget(
	ctx context.Context,
	namespace string,
	request adminv1.ProbeUpstreamRequest,
) (adminv1.BackendPoolSpec, string, error) {
	if name := strings.TrimSpace(request.PoolName); name != "" {
		var pool adminv1.BackendPool
		if s.Store == nil {
			return adminv1.BackendPoolSpec{}, "", unavailableError("store is not configured")
		}
		object, err := s.Store.Snapshot(ctx, store.Key{Namespace: namespace, Kind: "BackendPool", Name: name})
		if errors.Is(err, store.ErrNotFound) {
			return adminv1.BackendPoolSpec{}, "", notFoundError("backend pool")
		}
		if err != nil {
			return adminv1.BackendPoolSpec{}, "", err
		}
		if err := json.Unmarshal(object.Payload, &pool); err != nil {
			return adminv1.BackendPoolSpec{}, "", fmt.Errorf("decode pool %q: %w", name, err)
		}
		endpoint, err := poolProbeEndpoint(pool.Spec)
		if err != nil {
			return adminv1.BackendPoolSpec{}, "", invalidArgumentError(err.Error())
		}
		return pool.Spec, endpoint, nil
	}
	kind := strings.TrimSpace(request.Kind)
	if kind == "" {
		return adminv1.BackendPoolSpec{}, "", errors.New("poolName or kind is required")
	}
	endpoint := strings.TrimSpace(request.Endpoint)
	if endpoint == "" {
		return adminv1.BackendPoolSpec{}, "", errors.New("endpoint is required when poolName is omitted")
	}
	spec := adminv1.BackendPoolSpec{
		Kind:          kind,
		CredentialRef: strings.TrimSpace(request.CredentialRef),
		UpstreamAuth:  strings.TrimSpace(request.UpstreamAuth),
	}
	return spec, endpoint, nil
}

func poolProbeEndpoint(spec adminv1.BackendPoolSpec) (string, error) {
	if len(spec.StaticEndpoints) == 0 {
		return "", errors.New("pool has no static endpoints to probe")
	}
	for _, endpoint := range spec.StaticEndpoints {
		if strings.TrimSpace(endpoint.Address) != "" {
			return strings.TrimSpace(endpoint.Address), nil
		}
	}
	return "", errors.New("pool has no static endpoints to probe")
}

func probeUpstream(
	ctx context.Context,
	s *Server,
	namespace string,
	spec adminv1.BackendPoolSpec,
	baseEndpoint string,
	request adminv1.ProbeUpstreamRequest,
	timeout time.Duration,
) adminv1.ProbeUpstreamResponse {
	probePath, err := normalizeProbePath(request.ProbePath)
	if err != nil {
		return adminv1.ProbeUpstreamResponse{
			ProbeOrigin: probeOriginControlPlane,
			ErrorCode:   "invalid_probe_path",
			Message:     err.Error(),
		}
	}
	targetURL, requireHTTPS, err := buildProbeURL(baseEndpoint, probePath, spec.Kind)
	if err != nil {
		return adminv1.ProbeUpstreamResponse{
			ProbeOrigin: probeOriginControlPlane,
			ErrorCode:   "invalid_endpoint",
			Message:     err.Error(),
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil) //nolint:gosec // G704: authorized Admin probe to operator-configured upstream URL
	if err != nil {
		return adminv1.ProbeUpstreamResponse{
			ProbeOrigin: probeOriginControlPlane,
			ErrorCode:   "invalid_request",
			Message:     "failed to construct probe request",
		}
	}
	var credential *transport.Credential
	if shouldAttachCredential(spec, request) {
		credential, err = s.probeCredential(ctx, namespace, spec, request)
		if err != nil {
			return adminv1.ProbeUpstreamResponse{
				ProbeOrigin: probeOriginControlPlane,
				ErrorCode:   "credential_unavailable",
				Message:     "credential is unavailable for the upstream probe",
			}
		}
	}
	if credential != nil {
		header := probeAuthHeader(request.AuthHeader)
		credential = &transport.Credential{Header: header, Value: credential.Value}
	}
	client := s.ProbeHTTP.WithRequestTimeout(timeout)
	start := time.Now()
	resp, _, execErr := client.Execute(ctx, transport.Attempt{
		Request:          req,
		TargetID:         "probe",
		TargetGeneration: "probe",
		RequireHTTPS:     requireHTTPS,
		Revalidate:       func(string, string) bool { return true },
		Credential:       credential,
	})
	latency := time.Since(start).Milliseconds()
	if execErr != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return probeFailureResponse(execErr, latency, resp)
	}
	defer resp.Body.Close()
	body, truncated, readErr := readProbeBody(resp.Body)
	if readErr != nil {
		return adminv1.ProbeUpstreamResponse{
			ProbeOrigin: probeOriginControlPlane,
			StatusCode:  resp.StatusCode,
			LatencyMs:   latency,
			ErrorCode:   "response_read_failed",
			Message:     "failed to read upstream response",
		}
	}
	models := parseProbeModels(body, probeDeniedValues(credential, resp.Header))
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	return adminv1.ProbeUpstreamResponse{
		OK:          ok,
		ProbeOrigin: probeOriginControlPlane,
		StatusCode:  resp.StatusCode,
		LatencyMs:   latency,
		Models:      models,
		ModelCount:  len(models),
		Truncated:   truncated,
	}
}

func shouldAttachCredential(spec adminv1.BackendPoolSpec, request adminv1.ProbeUpstreamRequest) bool {
	if strings.TrimSpace(request.CredentialRef) != "" || strings.TrimSpace(spec.CredentialRef) != "" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(firstNonEmpty(request.UpstreamAuth, spec.UpstreamAuth))) {
	case "credential", "bearer", "api_key", "api-key":
		return true
	default:
		return false
	}
}

func (s *Server) probeCredential(
	ctx context.Context,
	namespace string,
	spec adminv1.BackendPoolSpec,
	request adminv1.ProbeUpstreamRequest,
) (*transport.Credential, error) {
	if s.CredentialVersions == nil || s.Credentials == nil {
		return nil, errors.New("credential service is not configured")
	}
	name := strings.TrimSpace(firstNonEmpty(request.CredentialRef, spec.CredentialRef))
	if name == "" {
		return nil, errors.New("credential reference is required for this upstream auth mode")
	}
	meta, err := s.Credentials.GetCredential(ctx, namespace, name)
	if err != nil {
		return nil, err
	}
	versionID, err := activeCredentialVersion(meta)
	if err != nil {
		return nil, err
	}
	opened, err := s.CredentialVersions.OpenVersion(ctx, versionID)
	if err != nil {
		return nil, err
	}
	defer opened.Destroy()
	return &transport.Credential{
		Header: "Authorization",
		Value:  string(opened.Material()),
	}, nil
}

func activeCredentialVersion(credential adminv1.Credential) (string, error) {
	for _, version := range credential.Versions {
		if version.Status == "active" {
			return credentialVersionID(credential.Meta.Namespace, credential.Meta.Name, version.Version), nil
		}
	}
	return "", errors.New("credential has no active version")
}

func probeAuthHeader(override string) string {
	header := strings.TrimSpace(override)
	if header == "" {
		return "Authorization"
	}
	switch strings.ToLower(header) {
	case "authorization", "x-api-key", "api-key":
		return header
	default:
		return "Authorization"
	}
}

func normalizeProbePath(path string) (string, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "/v1/models", nil
	}
	if !strings.HasPrefix(trimmed, "/") {
		return "", errors.New("probePath must start with /")
	}
	if strings.Contains(trimmed, "..") || strings.Contains(trimmed, "://") {
		return "", errors.New("probePath must be a relative path")
	}
	return trimmed, nil
}

// probeTimeout resolves timeoutMs against the documented [500, 10000] bounds.
// An absent value uses the host default; an explicitly out-of-range value is a
// 400 invalid-argument error instead of being silently clamped.
func probeTimeout(timeoutMs int) (time.Duration, *adminv1.APIError) {
	switch {
	case timeoutMs == 0:
		return probeDefaultTimeout, nil
	case timeoutMs < probeMinTimeoutMs || timeoutMs > probeMaxTimeoutMs:
		return 0, invalidArgumentError(fmt.Sprintf(
			"timeoutMs must be between %d and %d", probeMinTimeoutMs, probeMaxTimeoutMs))
	default:
		return time.Duration(timeoutMs) * time.Millisecond, nil
	}
}

//nolint:gocritic // unnamedResult: URL, HTTPS-required flag, and error are a fixed triple.
func buildProbeURL(baseEndpoint, probePath, kind string) (string, bool, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseEndpoint))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", false, errors.New("endpoint must be an absolute http(s) URL")
	}
	requireHTTPS := strings.EqualFold(strings.TrimSpace(kind), "external")
	if parsed.Path == "" {
		parsed.Path = probePath
	} else {
		parsed.Path = strings.TrimRight(parsed.Path, "/") + probePath
	}
	parsed.RawPath = ""
	parsed.Fragment = ""
	parsed.RawQuery = ""
	return parsed.String(), requireHTTPS, nil
}

//nolint:gocritic // unnamedResult: body bytes, truncated flag, and error are a fixed triple.
func readProbeBody(reader io.Reader) ([]byte, bool, error) {
	limited := io.LimitReader(reader, probeMaxBodyBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return nil, false, err
	}
	if len(body) > probeMaxBodyBytes {
		// Only the first 2 MiB is ever handed to parsing.
		return body[:probeMaxBodyBytes], true, nil
	}
	return body, false, nil
}

// probeDeniedValues collects plaintext credential material and upstream
// response header values so neither can be echoed as a model id.
func probeDeniedValues(credential *transport.Credential, headers http.Header) []string {
	denied := make([]string, 0, len(headers)+1)
	if credential != nil {
		denied = append(denied, credential.Value)
	}
	for _, values := range headers {
		denied = append(denied, values...)
	}
	return denied
}

func parseProbeModels(body []byte, denied []string) []string {
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	blocked := make(map[string]bool, len(denied))
	for _, value := range denied {
		if value = strings.TrimSpace(value); value != "" {
			blocked[value] = true
		}
	}
	out := make([]string, 0, len(payload.Data))
	for _, item := range payload.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" || len(id) > probeMaxModelIDBytes || !probeModelIDPattern.MatchString(id) || probeDenied(id, blocked) {
			continue
		}
		out = append(out, id)
		if len(out) >= probeModelsLimit {
			break
		}
	}
	return out
}

func probeDenied(id string, blocked map[string]bool) bool {
	if blocked[id] {
		return true
	}
	for value := range blocked {
		if strings.EqualFold(value, id) {
			return true
		}
	}
	return false
}

func probeFailureResponse(err error, latency int64, resp *http.Response) adminv1.ProbeUpstreamResponse {
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	message := "upstream probe failed"
	errorCode := "upstream_probe_failed"
	switch {
	case errors.Is(err, attempt.ErrAddressDenied):
		errorCode = "target_address_denied"
		message = "upstream target is outside the configured egress boundary"
	case errors.Is(err, context.DeadlineExceeded):
		errorCode = "control_plane_network_unreachable"
		message = "control plane probe timed out"
	case isNetworkUnreachable(err):
		errorCode = "control_plane_network_unreachable"
		message = "control plane could not reach the upstream target"
	}
	return adminv1.ProbeUpstreamResponse{
		ProbeOrigin: probeOriginControlPlane,
		StatusCode:  status,
		LatencyMs:   latency,
		ErrorCode:   errorCode,
		Message:     message,
	}
}

func credentialVersionID(namespace, name, version string) string {
	return normalizedNamespace(namespace) + "/" + name + "@" + version
}

func isNetworkUnreachable(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}
