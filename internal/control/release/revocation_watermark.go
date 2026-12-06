package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// AdvanceRevocationWatermarkTx advances the group watermark inside a caller-
// supplied transaction. It is the production hook for revocations.Authority so
// revocation facts and release commit gates share one atomic boundary. It must
// not open a nested Store transaction.
func (c *Coordinator) AdvanceRevocationWatermarkTx(
	ctx context.Context,
	tx store.Txn,
	group string,
	watermark uint64,
) error {
	if group != c.ReleaseGroup {
		return fmt.Errorf("release: revocation watermark group mismatch")
	}
	if tx == nil {
		return store.ErrNotSupported
	}
	if c.loadErr != nil {
		return c.loadErr
	}
	key := groupStateKey(group)
	object, err := tx.Get(ctx, key)
	expected := ""
	state := newGroupState(group)
	switch {
	case err == nil:
		expected = object.Revision
		state, err = decodeGroupState(group, object.Payload)
		if err != nil {
			return err
		}
	case errors.Is(err, store.ErrNotFound):
	default:
		return err
	}
	if watermark < state.RevocationWatermark {
		return store.ErrConflict
	}
	state.RevocationWatermark = watermark
	state.StateRevision++
	payload, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("release: encode revocation watermark state: %w", err)
	}
	return tx.Put(ctx, store.Object{
		Key:      key,
		Revision: strconv.FormatUint(state.StateRevision, 10),
		Payload:  payload,
	}, expected)
}

// ObserveRevocationWatermark refreshes cached release state after the shared
// transaction commits. It never lowers an already observed watermark.
func (c *Coordinator) ObserveRevocationWatermark(
	_ context.Context,
	group string,
	watermark uint64,
) error {
	if group != c.ReleaseGroup {
		return fmt.Errorf("release: revocation watermark group mismatch")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if watermark < c.state.RevocationWatermark {
		return store.ErrConflict
	}
	c.state.RevocationWatermark = watermark
	return nil
}
