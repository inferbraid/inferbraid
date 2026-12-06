package grpccarrier

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// TestHandlers are optional stage callbacks used by fixtures and examples.
type TestHandlers struct {
	Describe       func(context.Context) (DescribeResponse, error)
	ValidateConfig func(context.Context, []byte) (ValidateConfigResponse, error)
	RequestAdmit   func(context.Context, AdmitRequest) (AdmitResponse, error)
	Admit          func(context.Context, AdmitRequest) (AdmitResponse, error)
	Match          func(context.Context, L1DecisionRequest) (MatchResponse, error)
	FilterL1       func(context.Context, L1DecisionRequest) (FilterResponse, error)
	Select         func(context.Context, L1DecisionRequest) (SelectResponse, error)
	Failover       func(context.Context, FailoverRequest) (FailoverResponse, error)
	FilterL2       func(context.Context, L2DecisionRequest) (FilterResponse, error)
	Score          func(context.Context, L2DecisionRequest) (ScoreResponse, error)
	Pick           func(context.Context, L2DecisionRequest) (PickResponse, error)
	PostSchedule   func(context.Context, PostScheduleRequest) (AdmitResponse, error)
	RenewLease     func(context.Context, LeaseRequest) (LeaseResponse, error)
	ReleaseLease   func(context.Context, LeaseRequest) error
	OnFinish       func(context.Context, FinishRequest) error
	Authenticate   func(context.Context, AuthRequest) (AuthResponse, error)
	Transform      func(context.Context, string, TransformRequest) (TransformResponse, error)
	CollectSignals func(context.Context, CollectSignalsRequest) (SignalBatchWire, error)
	ConsumeEvents  func(context.Context, EventBatchWire) (EventAckWire, error)
}

// Server is a fixture/example gRPC plugin process.
type Server struct {
	VersionID string
	Handlers  TestHandlers

	mu     sync.Mutex
	leases map[string]LeaseWire
	grpc   *grpc.Server
}

// ListenAndServe starts a UDS or TCP plugin server. network is "unix" or "tcp".
func (s *Server) ListenAndServe(network, address string) (net.Listener, error) {
	if s.VersionID == "" {
		return nil, fmt.Errorf("grpccarrier: server VersionID required")
	}
	if s.leases == nil {
		s.leases = make(map[string]LeaseWire)
	}
	lc := net.ListenConfig{}
	ln, err := lc.Listen(context.Background(), network, address)
	if err != nil {
		return nil, err
	}
	s.grpc = grpc.NewServer(
		grpc.ForceServerCodec(jsonCodec{}),
		grpc.MaxRecvMsgSize(4<<20),
		grpc.MaxSendMsgSize(4<<20),
		grpc.UnaryInterceptor(s.versionGuard),
	)
	registerServices(s.grpc, s)
	go func() { _ = s.grpc.Serve(ln) }()
	return ln, nil
}

func (s *Server) Stop() {
	if s.grpc != nil {
		s.grpc.GracefulStop()
	}
}

func (s *Server) versionGuard(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	// Authority / :authority carries the pinned VersionID from the dialer.
	_, _ = metadata.FromIncomingContext(ctx)
	return handler(ctx, req)
}

// pluginService is the RegisterService HandlerType marker. Every Server
// implements the empty interface, satisfying grpc's Implements check.
type pluginService any

