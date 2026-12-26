package controller

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/adminclient"
	"github.com/inferbraid/inferbraid/operator/internal/status"
)

// ReleaseFacts converts Admin release progress into status facts. The release
// DTO does not distinguish admitted traffic members, so callers must add
// admission evidence from the current release-group view.
func ReleaseFacts(objectGeneration int64, accepted bool, adminRevision string, release adminv1.Release) status.Facts {
	facts := status.Facts{
		ObjectGeneration: objectGeneration,
		Accepted:         accepted,
		AdminRevision:    adminRevision,
		ReleaseID:        release.ID,
		ReleaseState:     release.State,
		TargetGeneration: objectGeneration,
	}
	if release.ID == "" {
		return facts
	}

	switch release.State {
	case "Failed", "Superseded":
		facts.Degraded = true
		facts.DegradedReason = status.ReasonReleaseFailed
		facts.DegradedMessage = "release terminated without convergence"
	}
	return facts
}

// BatchRequestID builds a stable request id from source UIDs and generations.
func BatchRequestID(releaseGroup string, refs []ObjectRef) string {
	parts := make([]string, 0, len(refs))
	for _, ref := range refs {
		parts = append(parts, fmt.Sprintf("%s:%s:%s:%d", ref.Kind, ref.UID, ref.Name, ref.Generation))
	}
	sort.Strings(parts)
	return "crd-batch:" + releaseGroup + ":" + strings.Join(parts, ",")
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// inventoryChange computes omissions only for an authoritative nonempty list.
// A changed revision for a live identity must never be treated as a removal.
func inventoryChange(live []adminv1.ResourceSelection, inventory adminclient.ReleaseInventory) (adminclient.InventoryChange, error) {
	type key struct{ kind, name string }
	change := adminclient.InventoryChange{WriterGeneration: inventory.WriterGeneration, Removed: []adminv1.ResourceSelection{}}
	if len(live) == 0 {
		return change, fmt.Errorf("empty declaration snapshot")
	}
	remaining := make(map[key]adminv1.ResourceSelection, len(inventory.Objects))
	for _, obj := range inventory.Objects {
		kind := obj.Kind
		// The public inventory uses the credential registry kind.
		if kind == "credential" {
			kind = KindCredential
		}
		switch kind {
		case KindEntry, KindModelRoute, KindBackendPool, KindPluginVersion, KindCredential:
		default:
			return change, fmt.Errorf("unsupported inventory kind %q", obj.Kind)
		}
		k := key{kind, obj.Name}
		if obj.Namespace == "" || obj.Namespace != live[0].Namespace || obj.Name == "" || obj.Revision == "" || remaining[k].Revision != "" {
			return change, fmt.Errorf("invalid or duplicate inventory identity")
		}
		remaining[k] = obj
	}
	for _, obj := range live {
		k := key{obj.Kind, obj.Name}
		if stored, ok := remaining[k]; !ok || stored.Namespace != obj.Namespace || stored.Revision != obj.Revision {
			return change, fmt.Errorf("inventory does not match accepted %s %s", obj.Kind, obj.Name)
		}
		delete(remaining, k)
	}
	for _, obj := range remaining {
		change.Removed = append(change.Removed, obj)
	}
	order := func(a, b adminv1.ResourceSelection) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	}
	slices.SortFunc(change.Removed, order)
	slices.SortFunc(live, order)
	return change, nil
}

// PublishReadyBatch requires a complete list and a watch fence immediately
// before publication. Rebuild the removal set from Admin on every repair.
func (r *Reconciler) PublishReadyBatch(ctx context.Context, refs []ObjectRef, base string, fence func() error) (adminv1.Release, error) {
	var zero adminv1.Release
	if len(refs) == 0 || fence == nil {
		return zero, fmt.Errorf("complete nonempty snapshot required")
	}
	live, err := r.ReadySelections(refs)
	if err != nil {
		return zero, err
	}
	if err := fence(); err != nil {
		return zero, err
	}
	group := r.Config.ReleaseGroup
	inventory, err := r.Admin.GetReleaseInventory(ctx, group)
	if err != nil {
		return zero, fmt.Errorf("read release inventory: %w", err)
	}
	if inventory.BaseRevision != base {
		return zero, fmt.Errorf("release group changed during repair")
	}
	change, err := inventoryChange(live, inventory)
	if err != nil {
		return zero, err
	}
	// Exclude the moving base so recovery after commit uses the original key.
	req := adminclient.InventoryReleaseRequest{ReleaseRequest: adminv1.ReleaseRequest{ReleaseGroup: group, Selections: live}, Inventory: change}
	data, err := json.Marshal(req)
	if err != nil {
		return zero, fmt.Errorf("encode inventory request: %w", err)
	}
	req.RequestID = fmt.Sprintf("crd-batch-%x", sha256.Sum256(append([]byte(BatchRequestID(group, refs)+"\n"), data...)))
	req.BaseRevision = base
	r.mu.Lock()
	key, id := r.lastRequestID, r.lastReleaseID
	r.mu.Unlock()
	known := key == req.RequestID && id != ""
	var release adminv1.Release
	if known {
		release, err = r.Admin.GetRelease(ctx, id)
	} else {
		release, err = r.Admin.GetReleaseByRequest(ctx, group, req.RequestID)
	}
	if !known && adminv1.IsCode(err, adminv1.ErrorNotFound) {
		if err := fence(); err != nil {
			return zero, err
		}
		release, err = r.Admin.CreateInventoryRelease(ctx, req)
		// A transport failure may follow a successful commit. Resolve the
		// original key before another scan can observe different revisions.
		var apiErr *adminv1.APIError
		if err != nil && ctx.Err() == nil && (!errors.As(err, &apiErr) || apiErr.Status >= 500) {
			found, lookupErr := r.Admin.GetReleaseByRequest(ctx, group, req.RequestID)
			if lookupErr != nil {
				return zero, errors.Join(err, fmt.Errorf("recover release request: %w", lookupErr))
			}
			release, err = found, nil
		}
	}
	if err != nil {
		return zero, err
	}
	if release.ID == "" || (known && release.ID != id) || release.RequestID != req.RequestID || release.ReleaseGroup != group {
		return zero, fmt.Errorf("control plane returned an unrelated release")
	}
	r.mu.Lock()
	r.lastRequestID, r.lastReleaseID = req.RequestID, release.ID
	r.mu.Unlock()
	if release.State == "Failed" || release.State == "Superseded" {
		return zero, fmt.Errorf("batch release ended in state %s", release.State)
	}
	if release.BaseRevision != base && (release.CandidateRevision == "" || release.CandidateRevision != base) {
		return zero, fmt.Errorf("batch release no longer matches the active revision")
	}
	if err := fence(); err != nil {
		return zero, err
	}
	return release, nil
}
