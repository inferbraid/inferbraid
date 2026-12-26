package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/backendpool"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	ctrldiscovery "github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	ctrlsync "github.com/inferbraid/inferbraid/internal/control/sync"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
	dpdiscovery "github.com/inferbraid/inferbraid/internal/dataplane/discovery"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	planholder "github.com/inferbraid/inferbraid/internal/dataplane/plan"
	dprev "github.com/inferbraid/inferbraid/internal/dataplane/revocations"
	dpsignals "github.com/inferbraid/inferbraid/internal/dataplane/signals"
	dpsync "github.com/inferbraid/inferbraid/internal/dataplane/sync"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/engineload"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/common"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	"github.com/inferbraid/inferbraid/internal/revocationref"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

var errRestoreRejected = errors.New("restore committed plan rejected")

const mergedInstanceID = "merged-dp"

type declarationVersions struct {
	store store.Store
}

func (v declarationVersions) PutDeclarationVersion(
	ctx context.Context,
	namespace, kind, name, revision string,
	payload []byte,
) error {
	key := declarationVersionKey(namespace, kind, name, revision)
	return v.store.Txn(ctx, func(tx store.Txn) error {
		current, err := tx.Get(ctx, key)
		switch {
		case err == nil:
			if !bytes.Equal(current.Payload, payload) {
				return store.ErrConflict
			}
			return nil
		case errors.Is(err, store.ErrNotFound):
			return tx.Put(ctx, store.Object{
				Key: key, Revision: "1", Payload: append([]byte(nil), payload...),
			}, "")
		default:
			return err
		}
	})
}

func (v declarationVersions) ReadDeclarationVersion(
	ctx context.Context,
	key store.Key,
	revision string,
) (store.Object, error) {
	historical, err := v.store.Snapshot(
		ctx,
		declarationVersionKey(key.Namespace, key.Kind, key.Name, revision),
	)
	if err == nil {
		return store.Object{
			Key: key, Revision: revision, Payload: historical.Payload,
		}, nil
	}
	current, currentErr := v.store.Snapshot(ctx, key)
	if currentErr != nil {
		return store.Object{}, currentErr
	}
	if current.Revision != revision {
		return store.Object{}, store.ErrNotFound
	}
	return current, nil
}

func declarationVersionKey(namespace, kind, name, revision string) store.Key {
	parts := []string{kind, name, revision}
	for index := range parts {
		parts[index] = base64.RawURLEncoding.EncodeToString([]byte(parts[index]))
	}
	return store.Key{
		Namespace: namespace,
		Kind:      "declaration_version",
		Name:      strings.Join(parts, "."),
	}
}

type releaseSubmitter struct {
	coordinator *release.Coordinator
	store       store.Store
	group       string

	mu    sync.RWMutex
	plans map[string]planv1.Plan
}

func newReleaseSubmitter(
	coordinator *release.Coordinator,
	st store.Store,
	group string,
) (*releaseSubmitter, error) {
	submitter := &releaseSubmitter{
		coordinator: coordinator,
		store:       st,
		group:       group,
		plans:       make(map[string]planv1.Plan),
	}
	for id, record := range coordinator.Snapshot().Releases {
		if len(record.Plan) == 0 {
			continue
		}
		plan, err := planv1.DecodeJSON(record.Plan)
		if err != nil {
			return nil, fmt.Errorf("restore release %q plan: %w", id, err)
		}
		submitter.plans[id] = plan
	}
	return submitter, nil
}

func (s *releaseSubmitter) Submit(
	ctx context.Context,
	request adminv1.ReleaseRequest,
	plan planv1.Plan,
) (adminv1.Release, error) {
	raw, err := json.Marshal(plan)
	if err != nil {
		return adminv1.Release{}, fmt.Errorf("encode release plan: %w", err)
	}
	releaseID := request.RequestID
	record, err := s.coordinator.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:                releaseID,
		InputFingerprint:         admin.ReleaseFingerprint(request),
		IntentDigest:             request.IntentDigest(),
		AuthorizationFingerprint: admin.PublicationScope(ctx),
		RequestID:                request.RequestID,
		BaseRevision:             request.BaseRevision,
		CandidateRevision:        plan.Revision,
		PlanDigest:               plan.Digest,
		Plan:                     raw,
		WarmDeadline:             time.Now().UTC().Add(30 * time.Second),
		WriterGeneration:         admin.PublicationGeneration(ctx),
		Authorize:                func(ctx context.Context, tx store.Txn) error { return admin.GuardCandidate(ctx, tx, request, plan) },
		FenceBindings: func(ctx context.Context, tx store.Txn) error {
			return ctrldiscovery.FenceReleaseBindings(ctx, tx, plan)
		},
	})
	if err != nil {
		return adminv1.Release{}, releaseAPIError(err)
	}
	// Cache only after BeginRelease accepts the candidate so failed submits
	// cannot leave an orphan plan that a later GetRelease would apply.
	s.mu.Lock()
	s.plans[releaseID] = plan
	s.mu.Unlock()
	return s.adminRelease(record), nil
}

func (s *releaseSubmitter) GetRelease(_ context.Context, id string) (adminv1.Release, error) {
	snapshot, err := s.snapshot()
	if err != nil {
		return adminv1.Release{}, releaseAPIError(err)
	}
	record, ok := snapshot.Releases[id]
	if !ok {
		return adminv1.Release{}, &adminv1.APIError{
			Code: adminv1.ErrorNotFound, Message: "release not found", Status: http.StatusNotFound,
		}
	}
	return s.adminRelease(record), nil
}

func (s *releaseSubmitter) planForRelease(id string) (planv1.Plan, bool) {
	s.mu.RLock()
	plan, ok := s.plans[id]
	s.mu.RUnlock()
	if ok {
		return plan, true
	}
	snapshot, err := s.snapshot()
	if err != nil {
		return planv1.Plan{}, false
	}
	record, ok := snapshot.Releases[id]
	if !ok || len(record.Plan) == 0 {
		return planv1.Plan{}, false
	}
	plan, err = planv1.DecodeJSON(record.Plan)
	if err != nil {
		return planv1.Plan{}, false
	}
	s.mu.Lock()
	s.plans[id] = plan
	s.mu.Unlock()
	return plan, true
}

