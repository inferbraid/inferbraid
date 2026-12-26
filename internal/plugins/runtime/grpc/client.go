package grpccarrier

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/inferbraid/inferbraid/internal/plugins/scorecheck"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type instance struct {
	manifest plugin.Manifest
	endpoint Endpoint
	limits   Limits
	conn     *grpc.ClientConn
	peer     PeerIdentity

	workers chan struct{}
	closed  atomic.Bool

	mu       sync.Mutex
	lateDrop uint64
}

func (i *instance) Close(context.Context) error {
	if !i.closed.CompareAndSwap(false, true) {
		return nil
	}
	if i.conn != nil {
		return i.conn.Close()
	}
	return nil
}

func (i *instance) LateDropped() uint64 {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.lateDrop
}

func (i *instance) invoke(ctx context.Context, call plugin.CallContext, fullMethod, stage string, req, resp any) error {
	if i.closed.Load() {
		return plugin.NewError(plugin.KindUnavailable, "carrier_closed", "grpc plugin instance is closed")
	}
	if call.PluginVersionID != "" && call.PluginVersionID != i.endpoint.VersionID {
		return plugin.NewError(plugin.KindUnavailable, "version_mismatch",
			fmt.Sprintf("call version %s cannot use endpoint pinned to %s", call.PluginVersionID, i.endpoint.VersionID))
	}
	if err := assertReadOnlyAllowed(call.Mode, stage, i.manifest.SupportsShadow, i.manifest.SupportsExplain); err != nil {
		return err
	}
	if readOnlyMode(call.Mode) {
		// Isolated read-only permission projection for external trials.
		call.CarrierVersionID = CarrierContractVersion + "/readonly"
	}

	select {
	case i.workers <- struct{}{}:
	default:
		return plugin.NewError(plugin.KindUnavailable, "plugin_overloaded", "grpc carrier concurrency limit reached")
	}
	defer func() { <-i.workers }()

	ctx, cancel := withDeadline(ctx, i.limits.DefaultDeadline)
	defer cancel()
	if !call.Deadline.IsZero() {
		var cancelDeadline context.CancelFunc
		ctx, cancelDeadline = context.WithDeadline(ctx, call.Deadline)
		defer cancelDeadline()
	}

	var abandoned atomic.Bool
	done := make(chan error, 1)
	go func() {
		err := i.conn.Invoke(ctx, fullMethod, req, resp, grpc.CallContentSubtype(jsonCodecName))
		if abandoned.Load() {
			i.mu.Lock()
			i.lateDrop++
			i.mu.Unlock()
			return
		}
		done <- mapRPCError(err)
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		abandoned.Store(true)
		return plugin.WrapError(plugin.KindTimeout, "plugin_timeout", "grpc stage deadline exceeded", ctx.Err())
	}
}

func mapRPCError(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		return plugin.WrapError(plugin.KindInternal, "grpc_error", "grpc invoke failed", err)
	}
	switch st.Code() {
	case codes.OK:
		return nil
	case codes.Canceled:
		return plugin.WrapError(plugin.KindUnavailable, "plugin_canceled", st.Message(), fmt.Errorf("%w: %w", context.Canceled, err))
	case codes.DeadlineExceeded:
		return plugin.WrapError(plugin.KindTimeout, "plugin_timeout", st.Message(), err)
	case codes.Unavailable, codes.ResourceExhausted:
		return plugin.WrapError(plugin.KindUnavailable, "plugin_unavailable", st.Message(), err)
	case codes.InvalidArgument, codes.FailedPrecondition, codes.Unimplemented:
		return plugin.WrapError(plugin.KindInvalidOutput, "contract_mismatch", st.Message(), err)
	default:
		return plugin.WrapError(plugin.KindInternal, "grpc_error", st.Message(), err)
	}
}

func fullMethod(service, method string) string {
	return "/" + service + "/" + method
}

// --- Auth ---

