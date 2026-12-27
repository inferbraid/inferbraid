package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/backendpool"
	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	"github.com/inferbraid/inferbraid/internal/dataplane/discovery"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/apikey"
	"github.com/inferbraid/inferbraid/internal/plugins/scorecheck"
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

// RoutingFailureReason returns a bounded target-availability reason for
// responses and diagnostics. It never exposes resolver or plugin errors.
func RoutingFailureReason(err error) string {
	if fault, ok := errors.AsType[*Fault](err); ok {
		switch fault.Class {
		case "discovery_unknown", "discovery_expired", "discovery_unavailable", "no_eligible_target":
			return fault.Class
		}
	}
	return ""
}

// DecisionRequest is the authorized, body-decoded view used for scheduling.
type DecisionRequest struct {
	Trace     *attribution.Trace
	Plan      planv1.Plan
	Entry     planv1.EntryMatch
	Route     planv1.AuthorizedRoute
	Meta      meta.RequestMeta
	Subject   meta.Subject
	Attrs     meta.Attrs
	RequestID string
	Affinity  string
	// Mode defaults to live. Shadow/Explain skip lease stages and never dial.
	Mode plugin.CallMode
	// Coordinator carries the same logical request across failover attempts.
	Coordinator     *attempt.Coordinator
	ExcludePools    map[string]bool
	AllowZeroWeight bool
	Attempt         int
	failoverPool    string
}

// Decision pins one pool and endpoint identity (plus optional multi-step
// execution plan) for a single upstream attempt.
type Decision struct {
	Pool                planv1.BackendPool
	Endpoint            planv1.StaticEndpoint
	AuthorizedEndpoints []planv1.StaticEndpoint
	PlanType            string
	PlanVersion         string
	ExecutionPlan       []byte
	Attempt             int
	AttemptBudget       int
	coordinator         *attempt.Coordinator
	request             DecisionRequest
	poolAttempt         *poolAttempt
	pickCleanup         *pickInflightCleanup
}

// Finish releases endpoint, pool, and request leases through the pinned
// coordinator. Old plugin instances keep ownership of their own leases.
func (d *Decision) Finish(ctx context.Context, reason plugin.FinishReason) error {
	if d == nil {
		return nil
	}
	d.poolAttempt.settle(poolNeutral)
	d.releasePickInflight()
	if d.coordinator == nil {
		return nil
	}
	return d.coordinator.Finish(ctx, reason)
}

type pickInflightCleanup struct {
	once     sync.Once
	releases []func()
}

func (c *pickInflightCleanup) release() {
	if c == nil {
		return
	}
	c.once.Do(func() {
		for _, release := range slices.Backward(c.releases) {
			release()
		}
	})
}

func (d *Decision) releasePickInflight() {
	if d != nil {
		d.pickCleanup.release()
	}
}

type pickInflightReleaser interface {
	ReleaseInflight(candidateID string)
}

// RecordTransportFailure feeds pool health only for genuine transport faults.
func (d *Decision) RecordTransportFailure() {
	if d == nil || d.Pool.ID == "" {
		return
	}
	d.poolAttempt.settle(poolFault)
}

// RecordSuccess clears cooldown state after a usable upstream response.
func (d *Decision) RecordSuccess() {
	if d == nil || d.Pool.ID == "" {
		return
	}
	d.poolAttempt.settle(poolSuccess)
}

// SetCurrentOwner records a runtime replacement without moving pinned leases.
func (d *Decision) SetCurrentOwner(mountID, pluginVersion string, owner attempt.LeaseOwner) {
	if d != nil && d.coordinator != nil {
		d.coordinator.SetCurrentOwner(mountID, pluginVersion, owner)
	}
}

type callOwner struct {
	trace   *attribution.Trace
	stage   planv1.Stage
	attempt int
	owner   attempt.LeaseOwner
	call    plugin.CallContext
}

func (o callOwner) RenewLease(ctx context.Context, lease plugin.Lease, key string) (plugin.Lease, error) {
	o.stage.Stage = plugin.StageRenewLease
	o.trace.Stage(o.stage, o.attempt, "dispatch", "")
	lease, err := o.owner.RenewLease(plugin.WithCall(o.trace.Context(ctx, o.attempt, "", "", ""), o.call), lease, key)
	o.trace.Stage(o.stage, o.attempt, "dispatch_result", attribution.Outcome(err))
	return lease, err
}

func (o callOwner) ReleaseLease(ctx context.Context, lease plugin.Lease, key string) error {
	o.stage.Stage = plugin.StageReleaseLease
	o.trace.Stage(o.stage, o.attempt, "dispatch", "")
	err := o.owner.ReleaseLease(plugin.WithCall(o.trace.Context(ctx, o.attempt, "", "", ""), o.call), lease, key)
	o.trace.Stage(o.stage, o.attempt, "dispatch_result", attribution.Outcome(err))
	return err
}