func (s *releaseSubmitter) adminRelease(record release.ReleaseRecord) adminv1.Release {
	return adminv1.Release{
		ID:                record.ReleaseID,
		RequestID:         record.ReleaseID,
		ReleaseGroup:      record.ReleaseGroup,
		BaseRevision:      record.BaseRevision,
		CandidateRevision: record.CandidateRevision,
		PlanDigest:        record.PlanDigest,
		State:             string(record.Status),
	}
}

func (s *releaseSubmitter) snapshot() (release.Snapshot, error) {
	if s.store == nil {
		return s.coordinator.Snapshot(), nil
	}
	current, err := release.OpenCoordinator(
		context.Background(),
		s.group,
		s.store,
		[]string{"sync/v1"},
	)
	if err != nil {
		return release.Snapshot{}, err
	}
	return current.Snapshot(), nil
}

func releaseAPIError(err error) error {
	if apiErr, ok := errors.AsType[*adminv1.APIError](err); ok {
		return apiErr
	}
	if errors.Is(err, revocations.ErrPlanVersionRevoked) {
		return err
	}
	if errors.Is(err, store.ErrConflict) {
		return &adminv1.APIError{
			Code: adminv1.ErrorConflict, Message: "release base, request identity, or revocation state conflicts",
			Status: http.StatusConflict,
		}
	}
	return &adminv1.APIError{
		Code: adminv1.ErrorUnavailable, Message: err.Error(), Status: http.StatusServiceUnavailable,
	}
}

type mergedRuntime struct {
	hub                   *ctrlsync.Hub
	coordinator           *release.Coordinator
	control               *ctrlsync.Session
	dp                    *dpsync.Client
	dpSession             *dpsync.Session
	submitter             *releaseSubmitter
	engine                *dataPlaneRuntime
	servingPlan           *planholder.Holder
	bindings              *credentials.MemoryBindings
	delivery              *credentials.DeliveryService
	withdrawals           *withdrawal.Service
	discoveryAuthority    *ctrldiscovery.Authority
	discoveryBridge       *dpdiscovery.Bridge
	discoveryTracker      *discoverySessionTracker
	activeDiscovery       map[string]syncv1.StreamScope
	revocationPlanPending bool

	statusMu sync.RWMutex
	lastErr  error
	admitted string
}

func newMergedRuntime(
	ctx context.Context,
	group string,
	hub *ctrlsync.Hub,
	host *pluginruntime.Host,
	runner *pipeline.Runner,
	bindings *credentials.MemoryBindings,
	delivery *credentials.DeliveryService,
	signalStore *dpsignals.Store,
) (*mergedRuntime, error) {
	coordinator := hub.Coordinator(group)
	submitter, err := newReleaseSubmitter(coordinator, hub.Store, group)
	if err != nil {
		return nil, err
	}
	bridge := dpdiscovery.NewBridge(nil, defaultDiscoveryValidityCap, defaultDiscoveryRefreshAhead)
	if runner != nil && runner.Endpoints == nil {
		runner.Endpoints = dpdiscovery.ViewResolver{View: bridge.View, Mode: dpdiscovery.Strict}
	}
	var discoveryAuthority *ctrldiscovery.Authority
	if hub.Store != nil {
		discoveryAuthority = ctrldiscovery.NewAuthority(hub.Store, ctrldiscovery.Options{})
	}
	runtime := &mergedRuntime{
		hub: hub, coordinator: coordinator, submitter: submitter,
		engine:      newDataPlaneRuntime(host, runner, signalStore),
		servingPlan: &planholder.Holder{},
		bindings:    bindings, delivery: delivery,
		withdrawals:        newWithdrawalService(hub.Store, coordinator),
		discoveryAuthority: discoveryAuthority,
		discoveryBridge:    bridge,
		discoveryTracker:   newDiscoverySessionTracker(),
		activeDiscovery:    make(map[string]syncv1.StreamScope),
	}
	revocationView := dprev.NewView(group, nil, 2*time.Minute)
	dp, err := dpsync.NewClient(dpsync.Config{
		InstanceID:   mergedInstanceID,
		SyncVersions: []string{"sync/v1"},
		PlanVersions: []string{planv1.SchemaVersion},
		Capabilities: runtime.engine.caps.Hello(),
		Holder:       runtime.servingPlan,
		Revocations:  revocationView,
		PrepareRuntime: func(ctx context.Context, plan planv1.Plan, restoring bool) (dpsync.PreparedRuntime, error) {
			return runtime.engine.prepareRuntime(ctx, plan, runtime.warmCredentials, restoring)
		},
	})
	if err != nil {
		return nil, err
	}
	runtime.dp = dp
	runtime.engine.useGuard = revocationUseGuard{client: dp}
	dpSession := dp.BeginSession()
	control := hub.Connect(group, mergedInstanceID)
	runtime.dpSession = dpSession
	runtime.control = control
	hello := dpSession.Hello()
	responses, err := hub.Handle(ctx, control, syncv1.ControlMessage{Hello: &hello})
	if err != nil {
		return nil, fmt.Errorf("merged sync hello: %w", err)
	}
	if err := runtime.process(ctx, responses); err != nil {
		return nil, err
	}
	return runtime, nil
}

func (m *mergedRuntime) run(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := m.syncTick(ctx); err != nil {
				m.statusMu.Lock()
				m.lastErr = err
				m.statusMu.Unlock()
			}
		}
	}
}