func (i *instance) Authenticate(ctx context.Context, in plugin.AuthInput) (plugin.AuthResult, error) {
	call, _ := plugin.CallFrom(ctx)
	req := AuthRequest{
		Call:    callToWire(call),
		Headers: cloneStrMap(in.Headers),
		Query:   cloneStrMap(in.Query),
	}
	var resp AuthResponse
	if err := i.invoke(ctx, call, fullMethod(ServiceAuth, "Authenticate"), plugin.StageAuthenticate, &req, &resp); err != nil {
		return plugin.AuthResult{}, err
	}
	return authResultFromWire(resp), nil
}

func authResultFromWire(resp AuthResponse) plugin.AuthResult {
	out := plugin.AuthResult{
		Rejected:      resp.Rejected,
		RejectCode:    resp.RejectCode,
		RejectMessage: resp.RejectMessage,
		Attrs:         cloneStrMap(resp.Attrs),
		AllowedModels: resp.AllowedModels,
	}
	if resp.Subject != nil {
		out.Subject = meta.Subject{ID: resp.Subject.ID, AuthDomain: resp.Subject.AuthDomain}
	}
	return out
}

// --- L1 ---

func (i *instance) RequestAdmit(ctx context.Context, in plugin.RequestAdmitInput) (plugin.AdmitResult, error) {
	call, _ := plugin.CallFrom(ctx)
	req := AdmitRequest{
		Call:           callToWire(call),
		RequestID:      call.RequestID,
		IdempotencyKey: in.IdempotencyKey,
		Subject:        SubjectWire{ID: in.Subject.ID, AuthDomain: in.Subject.AuthDomain},
		Attrs:          cloneStrMap(in.Attrs),
		Meta:           metaToWire(in.Meta),
	}
	var resp AdmitResponse
	if err := i.invoke(ctx, call, fullMethod(ServiceL1, "RequestAdmit"), plugin.StageRequestAdmit, &req, &resp); err != nil {
		return plugin.AdmitResult{}, err
	}
	return admitFromWire(resp), nil
}

func (i *instance) Admit(ctx context.Context, in plugin.PoolAdmitInput) (plugin.AdmitResult, error) {
	call, _ := plugin.CallFrom(ctx)
	req := AdmitRequest{
		Call:           callToWire(call),
		RequestID:      call.RequestID,
		IdempotencyKey: in.IdempotencyKey,
		PoolID:         in.PoolID,
		Subject:        SubjectWire{ID: in.Subject.ID, AuthDomain: in.Subject.AuthDomain},
		Meta:           metaToWire(in.Meta),
	}
	var resp AdmitResponse
	if err := i.invoke(ctx, call, fullMethod(ServiceL1, "Admit"), plugin.StageAdmit, &req, &resp); err != nil {
		return plugin.AdmitResult{}, err
	}
	return admitFromWire(resp), nil
}

func admitFromWire(resp AdmitResponse) plugin.AdmitResult {
	out := plugin.AdmitResult{
		Rejected:      resp.Rejected,
		NoCapacity:    resp.NoCapacity,
		RejectCode:    resp.RejectCode,
		RejectMessage: resp.RejectMessage,
	}
	if resp.Lease != nil {
		lease := wireToLease(*resp.Lease)
		out.Lease = &lease
	}
	return out
}

func (i *instance) Match(ctx context.Context, in plugin.L1DecisionInput) (plugin.MatchResult, error) {
	call, _ := plugin.CallFrom(ctx)
	req := L1DecisionRequest{
		Call:       callToWire(call),
		Subject:    SubjectWire{ID: in.Subject.ID, AuthDomain: in.Subject.AuthDomain},
		Attrs:      cloneStrMap(in.Attrs),
		Meta:       metaToWire(in.Meta),
		Candidates: candidatesToWire(in.Candidates),
	}
	var resp MatchResponse
	if err := i.invoke(ctx, call, fullMethod(ServiceL1, "Match"), plugin.StageMatch, &req, &resp); err != nil {
		return plugin.MatchResult{}, err
	}
	if err := validatePreferred(in.Candidates, resp.PreferredIDs); err != nil {
		return plugin.MatchResult{}, err
	}
	return plugin.MatchResult{PreferredIDs: append([]string(nil), resp.PreferredIDs...)}, nil
}

