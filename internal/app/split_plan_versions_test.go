package app

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
)

func TestSplitExchangePlanVersionsAndPendingShards(t *testing.T) {
	const group, instance = "split-plan-versions", "dp"
	const contract = "../../api/sync/v1/http-exchange.schema.json#/$defs/"
	compiler := jsonschema.NewCompiler()
	requestSchema, err := compiler.Compile(contract + "request")
	if err != nil {
		t.Fatal(err)
	}
	responseSchema, err := compiler.Compile(contract + "response")
	if err != nil {
		t.Fatal(err)
	}
	assertWire := func(schema *jsonschema.Schema, wire []byte) {
		t.Helper()
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(wire))
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(value); err != nil {
			t.Fatalf("exchange wire does not match schema: %v", err)
		}
	}
	ctx := t.Context()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	coordinator := release.NewCoordinator(group, st, nil)
	runtime := &controlPlaneRuntime{
		store: st, group: group, bindings: credentials.NewMemoryBindings(), revocations: newSplitRevocationHub(st, revocations.NewAuthority(st)),
		withdrawals: newWithdrawalService(st, coordinator), sessions: make(map[string]*remoteSession),
	}
	exchange := func(connectionID string, wantStatus int, messages ...syncv1.ControlMessage) controlExchangeResponse {
		t.Helper()
		payload, err := json.Marshal(controlExchangeRequest{ConnectionID: connectionID, Messages: messages})
		if err != nil {
			t.Fatal(err)
		}
		assertWire(requestSchema, payload)
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, controlExchangePath, bytes.NewReader(payload))
		request.Header.Set("X-InferBraid-Service-ID", instance)
		request.Header.Set("X-InferBraid-Release-Group", group)
		request.TLS = &tls.ConnectionState{
			PeerCertificates: []*x509.Certificate{{Raw: []byte("mock authenticated peer")}},
		}
		response := httptest.NewRecorder()
		runtime.handleExchange(response, request)
		if response.Code != wantStatus {
			t.Fatalf("exchange status=%d, want %d; body=%s", response.Code, wantStatus, response.Body)
		}
		if response.Code == http.StatusOK {
			assertWire(responseSchema, response.Body.Bytes())
		}
		var result controlExchangeResponse
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	submit := func(revision, base string, extraBytes int) planv1.Plan {
		t.Helper()
		plan, err := (planv1.Plan{SchemaVersion: planv1.SchemaVersion, ReleaseGroup: group, Revision: revision}).WithDigest()
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(plan)
		if err != nil {
			t.Fatal(err)
		}
		payload = append(payload, bytes.Repeat([]byte(" "), extraBytes)...)
		_, err = coordinator.BeginRelease(ctx, release.ReleaseRequest{
			ReleaseID: revision, CandidateRevision: revision, BaseRevision: base, PlanDigest: plan.Digest,
			Plan: payload, WarmDeadline: time.Now().Add(time.Minute),
		})
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	first := submit("first", "", 0)
	unsupported := exchange("", http.StatusOK, syncv1.ControlMessage{Hello: &syncv1.Hello{
		InstanceID: instance, SyncVersions: []string{"sync/v1"}, PlanVersions: []string{"plan/v2"},
	}})
	if len(unsupported.Messages) != 1 || unsupported.Messages[0].Nack == nil ||
		unsupported.Messages[0].Nack.Reason != "no_common_plan_version" || len(unsupported.PlanShards) != 0 {
		t.Fatalf("incompatible Hello received runtime data: messages=%+v shards=%d", unsupported.Messages, len(unsupported.PlanShards))
	}
	exchange(unsupported.ConnectionID, http.StatusConflict)

	legacy := exchange("", http.StatusOK, syncv1.ControlMessage{Hello: &syncv1.Hello{
		InstanceID: instance, SyncVersions: []string{"sync/v1"}, Capabilities: []string{splitIngressCapability},
	}})
	if len(legacy.Messages) != 2 || legacy.Messages[0].HelloAck == nil || legacy.Messages[1].Activate == nil ||
		legacy.Messages[1].Activate.PlanDigest != first.Digest || len(legacy.PlanShards) != 1 {
		t.Fatalf("legacy Hello could not restore plan/v1: messages=%+v shards=%d", legacy.Messages, len(legacy.PlanShards))
	}
	generation := legacy.Messages[0].HelloAck.SessionGeneration
	applied := syncv1.Applied{Revision: first.Revision, PlanDigest: first.Digest, SessionGeneration: generation}
	admission := syncv1.RequestAdmission(applied)
	missing := exchange(legacy.ConnectionID, http.StatusOK, syncv1.ControlMessage{Applied: &applied}, syncv1.ControlMessage{RequestAdmission: &admission})
	if len(missing.Messages) != 1 || missing.Messages[0].Nack == nil || missing.Messages[0].Nack.Reason != "refresh_required" || missing.Admission != nil {
		t.Fatal("capability alone granted admission")
	}
	batched := exchange(legacy.ConnectionID, http.StatusOK, splitRefresh(group, generation), syncv1.ControlMessage{RequestAdmission: &admission})
	if len(batched.Messages) != 2 || batched.Messages[1].Nack == nil || batched.Messages[1].Nack.Reason != "refresh_required" || batched.Admission != nil {
		t.Fatal("unsent refresh response admitted its own batch")
	}
	granted := exchange(legacy.ConnectionID, http.StatusOK, syncv1.ControlMessage{RequestAdmission: &admission})
	if len(granted.Messages) != 1 || granted.Messages[0].AdmissionGranted == nil || granted.Admission == nil || granted.Admission.Watermark == nil {
		t.Fatalf("v1 admission: %+v", granted.Messages)
	}

	second := submit("second", first.Revision, planShardSize)
	warming := exchange(legacy.ConnectionID, http.StatusOK)
	if len(warming.Messages) != 1 || warming.Messages[0].Prepare == nil || len(warming.PlanShards) != 1 ||
		warming.PlanShards[0].ReleaseID != second.Revision || warming.PlanShards[0].Total != 2 {
		t.Fatalf("warming did not deliver the first v1 shard: messages=%+v shards=%d", warming.Messages, len(warming.PlanShards))
	}
	cancelled := exchange(legacy.ConnectionID, http.StatusOK, syncv1.ControlMessage{Nack: &syncv1.Nack{
		ReleaseID: second.Revision, Stage: "prepare", Reason: "test_warmup_failed",
	}})
	if len(cancelled.Messages) != 0 || len(cancelled.PlanShards) != 0 {
		t.Fatalf("failed candidate still delivered: messages=%+v shards=%d", cancelled.Messages, len(cancelled.PlanShards))
	}
	reconnect := exchange("", http.StatusOK, syncv1.ControlMessage{Hello: &syncv1.Hello{
		InstanceID: instance, SyncVersions: []string{"sync/v1"}, AppliedRevision: first.Revision,
		PlanVersions: []string{planv1.SchemaVersion},
	}})
	if len(reconnect.Messages) != 1 || reconnect.Messages[0].HelloAck == nil || len(reconnect.PlanShards) != 0 {
		t.Fatalf("v1 reconnect unexpectedly reapplied: messages=%+v shards=%d", reconnect.Messages, len(reconnect.PlanShards))
	}
	restored, err := release.OpenCoordinator(ctx, group, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	if member := restored.Snapshot().Members[instance]; member.AdmissionGeneration != granted.Messages[0].AdmissionGranted.AdmissionGeneration {
		t.Fatalf("reconnect changed admission generation: %+v", member)
	}
	exchange(legacy.ConnectionID, http.StatusConflict)
	replacement := reconnect.Messages[0].HelloAck.SessionGeneration
	exchange(reconnect.ConnectionID, http.StatusOK, splitRefresh(group, replacement))
	admission.SessionGeneration = replacement
	applied.SessionGeneration = replacement
	denied := exchange(reconnect.ConnectionID, http.StatusOK, syncv1.ControlMessage{Applied: &applied}, syncv1.ControlMessage{RequestAdmission: &admission})
	if len(denied.Messages) != 1 || denied.Messages[0].Nack == nil || denied.Messages[0].Nack.Reason != "split_ingress_required" || denied.Admission != nil || reconnect.Admission != nil {
		t.Fatal("replacement inherited admission")
	}
	status, err := runtime.status(ctx)
	if err != nil || status["memberSummary"].(admin.MemberSummary).Admitted != 0 || status["converged"] != false {
		t.Fatalf("legacy peer counted as admitted: %v %v", status, err)
	}

	third := submit("third", first.Revision, planShardSize)
	restoring := exchange("", http.StatusOK, syncv1.ControlMessage{Hello: &syncv1.Hello{
		InstanceID: instance, SyncVersions: []string{"sync/v1"},
	}})
	if len(restoring.Messages) != 3 || restoring.Messages[0].HelloAck == nil ||
		restoring.Messages[1].Activate == nil || restoring.Messages[1].Activate.ReleaseID != first.Revision ||
		restoring.Messages[2].Prepare == nil || restoring.Messages[2].Prepare.ReleaseID != third.Revision {
		t.Fatalf("reconnect did not prioritize the committed activation: %+v", restoring.Messages)
	}
	if len(restoring.PlanShards) != 1 || restoring.PlanShards[0].ReleaseID != first.Revision {
		t.Fatal("the first shard did not restore the committed plan before warming the candidate")
	}
}

func splitRefresh(group, generation string) syncv1.ControlMessage {
	return syncv1.ControlMessage{Refresh: &syncv1.Refresh{Scope: syncv1.StreamScope{Kind: syncv1.StreamRevocations, ReleaseGroup: group}, RefreshID: "test-refresh", SessionGeneration: generation, Version: "0"}}
}
