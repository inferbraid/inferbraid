package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	operatorv1alpha1 "github.com/inferbraid/inferbraid/operator/api/v1alpha1"
	"github.com/inferbraid/inferbraid/operator/internal/discovery"
	"github.com/inferbraid/inferbraid/operator/internal/status"
	"github.com/inferbraid/inferbraid/operator/internal/translate"
)

// Config tunes reconcile and full-repair behavior.
type Config struct {
	WriterID          string
	FullRepairEvery   time.Duration
	ReleaseGroup      string
	BaseRevision      string
	ObservationPrefix string
}

// Reconciler performs idempotent CRD/Secret projection, discovery coordination,
// explicit release batching, and status write-back.
type Reconciler struct {
	Admin          AdminMirror
	Secrets        SecretMaterialReader
	Observer       EndpointObserver
	Status         StatusWriter
	Discovery      *discovery.Coordinator
	SecretsDeduper *discovery.SecretDeduper
	Clock          Clock
	Config         Config

	mu             sync.Mutex
	discoveryMu    sync.Mutex
	receipts       map[string]string                    // Kubernetes UID -> last successful Admin write revision
	projected      map[string]projectedDeclaration      // Kubernetes UID -> last accepted declaration
	poolAdminUIDs  map[string]string                    // Kubernetes UID -> Control Plane BackendPool UID
	pendingBatch   map[string]adminv1.ResourceSelection // key: kind/namespace/name@uid#generation
	lastFullRepair time.Time
	releases       *ReleaseTracker
	observeSeq     atomic.Uint64
}

// NewReconciler constructs a reconciler with discovery and secret dedupe helpers.
func NewReconciler(admin AdminMirror, cfg Config) *Reconciler {
	if cfg.WriterID == "" {
		cfg.WriterID = "inferbraid-operator"
	}
	if cfg.ReleaseGroup == "" {
		cfg.ReleaseGroup = adminv1.DefaultReleaseGroup
	}
	if cfg.ObservationPrefix == "" {
		cfg.ObservationPrefix = "observe"
	}
	if cfg.FullRepairEvery == 0 {
		cfg.FullRepairEvery = 5 * time.Minute
	}
	r := &Reconciler{
		Admin:          admin,
		SecretsDeduper: discovery.NewSecretDeduper(),
		Clock:          realClock{},
		Config:         cfg,
		receipts:       map[string]string{},
		projected:      map[string]projectedDeclaration{},
		poolAdminUIDs:  map[string]string{},
		pendingBatch:   map[string]adminv1.ResourceSelection{},
		releases:       newReleaseTracker(),
	}
	if inventory, ok := admin.(discovery.AdminDiscovery); ok {
		r.Discovery = discovery.NewCoordinator(inventory, cfg.WriterID)
	}
	return r
}

var ErrDiscoveryUnavailable = errors.New("control plane does not serve authoritative discovery inventory or observation endpoints")