func (i *instance) Filter(ctx context.Context, in plugin.L1DecisionInput) (plugin.FilterResult, error) {
	call, _ := plugin.CallFrom(ctx)
	req := L1DecisionRequest{
		Call:       callToWire(call),
		Subject:    SubjectWire{ID: in.Subject.ID, AuthDomain: in.Subject.AuthDomain},
		Attrs:      cloneStrMap(in.Attrs),
		Meta:       metaToWire(in.Meta),
		Candidates: candidatesToWire(in.Candidates),
	}
	var resp FilterResponse
	if err := i.invoke(ctx, call, fullMethod(ServiceL1, "Filter"), plugin.StageFilter, &req, &resp); err != nil {
		return plugin.FilterResult{}, err
	}
	if err := validateFilterIDs(in.Candidates, resp.CandidateIDs); err != nil {
		return plugin.FilterResult{}, err
	}
	return plugin.FilterResult{CandidateIDs: append([]string(nil), resp.CandidateIDs...)}, nil
}

func (i *instance) Select(ctx context.Context, in plugin.L1DecisionInput) (plugin.SelectResult, error) {
	call, _ := plugin.CallFrom(ctx)
	req := L1DecisionRequest{
		Call:       callToWire(call),
		Subject:    SubjectWire{ID: in.Subject.ID, AuthDomain: in.Subject.AuthDomain},
		Attrs:      cloneStrMap(in.Attrs),
		Meta:       metaToWire(in.Meta),
		Candidates: candidatesToWire(in.Candidates),
	}
	var resp SelectResponse
	if err := i.invoke(ctx, call, fullMethod(ServiceL1, "Select"), plugin.StageSelect, &req, &resp); err != nil {
		return plugin.SelectResult{}, err
	}
	if err := validateSelect(in.Candidates, resp.CandidateID); err != nil {
		return plugin.SelectResult{}, err
	}
	return plugin.SelectResult{CandidateID: resp.CandidateID}, nil
}

func (i *instance) Failover(ctx context.Context, in plugin.FailoverInput) (plugin.FailoverResult, error) {
	call, _ := plugin.CallFrom(ctx)
	req := FailoverRequest{
		Call:         callToWire(call),
		FailedPoolID: in.FailedPoolID,
		FailureKind:  in.FailureKind,
	}
	var resp FailoverResponse
	if err := i.invoke(ctx, call, fullMethod(ServiceL1, "Failover"), plugin.StageFailover, &req, &resp); err != nil {
		return plugin.FailoverResult{}, err
	}
	return plugin.FailoverResult{NextPoolID: resp.NextPoolID}, nil
}

func (i *instance) RenewLease(ctx context.Context, lease plugin.Lease, idempotencyKey string) (plugin.Lease, error) {
	call, _ := plugin.CallFrom(ctx)
	req := LeaseRequest{Lease: leaseToWire(lease), IdempotencyKey: idempotencyKey}
	var resp LeaseResponse
	service := ServiceL1
	if lease.Scope == plugin.LeaseScopeEndpoint {
		service = ServiceL2
	}
	if err := i.invoke(ctx, call, fullMethod(service, "RenewLease"), plugin.StageRenewLease, &req, &resp); err != nil {
		return plugin.Lease{}, err
	}
	return wireToLease(resp.Lease), nil
}

func (i *instance) ReleaseLease(ctx context.Context, lease plugin.Lease, idempotencyKey string) error {
	call, _ := plugin.CallFrom(ctx)
	req := LeaseRequest{Lease: leaseToWire(lease), IdempotencyKey: idempotencyKey}
	var resp LeaseResponse
	service := ServiceL1
	if lease.Scope == plugin.LeaseScopeEndpoint {
		service = ServiceL2
	}
	return i.invoke(ctx, call, fullMethod(service, "ReleaseLease"), plugin.StageReleaseLease, &req, &resp)
}

func (i *instance) OnFinish(ctx context.Context, lease plugin.Lease, reason plugin.FinishReason) error {
	call, _ := plugin.CallFrom(ctx)
	req := FinishRequest{Lease: leaseToWire(lease), Reason: string(reason)}
	var resp FinishResponse
	service := ServiceL1
	if lease.Scope == plugin.LeaseScopeEndpoint {
		service = ServiceL2
	}
	return i.invoke(ctx, call, fullMethod(service, "OnFinish"), plugin.StageOnFinish, &req, &resp)
}