func registerServices(gs *grpc.Server, s *Server) {
	gs.RegisterService(&grpc.ServiceDesc{
		ServiceName: ServicePluginInfo,
		HandlerType: (*pluginService)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "Describe", Handler: unaryHandler(s.describe)},
			{MethodName: "ValidateConfig", Handler: unaryHandler(s.validateConfig)},
		},
		Streams: []grpc.StreamDesc{},
	}, s)
	gs.RegisterService(&grpc.ServiceDesc{
		ServiceName: ServiceAuth,
		HandlerType: (*pluginService)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "Authenticate", Handler: unaryHandler(s.authenticate)},
			{MethodName: "Verify", Handler: unaryHandler(s.authenticate)},
			{MethodName: "Enrich", Handler: unaryHandler(s.authenticate)},
		},
		Streams: []grpc.StreamDesc{},
	}, s)
	gs.RegisterService(&grpc.ServiceDesc{
		ServiceName: ServiceL1,
		HandlerType: (*pluginService)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "RequestAdmit", Handler: unaryHandler(s.requestAdmit)},
			{MethodName: "Match", Handler: unaryHandler(s.match)},
			{MethodName: "Filter", Handler: unaryHandler(s.filterL1)},
			{MethodName: "Select", Handler: unaryHandler(s.selectL1)},
			{MethodName: "Admit", Handler: unaryHandler(s.admit)},
			{MethodName: "Failover", Handler: unaryHandler(s.failover)},
			{MethodName: "RenewLease", Handler: unaryHandler(s.renewLease)},
			{MethodName: "ReleaseLease", Handler: unaryHandler(s.releaseLease)},
			{MethodName: "OnFinish", Handler: unaryHandler(s.onFinish)},
		},
		Streams: []grpc.StreamDesc{},
	}, s)
	gs.RegisterService(&grpc.ServiceDesc{
		ServiceName: ServiceL2,
		HandlerType: (*pluginService)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "Filter", Handler: unaryHandler(s.filterL2)},
			{MethodName: "Score", Handler: unaryHandler(s.score)},
			{MethodName: "Pick", Handler: unaryHandler(s.pick)},
			{MethodName: "PostSchedule", Handler: unaryHandler(s.postSchedule)},
			{MethodName: "RenewLease", Handler: unaryHandler(s.renewLease)},
			{MethodName: "ReleaseLease", Handler: unaryHandler(s.releaseLease)},
			{MethodName: "OnFinish", Handler: unaryHandler(s.onFinish)},
		},
		Streams: []grpc.StreamDesc{},
	}, s)
	gs.RegisterService(&grpc.ServiceDesc{
		ServiceName: ServiceTransform,
		HandlerType: (*pluginService)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "PreRoute", Handler: unaryHandler(s.transformPreRoute)},
			{MethodName: "Upstream", Handler: unaryHandler(s.transformUpstream)},
			{MethodName: "Response", Handler: unaryHandler(s.transformResponse)},
		},
		Streams: []grpc.StreamDesc{},
	}, s)
	gs.RegisterService(&grpc.ServiceDesc{
		ServiceName: ServiceMetricsCollector,
		HandlerType: (*pluginService)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "CollectSignals", Handler: unaryHandler(s.collectSignals)},
		},
		Streams: []grpc.StreamDesc{},
	}, s)
	gs.RegisterService(&grpc.ServiceDesc{
		ServiceName: ServiceObserver,
		HandlerType: (*pluginService)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "ConsumeEvents", Handler: unaryHandler(s.consumeEvents)},
		},
		Streams: []grpc.StreamDesc{},
	}, s)
}

func unaryHandler(fn func(ctx context.Context, req any) (any, error)) grpc.MethodHandler {
	return func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
		var raw jsonRaw
		if err := dec(&raw); err != nil {
			return nil, err
		}
		handler := func(ctx context.Context, req any) (any, error) {
			return fn(ctx, req)
		}
		if interceptor == nil {
			return handler(ctx, raw)
		}
		info := &grpc.UnaryServerInfo{Server: srv}
		return interceptor(ctx, raw, info, handler)
	}
}

// jsonRaw captures the decoded request envelope for dispatch.
type jsonRaw = map[string]any

