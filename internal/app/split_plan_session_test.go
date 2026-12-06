package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	storeapi "github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestSplitExchangeRechecksSessionBeforeDeliveringPlan(t *testing.T) {
	t.Parallel()

	const group, instance = "split-plan-session", "dp"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	coordinator := release.NewCoordinator(group, st, nil)
	cp := func() *controlPlaneRuntime {
		return &controlPlaneRuntime{
			store: st, group: group, bindings: credentials.NewMemoryBindings(),
			withdrawals: newWithdrawalService(st, coordinator), sessions: make(map[string]*remoteSession),
		}
	}
	request := func(data controlExchangeRequest) *http.Request {
		t.Helper()
		wire, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, controlExchangePath, bytes.NewReader(wire))
		r.Header.Set("X-InferBraid-Service-ID", instance)
		r.Header.Set("X-InferBraid-Release-Group", group)
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Raw: []byte("authenticated test peer")}}}
		return r
	}
	hello := func(runtime *controlPlaneRuntime, capabilities ...string) controlExchangeResponse {
		t.Helper()
		w := httptest.NewRecorder()
		runtime.handleExchange(w, request(controlExchangeRequest{Messages: []syncv1.ControlMessage{{Hello: &syncv1.Hello{
			InstanceID: instance, SyncVersions: []string{"sync/v1"}, Capabilities: capabilities,
		}}}}))
		var response controlExchangeResponse
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK ||
			len(response.Messages) != 1 || response.Messages[0].HelloAck == nil || len(response.PlanShards) != 0 {
			t.Fatalf("unexpected hello response: HTTP %d: %s (%v)", w.Code, w.Body, err)
		}
		return response
	}
	primary, replacement := cp(), cp()
	active := hello(primary, "feature@1")
	plan, err := (planv1.Plan{ReleaseGroup: group, Revision: "candidate",
		RequiredCapabilities: []planv1.CapabilityRequirement{{Name: "feature", Version: "1"}},
	}).WithDigest()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID: "candidate", CandidateRevision: plan.Revision, PlanDigest: plan.Digest,
		Plan: payload, WarmDeadline: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	fence := &planSessionBarrierStore{Store: st, loaded: make(chan struct{}), resume: make(chan struct{})}
	primary.store = fence
	oldRequest := request(controlExchangeRequest{ConnectionID: active.ConnectionID})
	oldResponse := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		primary.handleExchange(oldResponse, oldRequest)
	}()
	select {
	case <-fence.loaded:
	case <-ctx.Done():
		t.Fatal("old session did not read the initial release state")
	}
	hello(replacement) // No feature@1, so it cannot receive the plan.
	close(fence.resume)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("old exchange did not return")
	}
	if oldResponse.Code != http.StatusConflict {
		t.Fatalf("replaced session received a plan response: HTTP %d: %s", oldResponse.Code, oldResponse.Body)
	}
}

type planSessionBarrierStore struct {
	storeapi.Store
	loaded, resume chan struct{}
	once           sync.Once
}

func (s *planSessionBarrierStore) Snapshot(ctx context.Context, key storeapi.Key) (storeapi.Object, error) {
	obj, err := s.Store.Snapshot(ctx, key)
	s.once.Do(func() {
		close(s.loaded)
		select {
		case <-s.resume:
		case <-ctx.Done():
		}
	})
	return obj, err
}