// --- L2 ---

type l2FilterInstance struct{ *instance }

func (i *l2FilterInstance) Filter(ctx context.Context, in plugin.L2DecisionInput) (plugin.FilterResult, error) {
	call, _ := plugin.CallFrom(ctx)
	req := L2DecisionRequest{
		Call:       callToWire(call),
		PoolID:     in.PoolID,
		Meta:       metaToWire(in.Meta),
		Candidates: candidatesToWire(in.Candidates),
	}
	var resp FilterResponse
	if err := i.invoke(ctx, call, fullMethod(ServiceL2, "Filter"), plugin.StageFilter, &req, &resp); err != nil {
		return plugin.FilterResult{}, err
	}
	if err := validateFilterIDs(in.Candidates, resp.CandidateIDs); err != nil {
		return plugin.FilterResult{}, err
	}
	return plugin.FilterResult{CandidateIDs: append([]string(nil), resp.CandidateIDs...)}, nil
}

func (i *instance) Score(ctx context.Context, in plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	call, _ := plugin.CallFrom(ctx)
	req := L2DecisionRequest{
		Call:       callToWire(call),
		PoolID:     in.PoolID,
		Meta:       metaToWire(in.Meta),
		Candidates: candidatesToWire(in.Candidates),
	}
	var resp ScoreResponse
	if err := i.invoke(ctx, call, fullMethod(ServiceL2, "Score"), plugin.StageScore, &req, &resp); err != nil {
		return plugin.ScoreResult{}, err
	}
	scores := make([]plugin.CandidateScore, 0, len(resp.Scores))
	for _, s := range resp.Scores {
		scores = append(scores, plugin.CandidateScore{CandidateID: s.CandidateID, Score: s.Score})
	}
	if err := scorecheck.Validate(in.Candidates, scores); err != nil {
		return plugin.ScoreResult{}, err
	}
	return plugin.ScoreResult{Scores: scores}, nil
}

func (i *instance) Pick(ctx context.Context, in plugin.L2DecisionInput) (plugin.PickResult, error) {
	call, _ := plugin.CallFrom(ctx)
	req := L2DecisionRequest{
		Call:       callToWire(call),
		PoolID:     in.PoolID,
		Meta:       metaToWire(in.Meta),
		Candidates: candidatesToWire(in.Candidates),
	}
	var resp PickResponse
	if err := i.invoke(ctx, call, fullMethod(ServiceL2, "Pick"), plugin.StagePick, &req, &resp); err != nil {
		return plugin.PickResult{}, err
	}
	if err := validateSelect(in.Candidates, resp.CandidateID); err != nil {
		return plugin.PickResult{}, err
	}
	return plugin.PickResult{
		CandidateID:   resp.CandidateID,
		PlanType:      resp.PlanType,
		PlanVersion:   resp.PlanVersion,
		ExecutionPlan: append([]byte(nil), resp.ExecutionPlan...),
	}, nil
}

func (i *instance) PostSchedule(ctx context.Context, in plugin.PostScheduleInput) (plugin.AdmitResult, error) {
	call, _ := plugin.CallFrom(ctx)
	req := PostScheduleRequest{
		Call:                callToWire(call),
		PoolID:              in.PoolID,
		CandidateID:         in.CandidateID,
		CandidateGeneration: in.Generation,
		IdempotencyKey:      in.IdempotencyKey,
	}
	var resp AdmitResponse
	if err := i.invoke(ctx, call, fullMethod(ServiceL2, "PostSchedule"), plugin.StagePostSchedule, &req, &resp); err != nil {
		return plugin.AdmitResult{}, err
	}
	return admitFromWire(resp), nil
}

// --- Transform / Metrics / Observer ---

