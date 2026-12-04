package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/release"
	ctrlsync "github.com/inferbraid/inferbraid/internal/control/sync"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	planholder "github.com/inferbraid/inferbraid/internal/dataplane/plan"
	dpsync "github.com/inferbraid/inferbraid/internal/dataplane/sync"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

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
		var plan planv1.Plan
		if err := json.Unmarshal(record.Plan, &plan); err != nil {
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
	s.mu.Lock()
	s.plans[releaseID] = plan
	s.mu.Unlock()
	record, err := s.coordinator.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         releaseID,
		BaseRevision:      request.BaseRevision,
		CandidateRevision: plan.Revision,
		PlanDigest:        plan.Digest,
		Plan:              raw,
		WarmDeadline:      time.Now().UTC().Add(30 * time.Second),
	})
	if err != nil {
		return adminv1.Release{}, releaseAPIError(err)
	}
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
	if !ok || len(record.Plan) == 0 || json.Unmarshal(record.Plan, &plan) != nil {
		return planv1.Plan{}, false
	}
	s.mu.Lock()
	s.plans[id] = plan
	s.mu.Unlock()
	return plan, true
}

func (s *releaseSubmitter) adminRelease(record release.ReleaseRecord) adminv1.Release {
	snapshot, err := s.snapshot()
	if err != nil {
		snapshot = s.coordinator.Snapshot()
	}
	members := make([]adminv1.ReleaseMemberStatus, 0, len(snapshot.Members))
	for id, member := range snapshot.Members {
		_, prepared := record.PreparedACKs[id]
		members = append(members, adminv1.ReleaseMemberStatus{
			InstanceID: id, SessionGeneration: member.SessionGeneration,
			Prepared: prepared, AppliedRevision: member.AppliedRevision,
		})
	}
	sort.Slice(members, func(i, j int) bool {
		return members[i].InstanceID < members[j].InstanceID
	})
	return adminv1.Release{
		ID:                record.ReleaseID,
		RequestID:         record.ReleaseID,
		ReleaseGroup:      record.ReleaseGroup,
		BaseRevision:      record.BaseRevision,
		CandidateRevision: record.CandidateRevision,
		PlanDigest:        record.PlanDigest,
		State:             string(record.Status),
		Members:           members,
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
	if errors.Is(err, store.ErrConflict) {
		return &adminv1.APIError{
			Code: adminv1.ErrorConflict, Message: "release base or request identity conflicts",
			Status: http.StatusConflict,
		}
	}
	return &adminv1.APIError{
		Code: adminv1.ErrorUnavailable, Message: err.Error(), Status: http.StatusServiceUnavailable,
	}
}

type mergedRuntime struct {
	hub         *ctrlsync.Hub
	coordinator *release.Coordinator
	control     *ctrlsync.Session
	dp          *dpsync.Client
	dpSession   *dpsync.Session
	submitter   *releaseSubmitter
	host        *pluginruntime.Host
	runner      *pipeline.Runner
	servingPlan *planholder.Holder
	bindings    *credentials.MemoryBindings
	delivery    *credentials.DeliveryService
	withdrawals *withdrawal.Service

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
) (*mergedRuntime, error) {
	coordinator := hub.Coordinator(group)
	submitter, err := newReleaseSubmitter(coordinator, hub.Store, group)
	if err != nil {
		return nil, err
	}
	runtime := &mergedRuntime{
		hub: hub, coordinator: coordinator, submitter: submitter,
		host: host, runner: runner, servingPlan: &planholder.Holder{},
		bindings: bindings, delivery: delivery,
		withdrawals: newWithdrawalService(hub.Store, coordinator),
	}
	dp, err := dpsync.NewClient(dpsync.Config{
		InstanceID:   mergedInstanceID,
		SyncVersions: []string{"sync/v1"},
		PlanVersions: []string{planv1.SchemaVersion},
		Capabilities: []string{
			"chat.v1@1",
			"plugin.auth@1",
			"static-endpoints@1",
		},
		Holder: runtime.servingPlan,
		PrepareRuntime: func(ctx context.Context, plan planv1.Plan) (dpsync.PreparedRuntime, error) {
			return runtime.prepareRuntime(ctx, plan, runtime.warmCredentials)
		},
	})
	if err != nil {
		return nil, err
	}
	runtime.dp = dp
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
	if _, ok := runtime.dp.CurrentPlan(); !ok {
		if committed, exists := coordinator.CommittedActivate(); exists {
			committed.SessionGeneration = control.Generation
			if err := runtime.process(ctx, []syncv1.ControlMessage{{Activate: &committed}}); err != nil {
				return nil, fmt.Errorf("restore merged committed plan: %w", err)
			}
		}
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
	if err := m.process(ctx, messages); err != nil {
		return err
	}
	return m.reportDrain(ctx, m.dp.DrainReports())
}

func (m *mergedRuntime) close(ctx context.Context) error {
	m.dp.Close()
	return errors.Join(
		m.hub.Disconnect(ctx, m.control),
		m.host.Close(ctx),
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
			if err := m.bindings.BindSession(credentials.DeliveryIdentity{
				InstanceID: mergedInstanceID, ReleaseGroup: message.HelloAck.ReleaseGroup,
			}, message.HelloAck.SessionGeneration); err != nil {
				return err
			}
		case message.Prepare != nil:
			plan, ok := m.submitter.planForRelease(message.Prepare.ReleaseID)
			if !ok {
				return fmt.Errorf("candidate plan for release %q is unavailable", message.Prepare.ReleaseID)
			}
			reply := m.dpSession.Prepare(ctx, *message.Prepare, plan)
			next, err := m.hub.Handle(ctx, m.control, reply)
			if err != nil {
				return fmt.Errorf("send merged prepare result: %w", err)
			}
			queue = append(queue, next...)
		case message.Activate != nil:
			next, err := m.activate(ctx, *message.Activate)
			if err != nil {
				return err
			}
			queue = append(queue, next...)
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
		case message.Nack != nil:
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
			return nil, fmt.Errorf("restore committed plan: %s", reply.Nack.Reason)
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
	host     *pluginruntime.Host
	snapshot *pluginruntime.Snapshot
	mounts   map[string]*runtimeMount
	value    *httpserver.Runtime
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
	return p.value, p.release, nil
}

func (p *preparedRuntime) Discard() { p.snapshot.Discard() }

func (p *preparedRuntime) release() {
	for _, mount := range p.mounts {
		mount.ref.Release()
	}
}

func (m *mergedRuntime) prepareRuntime(
	ctx context.Context,
	plan planv1.Plan,
	loadCredentials func(context.Context, planv1.Plan) (map[string]transport.Credential, error),
) (dpsync.PreparedRuntime, error) {
	mounts := make([]pluginruntime.MountSpec, 0, len(plan.Stages))
	pins := make(map[string]*runtimeMount, len(plan.Stages))
	runner := newPlanRunner(m.runner)
	for _, stage := range plan.Stages {
		key := stage.PluginName + "@" + stage.PluginVersion
		if stage.Carrier == string(plugin.RuntimeBuiltin) {
			key = stage.PluginName + "@builtin"
		}
		mounts = append(mounts, pluginruntime.MountSpec{
			ID: stage.MountID, PluginKey: key, Category: plugin.Category(stage.Category),
			Stage: stage.Stage, Config: append([]byte(nil), stage.Config...), Required: true,
		})
		mount := &runtimeMount{}
		pins[stage.MountID] = mount
		if err := registerMount(runner, stage, mount); err != nil {
			return nil, err
		}
	}
	outbound, err := loadCredentials(ctx, plan)
	if err != nil {
		return nil, err
	}
	snapshot, err := m.host.Prepare(ctx, pluginruntime.Plan{Revision: plan.Revision, Mounts: mounts})
	if err != nil {
		return nil, err
	}
	return &preparedRuntime{
		host: m.host, snapshot: snapshot, mounts: pins,
		value: &httpserver.Runtime{Runner: runner, Credentials: outbound},
	}, nil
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
		// Failover is consulted by attempt lifecycle hooks; mount warmup still pins it.
		return nil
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
		status["error"] = lastErr.Error()
	}
	return status
}

type runtimeMount struct {
	ref *pluginruntime.Ref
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
	return s.ref.Score(ctx, runtimeCall(ctx), input)
}

type runtimeL2Picker struct{ *runtimeMount }

func (p runtimeL2Picker) Pick(ctx context.Context, input plugin.L2DecisionInput) (plugin.PickResult, error) {
	return p.ref.Pick(ctx, runtimeCall(ctx), input)
}

type runtimeL2PostScheduler struct{ runtimeLeaseOwner }

func (s runtimeL2PostScheduler) PostSchedule(ctx context.Context, input plugin.PostScheduleInput) (plugin.AdmitResult, error) {
	return s.ref.PostSchedule(ctx, runtimeCall(ctx), input)
}
