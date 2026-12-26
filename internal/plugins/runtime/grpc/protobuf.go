package grpccarrier

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// ProtobufFactory hosts the public plugin.v1 protocol over an operator-provided
// Unix socket. The legacy fixture carrier continues to use its JSON codec.
type ProtobufFactory struct {
	installation      *Installation
	developmentScopes []registry.MountScope
	configGate        chan struct{}
	boundConfig       string
	manifest          plugin.Manifest
	endpoint          Endpoint
	limits            Limits
}

func NewProtobufFactory(manifest plugin.Manifest, socket string, peerUID uint32) (*ProtobufFactory, error) {
	if strings.HasPrefix(manifest.ImplementationID, "signed-sha256:") {
		return nil, fmt.Errorf("reserved plugin identity prefix")
	}
	manifest.Runtime = plugin.RuntimeGRPC
	manifest.ContractVersion = capabilities.GRPCContract
	manifest.CarrierVersion = capabilities.GRPCContract
	if !capabilities.ExternalManifest(manifest) {
		return nil, fmt.Errorf("unsupported external manifest for %s", manifest.Key())
	}
	if !filepath.IsAbs(socket) || strings.ContainsRune(socket, 0) {
		return nil, fmt.Errorf("plugin %s requires an absolute Unix socket path", manifest.Key())
	}
	manifest.Stages = slices.Clone(manifest.Stages)
	return &ProtobufFactory{
		manifest: manifest, configGate: make(chan struct{}, 1),
		endpoint: Endpoint{
			singleUse: true, Transport: TransportUDS, Address: socket, VersionID: manifest.Key(), ExpectedPeerUID: peerUID,
		},
		limits: (Limits{}).normalized(),
	}, nil
}

func (f *ProtobufFactory) Manifest() plugin.Manifest {
	manifest := f.manifest
	manifest.Stages = slices.Clone(manifest.Stages)
	return manifest
}

func (f *ProtobufFactory) Create(ctx context.Context, config []byte) (plugin.Instance, error) {
	return f.CreateForMount(ctx, config, registry.MountScope{})
}

