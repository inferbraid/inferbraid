package sync_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	planholder "github.com/inferbraid/inferbraid/internal/dataplane/plan"
	dpsync "github.com/inferbraid/inferbraid/internal/dataplane/sync"
)

func TestPrepareValidatesDigestAndWarmsWithoutCuttingTraffic(t *testing.T) {
	t.Parallel()
	var holder planholder.Holder
	old := validPlan(t, "r1", "binding-1", "plugin-v1")
	holder.Store(old)

	var (
		mu    sync.Mutex
		calls []string
	)
	record := func(name string) dpsync.WarmupHook {
		return func(_ context.Context, _ planv1.Plan) error {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, name)
			return nil
		}
	}
	client := newClient(t, &holder, dpsync.WarmupHooks{
		Adapters:      record("adapters"),
		Plugins:       record("plugins"),
		Credentials:   record("credentials"),
		RequiredViews: record("views"),
	})
	session := establishSession(t, client)
	candidate := validPlan(t, "r2", "binding-2", "plugin-v2")
	prepare := prepareFor(candidate, "release-2")

	reply := session.Prepare(context.Background(), prepare, candidate)
	if reply.Prepared == nil {
		t.Fatalf("prepare reply = %+v, want Prepared", reply)
	}
	current, ok := client.CurrentPlan()
	if !ok || current.Revision != "r1" {
		t.Fatalf("prepare cut traffic: current = %+v ok=%v", current, ok)
	}
	mu.Lock()
	if strings.Join(calls, ",") != "adapters,plugins,credentials,views" {
		t.Fatalf("warmup calls = %v", calls)
	}
	mu.Unlock()

	bad := candidate
	bad.Digest = "sha256:bad"
	badPrepare := prepareFor(bad, "release-bad")
	reply = session.Prepare(context.Background(), badPrepare, bad)
	if reply.Nack == nil || reply.Nack.Reason != "plan_digest_mismatch" {
		t.Fatalf("invalid digest reply = %+v", reply)
	}
}

func TestNewInstanceRequiresMatchingAdmissionBeforePinning(t *testing.T) {
	t.Parallel()
	client := newClient(t, nil, dpsync.WarmupHooks{})
	session := establishSession(t, client)
	candidate := validPlan(t, "r1", "binding-1", "plugin-v1")
	prepare := prepareFor(candidate, "release-1")
	if reply := session.Prepare(context.Background(), prepare, candidate); reply.Prepared == nil {
		t.Fatalf("prepare reply = %+v", reply)
	}

	output := session.Activate(syncv1.Activate{
		ReleaseID:         "release-1",
		ReleaseGroup:      "group-1",
		Revision:          candidate.Revision,
		PlanDigest:        candidate.Digest,
		SessionGeneration: "session-1",
	})
	if !containsApplied(output, "r1") || !containsAdmissionRequest(output, "r1") {
		t.Fatalf("activate output = %+v", output)
	}
	if client.IsAdmitted() {
		t.Fatal("new instance admitted before grant")
	}
	if _, err := client.PinForRequest(); !errors.Is(err, dpsync.ErrNotAdmitted) {
		t.Fatalf("pin error = %v, want ErrNotAdmitted", err)
	}

	err := session.GrantAdmission(syncv1.AdmissionGranted{
		AdmissionGeneration: "admission-1",
		Revision:            "r1",
		PlanDigest:          candidate.Digest,
		SessionGeneration:   "stale-session",
	})
	if !errors.Is(err, dpsync.ErrStaleSession) {
		t.Fatalf("stale grant error = %v", err)
	}
	if client.IsAdmitted() {
		t.Fatal("stale grant opened ingress")
	}

	err = session.GrantAdmission(syncv1.AdmissionGranted{
		AdmissionGeneration: "admission-1",
		Revision:            "r1",
		PlanDigest:          candidate.Digest,
		SessionGeneration:   "session-1",
	})
	if err != nil {
		t.Fatalf("grant admission: %v", err)
	}
	pin, err := client.PinForRequest()
	if err != nil {
		t.Fatalf("pin admitted request: %v", err)
	}
	if got := pin.Plan(); got.Revision != "r1" {
		t.Fatalf("pinned revision = %q", got.Revision)
	}
	pin.Release()
}