func (o callOwner) OnFinish(ctx context.Context, lease plugin.Lease, reason plugin.FinishReason) error {
	o.stage.Stage = plugin.StageOnFinish
	o.trace.Stage(o.stage, o.attempt, "dispatch", "")
	err := o.owner.OnFinish(plugin.WithCall(o.trace.Context(ctx, o.attempt, "", "", ""), o.call), lease, reason)
	o.trace.Stage(o.stage, o.attempt, "dispatch_result", attribution.Outcome(err))
	return err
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
// It defaults to the legacy "default" namespace.
func AuthorizeRoute(routes []planv1.AuthorizedRoute, entryID, routeKey, operationID string, allowedModels *[]string) (planv1.AuthorizedRoute, error) {
	return AuthorizeRouteInNamespace(routes, "default", entryID, routeKey, operationID, allowedModels)
}

// AuthorizeRouteInNamespace matches namespace and resource identity together.
// Same-named routes in different namespaces are not interchangeable.
func AuthorizeRouteInNamespace(
	routes []planv1.AuthorizedRoute, namespace, entryID, routeKey, operationID string, allowedModels *[]string,
) (planv1.AuthorizedRoute, error) {
	if allowedModels != nil && !slices.Contains(*allowedModels, routeKey) {
		return planv1.AuthorizedRoute{}, &Fault{Class: "route_not_found", Status: http.StatusNotFound, Cause: ErrRouteNotFound}
	}
	for _, route := range routes {
		if route.RouteNamespace() == namespaceOrDefault(namespace) &&
			route.EntryID == entryID && route.RouteKey == routeKey && route.OperationID == operationID {
			return route, nil
		}
	}
	return planv1.AuthorizedRoute{}, &Fault{Class: "route_not_found", Status: http.StatusNotFound, Cause: ErrRouteNotFound}
}

func namespaceOrDefault(namespace string) string {
	if namespace == "" {
		return "default"
	}
	return namespace
}

// Authenticate enforces the entry trust mode and invokes its pinned primary
// authenticator before body decoding. Only explicit trusted entries may run
// anonymously; legacy plans remain usable only when they pin an authenticator.
func (r *Runner) Authenticate(ctx context.Context, entry planv1.EntryMatch, header http.Header, query map[string]string) (plugin.AuthResult, error) {
	return r.AuthenticateTracked(ctx, nil, nil, entry, header, query)
}

// AuthenticateTracked records only the pinned mount and outcome.
func (r *Runner) AuthenticateTracked(ctx context.Context, trace *attribution.Trace, stages []planv1.Stage, entry planv1.EntryMatch, header http.Header, query map[string]string) (plugin.AuthResult, error) {
	if entry.AuthMountID == "" {
		if entry.AuthMode != "trusted" {
			return plugin.AuthResult{}, &Fault{Class: "unauthorized", Status: http.StatusUnauthorized, Cause: ErrUnauthorized}
		}
		return plugin.AuthResult{}, nil
	}
	if entry.AuthMode != "" && entry.AuthMode != "public" && entry.AuthMode != "trusted" {
		return plugin.AuthResult{}, &Fault{Class: "unauthorized", Status: http.StatusUnauthorized, Cause: ErrUnauthorized}
	}
	mountID := entry.AuthMountID
	stage := planv1.Stage{MountID: mountID, Stage: plugin.StageAuthenticate}
	if trace != nil {
		for _, s := range stages {
			if s.MountID == mountID && s.Stage == plugin.StageAuthenticate && s.StageNamespace() == namespaceOrDefault(entry.Namespace) {
				stage = s
				break
			}
		}
		trace.Stage(stage, 0, "selected", "")
	}
	auth := r.Authenticators[mountID]
	if auth == nil {
		return plugin.AuthResult{}, &Fault{Class: "auth_unavailable", Status: http.StatusServiceUnavailable, Cause: ErrUnauthorized}
	}
	headers := make(map[string]string, len(header))
	for key := range header {
		headers[key] = header.Get(key)
	}
	ctx = trace.Context(ctx, 0, "", "", "")
	authCtx := apikey.WithEntryScope(
		plugin.WithCall(ctx, plugin.CallContext{MountID: mountID, Mode: plugin.CallModeLive}),
		entry.Namespace,
		entry.EntryID,
	)
	trace.Stage(stage, 0, "dispatch", "")
	result, err := auth.Authenticate(authCtx, plugin.AuthInput{
		Headers: headers, Query: query,
	})
	outcome := attribution.Outcome(err)
	if err == nil && (result.Rejected || result.Subject.ID == "") {
		outcome = "rejected"
	}
	trace.Stage(stage, 0, "dispatch_result", outcome)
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
	if in.Mode == "" {
		in.Mode = plugin.CallModeLive
	}
	readOnly := IsReadOnlyMode(in.Mode)
	coordinator := in.Coordinator
	pickCleanup := &pickInflightCleanup{}
	if coordinator == nil {
		coordinator = attempt.NewCoordinator(ctx, in.RequestID, nil, r.authorizationFor(in.Plan, in.Route))
	}
	defer func() {
		if err != nil {
			pickCleanup.release()
		}
		if err != nil && in.Coordinator == nil {
			_ = coordinator.Finish(context.WithoutCancel(ctx), plugin.FinishReasonFailed)
		}
	}()
	candidates := eligiblePools(in, r.Health)
	if len(candidates) == 0 {
		return Decision{}, noTarget()
	}

	for _, stage := range matchingStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), in.Entry.EntryID, in.Route.RouteKey, plugin.StageRequestAdmit) {
		if readOnly || coordinator.RequestAdmitted(stage.MountID) {
			continue
		}
		in.Trace.Stage(stage, 0, "selected", "")
		admittor := r.RequestAdmittors[stage.MountID]
		if admittor == nil {
			return Decision{}, unavailable("request_admit_unavailable", stage.MountID)
		}
		callCtx := stageContext(ctx, in, stage)
		owner := trackedOwner(in, stage, callOwner{owner: admittor, call: callCtxFrom(callCtx)})
		err := coordinator.RequestAdmit(ctx, stage.MountID, stage.PluginVersion, owner,
			func(_ context.Context, key string) (plugin.AdmitResult, error) {
				in.Trace.Stage(stage, 0, "dispatch", "")
				admission, callErr := admittor.RequestAdmit(callCtx, plugin.RequestAdmitInput{
					Meta: in.Meta, Subject: in.Subject, Attrs: in.Attrs, IdempotencyKey: key,
				})
				outcome := attribution.Outcome(callErr)
				if callErr == nil && admission.Rejected {
					outcome = "rejected"
				}
				in.Trace.Stage(stage, 0, "dispatch_result", outcome)
				return admission, callErr
			})
		if err != nil {
			if errors.Is(err, attempt.ErrLeaseCapacity) || errors.Is(err, attempt.ErrLeaseRejected) {
				return Decision{}, capacity()
			}
			return Decision{}, classifyPluginError(err)
		}
	}

	poolCandidates := make([]plugin.Candidate, 0, len(candidates))
	for _, pool := range candidates {
		poolCandidates = append(poolCandidates, plugin.Candidate{ID: pool.ID, Generation: pool.UID, Attrs: pool.Capabilities})
	}
	for _, stage := range matchingStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), in.Entry.EntryID, in.Route.RouteKey, plugin.StageMatch) {
		in.Trace.Stage(stage, in.Attempt+1, "selected", "")
		matcher := r.L1Matchers[stage.MountID]
		if matcher == nil {
			return Decision{}, unavailable("l1_unavailable", stage.MountID)
		}
		in.Trace.Stage(stage, in.Attempt+1, "dispatch", "")
		result, err := matcher.Match(stageContext(ctx, in, stage), plugin.L1DecisionInput{
			Meta: in.Meta, Subject: in.Subject, Attrs: in.Attrs, Candidates: poolCandidates,
		})
		in.Trace.Stage(stage, in.Attempt+1, "dispatch_result", attribution.Outcome(err))
		if err != nil {
			return Decision{}, classifyPluginError(err)
		}
		poolCandidates, err = applyPreferences(poolCandidates, result.PreferredIDs)
		if err != nil {
			return Decision{}, err
		}
	}
	for _, stage := range matchingStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), in.Entry.EntryID, in.Route.RouteKey, plugin.StageFilter) {
		in.Trace.Stage(stage, in.Attempt+1, "selected", "")
		filterer := r.L1Filterers[stage.MountID]
		if filterer == nil {
			return Decision{}, unavailable("l1_unavailable", stage.MountID)
		}
		in.Trace.Stage(stage, in.Attempt+1, "dispatch", "")
		result, err := filterer.Filter(stageContext(ctx, in, stage), plugin.L1DecisionInput{
			Meta: in.Meta, Subject: in.Subject, Attrs: in.Attrs, Candidates: poolCandidates,
		})
		in.Trace.Stage(stage, in.Attempt+1, "dispatch_result", attribution.Outcome(err))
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
	stages := matchingStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), in.Entry.EntryID, in.Route.RouteKey, plugin.StageSelect)
	if in.failoverPool != "" {
		if !candidatePresent(poolCandidates, in.failoverPool, "") {
			return Decision{}, noTarget()
		}
		// The failover stage already selected a pool. Match and Filter still
		// run, but normal traffic weights cannot override the retry target.
		selectedPoolID = in.failoverPool
		stages = nil
	}
	for _, stage := range stages {
		in.Trace.Stage(stage, in.Attempt+1, "selected", "")
		selector := r.L1Selectors[stage.MountID]
		if selector == nil {
			return Decision{}, unavailable("l1_unavailable", stage.MountID)
		}
		var result plugin.SelectResult
		_, err := invokeStage(stageContext(ctx, in, stage), stage, func(stageCtx context.Context) error {
			var callErr error
			in.Trace.Stage(stage, in.Attempt+1, "dispatch", "")
			result, callErr = selector.Select(stageCtx, plugin.L1DecisionInput{
				Meta: in.Meta, Subject: in.Subject, Attrs: in.Attrs, Candidates: poolCandidates,
			})
			in.Trace.Stage(stage, in.Attempt+1, "dispatch_result", attribution.Outcome(callErr))
			return callErr
		})
		if err != nil {
			return Decision{}, classifyPluginError(err)
		}
		if err := validatePoolSelection(poolCandidates, result.CandidateID, stage, in.Route.RouteNamespace()); err != nil {
			return Decision{}, err
		}
		selectedPoolID = result.CandidateID
	}
	pool, ok := poolByResource(candidates, in.Route.RouteNamespace(), selectedPoolID)
	if !ok {
		return Decision{}, illegalCandidate(selectedPoolID)
	}
	for _, stage := range matchingStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), in.Entry.EntryID, in.Route.RouteKey, plugin.StageAdmit) {
		if readOnly {
			continue
		}
		in.Trace.Stage(stage, in.Attempt+1, "selected", "")
		admittor := r.L1Admittors[stage.MountID]
		if admittor == nil {
			return Decision{}, unavailable("l1_admit_unavailable", stage.MountID)
		}
		callCtx := stageContext(ctx, in, stage)
		owner := trackedOwner(in, stage, callOwner{owner: admittor, call: callCtxFrom(callCtx)})
		err := coordinator.EnterPool(ctx, pool.ID, stage.MountID, stage.PluginVersion, owner,
			func(_ context.Context, key string) (plugin.AdmitResult, error) {
				in.Trace.Stage(stage, in.Attempt+1, "dispatch", "")
				admission, callErr := admittor.Admit(callCtx, plugin.PoolAdmitInput{
					Meta: in.Meta, Subject: in.Subject, PoolID: pool.ID, IdempotencyKey: key,
				})
				outcome := attribution.Outcome(callErr)
				if callErr == nil && admission.Rejected {
					outcome = "rejected"
				}
				in.Trace.Stage(stage, in.Attempt+1, "dispatch_result", outcome)
				return admission, callErr
			})
		if err != nil {
			if errors.Is(err, attempt.ErrLeaseCapacity) || errors.Is(err, attempt.ErrLeaseRejected) {
				return Decision{}, capacity()
			}
			return Decision{}, classifyPluginError(err)
		}
	}

	endpoints, err := r.poolEndpoints(in.Plan.ReleaseGroup, pool)
	if err != nil {
		return Decision{}, err
	}
	if len(endpoints) == 0 {
		return Decision{}, noTarget()
	}
	decision = Decision{
		Pool: pool, Endpoint: endpoints[0], AuthorizedEndpoints: slices.Clone(endpoints),
		Attempt: in.Attempt, AttemptBudget: failoverBudget(in.Plan, in.Entry, in.Route),
		coordinator: coordinator, request: in, pickCleanup: pickCleanup,
	}
	if pool.Kind != backendpool.External {
		endpointCandidates := endpointPluginCandidates(endpoints)
		for _, stage := range matchingPoolStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), pool.ID, plugin.StageFilter) {
			in.Trace.Stage(stage, in.Attempt+1, "selected", "")
			filterer := r.L2Filterers[stage.MountID]
			if filterer == nil {
				return Decision{}, unavailable("l2_unavailable", stage.MountID)
			}
			in.Trace.Stage(stage, in.Attempt+1, "dispatch", "")
			result, err := filterer.Filter(stageContext(ctx, in, stage), plugin.L2DecisionInput{
				PoolID: pool.ID, Meta: in.Meta, Candidates: endpointCandidates,
			})
			in.Trace.Stage(stage, in.Attempt+1, "dispatch_result", attribution.Outcome(err))
			if err != nil {
				return Decision{}, classifyPluginError(err)
			}
			endpointCandidates, err = applyFilter(endpointCandidates, result.CandidateIDs)
			if err != nil {
				return Decision{}, err
			}
		}
		if len(endpointCandidates) == 0 {
			return Decision{}, noTarget()
		}
		aggregator := newScoreAggregator()
		for _, stage := range matchingPoolStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), pool.ID, plugin.StageScore) {
			in.Trace.Stage(stage, in.Attempt+1, "selected", "")
			scorer := r.L2Scorers[stage.MountID]
			if scorer == nil {
				return Decision{}, unavailable("l2_unavailable", stage.MountID)
			}
			var result plugin.ScoreResult
			degraded, err := invokeStage(stageContext(ctx, in, stage), stage, func(stageCtx context.Context) error {
				var callErr error
				in.Trace.Stage(stage, in.Attempt+1, "dispatch", "")
				result, callErr = scorer.Score(stageCtx, plugin.L2DecisionInput{
					PoolID: pool.ID, Meta: scoreMetadata(in, stage), Candidates: endpointCandidates,
					AggregatedScores: aggregator.result(endpointCandidates),
				})
				in.Trace.Stage(stage, in.Attempt+1, "dispatch_result", attribution.Outcome(callErr))
				return callErr
			})
			if err != nil {
				return Decision{}, classifyPluginError(err)
			}
			apply, err := scoreResultUsage(stage, result, degraded)
			if err != nil {
				return Decision{}, err
			}
			if !apply {
				reason := "empty"
				if degraded {
					reason = "degraded"
				}
				in.Trace.Stage(stage, in.Attempt+1, "score_skipped", reason)
				continue
			}
			if err := aggregator.merge(endpointCandidates, result.Scores, stage.ScoreWeight); err != nil {
				return Decision{}, err
			}
		}
		aggregated := aggregator.result(endpointCandidates)
		if len(aggregated) > 0 {
			endpointCandidates, err = applyScores(endpointCandidates, aggregated)
			if err != nil {
				return Decision{}, err
			}
		}
		selectedEndpoint := endpointCandidates[0]
		var planType, planVersion string
		var executionPlan []byte
		for _, stage := range matchingPoolStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), pool.ID, plugin.StagePick) {
			in.Trace.Stage(stage, in.Attempt+1, "selected", "")
			picker := r.L2Pickers[stage.MountID]
			if picker == nil {
				return Decision{}, unavailable("l2_unavailable", stage.MountID)
			}
			var result plugin.PickResult
			_, err := invokeStage(stageContext(ctx, in, stage), stage, func(stageCtx context.Context) error {
				var callErr error
				in.Trace.Stage(stage, in.Attempt+1, "dispatch", "")
				result, callErr = picker.Pick(stageCtx, plugin.L2DecisionInput{
					PoolID: pool.ID, Meta: in.Meta, Candidates: endpointCandidates,
					AggregatedScores: aggregated,
				})
				in.Trace.Stage(stage, in.Attempt+1, "dispatch_result", attribution.Outcome(callErr))
				return callErr
			})
			if err != nil {
				return Decision{}, classifyPluginError(err)
			}
			if releaser, ok := picker.(pickInflightReleaser); ok {
				candidateID := result.CandidateID
				pickCleanup.releases = append(pickCleanup.releases, func() {
					releaser.ReleaseInflight(candidateID)
				})
			}
			candidate, err := validateEndpointSelection(endpointCandidates, result.CandidateID)
			if err != nil {
				return Decision{}, err
			}
			selectedEndpoint = candidate
			planType = result.PlanType
			planVersion = result.PlanVersion
			executionPlan = append([]byte(nil), result.ExecutionPlan...)
		}
		endpoint, ok := endpointByIdentity(endpoints, selectedEndpoint.ID, selectedEndpoint.Generation)
		if !ok {
			return Decision{}, illegalCandidate(selectedEndpoint.ID)
		}
		if err := r.reserveEndpoint(ctx, in, coordinator, pool, endpoint); err != nil {
			return Decision{}, err
		}
		decision.Endpoint = endpoint
		decision.PlanType, decision.PlanVersion, decision.ExecutionPlan = planType, planVersion, executionPlan
	}
	// A concurrent request may have taken the last probe during admission.
	if !readOnly {
		decision.poolAttempt, ok = r.Health.acquire(pool.ID)
		if !ok {
			return Decision{}, noTarget()
		}
	}
	return decision, nil
}