// ReconcileDeclaration projects one CRD generation into Admin and updates local
// acceptance state. It does not publish until PublishReadyBatch is called with
// an explicit ready set.
func (r *Reconciler) ReconcileDeclaration(ctx context.Context, snapshot DeclarationSnapshot) (status.Evaluation, error) {
	now := r.now()
	var (
		mirror MirrorResult
		err    error
	)
	switch snapshot.Ref.Kind {
	case KindEntry:
		mirror, err = r.upsertEntry(ctx, snapshot)
	case KindModelRoute:
		mirror, err = r.upsertRoute(ctx, snapshot)
	case KindBackendPool:
		if usesDynamicDiscovery(snapshot.BackendPool) {
			if r.Discovery == nil {
				err = ErrDiscoveryUnavailable
			} else if _, parseErr := discovery.ParsePoolSource(snapshot.Ref.Namespace, snapshot.BackendPool.Spec, snapshot.BackendPool.Annotations); parseErr != nil {
				err = parseErr
			} else {
				mirror, err = r.upsertPool(ctx, snapshot)
				if err == nil && mirror.Accepted && mirror.AdminUID != "" {
					r.mu.Lock()
					r.poolAdminUIDs[snapshot.Ref.UID] = mirror.AdminUID
					r.mu.Unlock()
				}
				if err == nil && mirror.Accepted {
					err = r.syncPoolDiscovery(ctx, snapshot, mirror.AdminUID)
				}
			}
		} else {
			mirror, err = r.upsertPool(ctx, snapshot)
		}
	case KindPluginVersion:
		mirror, err = r.upsertPluginVersion(ctx, snapshot)
	case KindCredential:
		mirror, err = r.upsertCredential(ctx, snapshot)
	default:
		return status.Evaluation{}, fmt.Errorf("unsupported kind %q", snapshot.Ref.Kind)
	}
	if mirror.Accepted && snapshot.Ref.UID != "" {
		r.rememberProjection(snapshot)
	}

	facts := status.Facts{
		ObjectGeneration: snapshot.Ref.Generation,
		Now:              now,
	}
	if err != nil {
		r.mu.Lock()
		delete(r.pendingBatch, acceptKey(snapshot.Ref))
		r.mu.Unlock()
		facts.Degraded = true
		facts.DegradedReason = status.ReasonSyncFailed
		facts.DegradedMessage = err.Error()
		if errors.Is(err, ErrDiscoveryUnavailable) {
			facts.DegradedReason = status.ReasonDiscoveryNotReady
		}
		eval := status.Evaluate(facts)
		_ = r.writeStatus(ctx, snapshot, eval)
		return eval, err
	}

	facts.Accepted = mirror.Accepted
	facts.AdminRevision = mirror.AdminRevision
	if mirror.Accepted {
		r.queueSelection(snapshot, mirror.AdminRevision)
	}

	if record, ok := r.releases.bySource(snapshot.Ref.UID); ok && record.SourceGeneration == snapshot.Ref.Generation && record.ReleaseID != "" {
		release, getErr := r.Admin.GetRelease(ctx, record.ReleaseID)
		if getErr == nil {
			facts = ReleaseFacts(snapshot.Ref.Generation, mirror.Accepted, mirror.AdminRevision, release)
			facts.Now = now
		}
	}

	eval := status.Evaluate(facts)
	if writeErr := r.writeStatus(ctx, snapshot, eval); writeErr != nil && err == nil {
		err = writeErr
	}
	return eval, err
}

// ReconcileDelete removes the Admin mirror only when it still belongs to the
// deleted CRD UID. Control-plane mirror deletion never deletes the CRD.
func (r *Reconciler) ReconcileDelete(ctx context.Context, ref ObjectRef, entryRef, pluginVersion string) error {
	if err := r.deleteMirrorIfOwned(ctx, ref, entryRef, pluginVersion); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pendingBatch, acceptKey(ref))
	delete(r.receipts, ref.UID)
	r.SecretsDeduper.Forget(ref.UID)
	return nil
}

// PublishReadyBatch publishes when every provided ref is accepted for its
// generation. Related declarations must be listed explicitly; event order is
// ignored.
func (r *Reconciler) PublishReadyBatch(ctx context.Context, refs []ObjectRef) (adminv1.Release, status.Evaluation, error) {
	if len(refs) == 0 {
		return adminv1.Release{}, status.Evaluation{}, fmt.Errorf("release batch requires declarations")
	}
	selections, err := r.ReadySelections(refs)
	if err != nil {
		return adminv1.Release{}, status.Evaluation{}, err
	}
	firstRevision := selections[0].Revision

	batch := ReleaseBatch{
		ReleaseGroup: r.Config.ReleaseGroup,
		BaseRevision: r.Config.BaseRevision,
		RequestID:    BatchRequestID(r.Config.ReleaseGroup, refs),
		Selections:   selections,
	}
	release, err := r.PublishOnce(ctx, batch)
	if err != nil {
		facts := status.Facts{
			ObjectGeneration: refs[0].Generation,
			Accepted:         true,
			Degraded:         true,
			DegradedReason:   status.ReasonReleaseFailed,
			DegradedMessage:  err.Error(),
			Now:              r.now(),
		}
		return adminv1.Release{}, status.Evaluate(facts), err
	}
	for _, ref := range refs {
		r.BindReleaseToSource(ref.UID, ref.Generation, release)
	}
	facts := ReleaseFacts(refs[0].Generation, true, firstRevision, release)
	facts.Now = r.now()
	return release, status.Evaluate(facts), nil
}