func (m *mergedRuntime) syncTick(ctx context.Context) error {
	drain, err := pendingDrain(ctx, m.withdrawals, m.coordinator.Snapshot(), m.control.InstanceID, m.control.Generation)
	if err != nil {
		return err
	}
	messages := m.hub.Drain(m.control)
	if drain != nil {
		messages = append(messages, syncv1.ControlMessage{Drain: drain})
	}
	refresh, err := m.dpSession.BeginRevocationRefreshIfNeeded(30 * time.Second)
	if err != nil {
		return fmt.Errorf("merged revocation refresh: %w", err)
	}
	for _, message := range refresh {
		next, handleErr := m.hub.Handle(ctx, m.control, message)
		if handleErr != nil {
			return fmt.Errorf("send merged revocation refresh: %w", handleErr)
		}
		messages = append(messages, next...)
	}
	if err := m.process(ctx, messages); err != nil {
		return err
	}
	if m.revocationPlanPending && !m.dp.RevocationsPending() {
		m.revocationPlanPending = false
		if err := m.process(ctx, m.coordinator.CommandsForSession(m.control.InstanceID, m.control.Generation)); err != nil {
			return err
		}
	}
	if request := m.dpSession.RequestAdmissionIfNeeded(); request != nil {
		snapshot := m.coordinator.Snapshot()
		if snapshot.Warming == nil && snapshot.CommittedRevision == request.Revision {
			replies, err := requestRuntimeAdmission(ctx, m.withdrawals, m.coordinator, m.control.InstanceID, m.control.Generation, *request)
			if err != nil {
				return err
			}
			if err := m.process(ctx, replies); err != nil {
				return err
			}
		}
	}
	if m.discoveryBridge != nil && m.discoveryAuthority != nil && m.control != nil && m.control.Generation != "" {
		snapshot := m.coordinator.Snapshot()
		for _, due := range m.discoveryBridge.DueRefreshes() {
			r := due
			replies, _ := handleInboundDiscoveryMessage(
				ctx, m.discoveryAuthority, snapshot,
				m.control.InstanceID, m.control.Generation, m.discoveryTracker,
				syncv1.ControlMessage{Refresh: &r},
			)
			for _, reply := range replies {
				if reply.Nack != nil && reply.Nack.Stage == "discovery" && reply.Nack.ReleaseID != "" {
					m.discoveryBridge.Planner.Failed(reply.Nack.ReleaseID)
				}
			}
		}
		discoveryMsgs := pendingDiscoveryMessages(
			ctx, m.discoveryAuthority, m.control.ReleaseGroup, snapshot,
			m.control.InstanceID, m.control.Generation, m.discoveryTracker,
		)
		if len(discoveryMsgs) != 0 {
			if err := m.process(ctx, discoveryMsgs); err != nil {
				return err
			}
		}
	}
	return m.reportDrain(ctx, m.dp.DrainReports())
}

func (m *mergedRuntime) close(ctx context.Context) error {
	m.dp.Close()
	return errors.Join(
		m.hub.Disconnect(ctx, m.control),
		m.engine.host.Close(ctx),
	)
}

func (m *mergedRuntime) process(ctx context.Context, messages []syncv1.ControlMessage) error {
	queue := prioritizeControlMessages(messages)
	for len(queue) != 0 {
		message := queue[0]
		queue = queue[1:]
		switch {
		case message.HelloAck != nil:
			if err := m.dpSession.AcceptHello(*message.HelloAck); err != nil {
				return fmt.Errorf("accept merged hello: %w", err)
			}
			if m.discoveryBridge != nil {
				m.discoveryBridge.BeginSession(message.HelloAck.SessionGeneration)
			}
			if m.discoveryTracker != nil {
				m.discoveryTracker.reset()
			}
			if err := m.bindings.BindSession(credentials.DeliveryIdentity{
				InstanceID: mergedInstanceID, ReleaseGroup: message.HelloAck.ReleaseGroup,
			}, message.HelloAck.SessionGeneration); err != nil {
				return err
			}
			for _, refresh := range m.dpSession.RevocationMessages() {
				next, err := m.hub.Handle(ctx, m.control, refresh)
				if err != nil {
					return fmt.Errorf("send merged revocation refresh: %w", err)
				}
				queue = prioritizeControlMessages(append(queue, next...))
			}
		case message.Prepare != nil:
			if m.dp.RevocationsPending() {
				m.revocationPlanPending = true
				continue
			}
			plan, ok := m.submitter.planForRelease(message.Prepare.ReleaseID)
			if !ok {
				return fmt.Errorf("candidate plan for release %q is unavailable", message.Prepare.ReleaseID)
			}
			if m.discoveryBridge != nil {
				for _, pool := range plan.Pools {
					if pool.DiscoveryBindingID != "" && pool.UID != "" {
						m.discoveryBridge.Need(syncv1.StreamScope{
							Kind:         syncv1.StreamEndpoints,
							ReleaseGroup: plan.ReleaseGroup,
							PoolUID:      pool.UID,
							BindingID:    pool.DiscoveryBindingID,
						}, dpdiscovery.NeedWarmup, true)
					}
				}
			}
			reply := m.dpSession.Prepare(ctx, *message.Prepare, plan)
			next, err := m.hub.Handle(ctx, m.control, reply)
			if err != nil {
				return fmt.Errorf("send merged prepare result: %w", err)
			}
			queue = prioritizeControlMessages(append(queue, next...))
		case message.Activate != nil:
			if m.dp.RevocationsPending() {
				m.revocationPlanPending = true
				continue
			}
			next, err := m.activate(ctx, *message.Activate)
			// A cold DP with no active plan may wait for a corrective release.
			// Never acknowledge the failed restore or discard later control messages.
			if errors.Is(err, errRestoreRejected) && ctx.Err() == nil {
				if _, active := m.dp.CurrentPlan(); !active {
					m.statusMu.Lock()
					m.lastErr = err
					m.statusMu.Unlock()
					slog.WarnContext(ctx, "committed plan rejected during recovery, awaiting a corrective release")
					continue
				}
			}
			if err != nil {
				return err
			}
			if m.discoveryBridge != nil {
				if plan, ok := m.submitter.planForRelease(message.Activate.ReleaseID); ok {
					m.activeDiscovery = syncPlanDiscoveryNeeds(m.discoveryBridge, m.activeDiscovery, plan)
					for _, scope := range m.activeDiscovery {
						m.discoveryBridge.Need(scope, dpdiscovery.NeedWarmup, false)
					}
				}
			}
			queue = prioritizeControlMessages(append(queue, next...))
		case message.AdmissionGranted != nil:
			if err := m.dpSession.GrantAdmission(*message.AdmissionGranted); err != nil {
				if errors.Is(err, dpsync.ErrDraining) {
					continue
				}
				return fmt.Errorf("grant merged admission: %w", err)
			}
			current, ok := m.dp.CurrentPlan()
			if !ok {
				return fmt.Errorf("admitted merged data plane has no current plan")
			}
			if err := m.bindings.SetPlanState(
				credentials.DeliveryIdentity{InstanceID: mergedInstanceID, ReleaseGroup: current.ReleaseGroup},
				message.AdmissionGranted.SessionGeneration,
				current.Revision,
				credentials.PlanCommitted,
			); err != nil {
				return err
			}
			m.statusMu.Lock()
			m.lastErr = nil
			m.admitted = current.Revision
			m.statusMu.Unlock()
		case message.Drain != nil:
			reports := m.dpSession.Drain(*message.Drain)
			if len(reports) > 0 && reports[0].Draining != nil {
				m.statusMu.Lock()
				m.admitted = ""
				m.statusMu.Unlock()
			}
			if err := m.reportDrain(ctx, reports); err != nil {
				return err
			}
		case message.RefreshResult != nil && message.RefreshResult.Scope.Kind == syncv1.StreamEndpoints:
			if m.discoveryBridge != nil {
				if err := m.discoveryBridge.ApplyRefresh(*message.RefreshResult); err != nil {
					part, known := m.discoveryBridge.View.Partition(message.RefreshResult.Scope)
					slog.Warn("merged discovery refresh apply failed",
						"error", err,
						"binding", message.RefreshResult.Scope.BindingID,
						"resultVersion", message.RefreshResult.Version,
						"resultDigest", message.RefreshResult.Digest,
						"known", known,
						"partVersion", part.Version,
						"partDigest", part.Digest,
					)
				}
			}
		case message.Snapshot != nil && message.Snapshot.Scope.Kind == syncv1.StreamEndpoints:
			if m.discoveryBridge != nil {
				if _, err := m.discoveryBridge.Snapshot(*message.Snapshot); err != nil {
					slog.Warn("merged discovery snapshot apply failed", "error", err, "binding", message.Snapshot.Scope.BindingID)
				}
			}
		case message.Delta != nil && message.Delta.Scope.Kind == syncv1.StreamEndpoints:
			if m.discoveryBridge != nil {
				resync, _ := m.discoveryBridge.Delta(*message.Delta)
				if resync != nil && m.discoveryTracker != nil {
					m.discoveryTracker.invalidateSnapshot(resync.Scope.PoolUID, resync.Scope.BindingID)
				}
			}
		case message.Snapshot != nil, message.RefreshResult != nil, message.Delta != nil:
			next, err := m.dpSession.HandleRevocationMessage(message)
			if err != nil {
				return fmt.Errorf("merged revocation update: %w", err)
			}
			queue = append(queue, next...)
		case message.Resync != nil && message.Resync.Scope.Kind == syncv1.StreamRevocations:
			// A rejected local snapshot does not renew freshness. The next
			// bounded authoritative refresh retries without a resync loop.
		case message.Nack != nil:
			if message.Nack.Stage == "refresh" || message.Nack.Stage == "resync" {
				if _, err := m.dpSession.HandleRevocationMessage(message); err != nil {
					return fmt.Errorf("merged revocation rejection: %w", err)
				}
				continue
			}
			if message.Nack.Stage == "admission" && admissionPending(message.Nack.Reason) {
				continue
			}
			if message.Nack.Stage == "discovery" {
				if m.discoveryBridge != nil {
					if message.Nack.Reason == "writer_handoff" {
						m.discoveryBridge.Planner.SessionRotated()
					} else if message.Nack.ReleaseID != "" {
						m.discoveryBridge.Planner.Failed(message.Nack.ReleaseID)
					}
				}
				continue
			}
			return fmt.Errorf("merged control %s rejected: %s", message.Nack.Stage, message.Nack.Reason)
		}
	}
	return nil
}