func (r *Runner) reserveEndpoint(ctx context.Context, in DecisionRequest, coordinator *attempt.Coordinator, pool planv1.BackendPool, endpoint planv1.StaticEndpoint) error {
	for _, stage := range matchingPoolStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), pool.ID, plugin.StagePostSchedule) {
		in.Trace.Stage(stage, in.Attempt+1, "selected", "")
		scheduler := r.L2PostSchedulers[stage.MountID]
		if scheduler == nil {
			return unavailable("l2_post_schedule_unavailable", stage.MountID)
		}
		callCtx := stageContext(ctx, in, stage)
		owner := trackedOwner(in, stage, callOwner{owner: scheduler, call: callCtxFrom(callCtx)})
		err := coordinator.ReserveEndpoint(ctx, pool.ID, endpoint.ID, endpoint.Generation,
			fmt.Sprintf("%s/attempt/%d", in.RequestID, in.Attempt+1), stage.MountID, stage.PluginVersion, owner,
			func(_ context.Context, key string) (plugin.AdmitResult, error) {
				in.Trace.Stage(stage, in.Attempt+1, "dispatch", "")
				admission, callErr := scheduler.PostSchedule(callCtx, plugin.PostScheduleInput{
					Meta: in.Meta, PoolID: pool.ID, CandidateID: endpoint.ID, Generation: endpoint.Generation,
					AttemptID: fmt.Sprintf("%s/attempt/%d", in.RequestID, in.Attempt+1), IdempotencyKey: key,
				})
				outcome := attribution.Outcome(callErr)
				if callErr == nil && admission.Rejected {
					outcome = "rejected"
				}
				in.Trace.Stage(stage, in.Attempt+1, "dispatch_result", outcome)
				return admission, callErr
			})
		if err != nil {
			if errors.Is(err, attempt.ErrLeaseCapacity) || errors.Is(err, attempt.ErrLeaseRejected) {
				return capacity()
			}
			return classifyPluginError(err)
		}
	}
	return nil
}