func (s *Server) describe(ctx context.Context, _ any) (any, error) {
	if s.Handlers.Describe != nil {
		return s.Handlers.Describe(ctx)
	}
	name, version, _ := splitVersionID(s.VersionID)
	return DescribeResponse{
		Name:            name,
		Version:         version,
		Runtime:         string(plugin.RuntimeGRPC),
		ContractVersion: CarrierContractVersion,
		CarrierVersion:  CarrierContractVersion,
		Stages: []string{
			plugin.StageAuthenticate,
			plugin.StageRequestAdmit, plugin.StageMatch, plugin.StageFilter,
			plugin.StageSelect, plugin.StageAdmit, plugin.StageFailover,
			plugin.StageScore, plugin.StagePick, plugin.StagePostSchedule,
			plugin.StageRenewLease, plugin.StageReleaseLease, plugin.StageOnFinish,
			plugin.StagePreRoute, plugin.StageUpstream, plugin.StageResponse,
			plugin.StageCollectSignals, plugin.StageConsumeEvents,
		},
	}, nil
}

func (s *Server) validateConfig(ctx context.Context, req any) (any, error) {
	raw, _ := marshalJSON(req)
	var parsed ValidateConfigRequest
	_ = unmarshalJSON(raw, &parsed)
	if s.Handlers.ValidateConfig != nil {
		return s.Handlers.ValidateConfig(ctx, parsed.Config)
	}
	return ValidateConfigResponse{OK: true}, nil
}

func decodeAs[T any](req any) (T, error) {
	var out T
	raw, err := marshalJSON(req)
	if err != nil {
		return out, status.Errorf(codes.InvalidArgument, "encode: %v", err)
	}
	if err := unmarshalJSON(raw, &out); err != nil {
		return out, status.Errorf(codes.InvalidArgument, "decode: %v", err)
	}
	return out, nil
}