func TestSwitchPinsOldRequestAndReportsDrainedAfterLastReference(t *testing.T) {
	t.Parallel()
	client := newClient(t, nil, dpsync.WarmupHooks{})
	session := establishSession(t, client)
	first := validPlan(t, "r1", "binding-1", "plugin-v1")
	prepareAndActivate(t, session, first, "release-1")
	if err := session.GrantAdmission(syncv1.AdmissionGranted{
		AdmissionGeneration: "admission-1",
		Revision:            first.Revision,
		PlanDigest:          first.Digest,
		SessionGeneration:   "session-1",
	}); err != nil {
		t.Fatalf("grant admission: %v", err)
	}
	oldRequest, err := client.PinForRequest()
	if err != nil {
		t.Fatalf("pin old request: %v", err)
	}

	second := validPlan(t, "r2", "binding-2", "plugin-v2")
	secondPrepare := prepareFor(second, "release-2")
	secondPrepare.AdmissionGeneration = "admission-1"
	if reply := session.Prepare(context.Background(), secondPrepare, second); reply.Prepared == nil {
		t.Fatalf("prepare second reply = %+v", reply)
	}
	if output := session.Activate(syncv1.Activate{
		ReleaseID:         "release-2",
		ReleaseGroup:      second.ReleaseGroup,
		Revision:          second.Revision,
		PlanDigest:        second.Digest,
		SessionGeneration: "session-1",
	}); !containsApplied(output, second.Revision) {
		t.Fatalf("activate second output = %+v", output)
	}
	if !client.IsAdmitted() {
		t.Fatal("already-live instance closed ingress during plan switch")
	}
	newRequest, err := client.PinForRequest()
	if err != nil {
		t.Fatalf("pin new request: %v", err)
	}
	if got := oldRequest.Plan(); got.Revision != "r1" {
		t.Fatalf("old request revision = %q", got.Revision)
	}
	if got := newRequest.Plan(); got.Revision != "r2" {
		t.Fatalf("new request revision = %q", got.Revision)
	}
	if reports := client.DrainReports(); len(reports) != 0 {
		t.Fatalf("reported drained with live old request: %+v", reports)
	}

	oldRequest.Release()
	reports := client.DrainReports()
	if len(reports) != 1 || reports[0].Drained == nil || reports[0].Drained.Revision != "r1" {
		t.Fatalf("drain reports = %+v, want old plan Drained", reports)
	}
	if reports[0].InstanceDrained != nil {
		t.Fatalf("plan reclaim reported instance drain: %+v", reports)
	}
	newRequest.Release()
}

func TestLateOldActivateAndOldSessionAreIgnored(t *testing.T) {
	t.Parallel()
	client := newClient(t, nil, dpsync.WarmupHooks{})
	firstSession := establishSession(t, client)
	first := validPlan(t, "r1", "binding-1", "plugin-v1")
	firstActivate := prepareAndActivate(t, firstSession, first, "release-1")

	second := validPlan(t, "r2", "binding-2", "plugin-v2")
	prepareAndActivate(t, firstSession, second, "release-2")
	output := firstSession.Activate(firstActivate)
	if len(output) != 1 || output[0].Nack == nil {
		t.Fatalf("late activate output = %+v, want Nack", output)
	}
	current, _ := client.CurrentPlan()
	if current.Revision != "r2" {
		t.Fatalf("late activate regressed current to %q", current.Revision)
	}

	secondSession := client.BeginSession()
	if err := secondSession.AcceptHello(syncv1.HelloAck{
		ReleaseGroup:        "group-1",
		SelectedSyncVersion: "sync/v1",
		SessionGeneration:   "session-2",
	}); err != nil {
		t.Fatalf("accept second hello: %v", err)
	}
	reply := firstSession.Prepare(context.Background(), prepareFor(first, "release-old"), first)
	if reply.Nack == nil || reply.Nack.Reason != "stale_session" {
		t.Fatalf("old session prepare reply = %+v", reply)
	}
	current, _ = client.CurrentPlan()
	if current.Revision != "r2" {
		t.Fatalf("session switch cleared current plan: %+v", current)
	}
}

func TestInstanceDrainIsSeparateFromPlanDrained(t *testing.T) {
	t.Parallel()
	client := newClient(t, nil, dpsync.WarmupHooks{})
	session := establishSession(t, client)
	current := validPlan(t, "r1", "binding-1", "plugin-v1")
	prepareAndActivate(t, session, current, "release-1")
	if err := session.GrantAdmission(syncv1.AdmissionGranted{
		AdmissionGeneration: "admission-1",
		Revision:            current.Revision,
		PlanDigest:          current.Digest,
		SessionGeneration:   "session-1",
	}); err != nil {
		t.Fatalf("grant admission: %v", err)
	}
	request, err := client.PinForRequest()
	if err != nil {
		t.Fatalf("pin request: %v", err)
	}

	output := session.Drain(syncv1.Drain{
		WithdrawalID:        "withdrawal-1",
		InstanceID:          "instance-1",
		AdmissionGeneration: "admission-1",
		SessionGeneration:   "session-1",
	})
	if len(output) != 1 || output[0].Draining == nil {
		t.Fatalf("drain output = %+v, want only Draining while request is live", output)
	}
	if client.IsAdmitted() {
		t.Fatal("draining instance still admitted new requests")
	}
	if _, err := client.PinForRequest(); !errors.Is(err, dpsync.ErrNotAdmitted) {
		t.Fatalf("new request while draining error = %v", err)
	}

	request.Release()
	reports := client.DrainReports()
	if len(reports) != 1 || reports[0].InstanceDrained == nil {
		t.Fatalf("drain reports = %+v, want InstanceDrained", reports)
	}
	if reports[0].Drained != nil {
		t.Fatalf("instance drain reported plan Drained: %+v", reports)
	}
}