func callCtxFrom(ctx context.Context) plugin.CallContext {
	call, _ := plugin.CallFrom(ctx)
	return call
}

func (r *Runner) poolEndpoints(releaseGroup string, pool planv1.BackendPool) ([]planv1.StaticEndpoint, error) {
	if pool.Kind == backendpool.External {
		endpoint, err := backendpool.ExternalEndpoint(pool)
		if err != nil {
			return nil, &Fault{Class: "invalid_external_pool", Status: http.StatusServiceUnavailable, Cause: err}
		}
		if !endpoint.Selectable {
			return nil, nil
		}
		return []planv1.StaticEndpoint{endpoint}, nil
	}
	if pool.DiscoveryBindingID != "" {
		if r == nil || r.Endpoints == nil {
			return nil, discoveryUnavailable(discovery.ErrUnknown)
		}
		endpoints, err := r.Endpoints.EndpointsForPool(releaseGroup, pool)
		if errors.Is(err, discovery.ErrNoEligibleTarget) {
			return nil, nil
		}
		if err != nil {
			return nil, discoveryUnavailable(err)
		}
		return selectableEndpoints(endpoints), nil
	}
	return selectableEndpoints(pool.StaticEndpoints), nil
}

func discoveryUnavailable(err error) *Fault {
	class := "discovery_unavailable"
	switch {
	case errors.Is(err, discovery.ErrUnknown):
		class = "discovery_unknown"
	case errors.Is(err, discovery.ErrExpired):
		class = "discovery_expired"
	}
	return &Fault{Class: class, Status: http.StatusServiceUnavailable, Cause: err}
}