// CreateForMount binds validation to the compiled stage, independently of
// plugin-controlled configuration. The metadata is scoped to ValidateConfig.
func (f *ProtobufFactory) CreateForMount(ctx context.Context, config []byte, scope registry.MountScope) (plugin.Instance, error) {
	ctx, cancel := context.WithTimeout(ctx, f.limits.DialTimeout)
	defer cancel()
	digest := sum(config)
	if f.installation != nil {
		if err := f.installation.validate(f); err != nil {
			return nil, err
		}
		if err := protected(f.endpoint.Address, true); err != nil {
			return nil, err
		}
	}
	if !f.ApprovesConfig(scope, config) {
		return nil, fmt.Errorf("unapproved plugin configuration")
	}
	single := f.manifest.Category == plugin.CategoryObserver || slices.Contains(f.manifest.Stages, plugin.StageRequestAdmit)
	if single {
		select {
		case f.configGate <- struct{}{}:
			defer func() { <-f.configGate }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if f.boundConfig != "" && f.boundConfig != digest {
			return nil, fmt.Errorf("conflicting process-wide plugin configuration")
		}
	}
	conn, _, err := dial(ctx, f.endpoint, TLSConfig{}, f.limits)
	if err != nil {
		return nil, err
	}
	ready := false
	defer func() {
		if !ready {
			_ = conn.Close()
		}
	}()

	ctx = metadata.NewOutgoingContext(ctx, nil)
	info := pluginv1.NewPluginInfoClient(conn)
	desc, err := info.Describe(ctx, &pluginv1.DescribeRequest{})
	if err != nil {
		return nil, fmt.Errorf("describe external plugin: %w", mapRPCError(err))
	}
	m := f.manifest
	if desc.GetName() != m.Name || desc.GetVersion() != m.Version ||
		desc.GetImplementationId() != m.ImplementationID || desc.GetCategory() != string(m.Category) ||
		desc.GetRuntime() != string(m.Runtime) || desc.GetContractVersion() != m.ContractVersion ||
		(desc.GetCarrierVersion() != "" && desc.GetCarrierVersion() != m.CarrierVersion) {
		return nil, fmt.Errorf("external plugin identity or contract differs from registered manifest")
	}
	if err := capabilities.CheckGRPCPrivileges(desc.GetRequiredCapabilities(), desc.GetPermissions()); err != nil {
		return nil, fmt.Errorf("external plugin requests privileges unavailable to the registered stages")
	}
	for _, stage := range m.Stages {
		if !slices.Contains(desc.GetStages(), stage) {
			return nil, fmt.Errorf("external plugin does not describe registered stage %s", stage)
		}
	}
	validationCtx := ctx
	if namespace := scope.Namespace; namespace != "" {
		validationCtx = metadata.AppendToOutgoingContext(ctx, "inferbraid-mount-namespace", namespace)
	}
	result, err := info.ValidateConfig(validationCtx, &pluginv1.ValidateConfigRequest{Config: config})
	if err != nil {
		return nil, fmt.Errorf("validate external plugin config: %w", mapRPCError(err))
	}
	if !result.GetOk() {
		return nil, fmt.Errorf("external plugin rejected mount config")
	}
	i := &protobufInstance{
		conn: conn, limits: f.limits, config: slices.Clone(config),
		configID: "sha256:" + digest,
		l1:       pluginv1.NewL1Client(conn),
		l2:       pluginv1.NewL2Client(conn),
		observer: pluginv1.NewObserverClient(conn),
		slots:    make(chan struct{}, f.limits.MaxConcurrency),
	}
	if single {
		f.boundConfig = digest
	}
	ready = true
	switch m.Category {
	case plugin.CategoryL1:
		return &protobufL1{i}, nil
	case plugin.CategoryObserver:
		return &protobufObserver{i}, nil
	default:
		return &protobufL2{i}, nil
	}
}

type protobufInstance struct {
	cleanupWarning sync.Once
	conn           *grpc.ClientConn
	limits         Limits
	config         []byte
	configID       string
	l1             pluginv1.L1Client
	l2             pluginv1.L2Client
	observer       pluginv1.ObserverClient
	slots          chan struct{}
}

func (i *protobufInstance) Close(context.Context) error { return i.conn.Close() }

func invokeProto[In, Out any](
	ctx context.Context,
	i *protobufInstance,
	req *In,
	call func(context.Context, *In, ...grpc.CallOption) (*Out, error),
) (*Out, error) {
	info, _ := plugin.CallFrom(ctx)
	if err := assertReadOnlyAllowed(info.Mode, "", false, false); err != nil {
		return nil, err
	}
	select {
	case i.slots <- struct{}{}:
		defer func() { <-i.slots }()
	default:
		return nil, plugin.NewError(plugin.KindUnavailable, "plugin_overloaded", "gRPC plugin concurrency limit reached")
	}
	ctx, cancel := context.WithTimeout(ctx, i.limits.DefaultDeadline)
	defer cancel()
	out, err := call(metadata.NewOutgoingContext(ctx, nil), req)
	return out, mapRPCError(err)
}

func (i *protobufInstance) callContext(ctx context.Context) *pluginv1.CallContext {
	call, _ := plugin.CallFrom(ctx)
	var deadline int64
	if !call.Deadline.IsZero() {
		deadline = call.Deadline.UnixMilli()
	}
	return &pluginv1.CallContext{
		MountId: call.MountID, PlanRevision: call.PlanRevision, PluginVersionId: call.PluginVersionID,
		CarrierVersionId: capabilities.GRPCContract, ConfigVersionId: i.configID,
		EnvironmentVersion: call.EnvironmentVersion, RequestId: call.RequestID, AttemptId: call.AttemptID,
		CallId: call.CallID, Mode: string(call.Mode), DeadlineUnixMs: deadline,
	}
}

func protobufMeta(m meta.RequestMeta) *pluginv1.RequestMeta {
	// This v1 projection is an allowlist, not a serialization of RequestMeta.
	// Adapter-local Extensions must not cross the external plugin boundary.
	return &pluginv1.RequestMeta{
		OperationId: m.OperationID, RouteKey: m.RouteKey, ResponseMode: m.ResponseMode,
		RequiredCapabilities: m.RequiredCaps, EstimatedInputTokens: m.EstimatedIn, ExplicitBudget: m.ExplicitBudget,
	}
}

// Project only host-selected pool or endpoint capabilities. Never iterate
// the source map, which can include opaque engine or deployment metadata.
func candidateAttrs(stage string, src map[string]string) map[string]string {
	switch stage {
	case plugin.StageSelect:
		var hints map[string]string
		for _, key := range []string{"cost_units", "latency_ms", "capacity"} {
			raw := src[key]
			if raw == "" || len(raw) > 10 {
				continue
			}
			if n, err := strconv.ParseUint(raw, 10, 32); err == nil {
				if hints == nil {
					hints = make(map[string]string, 3)
				}
				hints[key] = strconv.FormatUint(n, 10)
			}
		}
		return hints
	case plugin.StagePick:
		if role := src["pd_role"]; role == "prefill" || role == "decode" {
			return map[string]string{"pd_role": role}
		}
	}
	return nil
}

// RequestAdmitInput comes from the authenticated runner. Reject invalid
// identity or tier instead of merging principals or changing quota classes.
func admissionAttrs(in plugin.RequestAdmitInput) (map[string]string, error) {
	if in.Subject.ID == "" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "invalid_identity", "missing admission identity")
	}
	for _, v := range []string{in.Subject.ID, in.Subject.AuthDomain} {
		if len(v) > 256 || !utf8.ValidString(v) || strings.ContainsAny(v, "\x00\r\n") {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "invalid_identity", "invalid admission identity")
		}
	}
	tier, ok := in.Attrs["tier"]
	if !ok {
		return nil, nil
	}
	if tier == "" || len(tier) > 64 || strings.Trim(tier, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-") != "" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "invalid_tier", "invalid admission tier")
	}
	return map[string]string{"tier": tier}, nil
}

