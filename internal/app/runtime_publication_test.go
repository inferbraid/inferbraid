package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	ctrlsync "github.com/inferbraid/inferbraid/internal/control/sync"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestRuntimePublicationPinsCredentialsAndLeaseOwnerThroughStream(t *testing.T) {
	testPublicationStream(t, false)
}

func TestCancelledStreamFinishesPinnedLease(t *testing.T) {
	testPublicationStream(t, true)
}

func publicationGateway(t *testing.T, old, newVersion *publicationLease) (*mergedRuntime, *httptest.Server, func(string, string, string)) {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "publication.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	key, err := credentials.NewEphemeralKeyProvider()
	if err != nil {
		t.Fatal(err)
	}
	credentialStore := credentials.NewStore(st, key)
	bindings := credentials.NewMemoryBindings()
	revocationAuthority := revocations.NewAuthority(st)
	delivery := credentials.NewDeliveryService(credentialStore, bindings, revocationAuthority)
	hub := ctrlsync.NewHub(st, []string{"sync/v1"})
	hub.SetRevocations(revocationAuthority)
	reg := registry.New()
	reg.MustRegister(publicationLeaseFactory{versions: map[string]*publicationLease{`"old"`: old, `"new"`: newVersion}})
	client := transport.NewHTTPClientWithOptions(transport.Options{AllowLoopback: true, RequestTimeout: 4 * time.Second})
	rt, err := newMergedRuntime(t.Context(), "publication", hub,
		pluginruntime.NewHost(reg), pipeline.New(), bindings, delivery, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.close(context.Background()) })
	input := httpserver.NewWithOptions(nil, httpserver.Options{Pin: rt.dp.PinHTTP, PlanRequired: true, Client: client})
	gateway := httptest.NewServer(mergedDataHandler(input.Handler(), rt, false))
	t.Cleanup(gateway.Close)
	credential := func(name string) string {
		t.Helper()
		out, err := credentialStore.PutCredential(t.Context(), "test", name, "", adminv1.CredentialWrite{
			Material: []byte("Bearer local-fake-" + name),
			Metadata: map[string]string{"scope": string(credentials.ScopeUpstreamOutbound)},
		})
		if err != nil {
			t.Fatal(err)
		}
		return out.Versions[0].Version
	}
	publish := func(revision, base string, target string) {
		t.Helper()
		credVersion := credential(revision)
		plan := planv1.Plan{
			SchemaVersion: planv1.SchemaVersion, ReleaseGroup: "publication", Revision: revision,
			EntryMatches: []planv1.EntryMatch{{
				EntryID: "entry", Listener: "data", Host: "*", PathPrefix: "/", AuthMode: "trusted",
			}},
			AuthorizedRoutes: []planv1.AuthorizedRoute{{
				EntryID: "entry", RouteKey: "test", OperationID: "openai.chat",
				PoolTargets: []planv1.PoolTarget{{PoolID: "pool", Weight: 100}},
			}},
			Pools: []planv1.BackendPool{{
				Capabilities: map[string]string{"streaming": "true"}, ID: "pool", UID: "pool", Kind: "local", CredentialVersionID: credentials.VersionID("test", revision, credVersion),
				StaticEndpoints: []planv1.StaticEndpoint{{ID: "endpoint", Generation: revision, Address: target, Selectable: true}},
			}},
			Stages: []planv1.Stage{{
				MountID: "admit", Scope: "entry/entry", Category: string(plugin.CategoryL1), Stage: plugin.StageRequestAdmit,
				PluginName: "publication-lease", PluginVersion: "builtin", Carrier: "builtin",
				Config: []byte(fmt.Sprintf("%q", revision)),
			}},
			CredentialVersions: []planv1.PinnedCredentialVersion{{Namespace: "test", Name: revision, Version: credVersion}},
		}
		plan.Digest, err = plan.ComputeDigest()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rt.submitter.Submit(t.Context(), adminv1.ReleaseRequest{RequestID: revision, BaseRevision: base}, plan); err != nil {
			t.Fatal(err)
		}
		if err := rt.syncTick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return rt, gateway, publish
}

