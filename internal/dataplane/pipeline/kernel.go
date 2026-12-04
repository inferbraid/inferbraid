package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

var (
	ErrRouteNotFound    = errors.New("pipeline: route not found")
	ErrNoTarget         = errors.New("pipeline: no eligible target")
	ErrCapacity         = errors.New("pipeline: capacity exhausted")
	ErrIllegalCandidate = errors.New("pipeline: plugin selected an illegal candidate")
	ErrUnauthorized     = errors.New("pipeline: unauthorized")
)

// Fault is a stable kernel failure class with an HTTP mapping.
type Fault struct {
	Class  string
	Status int
	Cause  error
}

func (f *Fault) Error() string {
	if f == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%s: %v", f.Class, f.Cause)
}

func (f *Fault) Unwrap() error { return f.Cause }

// StatusCode maps kernel failures without exposing plugin errors to callers.
func StatusCode(err error) int {
	if fault, ok := errors.AsType[*Fault](err); ok {
		return fault.Status
	}
	return http.StatusInternalServerError
}

// DecisionRequest is the authorized, body-decoded view used for scheduling.
type DecisionRequest struct {
	Plan      planv1.Plan
	Entry     planv1.EntryMatch
	Route     planv1.AuthorizedRoute
	Meta      meta.RequestMeta
	Subject   meta.Subject
	Attrs     meta.Attrs
	RequestID string
	// Mode defaults to live. Shadow/Explain skip lease stages and never dial.
	Mode plugin.CallMode
}

// Decision pins one pool and endpoint identity for a single M1 attempt.
type Decision struct {
	Pool          planv1.BackendPool
	Endpoint      planv1.StaticEndpoint
	PlanType      string
	ExecutionPlan []byte
	leases        []leaseHandle
	stopRenewal   context.CancelCauseFunc
	renewals      *sync.WaitGroup
}

// Finish releases attempt, pool, and request leases in reverse order.
func (d *Decision) Finish(ctx context.Context, reason plugin.FinishReason) error {
	if d == nil {
		return nil
	}
	if d.stopRenewal != nil {
		d.stopRenewal(nil)
		d.renewals.Wait()
	}
	result := finishLeases(ctx, d.leases, reason)
	d.leases = nil
	return result
}

type leaseHandle struct {
	owner attempt.LeaseOwner
	lease plugin.Lease
	key   string
	call  plugin.CallContext
}

func trackLease(ctx context.Context, owner attempt.LeaseOwner, lease plugin.Lease, key string) leaseHandle {
	call, _ := plugin.CallFrom(ctx)
	return leaseHandle{owner: owner, lease: lease, key: key, call: call}
}

// MatchEntry applies normalized listener, host, and segment-prefix matching.
// Exact hosts outrank wildcard hosts; ties use the longest path prefix.
func MatchEntry(entries []planv1.EntryMatch, listener, host, requestPath string) (planv1.EntryMatch, bool) {
	host = normalizeHost(host)
	requestPath = normalizePath(requestPath)
	bestRank, bestLength := -1, -1
	var best planv1.EntryMatch
	for _, entry := range entries {
		if entry.Listener != listener {
			continue
		}
		rank := hostRank(entry.Host, host)
		prefix := normalizePath(entry.PathPrefix)
		if rank < 0 || !segmentPrefix(requestPath, prefix) {
			continue
		}
		if rank > bestRank || (rank == bestRank && len(prefix) > bestLength) {
			best, bestRank, bestLength = entry, rank, len(prefix)
		}
	}
	return best, bestRank >= 0
}

// AuthorizeRoute hides unknown and disallowed models behind the same 404.
func AuthorizeRoute(routes []planv1.AuthorizedRoute, entryID, routeKey, operationID string, allowedModels *[]string) (planv1.AuthorizedRoute, error) {
	if allowedModels != nil && !slices.Contains(*allowedModels, routeKey) {
		return planv1.AuthorizedRoute{}, &Fault{Class: "route_not_found", Status: http.StatusNotFound, Cause: ErrRouteNotFound}
	}
	for _, route := range routes {
		if route.EntryID == entryID && route.RouteKey == routeKey && route.OperationID == operationID {
			return route, nil
		}
	}
	return planv1.AuthorizedRoute{}, &Fault{Class: "route_not_found", Status: http.StatusNotFound, Cause: ErrRouteNotFound}
}