func protobufCandidates(candidates []plugin.Candidate, stage string) []*pluginv1.Candidate {
	out := make([]*pluginv1.Candidate, 0, len(candidates))
	for _, c := range candidates {
		out = append(out, &pluginv1.Candidate{Id: c.ID, Generation: c.Generation, Attrs: candidateAttrs(stage, c.Attrs)})
	}
	return out
}

type protobufL1 struct{ *protobufInstance }

func (i *protobufL1) input(ctx context.Context, in plugin.L1DecisionInput, stage string) *pluginv1.L1DecisionRequest {
	call := i.callContext(ctx)
	return &pluginv1.L1DecisionRequest{
		MountId: call.MountId, RequestId: call.RequestId, Call: call,
		Meta: protobufMeta(in.Meta), Candidates: protobufCandidates(in.Candidates, stage), Config: i.config,
	}
}

func (i *protobufL1) Match(ctx context.Context, in plugin.L1DecisionInput) (plugin.MatchResult, error) {
	out, err := invokeProto(ctx, i.protobufInstance, i.input(ctx, in, plugin.StageMatch), i.l1.Match)
	return plugin.MatchResult{PreferredIDs: out.GetPreferredIds()}, err
}

func (i *protobufL1) Filter(ctx context.Context, in plugin.L1DecisionInput) (plugin.FilterResult, error) {
	out, err := invokeProto(ctx, i.protobufInstance, i.input(ctx, in, plugin.StageFilter), i.l1.Filter)
	return plugin.FilterResult{CandidateIDs: out.GetCandidateIds()}, err
}

// Select exposes only canonical unsigned policy hints for already eligible pools.
func (i *protobufL1) Select(ctx context.Context, in plugin.L1DecisionInput) (plugin.SelectResult, error) {
	req := i.input(ctx, in, plugin.StageSelect)
	out, err := invokeProto(ctx, i.protobufInstance, req, i.l1.Select)
	if err != nil {
		return plugin.SelectResult{}, err
	}
	id := out.GetCandidateId()
	if id == "" {
		return plugin.SelectResult{}, plugin.NewError(plugin.KindInvalidOutput, "missing_candidate", "select returned empty candidate_id")
	}
	if err := validateSelect(in.Candidates, id); err != nil {
		return plugin.SelectResult{}, err
	}
	return plugin.SelectResult{CandidateID: id}, nil
}

// RequestAdmit is once-per-logical-request admission. The idempotency key is
// stable across attempts; the lease scope comes from the plugin and is
// rechecked by the host before it is used.
func (i *protobufL1) RequestAdmit(ctx context.Context, in plugin.RequestAdmitInput) (plugin.AdmitResult, error) {
	attrs, err := admissionAttrs(in)
	if err != nil {
		return plugin.AdmitResult{}, err
	}
	call := i.callContext(ctx)
	req := &pluginv1.AdmitRequest{
		MountId: call.MountId, RequestId: call.RequestId, AttemptId: call.AttemptId,
		IdempotencyKey: in.IdempotencyKey, Subject: protobufSubject(in.Subject),
		Call: call, Attrs: attrs,
	}
	out, err := invokeProto(ctx, i.protobufInstance, req, i.l1.RequestAdmit)
	if err != nil {
		return plugin.AdmitResult{}, err
	}
	return admitFromProto(out), nil
}

