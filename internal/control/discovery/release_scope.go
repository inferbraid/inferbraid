package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// FenceReleaseBindings invalidates scoped authorization checks that started
// before this release was accepted. Call it in the candidate's transaction;
// it deliberately stores no release group association.
func FenceReleaseBindings(ctx context.Context, tx store.Txn, plan planv1.Plan) error {
	var keys []BindingKey
	for _, pool := range plan.Pools {
		if pool.DiscoveryBindingID != "" && pool.UID != "" {
			keys = append(keys, BindingKey{Namespace: pool.PoolNamespace(), PoolUID: pool.UID, BindingID: pool.DiscoveryBindingID})
		}
	}
	slices.SortFunc(keys, func(left, right BindingKey) int {
		return slices.Compare([]string{left.Namespace, left.PoolUID, left.BindingID}, []string{right.Namespace, right.PoolUID, right.BindingID})
	})
	for _, key := range slices.Compact(keys) {
		object, err := tx.Get(ctx, stateKey(key))
		if err != nil {
			return err
		}
		state, err := decodeState(key, object.Payload)
		if err != nil {
			return err
		}
		if state.Retired {
			return ErrRetired
		}
		state.ScopeRevision++
		state.StateRevision++
		raw, err := json.Marshal(state)
		if err != nil {
			return fmt.Errorf("discovery: encode binding scope fence: %w", err)
		}
		if err := tx.Put(ctx, store.Object{
			Key: object.Key, Revision: strconv.FormatUint(state.StateRevision, 10), Payload: raw,
		}, object.Revision); err != nil {
			return err
		}
	}
	return nil
}