// Authenticate invokes the entry's pinned primary authenticator before body decoding.
func (r *Runner) Authenticate(ctx context.Context, mountID string, header http.Header, query map[string]string) (plugin.AuthResult, error) {
	if mountID == "" {
		return plugin.AuthResult{}, nil
	}
	auth := r.Authenticators[mountID]
	if auth == nil {
		return plugin.AuthResult{}, &Fault{Class: "auth_unavailable", Status: http.StatusServiceUnavailable, Cause: ErrUnauthorized}
	}
	headers := make(map[string]string, len(header))
	for key := range header {
		headers[key] = header.Get(key)
	}
	result, err := auth.Authenticate(plugin.WithCall(ctx, plugin.CallContext{MountID: mountID, Mode: plugin.CallModeLive}), plugin.AuthInput{
		Headers: headers, Query: query,
	})
	if err != nil {
		return plugin.AuthResult{}, &Fault{Class: "auth_failed", Status: http.StatusUnauthorized, Cause: err}
	}
	if result.Rejected || result.Subject.ID == "" {
		return plugin.AuthResult{}, &Fault{Class: "unauthorized", Status: http.StatusUnauthorized, Cause: ErrUnauthorized}
	}
	return result, nil
}

// Decide executes request admission, L1, and L2, rechecking every plugin result
// against the authorized immutable plan.
func (r *Runner) Decide(ctx context.Context, in DecisionRequest) (decision Decision, err error) {
	var leases []leaseHandle
	defer func() {
		if err != nil {
			_ = finishLeases(context.WithoutCancel(ctx), leases, plugin.FinishReasonFailed)
		}
	}()
	if in.Mode == "" {
		in.Mode = plugin.CallModeLive
	}
	readOnly := IsReadOnlyMode(in.Mode)
	candidates := eligiblePools(in.Plan, in.Route)
	if len(candidates) == 0 {
		return Decision{}, noTarget()
	}
	for _, stage := range matchingStages(in.Plan.Stages, in.Entry.EntryID, in.Route.RouteKey, plugin.StageRequestAdmit) {
		if readOnly {
			continue
		}
		admittor := r.RequestAdmittors[stage.MountID]
		if admittor == nil {
			return Decision{}, unavailable("request_admit_unavailable", stage.MountID)
		}
		callCtx := stageContext(ctx, in, stage)
		result, err := admittor.RequestAdmit(callCtx, plugin.RequestAdmitInput{
			Meta: in.Meta, Subject: in.Subject, Attrs: in.Attrs,
			IdempotencyKey: in.RequestID + "/request-admit/" + stage.MountID,
		})
		if err != nil {
			return Decision{}, classifyPluginError(err)
		}
		if result.Lease != nil {
			key := in.RequestID + "/request-admit/" + stage.MountID
			leases = append(leases, trackLease(callCtx, admittor, *result.Lease, key))
		}
		if result.NoCapacity || result.Rejected {
			return Decision{}, capacity()
		}
	}

	poolCandidates := make([]plugin.Candidate, 0, len(candidates))
	for _, pool := range candidates {
		poolCandidates = append(poolCandidates, plugin.Candidate{ID: pool.ID, Generation: pool.UID, Attrs: pool.Capabilities})
	}
	for _, stage := range matchingStages(in.Plan.Stages, in.Entry.EntryID, in.Route.RouteKey, plugin.StageMatch) {
		matcher := r.L1Matchers[stage.MountID]
		if matcher == nil {
			return Decision{}, unavailable("l1_unavailable", stage.MountID)
		}
		result, err := matcher.Match(stageContext(ctx, in, stage), plugin.L1DecisionInput{
			Meta: in.Meta, Subject: in.Subject, Attrs: in.Attrs, Candidates: poolCandidates,
		})
		if err != nil {
			return Decision{}, classifyPluginError(err)
		}
		poolCandidates, err = applyPreferences(poolCandidates, result.PreferredIDs)
		if err != nil {
			return Decision{}, err
		}
	}
	for _, stage := range matchingStages(in.Plan.Stages, in.Entry.EntryID, in.Route.RouteKey, plugin.StageFilter) {
		filterer := r.L1Filterers[stage.MountID]
		if filterer == nil {
			return Decision{}, unavailable("l1_unavailable", stage.MountID)
		}
		result, err := filterer.Filter(stageContext(ctx, in, stage), plugin.L1DecisionInput{
			Meta: in.Meta, Subject: in.Subject, Attrs: in.Attrs, Candidates: poolCandidates,
		})
		if err != nil {
			return Decision{}, classifyPluginError(err)
		}
		poolCandidates, err = applyFilter(poolCandidates, result.CandidateIDs)
		if err != nil {
			return Decision{}, err
		}
	}
	if len(poolCandidates) == 0 {
		return Decision{}, noTarget()
	}
	selectedPoolID := poolCandidates[0].ID
	for _, stage := range matchingStages(in.Plan.Stages, in.Entry.EntryID, in.Route.RouteKey, plugin.StageSelect) {
		selector := r.L1Selectors[stage.MountID]
		if selector == nil {
			return Decision{}, unavailable("l1_unavailable", stage.MountID)
		}
		result, err := selector.Select(stageContext(ctx, in, stage), plugin.L1DecisionInput{
			Meta: in.Meta, Subject: in.Subject, Attrs: in.Attrs, Candidates: poolCandidates,
		})
		if err != nil {
			return Decision{}, classifyPluginError(err)
		}
		if !candidatePresent(poolCandidates, result.CandidateID, "") {
			return Decision{}, illegalCandidate(result.CandidateID)
		}
		selectedPoolID = result.CandidateID
	}
	pool, ok := poolByID(candidates, selectedPoolID)
	if !ok {
		return Decision{}, illegalCandidate(selectedPoolID)
	}
	for _, stage := range matchingStages(in.Plan.Stages, in.Entry.EntryID, in.Route.RouteKey, plugin.StageAdmit) {
		if readOnly {
			continue
		}
		admittor := r.L1Admittors[stage.MountID]
		if admittor == nil {
			return Decision{}, unavailable("l1_admit_unavailable", stage.MountID)
		}
		callCtx := stageContext(ctx, in, stage)
		result, err := admittor.Admit(callCtx, plugin.PoolAdmitInput{
			Meta: in.Meta, Subject: in.Subject, PoolID: pool.ID,
			IdempotencyKey: in.RequestID + "/pool-admit/" + stage.MountID + "/" + pool.ID,
		})
		if err != nil {
			return Decision{}, classifyPluginError(err)
		}
		if result.Lease != nil {
			key := in.RequestID + "/pool-admit/" + stage.MountID + "/" + pool.ID
			leases = append(leases, trackLease(callCtx, admittor, *result.Lease, key))
		}
		if result.NoCapacity || result.Rejected {
			return Decision{}, capacity()
		}
	}

	endpoints := selectableEndpoints(pool.StaticEndpoints)
	if len(endpoints) == 0 {
		return Decision{}, noTarget()
	}
	if pool.Kind == "external" {
		return Decision{Pool: pool, Endpoint: endpoints[0], leases: leases}, nil
	}

	endpointCandidates := endpointPluginCandidates(endpoints)
	for _, stage := range matchingPoolStages(in.Plan.Stages, pool.ID, plugin.StageFilter) {
		filterer := r.L2Filterers[stage.MountID]
		if filterer == nil {
			return Decision{}, unavailable("l2_unavailable", stage.MountID)
		}
		result, err := filterer.Filter(stageContext(ctx, in, stage), plugin.L2DecisionInput{
			PoolID: pool.ID, Meta: in.Meta, Candidates: endpointCandidates,
		})
		if err != nil {
			return Decision{}, classifyPluginError(err)
		}
		filtered := make([]plugin.Candidate, 0, len(result.CandidateIDs))
		for _, id := range result.CandidateIDs {
			candidate, found := pluginCandidateByID(endpointCandidates, id)
			if !found {
				return Decision{}, illegalCandidate(id)
			}
			filtered = append(filtered, candidate)
		}
		endpointCandidates = filtered
	}
	if len(endpointCandidates) == 0 {
		return Decision{}, noTarget()
	}
	for _, stage := range matchingPoolStages(in.Plan.Stages, pool.ID, plugin.StageScore) {
		scorer := r.L2Scorers[stage.MountID]
		if scorer == nil {
			return Decision{}, unavailable("l2_unavailable", stage.MountID)
		}
		result, err := scorer.Score(stageContext(ctx, in, stage), plugin.L2DecisionInput{
			PoolID: pool.ID, Meta: in.Meta, Candidates: endpointCandidates,
		})
		if err != nil {
			return Decision{}, classifyPluginError(err)
		}
		endpointCandidates, err = applyScores(endpointCandidates, result.Scores)
		if err != nil {
			return Decision{}, err
		}
	}
	selectedEndpoint := endpointCandidates[0]
	var planType string
	var executionPlan []byte
	for _, stage := range matchingPoolStages(in.Plan.Stages, pool.ID, plugin.StagePick) {
		picker := r.L2Pickers[stage.MountID]
		if picker == nil {
			return Decision{}, unavailable("l2_unavailable", stage.MountID)
		}
		result, err := picker.Pick(stageContext(ctx, in, stage), plugin.L2DecisionInput{
			PoolID: pool.ID, Meta: in.Meta, Candidates: endpointCandidates,
		})
		if err != nil {
			return Decision{}, classifyPluginError(err)
		}
		candidate, found := pluginCandidateByID(endpointCandidates, result.CandidateID)
		if !found {
			return Decision{}, illegalCandidate(result.CandidateID)
		}
		selectedEndpoint = candidate
		planType = result.PlanType
		executionPlan = append([]byte(nil), result.ExecutionPlan...)
	}
	endpoint, ok := endpointByIdentity(endpoints, selectedEndpoint.ID, selectedEndpoint.Generation)
	if !ok {
		return Decision{}, illegalCandidate(selectedEndpoint.ID)
	}
	for _, stage := range matchingPoolStages(in.Plan.Stages, pool.ID, plugin.StagePostSchedule) {
		if readOnly {
			continue
		}
		scheduler := r.L2PostSchedulers[stage.MountID]
		if scheduler == nil {
			return Decision{}, unavailable("l2_post_schedule_unavailable", stage.MountID)
		}
		callCtx := stageContext(ctx, in, stage)
		result, err := scheduler.PostSchedule(callCtx, plugin.PostScheduleInput{
			Meta: in.Meta, PoolID: pool.ID, CandidateID: endpoint.ID, Generation: endpoint.Generation,
			AttemptID:      in.RequestID + "/attempt/1",
			IdempotencyKey: in.RequestID + "/post-schedule/" + stage.MountID + "/" + endpoint.ID,
		})
		if err != nil {
			return Decision{}, classifyPluginError(err)
		}
		if result.Lease != nil {
			key := in.RequestID + "/post-schedule/" + stage.MountID + "/" + endpoint.ID
			leases = append(leases, trackLease(callCtx, scheduler, *result.Lease, key))
		}
		if result.NoCapacity || result.Rejected {
			return Decision{}, capacity()
		}
	}
	return Decision{
		Pool: pool, Endpoint: endpoint, PlanType: planType,
		ExecutionPlan: executionPlan, leases: leases,
	}, nil
}

