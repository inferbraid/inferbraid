package openaireponses_test

import (
	"context"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaireponses"
)

func TestResponsesStateHooks(t *testing.T) {
	t.Parallel()
	inst, err := openaireponses.Factory{}.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	type stateAPI interface {
		WithStateStore(protocol.StateStore)
		ValidateInputState(context.Context, []byte, protocol.AuthScope) protocol.StateDecision
		PrepareOutputDelivery(context.Context, string, string, string, protocol.AuthScope, time.Time) protocol.StateDecision
	}
	adapter := inst.(stateAPI)
	unwired := adapter.PrepareOutputDelivery(t.Context(), "resp_unwired", "pool-a", "g1", protocol.AuthScope{
		Namespace: "default", Domain: "responses",
	}, time.Now().Add(time.Hour))
	if unwired.OK || unwired.Deliver || unwired.UpstreamIntent || unwired.Reason != "state_store_unavailable" {
		t.Fatalf("unwired adapter must not register state: %+v", unwired)
	}
	store := protocol.NewMemoryStateStore()
	adapter.WithStateStore(store)

	decision := adapter.ValidateInputState(context.Background(), []byte(`{"model":"m","previous_response_id":"missing"}`), protocol.AuthScope{
		Namespace: "default", Domain: "responses",
	})
	if decision.UpstreamIntent || decision.OK {
		t.Fatalf("missing ref must block upstream: %+v", decision)
	}

	store.Put(protocol.StateRef{
		OpaqueID: "resp_ok", Domain: "responses", OwnerID: "pool-a", Generation: "g1",
		ExpiresAt: time.Now().Add(time.Hour),
		AuthScope: protocol.AuthScope{Namespace: "default", SubjectID: "u1"},
	})
	decision = adapter.ValidateInputState(context.Background(), []byte(`{"model":"m","previous_response_id":"resp_ok"}`), protocol.AuthScope{
		Namespace: "default", Domain: "responses", SubjectID: "u1",
	})
	if !decision.OK || !decision.UpstreamIntent {
		t.Fatalf("valid ref rejected: %+v", decision)
	}

	adapter.WithStateStore(protocol.NewMemoryStateStore().WithRegisterFailure())
	reg := adapter.PrepareOutputDelivery(context.Background(), "resp_new", "pool-a", "g2", protocol.AuthScope{
		Namespace: "default", Domain: "responses",
	}, time.Now().Add(time.Hour))
	if reg.Deliver || reg.UpstreamIntent {
		t.Fatalf("register failure must block delivery: %+v", reg)
	}
}
