package telemetry

import (
	"context"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// BatchSink persists observer terminal events through a telemetry Store.
type BatchSink struct {
	Store Store
}

func (s BatchSink) WriteBatch(ctx context.Context, events []plugin.Event) error {
	if s.Store == nil {
		return nil
	}
	return s.Store.InsertBatch(ctx, RowsFromEvents(events))
}