func normalizeHost(host string) string {
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
}

func normalizePath(value string) string {
	if value == "" {
		return "/"
	}
	value = path.Clean("/" + strings.TrimPrefix(value, "/"))
	if value == "." {
		return "/"
	}
	return value
}

func hostRank(pattern, host string) int {
	pattern = normalizeHost(pattern)
	if pattern == host && pattern != "" {
		return 2
	}
	if pattern == "*" {
		return 1
	}
	if strings.HasPrefix(pattern, "*.") {
		suffix := pattern[1:]
		if strings.HasSuffix(host, suffix) && host != strings.TrimPrefix(pattern, "*.") {
			return 1
		}
	}
	return -1
}

func segmentPrefix(value, prefix string) bool {
	return prefix == "/" || value == prefix || strings.HasPrefix(value, prefix+"/")
}

func eligiblePools(plan planv1.Plan, route planv1.AuthorizedRoute) []planv1.BackendPool {
	var pools []planv1.BackendPool
	for _, target := range route.PoolTargets {
		if target.Weight <= 0 {
			continue
		}
		pool, ok := poolByID(plan.Pools, target.PoolID)
		if !ok || !poolSupports(pool, route) {
			continue
		}
		pools = append(pools, pool)
	}
	return pools
}

func poolSupports(pool planv1.BackendPool, route planv1.AuthorizedRoute) bool {
	if operation := pool.Capabilities["operation"]; operation != "" && operation != route.OperationID {
		return false
	}
	for _, capability := range route.RequiredCapabilities {
		value, ok := pool.Capabilities[capability]
		if ok && value != "false" {
			continue
		}
		if capability == "chat.v1" && pool.Capabilities["operation"] == "openai.chat" {
			continue
		}
		return false
	}
	return true
}