// ReadySelections returns only Admin-accepted revisions for the supplied set.
func (r *Reconciler) ReadySelections(refs []ObjectRef) ([]adminv1.ResourceSelection, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	selections := make([]adminv1.ResourceSelection, 0, len(refs))
	for _, ref := range refs {
		selection, ok := r.pendingBatch[acceptKey(ref)]
		if !ok || selection.Revision == "" {
			return nil, fmt.Errorf("%s is not accepted for generation %d", ref.Name, ref.Generation)
		}
		selections = append(selections, selection)
	}
	return selections, nil
}

// KeepLiveDeclarations drops local state only after a complete Kubernetes list.
func (r *Reconciler) KeepLiveDeclarations(refs []ObjectRef) {
	byGeneration := make(map[string]bool, len(refs))
	byUID := make(map[string]bool, len(refs))
	for _, ref := range refs {
		byGeneration[acceptKey(ref)] = true
		byUID[ref.UID] = true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.pendingBatch {
		if !byGeneration[key] {
			delete(r.pendingBatch, key)
		}
	}
	for uid := range r.receipts {
		if !byUID[uid] {
			delete(r.receipts, uid)
			delete(r.poolAdminUIDs, uid)
			r.SecretsDeduper.Forget(uid)
		}
	}
}

// RefreshReleaseStatus re-queries a known release after a lost Admin response.
func (r *Reconciler) RefreshReleaseStatus(ctx context.Context, sourceUID string, generation int64) (adminv1.Release, error) {
	record, ok := r.releases.bySource(sourceUID)
	if !ok || record.ReleaseID == "" {
		return adminv1.Release{}, fmt.Errorf("no recorded release for source %s", sourceUID)
	}
	release, err := r.Admin.GetRelease(ctx, record.ReleaseID)
	if err != nil {
		return adminv1.Release{}, err
	}
	r.BindReleaseToSource(sourceUID, generation, release)
	return release, nil
}

// FullRepairDue reports whether a periodic full repair should run.
func (r *Reconciler) FullRepairDue() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastFullRepair.IsZero() {
		return true
	}
	return r.now().Sub(r.lastFullRepair) >= r.Config.FullRepairEvery
}

// MarkFullRepair records a completed periodic repair.
func (r *Reconciler) MarkFullRepair() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastFullRepair = r.now()
}

type projectedDeclaration struct {
	Ref           ObjectRef
	EntryRef      string
	PluginVersion string
}