func (s *Server) authenticate(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[AuthRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.Authenticate != nil {
		return s.Handlers.Authenticate(ctx, in)
	}
	return AuthResponse{Rejected: true, RejectCode: "unimplemented"}, nil
}

func (s *Server) requestAdmit(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[AdmitRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.RequestAdmit != nil {
		return s.Handlers.RequestAdmit(ctx, in)
	}
	return s.defaultAdmit(in, plugin.LeaseScopeRequest)
}

func (s *Server) admit(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[AdmitRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.Admit != nil {
		return s.Handlers.Admit(ctx, in)
	}
	return s.defaultAdmit(in, plugin.LeaseScopePool)
}

func (s *Server) defaultAdmit(in AdmitRequest, scope plugin.LeaseScope) (AdmitResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.leases[in.IdempotencyKey]; ok {
		return AdmitResponse{Lease: &existing}, nil
	}
	lease := LeaseWire{
		ID:             fmt.Sprintf("lease-%s", in.IdempotencyKey),
		Scope:          string(scope),
		ResourceID:     in.PoolID,
		ExpiresUnixMs:  time.Now().Add(30 * time.Second).UnixMilli(),
		IdempotencyKey: in.IdempotencyKey,
	}
	if lease.ResourceID == "" {
		lease.ResourceID = in.RequestID
	}
	s.leases[in.IdempotencyKey] = lease
	return AdmitResponse{Lease: &lease}, nil
}

func (s *Server) match(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[L1DecisionRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.Match != nil {
		return s.Handlers.Match(ctx, in)
	}
	return MatchResponse{}, nil
}

func (s *Server) filterL1(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[L1DecisionRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.FilterL1 != nil {
		return s.Handlers.FilterL1(ctx, in)
	}
	ids := make([]string, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		ids = append(ids, c.ID)
	}
	return FilterResponse{CandidateIDs: ids}, nil
}

func (s *Server) selectL1(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[L1DecisionRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.Select != nil {
		return s.Handlers.Select(ctx, in)
	}
	if len(in.Candidates) == 0 {
		return SelectResponse{}, nil
	}
	return SelectResponse{CandidateID: in.Candidates[0].ID}, nil
}

func (s *Server) failover(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[FailoverRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.Failover != nil {
		return s.Handlers.Failover(ctx, in)
	}
	return FailoverResponse{}, nil
}

func (s *Server) filterL2(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[L2DecisionRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.FilterL2 != nil {
		return s.Handlers.FilterL2(ctx, in)
	}
	ids := make([]string, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		ids = append(ids, c.ID)
	}
	return FilterResponse{CandidateIDs: ids}, nil
}

func (s *Server) score(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[L2DecisionRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.Score != nil {
		return s.Handlers.Score(ctx, in)
	}
	scores := make([]CandidateScoreWire, 0, len(in.Candidates))
	for i, c := range in.Candidates {
		scores = append(scores, CandidateScoreWire{CandidateID: c.ID, Score: 1.0 / float64(i+1)})
	}
	return ScoreResponse{Scores: scores}, nil
}

func (s *Server) pick(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[L2DecisionRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.Pick != nil {
		return s.Handlers.Pick(ctx, in)
	}
	if len(in.Candidates) == 0 {
		return PickResponse{}, nil
	}
	return PickResponse{CandidateID: in.Candidates[0].ID}, nil
}

func (s *Server) postSchedule(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[PostScheduleRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.PostSchedule != nil {
		return s.Handlers.PostSchedule(ctx, in)
	}
	return s.defaultAdmit(AdmitRequest{
		Call:           in.Call,
		IdempotencyKey: in.IdempotencyKey,
		PoolID:         in.CandidateID,
	}, plugin.LeaseScopeEndpoint)
}

func (s *Server) renewLease(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[LeaseRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.RenewLease != nil {
		return s.Handlers.RenewLease(ctx, in)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lease, ok := s.leases[in.IdempotencyKey]
	if !ok {
		lease = in.Lease
	}
	lease.ExpiresUnixMs = time.Now().Add(30 * time.Second).UnixMilli()
	s.leases[in.IdempotencyKey] = lease
	return LeaseResponse{Lease: lease}, nil
}

func (s *Server) releaseLease(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[LeaseRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.ReleaseLease != nil {
		if err := s.Handlers.ReleaseLease(ctx, in); err != nil {
			return nil, err
		}
		return LeaseResponse{}, nil
	}
	s.mu.Lock()
	delete(s.leases, in.IdempotencyKey)
	s.mu.Unlock()
	return LeaseResponse{}, nil
}

func (s *Server) onFinish(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[FinishRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.OnFinish != nil {
		if err := s.Handlers.OnFinish(ctx, in); err != nil {
			return nil, err
		}
	}
	return FinishResponse{}, nil
}

func (s *Server) transformPreRoute(ctx context.Context, req any) (any, error) {
	return s.transform(ctx, plugin.StagePreRoute, req)
}
func (s *Server) transformUpstream(ctx context.Context, req any) (any, error) {
	return s.transform(ctx, plugin.StageUpstream, req)
}
func (s *Server) transformResponse(ctx context.Context, req any) (any, error) {
	return s.transform(ctx, plugin.StageResponse, req)
}

func (s *Server) transform(ctx context.Context, stage string, req any) (any, error) {
	in, err := decodeAs[TransformRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.Transform != nil {
		return s.Handlers.Transform(ctx, stage, in)
	}
	return TransformResponse{Headers: in.Headers, BoundedBody: in.BoundedBody}, nil
}

func (s *Server) collectSignals(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[CollectSignalsRequest](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.CollectSignals != nil {
		return s.Handlers.CollectSignals(ctx, in)
	}
	return SignalBatchWire{}, nil
}

func (s *Server) consumeEvents(ctx context.Context, req any) (any, error) {
	in, err := decodeAs[EventBatchWire](req)
	if err != nil {
		return nil, err
	}
	if s.Handlers.ConsumeEvents != nil {
		return s.Handlers.ConsumeEvents(ctx, in)
	}
	accepted := min(len(in.Events), 1<<30)
	return EventAckWire{Accepted: int32(accepted)}, nil //nolint:gosec // bounded above
}

func splitVersionID(id string) (name, version string, ok bool) {
	for i := len(id) - 1; i >= 0; i-- {
		if id[i] == '@' {
			return id[:i], id[i+1:], true
		}
	}
	return id, "", false
}