func matchingStages(stages []planv1.Stage, entryID, routeKey, stageName string) []planv1.Stage {
	routeScope := "route/" + entryID + "/" + routeKey
	entryScope := "entry/" + entryID
	var result []planv1.Stage
	for _, stage := range stages {
		if stage.Stage == stageName && (stage.Scope == routeScope || stage.Scope == entryScope) {
			result = append(result, stage)
		}
	}
	return result
}

func matchingPoolStages(stages []planv1.Stage, poolID, stageName string) []planv1.Stage {
	scope := "pool/" + poolID
	var result []planv1.Stage
	for _, stage := range stages {
		if stage.Scope == scope && stage.Stage == stageName {
			result = append(result, stage)
		}
	}
	return result
}

func stageContext(ctx context.Context, in DecisionRequest, stage planv1.Stage) context.Context {
	mode := in.Mode
	if mode == "" {
		mode = plugin.CallModeLive
	}
	return plugin.WithCall(ctx, plugin.CallContext{
		MountID: stage.MountID, PlanRevision: in.Plan.Revision,
		PluginVersionID: stage.PluginVersion, RequestID: in.RequestID, Mode: mode,
	})
}

func finishLeases(ctx context.Context, leases []leaseHandle, reason plugin.FinishReason) error {
	var result error
	for _, lease := range slices.Backward(leases) {
		call := plugin.WithCall(ctx, lease.call)
		result = errors.Join(result, lease.owner.ReleaseLease(call, lease.lease, lease.key+"/release"),
			lease.owner.OnFinish(call, lease.lease, reason))
	}
	return result
}

