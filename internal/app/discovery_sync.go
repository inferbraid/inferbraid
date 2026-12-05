package app

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	ctrldiscovery "github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/release"
	dpdiscovery "github.com/inferbraid/inferbraid/internal/dataplane/discovery"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

const (
	defaultDiscoveryValidityCap  = 30 * time.Second
	defaultDiscoveryRefreshAhead = 10 * time.Second
)

// discoverySessionTracker tracks per-session endpoint snapshot and refresh
// deliveries so the control plane sends incremental changes without repeating
// already-delivered RefreshResults.
type discoverySessionTracker struct {
	mu            sync.Mutex
	sentSnapshots map[string]string
	sentRefreshes map[string]bool
	sentWriterGen map[string]uint64
}

func newDiscoverySessionTracker() *discoverySessionTracker {
	return &discoverySessionTracker{
		sentSnapshots: make(map[string]string),
		sentRefreshes: make(map[string]bool),
		sentWriterGen: make(map[string]uint64),
	}
}

func (t *discoverySessionTracker) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sentSnapshots = make(map[string]string)
	t.sentRefreshes = make(map[string]bool)
	t.sentWriterGen = make(map[string]uint64)
}

func (t *discoverySessionTracker) invalidateSnapshot(poolUID, bindingID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sentSnapshots, discoveryPartitionKey(poolUID, bindingID))
}

func discoveryPartitionKey(poolUID, bindingID string) string {
	return poolUID + "\x00" + bindingID
}

// planDiscoveryKeys extracts all unique (Namespace, PoolUID, BindingID) keys
// referenced by committed or active candidate plans in the release snapshot.
func planDiscoveryKeys(snapshot release.Snapshot) []ctrldiscovery.BindingKey {
	seen := make(map[string]struct{})
	var keys []ctrldiscovery.BindingKey
	addPlan := func(raw []byte) {
		if len(raw) == 0 {
			return
		}
		var plan planv1.Plan
		if json.Unmarshal(raw, &plan) != nil {
			return
		}
		for _, pool := range plan.Pools {
			if pool.DiscoveryBindingID == "" || pool.UID == "" {
				continue
			}
			key := ctrldiscovery.BindingKey{
				Namespace: pool.PoolNamespace(),
				PoolUID:   pool.UID,
				BindingID: pool.DiscoveryBindingID,
			}
			id := key.Namespace + "\x00" + key.PoolUID + "\x00" + key.BindingID
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			keys = append(keys, key)
		}
	}
	if snapshot.CommittedRevision != "" {
		for _, record := range snapshot.Releases {
			if record.CandidateRevision == snapshot.CommittedRevision {
				addPlan(record.Plan)
			}
		}
	}
	if snapshot.Warming != nil && snapshot.Warming.Prepare.ReleaseID != "" {
		if record, ok := snapshot.Releases[snapshot.Warming.Prepare.ReleaseID]; ok {
			addPlan(record.Plan)
		}
	}
	return keys
}

// resolveDiscoveryBindingKey finds the authoritative BindingKey matching a
// data-plane StreamScope across the active plans or store partitions.
func resolveDiscoveryBindingKey(
	ctx context.Context,
	authority *ctrldiscovery.Authority,
	snapshot release.Snapshot,
	scope syncv1.StreamScope,
) (ctrldiscovery.BindingKey, bool) {
	for _, key := range planDiscoveryKeys(snapshot) {
		if key.PoolUID == scope.PoolUID && key.BindingID == scope.BindingID {
			return key, true
		}
	}
	if authority == nil {
		return ctrldiscovery.BindingKey{}, false
	}
	for _, ns := range []string{"default", "inferbraid-system"} {
		key := ctrldiscovery.BindingKey{Namespace: ns, PoolUID: scope.PoolUID, BindingID: scope.BindingID}
		if _, err := authority.Snapshot(ctx, key); err == nil {
			return key, true
		}
	}
	return ctrldiscovery.BindingKey{}, false
}