func (m *mergedRuntime) reportDrain(ctx context.Context, reports []syncv1.ControlMessage) error {
	for i, reply := range reports {
		var err error
		switch {
		case reply.Draining != nil, reply.InstanceDrained != nil:
			err = recordRuntimeDrain(ctx, m.withdrawals, m.coordinator, m.control.InstanceID, m.control.Generation, reply)
		case reply.Drained != nil:
			_, err = m.coordinator.HandleDrainedForSession(ctx, m.control.InstanceID, *reply.Drained)
		}
		if err != nil {
			m.dp.RetryRetiredReports(reports[i:])
			return err
		}
	}
	return nil
}

func (m *mergedRuntime) activate(
	ctx context.Context,
	command syncv1.Activate,
) ([]syncv1.ControlMessage, error) {
	replies := m.dpSession.Activate(command)
	if needsCommittedPlan(replies) {
		candidate, found := m.submitter.planForRelease(command.ReleaseID)
		if !found {
			return nil, fmt.Errorf("committed plan for release %q is unavailable", command.ReleaseID)
		}
		reply := m.dpSession.PrepareCommitted(ctx, command, candidate)
		if reply.Nack != nil {
			return nil, fmt.Errorf("%w: %s", errRestoreRejected, reply.Nack.Reason)
		}
		replies = m.dpSession.Activate(command)
	}
	var next []syncv1.ControlMessage
	for _, reply := range replies {
		if reply.Nack != nil {
			return nil, fmt.Errorf("activate merged plan: %s", reply.Nack.Reason)
		}
		var responses []syncv1.ControlMessage
		var err error
		if reply.RequestAdmission != nil {
			responses, err = requestRuntimeAdmission(ctx, m.withdrawals, m.coordinator, m.control.InstanceID, m.control.Generation, *reply.RequestAdmission)
		} else {
			responses, err = m.hub.Handle(ctx, m.control, reply)
		}
		if err != nil {
			return nil, fmt.Errorf("report merged activation: %w", err)
		}
		next = append(next, responses...)
	}
	if m.dp.IsAdmitted() {
		m.statusMu.Lock()
		m.lastErr = nil
		m.admitted = command.Revision
		m.statusMu.Unlock()
	}
	return next, nil
}

func needsCommittedPlan(replies []syncv1.ControlMessage) bool {
	return len(replies) == 1 && replies[0].Nack != nil && replies[0].Nack.Reason == "candidate_not_prepared"
}

type preparedRuntime struct {
	host             *pluginruntime.Host
	snapshot         *pluginruntime.Snapshot
	mounts           map[string]*runtimeMount
	value            *httpserver.Runtime
	schedulers       []*dpsignals.Scheduler
	cancelSchedulers context.CancelFunc
	schedulerDone    sync.WaitGroup
	releaseOnce      sync.Once
}

func (p *preparedRuntime) Activate() (value any, reclaim func(), err error) {
	if err := p.host.Activate(p.snapshot); err != nil {
		return nil, nil, err
	}
	for id, mount := range p.mounts {
		ref, err := p.host.Pin(id)
		if err != nil {
			p.release()
			return nil, nil, err
		}
		mount.ref = ref
	}
	if len(p.schedulers) != 0 {
		schedulerCtx, cancel := context.WithCancel(context.Background())
		p.cancelSchedulers = cancel
		for _, scheduler := range p.schedulers {
			p.schedulerDone.Add(1)
			go func(current *dpsignals.Scheduler) {
				defer p.schedulerDone.Done()
				_, _ = current.CollectOnce(schedulerCtx)
				_ = current.Run(schedulerCtx)
			}(scheduler)
		}
	}
	return p.value, p.release, nil
}