func selectableEndpoints(endpoints []planv1.StaticEndpoint) []planv1.StaticEndpoint {
	result := make([]planv1.StaticEndpoint, 0, len(endpoints))
	for _, endpoint := range endpoints {
		if endpoint.Selectable && endpoint.ID != "" && endpoint.Generation != "" && endpoint.Address != "" {
			result = append(result, endpoint)
		}
	}
	return result
}

func endpointPluginCandidates(endpoints []planv1.StaticEndpoint) []plugin.Candidate {
	result := make([]plugin.Candidate, 0, len(endpoints))
	for _, endpoint := range endpoints {
		result = append(result, plugin.Candidate{ID: endpoint.ID, Generation: endpoint.Generation, Attrs: endpoint.Capabilities})
	}
	return result
}

func candidatePresent(candidates []plugin.Candidate, id, generation string) bool {
	for _, candidate := range candidates {
		if candidate.ID == id && (generation == "" || candidate.Generation == generation) {
			return true
		}
	}
	return false
}

func pluginCandidateByID(candidates []plugin.Candidate, id string) (plugin.Candidate, bool) {
	for _, candidate := range candidates {
		if candidate.ID == id {
			return candidate, true
		}
	}
	return plugin.Candidate{}, false
}

func applyPreferences(candidates []plugin.Candidate, preferredIDs []string) ([]plugin.Candidate, error) {
	if len(preferredIDs) == 0 {
		return candidates, nil
	}
	result := make([]plugin.Candidate, 0, len(candidates))
	seen := make(map[string]bool, len(preferredIDs))
	for _, id := range preferredIDs {
		candidate, ok := pluginCandidateByID(candidates, id)
		if !ok || seen[id] {
			return nil, illegalCandidate(id)
		}
		seen[id] = true
		result = append(result, candidate)
	}
	for _, candidate := range candidates {
		if !seen[candidate.ID] {
			result = append(result, candidate)
		}
	}
	return result, nil
}