func (i *protobufL1) RenewLease(ctx context.Context, lease plugin.Lease, key string) (plugin.Lease, error) {
	req := &pluginv1.LeaseRequest{Lease: leaseToProto(lease), IdempotencyKey: key}
	out, err := invokeProto(ctx, i.protobufInstance, req, i.l1.RenewLease)
	if err != nil {
		return plugin.Lease{}, err
	}
	return leaseFromProto(out.GetLease())
}

func (i *protobufL1) ReleaseLease(ctx context.Context, lease plugin.Lease, key string) error {
	req := &pluginv1.LeaseRequest{Lease: leaseToProto(lease), IdempotencyKey: key}
	_, err := invokeProto(ctx, i.protobufInstance, req, i.l1.ReleaseLease)
	if err != nil {
		i.cleanupWarning.Do(func() { slog.WarnContext(ctx, "external plugin lease cleanup incomplete", "operation", "ReleaseLease") })
	}
	return err
}

func (i *protobufL1) OnFinish(ctx context.Context, lease plugin.Lease, reason plugin.FinishReason) error {
	req := &pluginv1.FinishRequest{Lease: leaseToProto(lease), Reason: string(reason)}
	_, err := invokeProto(ctx, i.protobufInstance, req, i.l1.OnFinish)
	if err != nil {
		i.cleanupWarning.Do(func() { slog.WarnContext(ctx, "external plugin lease cleanup incomplete", "operation", "OnFinish") })
	}
	return err
}

func protobufSubject(s meta.Subject) *pluginv1.Subject {
	return &pluginv1.Subject{Id: s.ID, AuthDomain: s.AuthDomain}
}

func admitFromProto(out *pluginv1.AdmitResponse) plugin.AdmitResult {
	result := plugin.AdmitResult{
		Rejected: out.GetRejected(), NoCapacity: out.GetNoCapacity(),
		RejectCode: out.GetRejectCode(), RejectMessage: out.GetRejectMessage(),
	}
	if lease, err := leaseFromProto(out.GetLease()); err == nil && lease.ID != "" {
		result.Lease = &lease
	}
	return result
}

func leaseToProto(lease plugin.Lease) *pluginv1.Lease {
	out := &pluginv1.Lease{
		Id: lease.ID, Scope: string(lease.Scope), ResourceId: lease.ResourceID,
		IdempotencyKey: lease.IdempotencyKey,
	}
	if !lease.ExpiresAt.IsZero() {
		out.ExpiresUnixMs = lease.ExpiresAt.UnixMilli()
	}
	return out
}

func leaseFromProto(in *pluginv1.Lease) (plugin.Lease, error) {
	if in == nil {
		return plugin.Lease{}, nil
	}
	lease := plugin.Lease{
		ID: in.GetId(), Scope: plugin.LeaseScope(in.GetScope()),
		ResourceID: in.GetResourceId(), IdempotencyKey: in.GetIdempotencyKey(),
	}
	if in.GetExpiresUnixMs() > 0 {
		lease.ExpiresAt = time.UnixMilli(in.GetExpiresUnixMs())
	}
	return lease, nil
}

const maxExecutionPlanBytes = 64 << 10

// protobufObserver delivers bounded, redacted events over the public
// Observer.ConsumeEvents RPC. The first release is best-effort: the host
// never replays an unknown or invalid acknowledgement.
type protobufObserver struct{ *protobufInstance }

func (i *protobufObserver) ConsumeEvents(ctx context.Context, batch plugin.EventBatch) (plugin.EventAck, error) {
	call := i.callContext(ctx)
	req := &pluginv1.EventBatch{BatchId: call.CallId, Events: make([]*pluginv1.Event, 0, len(batch.Events))}
	if req.BatchId == "" {
		req.BatchId = call.RequestId
	}
	for _, event := range batch.Events {
		fields := externalEventFields(event.Payload)
		payload, err := json.Marshal(fields)
		if err != nil {
			return plugin.EventAck{}, plugin.NewError(plugin.KindInvalidOutput, "event_not_serializable", "invalid event payload")
		}
		req.Events = append(req.Events, &pluginv1.Event{
			Id: event.ID, RequestId: event.RequestID, AttemptId: event.AttemptID,
			Type: event.Type, PayloadJson: payload, Usage: protobufEventUsage(fields),
		})
	}
	out, err := invokeProto(ctx, i.protobufInstance, req, i.observer.ConsumeEvents)
	if err != nil {
		return plugin.EventAck{Dropped: len(batch.Events)}, err
	}
	ack := plugin.EventAck{Accepted: int(out.GetAccepted()), Dropped: int(out.GetDropped())}
	if ack.Accepted < 0 || ack.Dropped < 0 || ack.Accepted+ack.Dropped != len(batch.Events) {
		return plugin.EventAck{}, plugin.NewError(plugin.KindInvalidOutput, "invalid_event_ack",
			"event ack counts must be non-negative and sum to the batch size")
	}
	return ack, nil
}

