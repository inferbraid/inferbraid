package app

import (
	"context"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	dpcallerkeys "github.com/inferbraid/inferbraid/internal/dataplane/callerkeys"
)

func (c *controlPlaneRuntime) callerKeyUpdate(
	ctx context.Context,
	request controlExchangeRequest,
	sessionBound bool,
) (*syncv1.CallerKeyAuthority, *syncv1.CallerKeySnapshot) {
	proof := &syncv1.CallerKeyAuthority{
		Protocol: syncv1.CallerKeyAuthorityProtocol,
		Status:   syncv1.CallerKeySyncUnavailable,
	}
	if !sessionBound {
		return proof, nil
	}
	if request.CallerKeyGeneration == nil {
		// Advertise without giving an unordered poller verification records.
		proof.Status = syncv1.CallerKeySyncRequired
		return proof, nil
	}
	if c.callerKeys == nil {
		return proof, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	snapshot, err := c.callerKeys.Snapshot(readCtx)
	if err != nil {
		return proof, nil
	}
	proof.Generation, proof.Version = snapshot.Generation, snapshot.Version
	switch cursor := *request.CallerKeyGeneration; {
	case snapshot.Generation > cursor:
		proof.Status = syncv1.CallerKeySyncSnapshot
		return proof, &snapshot
	case snapshot.Generation == cursor && snapshot.Version == request.CallerKeyVersion:
		proof.Status = syncv1.CallerKeySyncUnchanged
	default:
		proof.Status = syncv1.CallerKeySyncConflict
	}
	return proof, nil
}

// applyCallerKeyUpdate affects only namespace-scoped keys. The ordered
// protocol is advertised per connection; old peers remain usable for
// unrelated control sync, but cannot supply CallerKey authorization.
func applyCallerKeyUpdate(
	view *dpcallerkeys.View,
	response controlExchangeResponse,
	checkedAt time.Time,
	orderedRequest bool,
) (ordered bool, status string) {
	proof, snapshot := response.CallerKeyAuthority, response.CallerKeys
	if proof == nil || proof.Protocol != syncv1.CallerKeyAuthorityProtocol {
		view.Invalidate(checkedAt)
		return false, "incompatible"
	}
	switch proof.Status {
	case syncv1.CallerKeySyncRequired:
		if !orderedRequest && snapshot == nil && proof.Generation == 0 && proof.Version == 0 {
			return true, proof.Status
		}
	case syncv1.CallerKeySyncUnavailable:
		if snapshot == nil && proof.Generation == 0 && proof.Version == 0 {
			return true, proof.Status
		}
	case syncv1.CallerKeySyncSnapshot:
		if orderedRequest && snapshot != nil && proof.Generation != 0 && proof.Version != 0 &&
			proof.Generation == snapshot.Generation && proof.Version == snapshot.Version {
			version, generation := view.Versions()
			if proof.Generation > generation || (proof.Generation == generation && proof.Version != version) {
				view.Replace(*snapshot, checkedAt)
				return true, proof.Status
			}
		}
	case syncv1.CallerKeySyncUnchanged:
		version, generation := view.Versions()
		if orderedRequest && snapshot == nil && generation != 0 &&
			proof.Generation == generation && proof.Version == version {
			view.Confirm(version, generation, checkedAt)
			return true, proof.Status
		}
	case syncv1.CallerKeySyncConflict:
		if orderedRequest && snapshot == nil && proof.Generation != 0 && proof.Version != 0 {
			view.Invalidate(checkedAt)
			version, generation := view.Versions()
			if proof.Generation == generation && proof.Version != version {
				view.Confirm(proof.Version, generation, checkedAt)
			}
			return true, proof.Status
		}
	}
	view.Invalidate(checkedAt)
	return true, "invalid_proof"
}