func applyFilter(candidates []plugin.Candidate, ids []string) ([]plugin.Candidate, error) {
	result := make([]plugin.Candidate, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		candidate, ok := pluginCandidateByID(candidates, id)
		if !ok || seen[id] {
			return nil, illegalCandidate(id)
		}
		seen[id] = true
		result = append(result, candidate)
	}
	return result, nil
}

func applyScores(candidates []plugin.Candidate, scores []plugin.CandidateScore) ([]plugin.Candidate, error) {
	if len(scores) == 0 {
		return candidates, nil
	}
	seen := make(map[string]bool, len(scores))
	bestID := ""
	bestScore := 0.0
	for index, score := range scores {
		if _, ok := pluginCandidateByID(candidates, score.CandidateID); !ok || seen[score.CandidateID] {
			return nil, illegalCandidate(score.CandidateID)
		}
		seen[score.CandidateID] = true
		if index == 0 || score.Score > bestScore {
			bestID, bestScore = score.CandidateID, score.Score
		}
	}
	best, _ := pluginCandidateByID(candidates, bestID)
	result := []plugin.Candidate{best}
	for _, candidate := range candidates {
		if candidate.ID != bestID {
			result = append(result, candidate)
		}
	}
	return result, nil
}

func poolByID(pools []planv1.BackendPool, id string) (planv1.BackendPool, bool) {
	for _, pool := range pools {
		if pool.ID == id {
			return pool, true
		}
	}
	return planv1.BackendPool{}, false
}

func endpointByIdentity(endpoints []planv1.StaticEndpoint, id, generation string) (planv1.StaticEndpoint, bool) {
	for _, endpoint := range endpoints {
		if endpoint.ID == id && endpoint.Generation == generation && endpoint.Selectable {
			return endpoint, true
		}
	}
	return planv1.StaticEndpoint{}, false
}

func classifyPluginError(err error) error {
	var pluginErr *plugin.Error
	if errors.As(err, &pluginErr) && (pluginErr.Kind == plugin.KindNoCapacity || pluginErr.Kind == plugin.KindBusinessReject) {
		return capacity()
	}
	return &Fault{Class: "plugin_failure", Status: http.StatusServiceUnavailable, Cause: err}
}

func noTarget() error {
	return &Fault{Class: "no_eligible_target", Status: http.StatusServiceUnavailable, Cause: ErrNoTarget}
}

func capacity() error {
	return &Fault{Class: "capacity", Status: http.StatusTooManyRequests, Cause: ErrCapacity}
}

func illegalCandidate(id string) error {
	return &Fault{Class: "illegal_candidate", Status: http.StatusServiceUnavailable, Cause: fmt.Errorf("%w: %s", ErrIllegalCandidate, id)}
}

func unavailable(class, mountID string) error {
	return &Fault{Class: class, Status: http.StatusServiceUnavailable, Cause: fmt.Errorf("mount %q is unavailable", mountID)}
}
