package app

import (
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	dpdiscovery "github.com/inferbraid/inferbraid/internal/dataplane/discovery"
)

func TestSplitExchangeIgnoresStaleEndpointPushAndContinues(t *testing.T) {
	t.Parallel()

	const group, generation = "test", "current"
	bridge := dpdiscovery.NewBridge(nil, time.Minute, time.Second)
	bridge.BeginSession(generation)
	dp := &splitDataPlane{
		options: ServeOptions{ReleaseGroup: group}, discoveryBridge: bridge,
		partitionMarks: make(map[string]string),
	}
	first := syncv1.StreamScope{Kind: syncv1.StreamEndpoints, ReleaseGroup: group, PoolUID: "first", BindingID: "one"}
	second := syncv1.StreamScope{Kind: syncv1.StreamEndpoints, ReleaseGroup: group, PoolUID: "second", BindingID: "two"}
	push := func(scope syncv1.StreamScope, version, payload string) syncv1.ControlMessage {
		return syncv1.ControlMessage{Snapshot: &syncv1.Snapshot{
			Scope: scope, Baseline: "base", Version: version, Payload: []byte(payload),
			Digest: dpdiscovery.Digest([]byte(payload)), SessionGeneration: generation,
		}}
	}
	const current = `{"endpoints":[]}`
	if _, err := dp.process(t.Context(), []syncv1.ControlMessage{push(first, "2", current)}); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.process(t.Context(), []syncv1.ControlMessage{
		push(first, "1", `{"endpoints":[{"id":"stale"}]}`),
		push(first, "2", `{"endpoints":[{"id":"conflict"}]}`),
		push(second, "4", current),
	}); err != nil {
		t.Fatalf("stale partition push interrupted the control exchange: %v", err)
	}
	if partition, _ := bridge.View.Partition(first); partition.Version != "2" || string(partition.Payload) != current {
		t.Fatalf("stale push replaced the accepted endpoint partition: %+v", partition)
	}
	for path, want := range map[string]string{"endpoints/test/first/one": "2", "endpoints/test/second/two": "4"} {
		if got := dp.partitionMarks[path]; got != want {
			t.Errorf("partition mark %s = %q, want %q", path, got, want)
		}
	}
}