// RecheckPoolEndpoint validates that an endpoint identity, generation, and
// address remain authorized for the pool immediately before upstream send.
func (r *Runner) RecheckPoolEndpoint(
	releaseGroup string,
	pool planv1.BackendPool,
	endpointID, generation, address string,
) bool {
	if pool.Kind == backendpool.External {
		endpoint, err := backendpool.ExternalEndpoint(pool)
		return err == nil && endpoint.Selectable && endpoint.ID == endpointID &&
			endpoint.Generation == generation && endpoint.Address == address
	}
	if pool.DiscoveryBindingID != "" {
		if r == nil || r.Endpoints == nil {
			return false
		}
		return r.Endpoints.RecheckPoolEndpoint(releaseGroup, pool, endpointID, generation, address)
	}
	for _, endpoint := range pool.StaticEndpoints {
		if endpoint.ID == endpointID {
			return endpoint.Generation == generation && endpoint.Address == address && endpoint.Selectable
		}
	}
	return false
}

func (r *Runner) authorizationFor(plan planv1.Plan, route planv1.AuthorizedRoute) attempt.Authorization {
	endpoints := make(map[string]map[string]string)
	for _, target := range route.PoolTargets {
		pool, ok := poolByResource(plan.Pools, target.TargetNamespace(), target.PoolID)
		if !ok {
			continue
		}
		versions := make(map[string]string)
		// Unavailable partitions contribute no authorized endpoint. Selection
		// reports the explicit fault if it chooses such a pool.
		eligible, _ := r.poolEndpoints(plan.ReleaseGroup, pool)
		for _, endpoint := range eligible {
			if endpoint.Selectable {
				versions[endpoint.ID] = endpoint.Generation
			}
		}
		endpoints[pool.ID] = versions
	}
	return attempt.Authorization{Endpoints: endpoints}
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

func eligiblePools(in DecisionRequest, health *PoolHealth) []planv1.BackendPool {
	var pools []planv1.BackendPool
	routeNamespace := in.Route.RouteNamespace()
	for _, target := range in.Route.PoolTargets {
		if target.TargetNamespace() != routeNamespace {
			continue
		}
		if target.Weight <= 0 && !in.AllowZeroWeight {
			continue
		}
		if in.ExcludePools[target.PoolID] {
			continue
		}
		if !health.Available(target.PoolID) {
			continue
		}
		pool, ok := poolByResource(in.Plan.Pools, target.TargetNamespace(), target.PoolID)
		if !ok || !poolSupports(pool, in.Route) {
			continue
		}
		pools = append(pools, pool)
	}
	return pools
}

func failoverBudget(plan planv1.Plan, entry planv1.EntryMatch, route planv1.AuthorizedRoute) int {
	stages := matchingStagesInNamespace(plan.Stages, route.RouteNamespace(), entry.EntryID, route.RouteKey, plugin.StageFailover)
	if len(stages) == 0 {
		return 1
	}
	return failoverStageBudget(stages[0])
}

func failoverStageBudget(stage planv1.Stage) int {
	var budget struct {
		MaxAttempts int `json:"maxAttempts"`
	}
	if json.Unmarshal(stage.Config, &budget) == nil && budget.MaxAttempts > 0 {
		return budget.MaxAttempts
	}
	return 2
}

// Failover selects the next authorized pool for the same logical request. It
// never repeats request admission and always revalidates the new target.
func (r *Runner) Failover(ctx context.Context, failed Decision, failureKind string) (Decision, error) {
	if failed.coordinator == nil {
		return Decision{}, fmt.Errorf("pipeline: decision has no request lifecycle")
	}
	failed.poolAttempt.settle(poolNeutral)
	failed.releasePickInflight()
	stages := matchingStagesInNamespace(failed.request.Plan.Stages, failed.request.Route.RouteNamespace(), failed.request.Entry.EntryID, failed.request.Route.RouteKey, plugin.StageFailover)
	if len(stages) == 0 || failed.Attempt+1 >= failed.AttemptBudget {
		return Decision{}, noTarget()
	}
	excluded := make(map[string]bool, len(failed.request.ExcludePools)+1)
	for id := range failed.request.ExcludePools {
		excluded[id] = true
	}
	excluded[failed.Pool.ID] = true

	for _, stage := range stages {
		if failed.Attempt+1 >= failoverStageBudget(stage) {
			continue
		}
		failed.request.Trace.Stage(stage, failed.request.Attempt+1, "selected", "")
		failer := r.L1Failovers[stage.MountID]
		if failer == nil {
			return Decision{}, unavailable("failover_unavailable", stage.MountID)
		}
		failed.request.Trace.Stage(stage, failed.request.Attempt+1, "dispatch", "")
		result, err := failer.Failover(stageContext(ctx, failed.request, stage), plugin.FailoverInput{
			Meta: failed.request.Meta, Subject: failed.request.Subject,
			FailedPoolID: failed.Pool.ID, FailureKind: failureKind,
		})
		failed.request.Trace.Stage(stage, failed.request.Attempt+1, "dispatch_result", attribution.Outcome(err))
		if err != nil {
			return Decision{}, classifyPluginError(err)
		}
		next := result.NextPoolID
		if next == "" || excluded[next] || !routeAllowsPool(failed.request.Route, next) ||
			!stageAllowsPool(stage, failed.request.Route.RouteNamespace(), next) {
			continue
		}
		retry := failed.request
		retry.Coordinator = failed.coordinator
		retry.ExcludePools = excluded
		retry.AllowZeroWeight = true
		retry.failoverPool = next
		retry.Attempt = failed.Attempt + 1
		return r.Decide(ctx, retry)
	}
	return Decision{}, noTarget()
}

func routeAllowsPool(route planv1.AuthorizedRoute, poolID string) bool {
	for _, target := range route.PoolTargets {
		if target.PoolID == poolID {
			return true
		}
	}
	return false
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

func matchingStagesInNamespace(stages []planv1.Stage, namespace, entryID, routeKey, stageName string) []planv1.Stage {
	wantNamespace := namespaceOrDefault(namespace)
	prefix := ""
	if wantNamespace != "default" {
		prefix = wantNamespace + "/"
	}
	routeScope := prefix + "route/" + entryID + "/" + routeKey
	entryScope := prefix + "entry/" + entryID
	var result []planv1.Stage
	for _, stage := range stages {
		if stage.StageNamespace() != wantNamespace {
			continue
		}
		if stage.Stage == stageName && (stage.Scope == routeScope || stage.Scope == entryScope) {
			result = append(result, stage)
		}
	}
	return result
}

func matchingPoolStagesInNamespace(stages []planv1.Stage, namespace, poolID, stageName string) []planv1.Stage {
	wantNamespace := namespaceOrDefault(namespace)
	prefix := ""
	if wantNamespace != "default" {
		prefix = wantNamespace + "/"
	}
	scope := prefix + "pool/" + poolID
	var result []planv1.Stage
	for _, stage := range stages {
		if stage.StageNamespace() == wantNamespace && stage.Scope == scope && stage.Stage == stageName {
			result = append(result, stage)
		}
	}
	return result
}

func invokeStage(ctx context.Context, stage planv1.Stage, fn func(context.Context) error) (bool, error) {
	if stage.TimeoutMillis < 0 || stage.TimeoutMillis > plugin.MaxTimeoutMillis {
		return false, fmt.Errorf("pipeline: stage %s timeoutMillis %d is out of range", stage.MountID, stage.TimeoutMillis)
	}
	stageCtx := ctx
	cancel := func() {}
	if stage.TimeoutMillis > 0 {
		stageCtx, cancel = context.WithTimeout(ctx, time.Duration(stage.TimeoutMillis)*time.Millisecond)
	}
	defer cancel()
	err := fn(stageCtx)
	if err == nil {
		return false, nil
	}
	if errors.Is(stageCtx.Err(), context.DeadlineExceeded) {
		err = context.DeadlineExceeded
	}
	if stage.Optional && stage.FailurePolicy == string(plugin.FailurePolicySkip) &&
		plugin.OptionalStage(plugin.Category(stage.Category), stage.Stage) {
		return true, nil
	}
	return false, err
}

type scoreAggregator struct {
	totals  map[string]float64
	weights map[string]float64
}

func newScoreAggregator() *scoreAggregator {
	return &scoreAggregator{
		totals: make(map[string]float64), weights: make(map[string]float64),
	}
}

func (a *scoreAggregator) merge(candidates []plugin.Candidate, scores []plugin.CandidateScore, weight float64) error {
	if weight < 0 {
		return fmt.Errorf("pipeline: negative score weight")
	}
	if weight == 0 {
		weight = 1
	}
	// Validate the whole batch before changing any accumulated score.
	if err := scorecheck.Validate(candidates, scores); err != nil {
		if err.Code == "unknown_candidate" || err.Code == "duplicate_score" {
			return &Fault{Class: "illegal_candidate", Status: http.StatusServiceUnavailable, Cause: fmt.Errorf("%w: %w", ErrIllegalCandidate, err)}
		}
		return &Fault{Class: "l2_score_invalid", Status: http.StatusServiceUnavailable, Cause: err}
	}
	for _, score := range scores {
		a.totals[score.CandidateID] += score.Score * weight
		a.weights[score.CandidateID] += weight
	}
	return nil
}

func (a *scoreAggregator) result(candidates []plugin.Candidate) []plugin.CandidateScore {
	result := make([]plugin.CandidateScore, 0, len(candidates))
	for _, candidate := range candidates {
		weight := a.weights[candidate.ID]
		if weight == 0 {
			continue
		}
		result = append(result, plugin.CandidateScore{
			CandidateID: candidate.ID, Score: min(1, max(0, a.totals[candidate.ID]/weight)),
		})
	}
	return result
}

func stageContext(ctx context.Context, in DecisionRequest, stage planv1.Stage) context.Context {
	mode := in.Mode
	if mode == "" {
		mode = plugin.CallModeLive
	}
	if in.Trace != nil {
		number := in.Attempt + 1
		if stage.Stage == plugin.StageRequestAdmit {
			number = 0
		}
		ctx = in.Trace.Context(ctx, number, "", "", "")
	}
	return plugin.WithCall(ctx, plugin.CallContext{
		MountID: stage.MountID, PlanRevision: in.Plan.Revision,
		PluginVersionID: stage.PluginVersion, RequestID: in.RequestID, Mode: mode,
	})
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

func poolByResource(pools []planv1.BackendPool, namespace, id string) (planv1.BackendPool, bool) {
	for _, pool := range pools {
		if pool.ID == id && namespaceOrDefault(pool.Namespace) == namespaceOrDefault(namespace) {
			return pool, true
		}
	}
	return planv1.BackendPool{}, false
}

func stageAllowsPool(stage planv1.Stage, namespace, poolID string) bool {
	if len(stage.AllowedPools) == 0 {
		return true
	}
	want := namespaceOrDefault(namespace) + "/" + poolID
	return slices.Contains(stage.AllowedPools, want)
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

// scoreMetadata projects only the host-scoped digest into the sticky scorer.
func scoreMetadata(in DecisionRequest, stage planv1.Stage) meta.RequestMeta {
	scoreMeta := in.Meta
	if builtinStage(stage) && stage.PluginName == "session-sticky" {
		scoreMeta.Extensions = map[string]any{"headers": map[string]string{"X-InferBraid-Session": in.Affinity}}
	}
	return scoreMeta
}

// Retain only the mount identity for callbacks that outlive the decision.
func trackedOwner(in DecisionRequest, stage planv1.Stage, owner callOwner) callOwner {
	if in.Trace != nil {
		owner.trace = in.Trace
		owner.stage = planv1.Stage{MountID: stage.MountID, PluginName: stage.PluginName, PluginVersion: stage.PluginVersion, Carrier: stage.Carrier, Namespace: stage.Namespace}
		if stage.Stage != plugin.StageRequestAdmit {
			owner.attempt = in.Attempt + 1
		}
	}
	return owner
}