func TestWarmupFailureNacksAndKeepsCurrentPlan(t *testing.T) {
	t.Parallel()
	var holder planholder.Holder
	first := validPlan(t, "r1", "binding-1", "plugin-v1")
	holder.Store(first)
	client := newClient(t, &holder, dpsync.WarmupHooks{
		Plugins: func(context.Context, planv1.Plan) error {
			return errors.New("plugin unavailable")
		},
	})
	session := establishSession(t, client)
	second := validPlan(t, "r2", "binding-2", "plugin-v2")
	reply := session.Prepare(context.Background(), prepareFor(second, "release-2"), second)
	if reply.Nack == nil || !strings.Contains(reply.Nack.Reason, "plugin unavailable") {
		t.Fatalf("warmup failure reply = %+v", reply)
	}
	current, _ := client.CurrentPlan()
	if current.Revision != "r1" {
		t.Fatalf("warmup failure changed current plan: %+v", current)
	}
}

func TestHelloAdvertisesNegotiationInputs(t *testing.T) {
	t.Parallel()
	client := newClient(t, nil, dpsync.WarmupHooks{})
	session := client.BeginSession()
	hello := session.Hello()
	if hello.InstanceID != "instance-1" ||
		strings.Join(hello.SyncVersions, ",") != "sync/v1" ||
		strings.Join(hello.PlanVersions, ",") != planv1.SchemaVersion ||
		strings.Join(hello.Capabilities, ",") != "chat.v1" {
		t.Fatalf("hello = %+v", hello)
	}
	if err := session.AcceptHello(syncv1.HelloAck{
		ReleaseGroup:        "group-1",
		SelectedSyncVersion: "sync/v2",
		SessionGeneration:   "session-1",
	}); !errors.Is(err, dpsync.ErrNegotiation) {
		t.Fatalf("unsupported selection error = %v", err)
	}
}

func newClient(t *testing.T, holder *planholder.Holder, hooks dpsync.WarmupHooks) *dpsync.Client {
	t.Helper()
	client, err := dpsync.NewClient(dpsync.Config{
		InstanceID:      "instance-1",
		SyncVersions:    []string{"sync/v1"},
		PlanVersions:    []string{planv1.SchemaVersion},
		Capabilities:    []string{"chat.v1"},
		BuiltinVersions: []syncv1.ImplementationVersion{{Name: "protocol", Version: "v1"}},
		Holder:          holder,
		Warmup:          hooks,
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return client
}

func establishSession(t *testing.T, client *dpsync.Client) *dpsync.Session {
	t.Helper()
	session := client.BeginSession()
	if err := session.AcceptHello(syncv1.HelloAck{
		ReleaseGroup:        "group-1",
		SelectedSyncVersion: "sync/v1",
		SessionGeneration:   "session-1",
	}); err != nil {
		t.Fatalf("accept hello: %v", err)
	}
	return session
}

func validPlan(t *testing.T, revision, binding, pluginVersion string) planv1.Plan {
	t.Helper()
	p, err := (planv1.Plan{
		SchemaVersion: planv1.SchemaVersion,
		ReleaseGroup:  "group-1",
		Revision:      revision,
		DiscoveryBindings: []planv1.DiscoveryBinding{{
			PoolUID:   "pool-uid-1",
			BindingID: binding,
		}},
		PluginVersions: []planv1.PinnedPluginVersion{{
			Namespace:        "default",
			Name:             "auth",
			Version:          pluginVersion,
			ImplementationID: "auth-" + pluginVersion,
		}},
		RequiredCapabilities: []planv1.CapabilityRequirement{{Name: "chat.v1"}},
	}).WithDigest()
	if err != nil {
		t.Fatalf("digest plan: %v", err)
	}
	return p
}

func prepareFor(p planv1.Plan, releaseID string) syncv1.Prepare {
	return syncv1.Prepare{
		ReleaseID:         releaseID,
		ReleaseGroup:      p.ReleaseGroup,
		CandidateRevision: p.Revision,
		PlanDigest:        p.Digest,
		SessionGeneration: "session-1",
	}
}

func prepareAndActivate(
	t *testing.T,
	session *dpsync.Session,
	p planv1.Plan,
	releaseID string,
) syncv1.Activate {
	t.Helper()
	if reply := session.Prepare(context.Background(), prepareFor(p, releaseID), p); reply.Prepared == nil {
		t.Fatalf("prepare reply = %+v", reply)
	}
	activate := syncv1.Activate{
		ReleaseID:         releaseID,
		ReleaseGroup:      p.ReleaseGroup,
		Revision:          p.Revision,
		PlanDigest:        p.Digest,
		SessionGeneration: "session-1",
	}
	if output := session.Activate(activate); !containsApplied(output, p.Revision) {
		t.Fatalf("activate output = %+v", output)
	}
	return activate
}

func containsApplied(messages []syncv1.ControlMessage, revision string) bool {
	for _, message := range messages {
		if message.Applied != nil && message.Applied.Revision == revision {
			return true
		}
	}
	return false
}

func containsAdmissionRequest(messages []syncv1.ControlMessage, revision string) bool {
	for _, message := range messages {
		if message.RequestAdmission != nil && message.RequestAdmission.Revision == revision {
			return true
		}
	}
	return false
}
