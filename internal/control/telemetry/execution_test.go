package telemetry

import (
	"testing"
	"time"

	api "github.com/inferbraid/inferbraid/api/admin/v1"
)

func TestA3RingBound(t *testing.T) {
	s := &ExecutionStore{}
	f := api.ExecutionFact{Namespace: "a", ReleaseGroup: "g", RequestID: "id", Observed: time.Now().Add(-11 * time.Minute).UnixMilli()}
	s.Append(f)
	if p := s.Executions("a", "g", "id", ""); len(p.Items) != 0 || p.Watermark != nil || p.Dropped != nil {
		t.Fatal(p)
	}
	f.Observed = time.Now().UnixMilli()
	for range 4097 {
		s.Append(f)
	}
	if p := s.Executions("a", "g", "id", ""); len(p.Items) != 256 || !p.Truncated || p.Watermark == nil {
		t.Fatal(len(p.Items))
	}
	f.Namespace = "b"
	for range 4096 {
		s.Append(f)
	}
	if p := s.Executions("a", "g", "id", ""); len(p.Items) != 0 || p.Reason != "no_evidence" {
		t.Fatal(len(p.Items))
	}
}