// pendingDiscoveryMessages collects newly acknowledged RefreshResults and
// updated Snapshot messages for one control session.
func pendingDiscoveryMessages(
	ctx context.Context,
	authority *ctrldiscovery.Authority,
	releaseGroup string,
	snapshot release.Snapshot,
	instanceID, sessionGeneration string,
	tracker *discoverySessionTracker,
) []syncv1.ControlMessage {
	if authority == nil || sessionGeneration == "" || tracker == nil {
		return nil
	}
	keys := planDiscoveryKeys(snapshot)
	if len(keys) == 0 {
		return nil
	}
	refreshSvc := ctrldiscovery.NewRefreshService(authority, releaseGroup)
	var out []syncv1.ControlMessage
	for _, key := range keys {
		partKey := discoveryPartitionKey(key.PoolUID, key.BindingID)
		partSnap, err := authority.Snapshot(ctx, key)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			continue
		}

		// Detect writer takeover so DP can re-register invalidated refreshes.
		tracker.mu.Lock()
		prevGen := tracker.sentWriterGen[partKey]
		if partSnap.Writer.Generation > prevGen {
			tracker.sentWriterGen[partKey] = partSnap.Writer.Generation
		}
		tracker.mu.Unlock()
		if prevGen != 0 && partSnap.Writer.Generation > prevGen {
			out = append(out, syncv1.ControlMessage{
				Nack: &syncv1.Nack{
					Stage:     "discovery",
					Reason:    "writer_handoff",
					ReleaseID: key.PoolUID + "\x00" + key.BindingID,
				},
			})
		}

		// Deliver the latest authoritative Snapshot before acknowledged
		// RefreshResults so the data plane's partition version/digest matches
		// the RefreshResult even when an earlier ordinary push arrived between
		// BeginRefresh and AcknowledgeObservation.
		if partSnap.Inventory.Version > 0 {
			if snapMsg, snapErr := ctrldiscovery.SnapshotMessage(releaseGroup, key, sessionGeneration, partSnap.Inventory); snapErr == nil {
				mark := snapMsg.Version + "|" + snapMsg.Digest
				tracker.mu.Lock()
				lastMark := tracker.sentSnapshots[partKey]
				if lastMark != mark {
					tracker.sentSnapshots[partKey] = mark
				}
				tracker.mu.Unlock()
				if lastMark != mark {
					msg := snapMsg
					out = append(out, syncv1.ControlMessage{Snapshot: &msg})
				}
			}
		}

		if acks, ackErr := authority.AcknowledgedForSession(ctx, key, instanceID, sessionGeneration); ackErr == nil {
			for _, ack := range acks {
				results, resErr := refreshSvc.RefreshResults(key, ack)
				if resErr != nil {
					continue
				}
				for _, res := range results {
					tracker.mu.Lock()
					alreadySent := tracker.sentRefreshes[res.RefreshID]
					if !alreadySent {
						tracker.sentRefreshes[res.RefreshID] = true
					}
					lastSnapMark := tracker.sentSnapshots[partKey]
					resMark := res.Version + "|" + res.Digest
					needSnap := !alreadySent && len(res.Snapshot) > 0 && lastSnapMark != resMark
					if needSnap {
						tracker.sentSnapshots[partKey] = resMark
					}
					tracker.mu.Unlock()
					if alreadySent {
						continue
					}
					if needSnap {
						snap := syncv1.Snapshot{
							Scope:             res.Scope,
							Baseline:          res.Version,
							Version:           res.Version,
							Digest:            res.Digest,
							Payload:           append([]byte(nil), res.Snapshot...),
							SessionGeneration: res.SessionGeneration,
						}
						out = append(out, syncv1.ControlMessage{Snapshot: &snap})
					}
					r := res
					out = append(out, syncv1.ControlMessage{RefreshResult: &r})
				}
			}
		}
	}
	return out
}

// syncPlanDiscoveryNeeds updates a data-plane discovery Bridge so that all
// dynamic discovery bindings in the active plan are marked NeedActive and any
// retired bindings are cleared.
func syncPlanDiscoveryNeeds(
	bridge *dpdiscovery.Bridge,
	active map[string]syncv1.StreamScope,
	plan planv1.Plan,
) map[string]syncv1.StreamScope {
	next := make(map[string]syncv1.StreamScope, len(plan.Pools))
	for _, pool := range plan.Pools {
		if pool.DiscoveryBindingID == "" || pool.UID == "" {
			continue
		}
		scope := syncv1.StreamScope{
			Kind:         syncv1.StreamEndpoints,
			ReleaseGroup: plan.ReleaseGroup,
			PoolUID:      pool.UID,
			BindingID:    pool.DiscoveryBindingID,
		}
		key := discoveryPartitionKey(scope.PoolUID, scope.BindingID)
		next[key] = scope
		if bridge != nil {
			bridge.Need(scope, dpdiscovery.NeedActive, true)
		}
	}
	if bridge != nil {
		for key, oldScope := range active {
			if _, stillNeeded := next[key]; !stillNeeded {
				bridge.Need(oldScope, dpdiscovery.NeedActive, false)
			}
		}
	}
	return next
}

// handleInboundDiscoveryMessage registers a data-plane endpoint Refresh or
// Resync on the control plane.
func handleInboundDiscoveryMessage(
	ctx context.Context,
	authority *ctrldiscovery.Authority,
	snapshot release.Snapshot,
	instanceID, sessionGeneration string,
	tracker *discoverySessionTracker,
	message syncv1.ControlMessage,
) ([]syncv1.ControlMessage, error) {
	if authority == nil {
		return nil, nil
	}
	switch {
	case message.Refresh != nil && message.Refresh.Scope.Kind == syncv1.StreamEndpoints:
		key, ok := resolveDiscoveryBindingKey(ctx, authority, snapshot, message.Refresh.Scope)
		if !ok {
			return nil, nil
		}
		err := authority.RegisterRefresh(ctx, key, ctrldiscovery.RefreshRegistration{
			RefreshID:         message.Refresh.RefreshID,
			InstanceID:        instanceID,
			SessionGeneration: sessionGeneration,
		})
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return []syncv1.ControlMessage{{Nack: &syncv1.Nack{
				Stage: "discovery", Reason: "refresh_rejected", ReleaseID: message.Refresh.RefreshID,
			}}}, nil
		}
		return nil, nil
	case message.Resync != nil && message.Resync.Scope.Kind == syncv1.StreamEndpoints:
		if tracker != nil {
			tracker.invalidateSnapshot(message.Resync.Scope.PoolUID, message.Resync.Scope.BindingID)
		}
		return nil, nil
	default:
		return nil, nil
	}
}
