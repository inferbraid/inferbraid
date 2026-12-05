// Package manager runs namespaced Operator reconciliation against Kubernetes and Admin.
package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/adminclient"
	"github.com/inferbraid/inferbraid/operator/internal/controller"
	"github.com/inferbraid/inferbraid/operator/internal/discovery"
	"github.com/inferbraid/inferbraid/operator/internal/kubeclient"
	"github.com/inferbraid/inferbraid/operator/internal/status"
)

type Manager struct {
	namespace, group string
	kube             *kubeclient.Client
	admin            *adminclient.Client
	rec              *controller.Reconciler
	resync           time.Duration
	kinds            []string
	dirty            chan struct{}
	discoveryDirty   chan struct{}
	podsWake         chan struct{}
	watches          atomic.Int32
	change           atomic.Uint64
	watchEpoch       atomic.Uint64
	repairedEpoch    atomic.Uint64

	poolsMu      sync.RWMutex
	dynamicPools []controller.DeclarationSnapshot
}

func New(namespace, group string, kube *kubeclient.Client, admin *adminclient.Client, resync time.Duration) *Manager {
	rec := controller.NewReconciler(admin, controller.Config{ReleaseGroup: group})
	rec.Secrets = kubeclient.SecretReader{Client: kube, Namespace: namespace}
	if admin != nil {
		rec.Discovery = discovery.NewCoordinator(admin.Discovery(), "inferbraid-operator")
	}
	if kube != nil {
		rec.Observer = kubeclient.PodObserver{Client: kube, Namespace: namespace}
	}
	return &Manager{
		namespace: namespace, group: group, kube: kube, admin: admin, rec: rec, resync: resync,
		kinds: kubeclient.DeclarationKinds(), dirty: make(chan struct{}, 1),
		discoveryDirty: make(chan struct{}, 1), podsWake: make(chan struct{}, 1),
	}
}

func (m *Manager) Ready() bool {
	repaired := m.repairedEpoch.Load()
	return repaired != 0 && repaired == m.watchEpoch.Load() && int(m.watches.Load()) == len(m.kinds)
}

func (m *Manager) Run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	var watchers sync.WaitGroup
	defer func() {
		m.repairedEpoch.Store(0)
		cancel()
		watchers.Wait()
	}()
	for _, kind := range m.kinds {
		watchers.Go(func() { m.watch(ctx, kind) })
	}
	watchers.Go(func() { m.watchPods(ctx) })
	watchers.Go(func() { m.runDiscoveryLoop(ctx) })
	ticker := time.NewTicker(m.resync)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-m.dirty:
		}
		if int(m.watches.Load()) != len(m.kinds) {
			continue
		}
		epoch := m.watchEpoch.Load()
		before := m.change.Load()
		if err := m.repair(ctx, before); err != nil {
			m.repairedEpoch.Store(0)
			if ctx.Err() == nil && !errors.Is(err, errSnapshotChanged) {
				slog.Warn("operator reconciliation incomplete", "namespace", m.namespace, "error", err)
			}
		} else {
			m.repairedEpoch.Store(epoch)
		}
	}
}