func testPublicationStream(t *testing.T, cancelStream bool) {
	t.Helper()
	finishGate := make(chan struct{})
	old := &publicationLease{tag: "old", renew: make(chan struct{}, 10), finish: make(chan string, 1), finishGate: finishGate}
	newVersion := &publicationLease{tag: "new", renew: make(chan struct{}, 10), finish: make(chan string, 1)}
	rt, gateway, publish := publicationGateway(t, old, newVersion)
	received := make(chan string, 4)
	endStream := make(chan struct{})
	stopped := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		received <- auth
		if auth != "Bearer local-fake-old" {
			_, _ = io.WriteString(w, `{"model":"new"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"old\":true}\n\n")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-endStream:
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		case <-r.Context().Done():
			close(stopped)
		}
	}))
	defer upstream.Close()
	// Release the upstream before closing the test listeners on any failure.
	defer func() {
		select {
		case <-endStream:
		default:
			close(endStream)
		}
		select {
		case <-finishGate:
		default:
			close(finishGate)
		}
	}()

	send := func(id string, streaming bool) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, gateway.URL+"/v1/chat/completions",
			strings.NewReader(fmt.Sprintf(`{"model":"test","stream":%t}`, streaming)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Request-ID", id)
		req.Header.Set("Authorization", "Bearer caller-only")
		response, err := gateway.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			t.Fatalf("status = %d: %s", response.StatusCode, body)
		}
		return response
	}
	publish("old", "", upstream.URL)
	stream := send("first", true)
	defer stream.Body.Close()
	if got := <-received; got != "Bearer local-fake-old" {
		t.Fatalf("old outbound authorization = %q", got)
	}

	publish("new", "old", upstream.URL)
	if old.closed.Load() != 0 || rt.coordinator.PlanDrained("old") {
		t.Fatal("old resources were reclaimed while SSE and its lease were live")
	}
	response := send("second", false)
	response.Body.Close()
	if got := <-received; got != "Bearer local-fake-new" {
		t.Fatalf("new outbound authorization = %q", got)
	}
	for len(old.renew) != 0 {
		<-old.renew
	}
	select {
	case <-old.renew:
	case <-time.After(2 * time.Second):
		t.Error("stream did not renew its old lease after publication")
	}

	member := rt.coordinator.Snapshot().Members[mergedInstanceID]
	_, err := rt.withdrawals.Create(t.Context(), withdrawal.CreateRequest{
		ID: "stream-drain", ReleaseGroup: "publication", InstanceID: mergedInstanceID,
		AdmissionGeneration: member.AdmissionGeneration, SessionGeneration: member.SessionGeneration,
		IngressCoverage: []string{"trusted-test-ingress"}, CoverageVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.withdrawals.ConfirmIngress(t.Context(), "stream-drain", withdrawal.IngressConfirmation{
		Evidence: withdrawal.EvidenceHandoff,
	}); err != nil {
		t.Fatal(err)
	}
	tick := func() withdrawal.Operation {
		t.Helper()
		if err := rt.syncTick(t.Context()); err != nil {
			t.Fatal(err)
		}
		op, err := rt.withdrawals.Get(t.Context(), "stream-drain")
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
	if op := tick(); !op.DataPlaneDraining || op.InstanceDrained {
		t.Fatalf("stream did not hold instance drain open: %+v", op)
	}
	if cancelStream {
		stream.Body.Close()
		select {
		case <-stopped:
		case <-time.After(2 * time.Second):
			t.Fatal("upstream did not stop on cancellation")
		}
	} else {
		close(endStream)
	}
	select {
	case id := <-old.finish:
		if id != "old" {
			t.Fatalf("old finish lease ID = %q", id)
		}
	case <-time.After(time.Second):
		t.Fatal("old plugin did not finish its lease")
	}
	if op := tick(); op.InstanceDrained || old.closed.Load() != 0 {
		t.Fatalf("blocked lease finish did not hold drain and old plugin open: %+v", op)
	}
	close(finishGate)
	if !cancelStream {
		body, err := io.ReadAll(stream.Body)
		if err != nil || !strings.Contains(string(body), "[DONE]") {
			t.Fatalf("old SSE = %s, error = %v", body, err)
		}
	} else {
		deadline := time.Now().Add(time.Second)
		for !rt.coordinator.PlanDrained("old") && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if op := tick(); !op.InstanceDrained {
		t.Fatalf("drain did not complete after lease finish: %+v", op)
	}
	if old.closed.Load() != 1 || !rt.coordinator.PlanDrained("old") {
		t.Fatal("old runtime was not reclaimed once the request finished")
	}
	if len(received) != 0 {
		t.Fatal("gateway unexpectedly replayed an inference request")
	}
}

type publicationLeaseFactory struct{ versions map[string]*publicationLease }

func (publicationLeaseFactory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name: "publication-lease", Version: "builtin", Category: plugin.CategoryL1,
		Runtime: plugin.RuntimeBuiltin, Stages: []string{plugin.StageRequestAdmit},
	}
}

func (f publicationLeaseFactory) Create(_ context.Context, config []byte) (plugin.Instance, error) {
	result := f.versions[string(config)]
	if result == nil {
		return nil, fmt.Errorf("unknown test lease config %s", config)
	}
	return result, nil
}

type publicationLease struct {
	observe func(plugin.FinishReason)

	tag        string
	closed     atomic.Int32
	renew      chan struct{}
	finish     chan string
	finishGate <-chan struct{}
}

func (p *publicationLease) Close(context.Context) error { p.closed.Add(1); return nil }
func (p *publicationLease) RequestAdmit(_ context.Context, in plugin.RequestAdmitInput) (plugin.AdmitResult, error) {
	id := p.tag
	if p.observe != nil {
		id = in.IdempotencyKey
	}
	return plugin.AdmitResult{Lease: &plugin.Lease{
		ID: id, Scope: plugin.LeaseScopeRequest, ExpiresAt: time.Now().Add(1500 * time.Millisecond),
		IdempotencyKey: in.IdempotencyKey,
	}}, nil
}
func (p *publicationLease) RenewLease(_ context.Context, lease plugin.Lease, _ string) (plugin.Lease, error) {
	if p.observe == nil && lease.ID != p.tag {
		return plugin.Lease{}, fmt.Errorf("wrong lease owner: %s", p.tag)
	}
	select {
	case p.renew <- struct{}{}:
	default:
	}
	lease.ExpiresAt = time.Now().Add(1500 * time.Millisecond)
	return lease, nil
}
func (*publicationLease) ReleaseLease(context.Context, plugin.Lease, string) error { return nil }
func (p *publicationLease) OnFinish(ctx context.Context, lease plugin.Lease, reason plugin.FinishReason) error {
	if p.observe != nil {
		p.observe(reason)
		return nil
	}
	p.finish <- lease.ID
	if p.finishGate != nil {
		select {
		case <-p.finishGate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
