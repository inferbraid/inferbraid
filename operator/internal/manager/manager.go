// Package manager runs namespaced Operator reconciliation against Kubernetes and Admin.
package manager

import (
	"context"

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
	grants           kubeclient.SecretGrants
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

func New(namespace, group string, kube *kubeclient.Client, admin *adminclient.Client, resync time.Duration, grants kubeclient.SecretGrants) *Manager {
	rec := controller.NewReconciler(admin, controller.Config{ReleaseGroup: group})
	rec.Secrets = kubeclient.NewSecretReader(kube, namespace, grants)
	if admin != nil {
		rec.Discovery = discovery.NewCoordinator(admin.Discovery(), "inferbraid-operator")
	}
	if kube != nil {
		rec.Observer = kubeclient.PodObserver{Client: kube, Namespace: namespace}
	}
	return &Manager{
		grants: maps.Clone(grants), namespace: namespace, group: group, kube: kube, admin: admin, rec: rec, resync: resync,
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
	evaluations := make([]status.Evaluation, len(snapshots))
	var reconcileErr error
	var dynamicPools []controller.DeclarationSnapshot
	view, adminErr := m.admin.GetReleaseGroup(ctx, m.group)
	reason := status.ReasonAdminUnavailable
	if adminErr == nil && len(snapshots) > 0 {
		adminErr = m.authorizeSnapshot(ctx, snapshots, view.CommittedRevision)
		switch {
		case errors.Is(adminErr, errSecretGrant):
			reason = status.ReasonSecretScopeDenied
		case errors.Is(adminErr, errDiscoveryScope):
			reason = status.ReasonDiscoveryNotReady
		case errors.Is(adminErr, errDeclarationScope):
			reason = status.ReasonSyncFailed
		}
	}
	for i, snapshot := range snapshots {
		refs[i] = snapshot.Ref
		if adminErr != nil {
			evaluations[i] = degraded(snapshot.Ref.Generation, "", reason, adminErr.Error())
			continue
		}
		evaluation, err := m.rec.ReconcileDeclaration(ctx, snapshot)
		evaluations[i] = evaluation
		if err != nil {
			reconcileErr = errors.Join(reconcileErr, fmt.Errorf("%s %s: %w", snapshot.Ref.Kind, snapshot.Ref.Name, err))
		} else if snapshot.BackendPool != nil && controller.UsesDynamicDiscovery(snapshot.BackendPool) {
			dynamicPools = append(dynamicPools, snapshot)
		}
	}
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
	if reconcileErr == nil && adminErr == nil && len(refs) > 0 {
		release, releaseErr = m.rec.PublishReadyBatch(ctx, refs, view.CommittedRevision, func() error {
			if before != m.change.Load() || int(m.watches.Load()) != len(m.kinds) {
				return errSnapshotChanged
			}
			return nil
		})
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
	if release.ReleaseGroup != "" && release.ReleaseGroup == view.Group && view.Admission.AdmittedMembers > 0 && view.Admission.AppliedMembers >= 0 && view.Admission.AppliedMembers <= view.Admission.AdmittedMembers {
		facts.AdmittedMembers = view.Admission.AdmittedMembers
		facts.AppliedMembers = view.Admission.AppliedMembers
	}
	return facts
}

var (
	errSecretGrant      = errors.New("Credential binding outside Operator grant")
	errDiscoveryScope   = errors.New("unsupported discovery source: only same-namespace Pod selectors are available for dynamic pools")
	errDeclarationScope = errors.New("declaration outside Operator namespace or release group")
)

// Check the entire snapshot before reading material or writing any draft.
// Core still checks ownership transactionally on every mutation.
func (m *Manager) authorizeSnapshot(ctx context.Context, snapshots []controller.DeclarationSnapshot, base string) error {
	for _, s := range snapshots {
		if m.namespace == "" || m.group == "" || s.Ref.Namespace != m.namespace {
			return errDeclarationScope
		}
		if s.Entry != nil {
			group := s.Entry.Spec.ReleaseGroup
			if group == "" {
				group = adminv1.DefaultReleaseGroup
			}
			if group != m.group {
				return errDeclarationScope
			}
		}
		if c := s.Credential; c != nil {
			ref, ok := m.grants[c.Name]
			if !ok || ref != c.Spec.SecretRef {
				return errSecretGrant
			}
		}
		if p := s.BackendPool; p != nil {
			if ns := p.Annotations[discovery.AnnotationNamespace]; ns != "" && ns != m.namespace {
				return errDiscoveryScope
			}
			if p.Annotations[discovery.AnnotationService] != "" || (p.Spec.Discovery != nil && p.Spec.Discovery.ServiceName != "") {
				return errDiscoveryScope
			}
			if controller.UsesDynamicDiscovery(p) {
				source, err := discovery.ParsePoolSource(m.namespace, p.Spec, p.Annotations)
				if err != nil || source.Kind != discovery.SourceKindSelector || source.Namespace != m.namespace {
					return errDiscoveryScope
				}
			}
		}
	}
	inventory, err := m.admin.GetReleaseInventory(ctx, m.group)
	if err != nil {
		return err
	}
	if inventory.BaseRevision != base {
		return errors.New("release inventory base changed")
	}
	for _, o := range inventory.Objects {
		if o.Namespace != m.namespace {
			return errors.New("inventory outside Operator namespace")
		}
	}
	return nil
}
