// Package ownership defines the durable writer identity shared by Admin and release.
package ownership

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/inferbraid/inferbraid/sdk/go/store"
)

type Fence struct {
	Namespace, Writer string
	Generation        uint64
	Frozen            bool
}

func RegistryKey() store.Key {
	return store.Key{Namespace: "_system", Kind: "admin_ownership", Name: "v1"}
}

// Check runs while the coordinator holds the authoritative group lock.
// Legacy callers without a proof are valid only on unmanaged groups.
func Check(ctx context.Context, tx store.Txn, group string, generation uint64) error {
	if tx == nil {
		if generation == 0 {
			return nil
		}
		return store.ErrConflict
	}
	obj, err := tx.Get(ctx, RegistryKey())
	if errors.Is(err, store.ErrNotFound) && generation == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	var registry struct {
		Groups map[string]*Fence
		Legacy map[string]bool
	}
	if json.Unmarshal(obj.Payload, &registry) != nil || registry.Groups == nil || registry.Legacy == nil || len(registry.Legacy) > 0 {
		return store.ErrConflict
	}
	fence, managed := registry.Groups[group]
	if !managed && generation == 0 {
		return nil
	}
	if fence == nil || fence.Frozen || generation == 0 || fence.Generation != generation {
		return store.ErrConflict
	}
	return nil
}