func (p *preparedRuntime) Discard() { p.snapshot.Discard() }

func (p *preparedRuntime) release() {
	p.releaseOnce.Do(func() {
		if p.cancelSchedulers != nil {
			p.cancelSchedulers()
			p.schedulerDone.Wait()
		}
		for _, mount := range p.mounts {
			if mount.ref != nil {
				mount.ref.Release()
			}
		}
	})
}

func (d *dataPlaneRuntime) prepareRuntime(
	ctx context.Context,
	plan planv1.Plan,
	loadCredentials func(context.Context, planv1.Plan) (map[string]transport.Credential, error),
	restoring bool,
) (dpsync.PreparedRuntime, error) {
	if err := d.caps.CheckPlan(plan.RequiredCapabilities); err != nil {
		return nil, err
	}
	if err := backendpool.ValidateExternalPlan(plan); err != nil {
		return nil, err
	}
	// Legacy Responses plans did not require stateless validation.
	stateless := false
	for _, required := range plan.RequiredCapabilities {
		if required.Name == capabilities.Responses && required.Version == capabilities.PlanVersion1 {
			stateless = true
		}
	}
	for _, route := range plan.AuthorizedRoutes {
		if route.OperationID == "openai.responses" && !stateless {
			return nil, fmt.Errorf("OpenAI Responses route %q has no state ownership runtime", route.RouteKey)
		}
	}
	revoked, err := d.useGuard.checkWarmup(plan, restoring)
	if err != nil {
		return nil, err
	}
	mounts := make([]pluginruntime.MountSpec, 0, len(plan.Stages))
	pins := make(map[string]*runtimeMount, len(plan.Stages))
	collectors := make(map[string]dpsignals.Collector)
	observers := make(map[string]plugin.Observer)
	protocolUses := make(map[string]func(context.Context) error)
	runner := newPlanRunner(d.runner)
	stores := map[string]*dpsignals.Store{}
	for _, stage := range plan.Stages {
		if stage.Category == string(plugin.CategoryMetricsCollector) {
			stores[stage.Scope] = d.signalStore.NewScope()
		}
	}
	implementations := make(map[[3]string]string, len(plan.PluginVersions))
	for _, pin := range plan.PluginVersions {
		ns := pin.Namespace
		if ns == "" {
			ns = adminv1.DefaultNamespace
		}
		implementations[[3]string{ns, pin.Name, pin.Version}] = pin.ImplementationID
	}
	for _, stage := range plan.Stages {
		if stage.Category == string(plugin.CategoryProtocol) && stage.PluginName == "openai-responses" && !stateless {
			return nil, fmt.Errorf("OpenAI Responses mount %q has no state ownership runtime", stage.MountID)
		}
		spec := runtimeMountSpec(stage)
		_, spec.Revoked = revoked[revocationref.Ref{Kind: syncv1.RevocationKindPlugin, VersionID: spec.VersionID}]
		if spec.Carrier != "" && spec.Carrier != plugin.RuntimeBuiltin {
			if !capabilities.ExternalStage(spec.Carrier, spec.Category, spec.Stage) {
				return nil, fmt.Errorf("mount %q is not wired for %s/%s/%s", spec.ID, spec.Carrier, spec.Category, spec.Stage)
			}
			spec.ImplementationID = implementations[[3]string{stage.StageNamespace(), stage.PluginName, stage.PluginVersion}]
			if spec.ImplementationID == "" {
				return nil, fmt.Errorf("external mount %q lacks a pinned implementation", spec.ID)
			}
		}
		mounts = append(mounts, spec)
		mount := &runtimeMount{}
		if stage.PluginName == "engine-load" && spec.Carrier == plugin.RuntimeBuiltin {
			mount.engineStore = stores[stage.Scope]
		}
		pins[stage.MountID] = mount
		if spec.Category == plugin.CategoryProtocol && (spec.Stage == plugin.StageDecode || spec.Stage == plugin.StageEncodeUpstream) {
			protocolUses[stage.MountID] = mount.checkEmbeddedUse
		}
		if stage.Category == string(plugin.CategoryObserver) && stage.Stage == plugin.StageConsumeEvents {
			observers[stage.MountID] = mount
		}
		if stage.Category == string(plugin.CategoryMetricsCollector) && stage.Stage == plugin.StageCollectSignals {
			collectors[stage.MountID] = mount
		}
		if err := registerMount(runner, stage, mount); err != nil {
			return nil, err
		}
	}
	runtime := &httpserver.Runtime{
		Runner: runner, Observers: observers, UseGuard: d.useGuard, ProtocolUses: protocolUses,
	}
	if err := runtime.PrepareProtocolBindings(plan); err != nil {
		return nil, err
	}
	schedulers, err := newPlanSignalSchedulers(plan, stores, collectors)
	if err != nil {
		return nil, err
	}
	credentialPlan := plan
	if restoring && len(revoked) != 0 {
		credentialPlan.CredentialVersions = make([]planv1.PinnedCredentialVersion, 0, len(plan.CredentialVersions))
		for _, pin := range plan.CredentialVersions {
			ref := revocationref.Ref{
				Kind:      syncv1.RevocationKindCredential,
				VersionID: credentials.VersionID(pin.Namespace, pin.Name, pin.Version),
			}
			if _, denied := revoked[ref]; !denied {
				credentialPlan.CredentialVersions = append(credentialPlan.CredentialVersions, pin)
			}
		}
	}
	outbound, err := loadCredentials(ctx, credentialPlan)
	if err != nil {
		return nil, err
	}
	snapshot, err := d.host.Prepare(ctx, pluginruntime.Plan{
		ReleaseGroup: plan.ReleaseGroup, Revision: plan.Revision, Mounts: mounts, HostCapabilities: d.caps.BuiltinHost(),
		PluginUse: d.useGuard,
		CarrierCapabilities: map[plugin.Runtime]plugin.CapabilitySet{
			plugin.RuntimeGRPC: capabilities.GRPCHostCapabilities(),
		},
	})
	if err != nil {
		return nil, err
	}
	runtime.Credentials = outbound
	return &preparedRuntime{
		host: d.host, snapshot: snapshot, mounts: pins,
		schedulers: schedulers,
		value:      runtime,
	}, nil
}