func (r *Reconciler) rememberProjection(snapshot DeclarationSnapshot) {
	item := projectedDeclaration{Ref: snapshot.Ref}
	if snapshot.ModelRoute != nil {
		item.EntryRef = snapshot.ModelRoute.Spec.EntryRef
	}
	if snapshot.PluginVersion != nil {
		item.PluginVersion = pluginVersion(snapshot)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.projected == nil {
		r.projected = map[string]projectedDeclaration{}
	}
	r.projected[snapshot.Ref.UID] = item
}

// DeleteAbsent removes Admin mirrors for CRDs that are missing from a complete
// list when Core still records that Kubernetes UID as the source.
func (r *Reconciler) DeleteAbsent(ctx context.Context, live []ObjectRef) error {
	liveUID := make(map[string]bool, len(live))
	for _, ref := range live {
		if ref.UID != "" {
			liveUID[ref.UID] = true
		}
	}
	r.mu.Lock()
	gone := make([]projectedDeclaration, 0)
	for uid, item := range r.projected {
		if !liveUID[uid] {
			gone = append(gone, item)
		}
	}
	r.mu.Unlock()
	sort.Slice(gone, func(i, j int) bool { return gone[i].Ref.UID < gone[j].Ref.UID })
	var errs error
	for _, item := range gone {
		if err := r.ReconcileDelete(ctx, item.Ref, item.EntryRef, item.PluginVersion); err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		r.mu.Lock()
		delete(r.projected, item.Ref.UID)
		r.mu.Unlock()
	}
	return errs
}

func (r *Reconciler) upsertCredential(ctx context.Context, snapshot DeclarationSnapshot) (MirrorResult, error) {
	ctx = crdSourceContext(ctx, snapshot.Ref)
	if r.Secrets == nil {
		return MirrorResult{}, fmt.Errorf("secret reader is not configured")
	}
	translator := translate.CredentialTranslator{Secrets: r.Secrets, Authorizer: r.Secrets}
	write, err := translator.Translate(ctx, snapshot.Credential)
	if err != nil {
		return MirrorResult{}, err
	}
	defer clear(write.Material)
	key := discovery.SecretWriteKey{
		SourceUID:        snapshot.Ref.UID,
		SourceGeneration: snapshot.Ref.Generation,
		SecretName:       snapshot.Credential.Spec.SecretRef.Name,
		SecretKey:        snapshot.Credential.Spec.SecretRef.Key,
	}
	existing, err := r.Admin.GetCredential(ctx, snapshot.Ref.Namespace, snapshot.Ref.Name)
	r.mu.Lock()
	receipt := r.receipts[snapshot.Ref.UID]
	r.mu.Unlock()
	unchanged := receipt != "" && receipt == existing.Meta.Revision && !r.SecretsDeduper.ShouldWrite(key, write.Material)
	result, err := r.project(snapshot, existing.Meta, err, unchanged, func(match string) (adminv1.ResourceMeta, error) {
		written, err := r.Admin.PutCredential(ctx, snapshot.Ref.Namespace, snapshot.Ref.Name, match, write)
		return written.Meta, err
	})
	if err == nil && !result.Skipped {
		r.SecretsDeduper.Forget(key.SourceUID)
		r.SecretsDeduper.Remember(key, write.Material)
	}
	return result, err
}

func UsesDynamicDiscovery(pool *operatorv1alpha1.BackendPool) bool {
	return usesDynamicDiscovery(pool)
}

func usesDynamicDiscovery(pool *operatorv1alpha1.BackendPool) bool {
	if pool == nil {
		return false
	}
	source := pool.Annotations[discovery.AnnotationSource]
	return pool.Spec.Discovery != nil || (source != "" && source != discovery.SourceKindStatic)
}

// SyncPoolDiscovery observes current Ready endpoints for a dynamic BackendPool
// and synchronizes them plus any pending data-plane observation rounds without
// creating a new configuration release.
func (r *Reconciler) SyncPoolDiscovery(ctx context.Context, snapshot DeclarationSnapshot) error {
	if snapshot.BackendPool == nil || !usesDynamicDiscovery(snapshot.BackendPool) {
		return nil
	}
	if r.Discovery == nil {
		return ErrDiscoveryUnavailable
	}
	r.mu.Lock()
	adminUID := r.poolAdminUIDs[snapshot.Ref.UID]
	r.mu.Unlock()
	return r.syncPoolDiscovery(ctx, snapshot, adminUID)
}

func (r *Reconciler) syncPoolDiscovery(ctx context.Context, snapshot DeclarationSnapshot, adminPoolUID string) error {
	r.discoveryMu.Lock()
	defer r.discoveryMu.Unlock()

	pool := snapshot.BackendPool
	if pool == nil {
		return nil
	}
	poolUID := firstNonEmpty(adminPoolUID, snapshot.Ref.UID)
	bindingID := ""
	if pool.Spec.Discovery != nil {
		bindingID = pool.Spec.Discovery.EffectiveBindingID(poolUID)
	}
	if bindingID == "" && len(pool.Spec.StaticEndpoints) == 0 && pool.Annotations[discovery.AnnotationSource] == "" {
		return nil
	}
	if bindingID == "" {
		bindingID = "crd:" + snapshot.Ref.UID
	}
	source, err := discovery.ParsePoolSource(snapshot.Ref.Namespace, pool.Spec, pool.Annotations)
	if err != nil {
		return err
	}
	key := discovery.BindingKey{
		Namespace: snapshot.Ref.Namespace,
		PoolUID:   poolUID,
		BindingID: bindingID,
	}
	// Freeze when a previous source exists with a different definition so old
	// referenced bindings cannot refresh under a new selector.
	freeze := false
	if existing, ok := r.Discovery.SourceOf(key); ok && existing.DefinitionRevision != "" &&
		existing.DefinitionRevision != source.DefinitionRevision {
		freeze = true
	}
	if err := r.Discovery.EnsureBinding(key, source, freeze); err != nil {
		return err
	}
	frozen, _ := r.Discovery.SourceOf(key)

	var endpoints []discovery.ObservedEndpoint
	switch {
	case frozen.Kind == discovery.SourceKindStatic:
		endpoints = discovery.StaticEndpoints(pool.Spec.StaticEndpoints, frozen.AddressMode)
	case r.Observer != nil:
		endpoints, err = r.Observer.Observe(ctx, frozen, pool.Spec.StaticEndpoints)
		if err != nil {
			return err
		}
	default:
		return fmt.Errorf("%s: endpoint observer is required for %s discovery", status.ReasonDiscoveryNotReady, frozen.Kind)
	}
	_, err = r.Discovery.SyncInventory(ctx, key, endpoints)
	if err != nil {
		return err
	}
	seq := r.observeSeq.Add(1)
	requestID := fmt.Sprintf("%s:%s:%d:%d", r.Config.ObservationPrefix, snapshot.Ref.UID, snapshot.Ref.Generation, seq)
	_, err = r.Discovery.ClaimAndObserve(ctx, key, requestID, func(adminv1.ObservationClaim) ([]discovery.ObservedEndpoint, error) {
		if frozen.Kind == discovery.SourceKindStatic {
			return discovery.StaticEndpoints(pool.Spec.StaticEndpoints, frozen.AddressMode), nil
		}
		if r.Observer == nil {
			return nil, discovery.ErrStaleCache
		}
		return r.Observer.Observe(ctx, frozen, pool.Spec.StaticEndpoints)
	})
	return err
}

func (r *Reconciler) queueSelection(snapshot DeclarationSnapshot, revision string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := snapshot.Ref.Name
	if snapshot.Ref.Kind == KindPluginVersion {
		name += "@" + pluginVersion(snapshot)
	}
	r.pendingBatch[acceptKey(snapshot.Ref)] = adminv1.ResourceSelection{
		Kind: snapshot.Ref.Kind, Namespace: snapshot.Ref.Namespace, Name: name, Revision: revision,
	}
}

func (r *Reconciler) writeStatus(ctx context.Context, snapshot DeclarationSnapshot, eval status.Evaluation) error {
	return WriteStatus(ctx, r.Status, snapshot, eval)
}

// WriteStatus writes the evaluation without modifying the input snapshot or
// changing resourceVersion when the conditions are unchanged.
func WriteStatus(ctx context.Context, writer StatusWriter, snapshot DeclarationSnapshot, eval status.Evaluation) error {
	if writer == nil {
		return nil
	}
	_, current := snapshot.Object()
	if current == nil {
		return fmt.Errorf("unsupported kind %q", snapshot.Ref.Kind)
	}
	next := operatorv1alpha1.DeclarationStatus{
		ObservedGeneration: eval.ObservedGeneration,
		AdminRevision:      eval.AdminRevision,
		Conditions:         status.MergeConditions(current.Conditions, eval.Conditions, time.Now()),
	}
	if next.AdminRevision == "" {
		// Retain the last write receipt without claiming acceptance of the
		// new generation. This keeps restart recovery possible after outages.
		next.AdminRevision = current.AdminRevision
		next.ObservedGeneration = current.ObservedGeneration
	}
	if reflect.DeepEqual(*current, next) {
		return nil
	}
	return writer.UpdateStatus(ctx, snapshot.Ref.Kind, nextObject(snapshot, next))
}

func nextObject(snapshot DeclarationSnapshot, next operatorv1alpha1.DeclarationStatus) any {
	object, _ := snapshot.Object()
	cloned := object.DeepCopyObject()
	switch typed := cloned.(type) {
	case *operatorv1alpha1.Entry:
		typed.Status = next
	case *operatorv1alpha1.ModelRoute:
		typed.Status = next
	case *operatorv1alpha1.BackendPool:
		typed.Status = next
	case *operatorv1alpha1.PluginVersion:
		typed.Status = next
	case *operatorv1alpha1.Credential:
		typed.Status = next
	}
	return cloned
}

func (r *Reconciler) now() time.Time {
	if r.Clock == nil {
		return time.Now().UTC()
	}
	return r.Clock.Now()
}

func acceptKey(ref ObjectRef) string {
	return ref.Kind + "/" + ref.Namespace + "/" + ref.Name + "@" + ref.UID + "#" + strconv.FormatInt(ref.Generation, 10)
}