func protobufEventUsage(payload map[string]any) *pluginv1.Usage {
	wire := eventUsage(payload)
	if wire == nil {
		return nil
	}
	return &pluginv1.Usage{
		Availability: wire.Availability, Semantics: wire.Semantics,
		InputTokens: wire.InputTokens, OutputTokens: wire.OutputTokens, TotalTokens: wire.TotalTokens,
	}
}

type protobufL2 struct{ *protobufInstance }

func protobufScores(scores []plugin.CandidateScore) []*pluginv1.CandidateScore {
	if len(scores) == 0 {
		return nil
	}
	out := make([]*pluginv1.CandidateScore, 0, len(scores))
	for _, s := range scores {
		out = append(out, &pluginv1.CandidateScore{CandidateId: s.CandidateID, Score: s.Score})
	}
	return out
}

func (i *protobufL2) input(ctx context.Context, in plugin.L2DecisionInput, stage string) *pluginv1.L2DecisionRequest {
	var scores []*pluginv1.CandidateScore
	if stage == plugin.StagePick {
		scores = protobufScores(in.AggregatedScores)
	}
	return &pluginv1.L2DecisionRequest{
		Call: i.callContext(ctx), PoolId: in.PoolID, Meta: protobufMeta(in.Meta),
		Candidates: protobufCandidates(in.Candidates, stage), Config: i.config,
		AggregatedScores: scores,
	}
}

func (i *protobufL2) Filter(ctx context.Context, in plugin.L2DecisionInput) (plugin.FilterResult, error) {
	out, err := invokeProto(ctx, i.protobufInstance, i.input(ctx, in, plugin.StageFilter), i.l2.Filter)
	return plugin.FilterResult{CandidateIDs: out.GetCandidateIds()}, err
}

func (i *protobufL2) Score(ctx context.Context, in plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	out, err := invokeProto(ctx, i.protobufInstance, i.input(ctx, in, plugin.StageScore), i.l2.Score)
	if err != nil {
		return plugin.ScoreResult{}, err
	}
	scores := make([]plugin.CandidateScore, 0, len(out.GetScores()))
	for _, score := range out.GetScores() {
		scores = append(scores, plugin.CandidateScore{CandidateID: score.GetCandidateId(), Score: score.GetScore()})
	}
	return plugin.ScoreResult{Scores: scores}, nil
}

func (i *protobufL2) Pick(ctx context.Context, in plugin.L2DecisionInput) (plugin.PickResult, error) {
	out, err := invokeProto(ctx, i.protobufInstance, i.input(ctx, in, plugin.StagePick), i.l2.Pick)
	if err != nil {
		return plugin.PickResult{}, err
	}
	candidateID := strings.TrimSpace(out.GetCandidateId())
	if candidateID == "" {
		return plugin.PickResult{}, plugin.NewError(plugin.KindInvalidOutput, "missing_candidate", "pick returned empty candidate_id")
	}
	if err := validateSelect(in.Candidates, candidateID); err != nil {
		return plugin.PickResult{}, err
	}
	rawPlan := out.GetExecutionPlan()
	if len(rawPlan) > maxExecutionPlanBytes {
		return plugin.PickResult{}, plugin.NewError(plugin.KindInvalidOutput, "execution_plan_too_large",
			fmt.Sprintf("pick execution_plan exceeds %d bytes", maxExecutionPlanBytes))
	}
	return plugin.PickResult{
		CandidateID:   candidateID,
		PlanType:      strings.TrimSpace(out.GetPlanType()),
		PlanVersion:   strings.TrimSpace(out.GetPlanVersion()),
		ExecutionPlan: slices.Clone(rawPlan),
	}, nil
}

var (
	_ plugin.L1Matcher       = (*protobufL1)(nil)
	_ plugin.L1Filterer      = (*protobufL1)(nil)
	_ plugin.RequestAdmittor = (*protobufL1)(nil)
	_ plugin.L2Filterer      = (*protobufL2)(nil)
	_ plugin.L2Scorer        = (*protobufL2)(nil)
	_ plugin.L2Picker        = (*protobufL2)(nil)
	_ plugin.Observer        = (*protobufObserver)(nil)
)