func runtimeMountSpec(stage planv1.Stage) pluginruntime.MountSpec {
	key := stage.PluginName + "@" + stage.PluginVersion
	if stage.Carrier == string(plugin.RuntimeBuiltin) {
		key = stage.PluginName + "@builtin"
	}
	spec := pluginruntime.MountSpec{
		Resource: stage.Scope, Namespace: stage.StageNamespace(), ID: stage.MountID, PluginKey: key, Category: plugin.Category(stage.Category),
		VersionID: revocationref.VersionID(stage.Namespace, stage.PluginName, stage.PluginVersion),
		Carrier:   plugin.Runtime(stage.Carrier),
		Stage:     stage.Stage, Config: append([]byte(nil), stage.Config...),
		Required: !stage.Optional,
		Governance: plugin.MountGovernance{
			FailurePolicy: plugin.FailurePolicy(stage.FailurePolicy),
			TimeoutMillis: stage.TimeoutMillis,
		},
	}
	if spec.Governance.FailurePolicy == plugin.FailurePolicySkip {
		spec.Fallback = pluginruntime.FallbackSkip
	}
	return spec
}

func newPlanSignalSchedulers(
	plan planv1.Plan,
	stores map[string]*dpsignals.Store,
	collectors map[string]dpsignals.Collector,
) ([]*dpsignals.Scheduler, error) {
	var schedulers []*dpsignals.Scheduler
	for _, stage := range plan.Stages {
		if stage.Category != string(plugin.CategoryMetricsCollector) ||
			stage.Stage != plugin.StageCollectSignals {
			continue
		}
		collector := collectors[stage.MountID]
		if collector == nil {
			return nil, fmt.Errorf("signal collector mount %q is not wired", stage.MountID)
		}
		poolID := strings.TrimPrefix(stage.Scope, "pool/")
		if stage.Namespace != "" && stage.Namespace != "default" {
			poolID = strings.TrimPrefix(stage.Scope, stage.Namespace+"/pool/")
		}
		var endpoints []plugin.Candidate
		found := false
		for _, pool := range plan.Pools {
			poolNamespace := pool.Namespace
			if poolNamespace == "" {
				poolNamespace = "default"
			}
			if pool.ID != poolID || poolNamespace != stage.StageNamespace() {
				continue
			}
			found = true
			for _, endpoint := range pool.StaticEndpoints {
				if !endpoint.Selectable {
					continue
				}
				attrs := maps.Clone(endpoint.Capabilities)
				if stage.PluginName == "vllm" || stage.PluginName == "sglang" {
					u, err := url.Parse(endpoint.Address)
					if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
						return nil, fmt.Errorf("invalid engine origin for %q", endpoint.ID)
					}
					origin := url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/metrics"}
					attrs = map[string]string{common.AttrMetricsURL: origin.String()}
				}
				endpoints = append(endpoints, plugin.Candidate{
					ID: endpoint.ID, Generation: endpoint.Generation, Attrs: attrs,
				})
			}
			break
		}
		if !found {
			return nil, fmt.Errorf("signal collector mount %q references unknown pool %q", stage.MountID, poolID)
		}
		limit := 0
		if stage.PluginName == "vllm" || stage.PluginName == "sglang" {
			limit = backendpool.MaxEngineEndpoints
			if len(endpoints) > limit {
				return nil, fmt.Errorf("engine collector exceeds %d endpoints", limit)
			}
		}
		endpointSnapshot := append([]plugin.Candidate(nil), endpoints...)
		scheduler, err := dpsignals.NewScheduler(stores[stage.Scope], collector, dpsignals.SchedulerConfig{
			Limit:   limit,
			MountID: stage.MountID,
			PoolID:  poolID,
			Endpoints: func() []plugin.Candidate {
				out := make([]plugin.Candidate, len(endpointSnapshot))
				for index, endpoint := range endpointSnapshot {
					out[index] = endpoint
					out[index].Attrs = maps.Clone(endpoint.Attrs)
				}
				return out
			},
		})
		if err != nil {
			return nil, err
		}
		schedulers = append(schedulers, scheduler)
	}
	return schedulers, nil
}

func (m *mergedRuntime) warmCredentials(ctx context.Context, plan planv1.Plan) (map[string]transport.Credential, error) {
	identity := credentials.DeliveryIdentity{
		InstanceID: mergedInstanceID, ReleaseGroup: plan.ReleaseGroup,
	}
	versions := make([]credentials.AllocatedVersion, 0, len(plan.CredentialVersions))
	versionIDs := make([]string, 0, len(plan.CredentialVersions))
	for _, version := range plan.CredentialVersions {
		id := credentials.VersionID(version.Namespace, version.Name, version.Version)
		versionIDs = append(versionIDs, id)
		versions = append(versions, credentials.AllocatedVersion{
			VersionID: id, Scope: credentials.ScopeUpstreamOutbound,
		})
	}
	if err := m.bindings.AllocatePlan(credentials.PlanAllocation{
		Identity: identity, SessionGeneration: m.control.Generation,
		PlanIdentity: plan.Revision, State: credentials.PlanCandidate, Versions: versions,
	}); err != nil {
		return nil, err
	}
	if len(versionIDs) == 0 {
		return nil, nil
	}
	response, err := m.delivery.GetVersions(
		credentials.WithDeliveryIdentity(ctx, identity),
		syncv1.GetVersionsRequest{
			SessionGeneration:  m.control.Generation,
			PlanIdentity:       plan.Revision,
			CredentialVersions: versionIDs,
		},
	)
	if err != nil {
		return nil, err
	}
	return deliveredCredentials(versionIDs, response)
}

func deliveredCredentials(versionIDs []string, response syncv1.GetVersionsResponse) (map[string]transport.Credential, error) {
	outbound := make(map[string]transport.Credential, len(versionIDs))
	for _, id := range versionIDs {
		outbound[id] = transport.Credential{}
	}
	for _, material := range response.Credentials {
		if material.RejectCode != "" {
			return nil, fmt.Errorf("credential %q delivery rejected: %s", material.VersionID, material.RejectCode)
		}
		if existing, ok := outbound[material.VersionID]; !ok || existing.Header != "" || len(material.Ciphertext) == 0 {
			return nil, fmt.Errorf("unexpected material for credential %q", material.VersionID)
		}
		outbound[material.VersionID] = transport.Credential{
			Header: "Authorization", Value: string(material.Ciphertext),
		}
	}
	for id, value := range outbound {
		if value.Header == "" {
			return nil, fmt.Errorf("credential %q was not delivered", id)
		}
	}
	return outbound, nil
}

