package app

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	ctrldiscovery "github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/release"
	dpdiscovery "github.com/inferbraid/inferbraid/internal/dataplane/discovery"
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
	sentRefreshes map[discoveryDelivery]time.Time
	sentWriterGen map[string]uint64
}

type discoveryDelivery struct {
	binding   ctrldiscovery.BindingKey
	roundID   string
	refreshID string
}

func newDiscoverySessionTracker() *discoverySessionTracker {
	return &discoverySessionTracker{
		sentSnapshots: make(map[string]string),
		sentRefreshes: make(map[discoveryDelivery]time.Time),
		sentWriterGen: make(map[string]uint64),
	}
}

func (t *discoverySessionTracker) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sentSnapshots = make(map[string]string)
	t.sentRefreshes = make(map[discoveryDelivery]time.Time)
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
		if json.Unmarshal(raw, &plan) != nil || (plan.ReleaseGroup != "" && plan.ReleaseGroup != snapshot.ReleaseGroup) {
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
	for _, record := range snapshot.Releases {
		if (snapshot.CommittedRevision != "" && record.CandidateRevision == snapshot.CommittedRevision) ||
			len(snapshot.PlanReferences[record.CandidateRevision]) != 0 {
			addPlan(record.Plan)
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
// data-plane StreamScope across the authenticated group's plans only.
func resolveDiscoveryBindingKey(
	snapshot release.Snapshot,
	scope syncv1.StreamScope,
) (ctrldiscovery.BindingKey, bool) {
	if scope.ReleaseGroup == "" || scope.ReleaseGroup != snapshot.ReleaseGroup {
		return ctrldiscovery.BindingKey{}, false
	}
	key := discoveryBindingsByScope(snapshot)[discoveryPartitionKey(scope.PoolUID, scope.BindingID)]
	return key, key != (ctrldiscovery.BindingKey{})
}

func discoveryBindingsByScope(snapshot release.Snapshot) map[string]ctrldiscovery.BindingKey {
	index := make(map[string]ctrldiscovery.BindingKey)
	for _, key := range planDiscoveryKeys(snapshot) {
		id := discoveryPartitionKey(key.PoolUID, key.BindingID)
		if _, ambiguous := index[id]; ambiguous {
			index[id] = ctrldiscovery.BindingKey{} // StreamScope has no namespace.
		} else {
			index[id] = key
		}
	}
	return index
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
	if authority == nil || sessionGeneration == "" || tracker == nil || snapshot.ReleaseGroup != releaseGroup {
		return nil
	}
	keys := discoveryBindingsByScope(snapshot)
	if len(keys) == 0 {
		return nil
	}
	refreshSvc := ctrldiscovery.NewRefreshService(authority, releaseGroup)
	now := time.Now()
	tracker.mu.Lock()
	for id, deadline := range tracker.sentRefreshes {
		if !now.Before(deadline) {
			delete(tracker.sentRefreshes, id)
		}
	}
	tracker.mu.Unlock()
	var out []syncv1.ControlMessage
	for partKey, key := range keys {
		if key == (ctrldiscovery.BindingKey{}) {
			continue
		}
		partSnap, err := authority.Snapshot(ctx, key)
		if err != nil || partSnap.Retired {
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

		// Send the current inventory before any freshness result for that
		// version. A completed observation for a replaced inventory cannot
		// renew the current view or make its older inventory current again.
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

		if acks, ackErr := authority.AcknowledgedForRuntime(ctx, key, releaseGroup, instanceID, sessionGeneration); ackErr == nil {
			for _, ack := range acks {
				if ack.Inventory.Version > partSnap.Inventory.Version {
					// The separate acknowledgement read raced with an
					// inventory update. Reconcile this in the next exchange.
					continue
				}
				superseded := ack.Inventory.Version != partSnap.Inventory.Version ||
					ack.Inventory.Digest != partSnap.Inventory.Digest ||
					ack.Inventory.WriterGeneration != partSnap.Writer.Generation
				results, resErr := refreshSvc.RefreshResults(key, ack)
				if resErr != nil {
					continue
				}
				for _, res := range results {
					tracker.mu.Lock()
					delivery := discoveryDelivery{binding: key, roundID: ack.RoundID, refreshID: res.RefreshID}
					_, alreadySent := tracker.sentRefreshes[delivery]
					if !alreadySent {
						tracker.sentRefreshes[delivery] = now.Add(authority.RefreshTTL())
					}
					tracker.mu.Unlock()
					if alreadySent {
						continue
					}
					if superseded {
						out = append(out, syncv1.ControlMessage{Nack: &syncv1.Nack{
							Stage: "discovery", Reason: "refresh_superseded", ReleaseID: res.RefreshID,
						}})
						continue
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
		refresh := message.Refresh
		key, ok := resolveDiscoveryBindingKey(snapshot, refresh.Scope)
		if ok && sessionGeneration != "" && refresh.SessionGeneration == sessionGeneration {
			err := authority.RegisterRefresh(ctx, key, ctrldiscovery.RefreshRegistration{
				RefreshID: refresh.RefreshID, ReleaseGroup: snapshot.ReleaseGroup, InstanceID: instanceID,
				SessionGeneration: sessionGeneration,
			})
			if err == nil {
				return nil, nil
			}
		}
		return []syncv1.ControlMessage{{Nack: &syncv1.Nack{
			Stage: "discovery", Reason: "refresh_rejected", ReleaseID: refresh.RefreshID,
		}}}, nil
	case message.Resync != nil && message.Resync.Scope.Kind == syncv1.StreamEndpoints:
		resync := message.Resync
		if _, ok := resolveDiscoveryBindingKey(snapshot, resync.Scope); ok &&
			tracker != nil && sessionGeneration != "" && resync.SessionGeneration == sessionGeneration {
			tracker.invalidateSnapshot(resync.Scope.PoolUID, resync.Scope.BindingID)
		}
		return nil, nil
	default:
		return nil, nil
	}
}