func (i *instance) Transform(ctx context.Context, in plugin.TransformInput) (plugin.TransformResult, error) {
	call, _ := plugin.CallFrom(ctx)
	method := in.Stage
	if method == "" {
		method = plugin.StagePreRoute
	}
	req := TransformRequest{
		Call:        callToWire(call),
		Headers:     cloneStrMap(in.Headers),
		BoundedBody: append([]byte(nil), in.Body...),
	}
	var resp TransformResponse
	if err := i.invoke(ctx, call, fullMethod(ServiceTransform, method), method, &req, &resp); err != nil {
		return plugin.TransformResult{}, err
	}
	return plugin.TransformResult{
		Headers:       cloneStrMap(resp.Headers),
		Body:          append([]byte(nil), resp.BoundedBody...),
		Rejected:      resp.Rejected,
		RejectCode:    resp.RejectCode,
		RejectMessage: resp.RejectMessage,
	}, nil
}

func (i *instance) CollectSignals(ctx context.Context, in plugin.CollectSignalsInput) (plugin.SignalBatch, error) {
	call, _ := plugin.CallFrom(ctx)
	req := CollectSignalsRequest{
		PoolID:    in.PoolID,
		Endpoints: candidatesToWire(in.Endpoints),
		Cursor:    in.Cursor,
		Limit:     int32(min(in.Limit, 1<<30)), //nolint:gosec // bounded batch limit
	}
	var resp SignalBatchWire
	if err := i.invoke(ctx, call, fullMethod(ServiceMetricsCollector, "CollectSignals"), plugin.StageCollectSignals, &req, &resp); err != nil {
		return plugin.SignalBatch{}, err
	}
	out := plugin.SignalBatch{Cursor: resp.Cursor}
	for _, s := range resp.Signals {
		sig := plugin.Signal{
			EndpointID:      s.EndpointID,
			Generation:      s.Generation,
			Name:            s.Name,
			Value:           s.Value,
			Source:          s.Source,
			SemanticVersion: s.SemanticVersion,
		}
		if s.SampledUnixMs > 0 {
			sig.SampledAt = time.UnixMilli(s.SampledUnixMs)
		}
		if s.ExpiresUnixMs > 0 {
			sig.ExpiresAt = time.UnixMilli(s.ExpiresUnixMs)
		}
		out.Signals = append(out.Signals, sig)
	}
	return out, nil
}

func (i *instance) ConsumeEvents(ctx context.Context, batch plugin.EventBatch) (plugin.EventAck, error) {
	call, _ := plugin.CallFrom(ctx)
	req := EventBatchWire{}
	for _, e := range batch.Events {
		payload, _ := json.Marshal(e.Payload)
		req.Events = append(req.Events, EventWire{
			ID:          e.ID,
			RequestID:   e.RequestID,
			AttemptID:   e.AttemptID,
			Type:        e.Type,
			PayloadJSON: payload,
			Usage:       eventUsage(e.Payload),
		})
	}
	var resp EventAckWire
	if err := i.invoke(ctx, call, fullMethod(ServiceObserver, "ConsumeEvents"), plugin.StageConsumeEvents, &req, &resp); err != nil {
		return plugin.EventAck{Dropped: len(batch.Events)}, err
	}
	return plugin.EventAck{Accepted: int(resp.Accepted), Dropped: int(resp.Dropped)}, nil
}

// Ensure interface compliance for common shapes.
var (
	_ plugin.Authenticator    = (*instance)(nil)
	_ plugin.RequestAdmittor  = (*instance)(nil)
	_ plugin.L1Admittor       = (*instance)(nil)
	_ plugin.L1Matcher        = (*instance)(nil)
	_ plugin.L1Filterer       = (*instance)(nil)
	_ plugin.L1Selector       = (*instance)(nil)
	_ plugin.L1FailOverer     = (*instance)(nil)
	_ plugin.L2Scorer         = (*instance)(nil)
	_ plugin.L2Picker         = (*instance)(nil)
	_ plugin.L2PostScheduler  = (*instance)(nil)
	_ plugin.Transformer      = (*instance)(nil)
	_ plugin.MetricsCollector = (*instance)(nil)
	_ plugin.Observer         = (*instance)(nil)
	_ plugin.L2Filterer       = (*l2FilterInstance)(nil)
)