func (m *Manager) watch(ctx context.Context, kind string) {
	for ctx.Err() == nil {
		stream, err := m.kube.WatchDeclarations(ctx, m.namespace, kind)
		if err == nil {
			m.watchEpoch.Add(1)
			m.watches.Add(1)
			m.invalidate()
			m.receive(ctx, stream)
			stream.Stop()
			m.watches.Add(-1)
			m.watchEpoch.Add(1)
			m.invalidate()
		} else if ctx.Err() == nil {
			slog.Warn("operator watch unavailable", "kind", kind, "namespace", m.namespace, "error", err)
		}
		timer := time.NewTimer(min(time.Second, m.resync))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (m *Manager) receive(ctx context.Context, stream watch.Interface) {
	type observed struct {
		generation  int64
		annotations map[string]string
	}
	seen := map[types.UID]observed{}
	for {
		select {
		case <-ctx.Done():
			return
		case event, open := <-stream.ResultChan():
			if !open || event.Type == watch.Error {
				return
			}
			switch event.Type {
			case watch.Added, watch.Modified:
				object, err := meta.Accessor(event.Object)
				if err != nil {
					m.invalidate()
					continue
				}
				old, ok := seen[object.GetUID()]
				next := observed{object.GetGeneration(), object.GetAnnotations()}
				seen[object.GetUID()] = next
				if !ok || old.generation != next.generation || !maps.Equal(old.annotations, next.annotations) {
					m.invalidate()
				}
			case watch.Deleted:
				if object, err := meta.Accessor(event.Object); err == nil {
					delete(seen, object.GetUID())
				}
				m.invalidate()
			}
		}
	}
}

func (m *Manager) invalidate() {
	m.change.Add(1)
	select {
	case m.dirty <- struct{}{}:
	default:
	}
}

func (m *Manager) invalidateDiscovery() {
	select {
	case m.discoveryDirty <- struct{}{}:
	default:
	}
}

func (m *Manager) hasDynamicPools() bool {
	m.poolsMu.RLock()
	defer m.poolsMu.RUnlock()
	return len(m.dynamicPools) > 0
}

func (m *Manager) watchPods(ctx context.Context) {
	if m.kube == nil {
		return
	}
	waitInterval := min(time.Second, max(50*time.Millisecond, m.resync))
	for ctx.Err() == nil {
		if !m.hasDynamicPools() {
			timer := time.NewTimer(waitInterval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-m.podsWake:
				timer.Stop()
			case <-timer.C:
			}
			continue
		}
		stream, err := m.kube.WatchPods(ctx, m.namespace)
		if err == nil {
			m.invalidateDiscovery()
			m.receivePods(ctx, stream)
			stream.Stop()
		}
		timer := time.NewTimer(waitInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (m *Manager) receivePods(ctx context.Context, stream watch.Interface) {
	seen := map[string]string{}
	for {
		select {
		case <-ctx.Done():
			return
		case event, open := <-stream.ResultChan():
			if !open || event.Type == watch.Error {
				return
			}
			uid, fingerprint, ok := kubeclient.PodEndpointFingerprint(event.Object)
			if !ok {
				continue
			}
			switch event.Type {
			case watch.Added, watch.Modified:
				if prev, exists := seen[uid]; !exists || prev != fingerprint {
					seen[uid] = fingerprint
					m.invalidateDiscovery()
				}
			case watch.Deleted:
				delete(seen, uid)
				m.invalidateDiscovery()
			}
		}
	}
}

func (m *Manager) runDiscoveryLoop(ctx context.Context) {
	interval := min(time.Second, max(50*time.Millisecond, m.resync))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-m.discoveryDirty:
		}
		m.syncDynamicPools(ctx)
	}
}

func (m *Manager) syncDynamicPools(ctx context.Context) {
	m.poolsMu.RLock()
	pools := append([]controller.DeclarationSnapshot(nil), m.dynamicPools...)
	m.poolsMu.RUnlock()
	for _, snapshot := range pools {
		if ctx.Err() != nil {
			return
		}
		if err := m.rec.SyncPoolDiscovery(ctx, snapshot); err != nil && ctx.Err() == nil {
			slog.Warn("operator dynamic pool discovery sync incomplete",
				"namespace", m.namespace, "pool", snapshot.Ref.Name, "error", err)
		}
	}
}

var errSnapshotChanged = errors.New("declarations changed during reconciliation")

func (m *Manager) repair(ctx context.Context, before uint64) error {
	snapshots, err := m.kube.ListDeclarations(ctx, m.namespace)
	if err != nil {
		return err
	}
	refs := make([]controller.ObjectRef, len(snapshots))
	for i, snapshot := range snapshots {
		refs[i] = snapshot.Ref
	}
	evaluations := make([]status.Evaluation, len(snapshots))
	var reconcileErr error
	if err := m.rec.DeleteAbsent(ctx, refs); err != nil {
		reconcileErr = errors.Join(reconcileErr, fmt.Errorf("delete absent declarations: %w", err))
	}
	var dynamicPools []controller.DeclarationSnapshot
	view, adminErr := m.admin.GetReleaseGroup(ctx, m.group)
	for i, snapshot := range snapshots {
		refs[i] = snapshot.Ref
		if adminErr != nil {
			evaluations[i] = degraded(snapshot.Ref.Generation, "", status.ReasonAdminUnavailable, adminErr.Error())
			continue
		}
		if snapshot.Entry != nil {
			group := snapshot.Entry.Spec.ReleaseGroup
			if group == "" {
				group = adminv1.DefaultReleaseGroup
			}
			if group != m.group {
				err := fmt.Errorf("entry declares release group %q, outside the Operator group %q", group, m.group)
				reconcileErr = errors.Join(reconcileErr, err)
				evaluations[i] = degraded(snapshot.Ref.Generation, "", status.ReasonSyncFailed, err.Error())
				continue
			}
		}
		evaluation, err := m.rec.ReconcileDeclaration(ctx, snapshot)
		evaluations[i] = evaluation
		if err != nil {
			reconcileErr = errors.Join(reconcileErr, fmt.Errorf("%s %s: %w", snapshot.Ref.Kind, snapshot.Ref.Name, err))
		} else if snapshot.BackendPool != nil && controller.UsesDynamicDiscovery(snapshot.BackendPool) {
			dynamicPools = append(dynamicPools, snapshot)
		}
	}
	// Absent CRDs are deleted above only when Core recorded their UID.
	// KeepLiveDeclarations drops local receipts after that attempt.
	m.rec.KeepLiveDeclarations(refs)
	m.poolsMu.Lock()
	m.dynamicPools = dynamicPools
	m.poolsMu.Unlock()
	if len(dynamicPools) > 0 {
		select {
		case m.podsWake <- struct{}{}:
		default:
		}
		m.invalidateDiscovery()
	}

	var release adminv1.Release
	releaseErr := adminErr
	if reconcileErr == nil && adminErr == nil {
		if before != m.change.Load() || int(m.watches.Load()) != len(m.kinds) {
			// Still write receipts for successful Admin puts so that the next
			// complete scan (or a process restart) can verify their continuity.
			releaseErr = errSnapshotChanged
		} else {
			release, releaseErr = m.publish(ctx, before, view, refs)
		}
	}
	writer := kubeclient.DeclarationStatusWriter{Client: m.kube}
	for i, snapshot := range snapshots {
		evaluation := evaluations[i]
		_, previous := snapshot.Object()
		if errors.Is(releaseErr, errSnapshotChanged) && evaluation.AdminRevision != "" &&
			previous.AdminRevision == evaluation.AdminRevision && previous.ObservedGeneration == evaluation.ObservedGeneration {
			continue
		}
		if evaluation.AdminRevision != "" {
			switch {
			case releaseErr != nil && !errors.Is(releaseErr, errSnapshotChanged):
				evaluation = degraded(snapshot.Ref.Generation, evaluation.AdminRevision, status.ReasonReleaseFailed, releaseErr.Error())
			case release.ID != "":
				evaluation = status.Evaluate(releaseFacts(snapshot.Ref.Generation, evaluation.AdminRevision, release, view))
			case reconcileErr != nil:
				evaluation = degraded(snapshot.Ref.Generation, evaluation.AdminRevision, status.ReasonDependenciesNotReady,
					"the complete declaration batch is not ready")
			}
		}
		if err := controller.WriteStatus(ctx, writer, snapshot, evaluation); err != nil {
			reconcileErr = errors.Join(reconcileErr, err)
		}
	}
	return errors.Join(reconcileErr, releaseErr)
}

func (m *Manager) publish(
	ctx context.Context, before uint64, view adminclient.ReleaseGroupView, refs []controller.ObjectRef,
) (adminv1.Release, error) {
	selections, err := m.rec.ReadySelections(refs)
	if err != nil {
		return adminv1.Release{}, err
	}
	// The actual Core uses requestId as the lookup ID. Including the
	// accepted revisions handles rotations and mirror repairs without a
	// Kubernetes generation change and allows lookup after a lost POST.
	request := controller.BatchRequestID(m.group, refs)
	payload, err := json.Marshal(selections)
	if err != nil {
		return adminv1.Release{}, fmt.Errorf("encode batch selections: %w", err)
	}
	sum := sha256.Sum256(append([]byte(request+"\n"), payload...))
	requestID := "crd-batch-" + hex.EncodeToString(sum[:])
	release, err := m.admin.GetRelease(ctx, requestID)
	if err == nil && release.ID != "" && release.RequestID == requestID && release.ReleaseGroup == m.group {
		switch {
		case release.State == "Failed" || release.State == "Superseded":
			return adminv1.Release{}, fmt.Errorf("batch release ended in state %s", release.State)
		case release.CandidateRevision == view.CommittedRevision || release.BaseRevision == view.CommittedRevision:
			return release, nil
		default:
			return adminv1.Release{}, fmt.Errorf("batch release is no longer based on the active release-group revision")
		}
	}
	if err == nil {
		return adminv1.Release{}, fmt.Errorf("control plane returned an unrelated release")
	}
	if !adminv1.IsCode(err, adminv1.ErrorNotFound) {
		return adminv1.Release{}, err
	}
	if len(refs) == 0 {
		// In an empty namespace the release lookup still checks access.
		// Do not interpret an empty list as permission to wipe a group.
		return adminv1.Release{}, nil
	}
	if before != m.change.Load() || int(m.watches.Load()) != len(m.kinds) {
		return adminv1.Release{}, errSnapshotChanged
	}
	release, err = m.rec.PublishOnce(ctx, controller.ReleaseBatch{
		ReleaseGroup: m.group, BaseRevision: view.CommittedRevision, RequestID: requestID, Selections: selections,
	})
	if err != nil {
		return adminv1.Release{}, err
	}
	if release.ID == "" || release.RequestID != requestID || release.ReleaseGroup != m.group {
		return adminv1.Release{}, fmt.Errorf("control plane did not acknowledge the submitted batch")
	}
	return release, nil
}

func degraded(generation int64, revision, reason, message string) status.Evaluation {
	return status.Evaluate(status.Facts{
		ObjectGeneration: generation, Accepted: revision != "", AdminRevision: revision,
		Degraded: true, DegradedReason: reason, DegradedMessage: message,
	})
}

func releaseFacts(generation int64, revision string, release adminv1.Release, view adminclient.ReleaseGroupView) status.Facts {
	facts := controller.ReleaseFacts(generation, true, revision, release)
	if (release.State != "Committed" && release.State != "Converged") ||
		release.CandidateRevision == "" || release.CandidateRevision != view.CommittedRevision ||
		release.PlanDigest == "" || release.PlanDigest != view.CommittedDigest {
		return facts
	}
	for _, member := range view.Members {
		if member.State != "Ready" || member.AdmissionGeneration == "" {
			continue
		}
		facts.AdmittedMembers++
		if member.AdmissionRevision == release.CandidateRevision && member.AppliedRevision == release.CandidateRevision &&
			member.AppliedPlanDigest == release.PlanDigest {
			facts.AppliedMembers++
		}
	}
	facts.EmptyGroupCommit = facts.AdmittedMembers == 0
	return facts
}