func newPlanRunner(base *pipeline.Runner) *pipeline.Runner {
	runner := *base
	runner.Authenticators = make(map[string]plugin.Authenticator)
	runner.RequestAdmittors = make(map[string]plugin.RequestAdmittor)
	runner.L1Matchers = make(map[string]plugin.L1Matcher)
	runner.L1Filterers = make(map[string]plugin.L1Filterer)
	runner.L1Selectors = make(map[string]plugin.L1Selector)
	runner.L1Admittors = make(map[string]plugin.L1Admittor)
	runner.L1Failovers = make(map[string]plugin.L1FailOverer)
	runner.L2Filterers = make(map[string]plugin.L2Filterer)
	runner.L2Scorers = make(map[string]plugin.L2Scorer)
	runner.L2Pickers = make(map[string]plugin.L2Picker)
	runner.L2PostSchedulers = make(map[string]plugin.L2PostScheduler)
	return &runner
}

func registerMount(runner *pipeline.Runner, stage planv1.Stage, mount *runtimeMount) error {
	switch {
	case stage.Category == string(plugin.CategoryAuth) && stage.Stage == plugin.StageAuthenticate:
		runner.Authenticators[stage.MountID] = runtimeAuthenticator{runtimeMount: mount}
	case stage.Category == string(plugin.CategoryL1) && stage.Stage == plugin.StageMatch:
		runner.L1Matchers[stage.MountID] = runtimeL1Matcher{runtimeMount: mount}
	case stage.Category == string(plugin.CategoryL1) && stage.Stage == plugin.StageSelect:
		runner.L1Selectors[stage.MountID] = runtimeL1Selector{runtimeMount: mount}
	case stage.Category == string(plugin.CategoryL1) && stage.Stage == plugin.StageFilter:
		runner.L1Filterers[stage.MountID] = runtimeL1Filterer{runtimeMount: mount}
	case stage.Category == string(plugin.CategoryL1) && stage.Stage == plugin.StageAdmit:
		runner.L1Admittors[stage.MountID] = runtimeL1Admittor{runtimeLeaseOwner{mount}}
	case stage.Category == string(plugin.CategoryL1) && stage.Stage == plugin.StageRequestAdmit:
		runner.RequestAdmittors[stage.MountID] = runtimeRequestAdmittor{runtimeLeaseOwner{mount}}
	case stage.Category == string(plugin.CategoryL1) && stage.Stage == plugin.StageFailover:
		runner.L1Failovers[stage.MountID] = runtimeL1Failover{runtimeMount: mount}
	case stage.Category == string(plugin.CategoryL2) && stage.Stage == plugin.StageFilter:
		runner.L2Filterers[stage.MountID] = runtimeL2Filterer{runtimeMount: mount}
	case stage.Category == string(plugin.CategoryL2) && stage.Stage == plugin.StageScore:
		runner.L2Scorers[stage.MountID] = runtimeL2Scorer{runtimeMount: mount}
	case stage.Category == string(plugin.CategoryL2) && stage.Stage == plugin.StagePick:
		runner.L2Pickers[stage.MountID] = runtimeL2Picker{runtimeMount: mount}
	case stage.Category == string(plugin.CategoryL2) && stage.Stage == plugin.StagePostSchedule:
		runner.L2PostSchedulers[stage.MountID] = runtimeL2PostScheduler{runtimeLeaseOwner{mount}}
	case stage.Category == string(plugin.CategoryProtocol),
		stage.Category == string(plugin.CategoryTransform),
		stage.Category == string(plugin.CategoryObserver),
		stage.Category == string(plugin.CategoryMetricsCollector),
		stage.Category == string(plugin.CategoryUpstreamExecutor):
		return nil
	default:
		return fmt.Errorf("merged runtime does not expose stage %s/%s to the request kernel", stage.Category, stage.Stage)
	}
	return nil
}

func (m *mergedRuntime) status() map[string]any {
	snapshot := m.coordinator.Snapshot()
	applied, appliedOK := m.dp.CurrentPlan()
	m.statusMu.RLock()
	lastErr := m.lastErr
	admittedRevision := m.admitted
	m.statusMu.RUnlock()
	admitted := appliedOK &&
		admittedRevision == applied.Revision &&
		admittedRevision == snapshot.CommittedRevision
	status := map[string]any{
		"live":              true,
		"ready":             lastErr == nil && admitted,
		"committed":         snapshot.CommittedRevision != "",
		"committedRevision": snapshot.CommittedRevision,
		"applied":           appliedOK,
		"appliedRevision":   "",
		"admitted":          admitted,
		"admittedRevision":  admittedRevision,
		"releaseGroups": []adminv1.ReleaseGroupStatus{{
			ReleaseGroup:    snapshot.ReleaseGroup,
			DesiredRevision: snapshot.CommittedRevision,
			Converged:       admitted,
		}},
	}
	if appliedOK {
		status["appliedRevision"] = applied.Revision
	}
	if lastErr != nil {
		status["error"] = "runtime unavailable"
	}
	return status
}

type revocationUseGuard struct {
	client *dpsync.Client
}

func (g revocationUseGuard) CheckUse(_ context.Context, check httpserver.UseCheck) error {
	if check.CredentialVersionID == "" {
		return nil
	}
	return g.client.CheckNewUse(syncv1.RevocationKindCredential, check.CredentialVersionID)
}

func (g revocationUseGuard) TrackUse(ctx context.Context, check httpserver.UseCheck) (tracked context.Context, stopTracking func()) {
	return g.client.TrackStream(ctx, syncv1.RevocationKindCredential, check.CredentialVersionID)
}

func (g revocationUseGuard) CheckPlugin(versionID string) error {
	return g.client.CheckNewUse(syncv1.RevocationKindPlugin, versionID)
}

func (g revocationUseGuard) TrackPlugin(versionID string, cancel context.CancelCauseFunc) func() {
	return g.client.TrackCancellation(syncv1.RevocationKindPlugin, versionID, cancel)
}

