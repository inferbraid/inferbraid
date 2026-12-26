package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

var errReleaseGroupForbidden = errors.New("discovery: binding outside authorized release groups")

// AdminGrant contains trusted identity and scope from the Admin credential.
type AdminGrant struct {
	Subject              string
	Guard                func(context.Context, store.Txn, BindingKey) error
	ReleaseGroups        map[string]bool
	CanAdoptLegacyWriter bool
	scopeRevision        uint64
}

func (g AdminGrant) allowsGroups(groups map[string]bool) bool {
	if len(g.ReleaseGroups) == 0 {
		return true
	}
	for group := range groups {
		if !g.ReleaseGroups[group] {
			return false
		}
	}
	return true
}

type adminGrantKey struct{}

func adminGrantFrom(ctx context.Context) (AdminGrant, bool) {
	grant, ok := ctx.Value(adminGrantKey{}).(AdminGrant)
	return grant, ok
}

func (h *AdminHandlers) authorizeMutation(
	ctx context.Context, namespace, bindingID, poolUID string, grant AdminGrant,
) (context.Context, BindingKey, error) {
	if strings.TrimSpace(grant.Subject) == "" {
		return ctx, BindingKey{}, ErrWriterForbidden
	}
	key, err := h.resolveBinding(ctx, namespace, bindingID, poolUID)
	if err != nil {
		return ctx, BindingKey{}, err
	}
	if len(grant.ReleaseGroups) != 0 {
		snapshot, err := h.Authority.Snapshot(ctx, key)
		if err != nil {
			return ctx, BindingKey{}, err
		}
		if err := h.checkBindingScope(ctx, snapshot, grant); err != nil {
			return ctx, BindingKey{}, err
		}
		grant.scopeRevision = snapshot.scopeRevision
	}
	return context.WithValue(ctx, adminGrantKey{}, grant), key, nil
}

func (h *AdminHandlers) checkBindingScope(ctx context.Context, snapshot Snapshot, grant AdminGrant) error {
	if len(grant.ReleaseGroups) == 0 {
		return nil
	}
	groups := make(map[string]bool)
	lister, ok := h.Store.(store.Lister)
	if !ok {
		return store.ErrNotSupported
	}
	if err := activeBindingGroups(ctx, lister, snapshot.Key, groups); err != nil {
		return err
	}
	if err := h.draftBindingGroups(ctx, lister, snapshot.Key, groups); err != nil {
		return err
	}
	// Partitions can be shared. A scoped writer must be authorized for every
	// group consuming the inventory, and an unknown scope cannot be granted.
	if len(groups) == 0 || !grant.allowsGroups(groups) {
		return errReleaseGroupForbidden
	}
	return nil
}

func activeBindingGroups(ctx context.Context, lister store.Lister, key BindingKey, groups map[string]bool) error {
	records, err := lister.List(ctx, store.ListFilter{Namespace: "_system", Kind: "release_group_state"})
	if err != nil {
		return err
	}
	for _, record := range records {
		// An accepted candidate or a retained plan can constrain the scope.
		// A failed submission cannot leave an authorization association.
		var state struct {
			DesiredReleaseID string                           `json:"desiredReleaseId"`
			WarmingReleaseID string                           `json:"warmingReleaseId"`
			Releases         map[string]release.ReleaseRecord `json:"releases"`
			PlanReferences   map[string]map[string]bool       `json:"planReferences"`
		}
		if err := json.Unmarshal(record.Payload, &state); err != nil {
			return fmt.Errorf("decode discovery release group %q: %w", record.Key.Name, err)
		}
		for _, id := range []string{state.DesiredReleaseID, state.WarmingReleaseID} {
			if id != "" && len(state.Releases[id].Plan) == 0 {
				return fmt.Errorf("discovery cannot determine binding scope for release %q", id)
			}
		}
		for id, rel := range state.Releases {
			if id != state.DesiredReleaseID && id != state.WarmingReleaseID && len(state.PlanReferences[rel.CandidateRevision]) == 0 {
				continue
			}
			var plan planv1.Plan
			if err := json.Unmarshal(rel.Plan, &plan); err != nil {
				return fmt.Errorf("decode discovery release %q: %w", id, err)
			}
			if plan.ReleaseGroup != "" && plan.ReleaseGroup != record.Key.Name {
				return fmt.Errorf("discovery release %q does not match stored release group %q", id, record.Key.Name)
			}
			for _, pool := range plan.Pools {
				if pool.UID == key.PoolUID && pool.DiscoveryBindingID == key.BindingID && pool.PoolNamespace() == key.Namespace {
					groups[record.Key.Name] = true
					break
				}
			}
		}
	}
	return nil
}

func (h *AdminHandlers) draftBindingGroups(ctx context.Context, lister store.Lister, key BindingKey, groups map[string]bool) error {
	pools, err := lister.List(ctx, store.ListFilter{Namespace: key.Namespace, Kind: "BackendPool"})
	if err != nil {
		return err
	}
	matchingPools := make(map[string]bool)
	for _, object := range pools {
		var pool adminv1.BackendPool
		if err := json.Unmarshal(object.Payload, &pool); err != nil {
			return fmt.Errorf("decode discovery draft pool %q: %w", object.Key.Name, err)
		}
		if pool.Meta.UID == key.PoolUID && pool.Spec.Discovery != nil && pool.Spec.Discovery.EffectiveBindingID(key.PoolUID) == key.BindingID {
			matchingPools[object.Key.Name] = true
			matchingPools[key.Namespace+"/"+object.Key.Name] = true
		}
	}
	if len(matchingPools) == 0 {
		return nil
	}
	routes, err := lister.List(ctx, store.ListFilter{Namespace: key.Namespace, Kind: "ModelRoute"})
	if err != nil {
		return err
	}
	for _, object := range routes {
		var route adminv1.ModelRoute
		if err := json.Unmarshal(object.Payload, &route); err != nil {
			return fmt.Errorf("decode discovery draft route %q: %w", object.Key.Name, err)
		}
		for _, target := range route.Spec.Targets {
			if !matchingPools[target.Pool] {
				continue
			}
			entryObject, err := h.Store.Snapshot(ctx, store.Key{Namespace: key.Namespace, Kind: "Entry", Name: route.EntryID})
			if errors.Is(err, store.ErrNotFound) {
				break // The draft route does not yet have a resolvable Entry.
			}
			if err != nil {
				return err
			}
			var entry adminv1.Entry
			if err := json.Unmarshal(entryObject.Payload, &entry); err != nil {
				return fmt.Errorf("decode discovery draft entry %q: %w", route.EntryID, err)
			}
			group := entry.Spec.ReleaseGroup
			if group == "" {
				group = adminv1.DefaultReleaseGroup
			}
			groups[group] = true
			break
		}
	}
	return nil
}