func (g revocationUseGuard) checkWarmup(plan planv1.Plan, restoring bool) (map[revocationref.Ref]struct{}, error) {
	var revoked map[revocationref.Ref]struct{}
	for ref := range revocationref.PlanVersions(plan) {
		err := g.client.CheckNewUse(ref.Kind, ref.VersionID)
		if restoring && errors.Is(err, dprev.ErrRevoked) {
			if revoked == nil {
				revoked = make(map[revocationref.Ref]struct{})
			}
			revoked[ref] = struct{}{}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("warm %s %q: %w", ref.Kind, ref.VersionID, err)
		}
	}
	return revoked, nil
}

type runtimeMount struct {
	engineStore *dpsignals.Store
	ref         *pluginruntime.Ref
}

func (m *runtimeMount) checkEmbeddedUse(ctx context.Context) error {
	return m.ref.CheckEmbeddedUse(ctx)
}

func (m *runtimeMount) CollectSignals(
	ctx context.Context,
	call plugin.CallContext,
	input plugin.CollectSignalsInput,
) (plugin.SignalBatch, error) {
	if m == nil || m.ref == nil {
		return plugin.SignalBatch{}, fmt.Errorf("signal collector mount is not active")
	}
	return m.ref.CollectSignals(ctx, call, input)
}

func (m *runtimeMount) ConsumeEvents(ctx context.Context, batch plugin.EventBatch) (plugin.EventAck, error) {
	if m == nil || m.ref == nil {
		return plugin.EventAck{}, fmt.Errorf("observer mount is not active")
	}
	return m.ref.ConsumeEvents(ctx, runtimeCall(ctx), batch)
}

func (*runtimeMount) Close(context.Context) error { return nil }

func runtimeCall(ctx context.Context) plugin.CallContext {
	call, _ := plugin.CallFrom(ctx)
	return call
}

type runtimeAuthenticator struct{ *runtimeMount }

func (a runtimeAuthenticator) Authenticate(ctx context.Context, input plugin.AuthInput) (plugin.AuthResult, error) {
	return a.ref.Authenticate(ctx, runtimeCall(ctx), input)
}

type runtimeL1Selector struct{ *runtimeMount }

func (s runtimeL1Selector) Select(ctx context.Context, input plugin.L1DecisionInput) (plugin.SelectResult, error) {
	return s.ref.Select(ctx, runtimeCall(ctx), input)
}

type runtimeL1Failover struct{ *runtimeMount }

func (s runtimeL1Failover) Failover(ctx context.Context, input plugin.FailoverInput) (plugin.FailoverResult, error) {
	return s.ref.Failover(ctx, runtimeCall(ctx), input)
}

type runtimeL1Filterer struct{ *runtimeMount }

func (f runtimeL1Filterer) Filter(ctx context.Context, input plugin.L1DecisionInput) (plugin.FilterResult, error) {
	return f.ref.FilterL1(ctx, runtimeCall(ctx), input)
}

type runtimeL2Filterer struct{ *runtimeMount }

func (f runtimeL2Filterer) Filter(ctx context.Context, input plugin.L2DecisionInput) (plugin.FilterResult, error) {
	return f.ref.FilterL2(ctx, runtimeCall(ctx), input)
}

type runtimeL1Matcher struct{ *runtimeMount }

func (m runtimeL1Matcher) Match(ctx context.Context, input plugin.L1DecisionInput) (plugin.MatchResult, error) {
	return m.ref.Match(ctx, runtimeCall(ctx), input)
}

type runtimeLeaseOwner struct{ *runtimeMount }

func (a runtimeLeaseOwner) RenewLease(ctx context.Context, lease plugin.Lease, key string) (plugin.Lease, error) {
	return a.ref.RenewLease(ctx, runtimeCall(ctx), lease, key)
}

func (a runtimeLeaseOwner) ReleaseLease(ctx context.Context, lease plugin.Lease, key string) error {
	return a.ref.ReleaseLease(ctx, runtimeCall(ctx), lease, key)
}

func (a runtimeLeaseOwner) OnFinish(ctx context.Context, lease plugin.Lease, reason plugin.FinishReason) error {
	return a.ref.OnFinish(ctx, runtimeCall(ctx), lease, reason)
}

type runtimeL1Admittor struct{ runtimeLeaseOwner }

func (a runtimeL1Admittor) Admit(ctx context.Context, input plugin.PoolAdmitInput) (plugin.AdmitResult, error) {
	return a.ref.Admit(ctx, runtimeCall(ctx), input)
}

type runtimeRequestAdmittor struct{ runtimeLeaseOwner }

func (a runtimeRequestAdmittor) RequestAdmit(ctx context.Context, input plugin.RequestAdmitInput) (plugin.AdmitResult, error) {
	return a.ref.RequestAdmit(ctx, runtimeCall(ctx), input)
}

type runtimeL2Scorer struct{ *runtimeMount }

func (s runtimeL2Scorer) Score(ctx context.Context, input plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	if s.engineStore != nil {
		ctx = engineload.WithStore(ctx, s.engineStore)
	}
	return s.ref.Score(ctx, runtimeCall(ctx), input)
}

type runtimeL2Picker struct{ *runtimeMount }

func (p runtimeL2Picker) Pick(ctx context.Context, input plugin.L2DecisionInput) (plugin.PickResult, error) {
	return p.ref.Pick(ctx, runtimeCall(ctx), input)
}

func (p runtimeL2Picker) ReleaseInflight(candidateID string) {
	p.ref.ReleaseInflight(candidateID)
}

type runtimeL2PostScheduler struct{ runtimeLeaseOwner }

func (s runtimeL2PostScheduler) PostSchedule(ctx context.Context, input plugin.PostScheduleInput) (plugin.AdmitResult, error) {
	return s.ref.PostSchedule(ctx, runtimeCall(ctx), input)
}

func (m *mergedRuntime) liveAdmissions(s release.Snapshot) bool {
	member, ok := s.Members[mergedInstanceID]
	return ok && len(s.Members) == 1 && m.dp.MatchesAdmission(mergedInstanceID, s.ReleaseGroup, syncv1.AdmissionGranted{
		SessionGeneration: member.SessionGeneration, AdmissionGeneration: member.AdmissionGeneration,
		Revision: s.CommittedRevision, PlanDigest: s.CommittedPlanDigest,
	})
}
