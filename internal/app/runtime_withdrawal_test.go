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
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
)

func TestSplitExchangeRetriesDurableDrainAfterControlTakeover(t *testing.T) {
	const group, instance, revision, digest = "withdrawal", "test-dp", "r1", "test-plan"
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "withdrawal.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	ctx := t.Context()
	coordinator := func() *release.Coordinator {
		t.Helper()
		coordinator, err := release.OpenCoordinator(ctx, group, st, []string{"sync/v1"})
		if err != nil {
			t.Fatal(err)
		}
		return coordinator
	}
	newCP := func() *controlPlaneRuntime {
		return &controlPlaneRuntime{store: st, group: group, bindings: credentials.NewMemoryBindings(), revocations: newSplitRevocationHub(st, revocations.NewAuthority(st)),
			withdrawals: newWithdrawalService(st, coordinator()), sessions: make(map[string]*remoteSession)}
	}
	exchange := func(cp *controlPlaneRuntime, connection string, status int, messages ...syncv1.ControlMessage) controlExchangeResponse {
		t.Helper()
		payload, err := json.Marshal(controlExchangeRequest{ConnectionID: connection, Messages: messages})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, controlExchangePath, bytes.NewReader(payload))
		r.Header.Set("X-InferBraid-Service-ID", instance)
		r.Header.Set("X-InferBraid-Release-Group", group)
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Raw: []byte("mock authenticated peer")}}}
		w := httptest.NewRecorder()
		cp.handleExchange(w, r)
		if w.Code != status {
			t.Fatalf("exchange status=%d body=%s", w.Code, w.Body)
		}
		var response controlExchangeResponse
		if status == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
		}
		return response
	}
	drain := func(response controlExchangeResponse) *syncv1.Drain {
		for _, message := range response.Messages {
			if message.Drain != nil {
				return message.Drain
			}
		}
		return nil
	}
	cp := newCP()
	if _, err := coordinator().BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID: "r", CandidateRevision: revision, PlanDigest: digest, WarmDeadline: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	hello := syncv1.ControlMessage{Hello: &syncv1.Hello{InstanceID: instance, SyncVersions: []string{"sync/v1"}, Capabilities: []string{splitIngressCapability}}}
	first := exchange(cp, "", http.StatusOK, hello)
	oldGen := first.Messages[0].HelloAck.SessionGeneration
	exchange(cp, first.ConnectionID, http.StatusOK, splitRefresh(group, oldGen))
	exchange(cp, first.ConnectionID, http.StatusOK,
		syncv1.ControlMessage{Applied: &syncv1.Applied{Revision: revision, PlanDigest: digest, SessionGeneration: oldGen}},
		syncv1.ControlMessage{RequestAdmission: &syncv1.RequestAdmission{Revision: revision, PlanDigest: digest, SessionGeneration: oldGen}})
	member := coordinator().Snapshot().Members[instance]
	if member.AdmissionGeneration == "" {
		t.Fatal("data plane did not receive an admission")
	}
	_, err = cp.withdrawals.Create(ctx, withdrawal.CreateRequest{
		ID: "w", ReleaseGroup: group, InstanceID: instance,
		AdmissionGeneration: member.AdmissionGeneration, SessionGeneration: oldGen,
		IngressCoverage: []string{"trusted-test-ingress"}, CoverageVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if drain(exchange(cp, first.ConnectionID, http.StatusOK)) != nil {
		t.Fatal("issued drain without ingress handoff")
	}
	if _, err := cp.withdrawals.ConfirmIngress(ctx, "w", withdrawal.IngressConfirmation{
		Evidence: withdrawal.EvidenceHandoff, CoverageVersion: "1",
	}); err != nil {
		t.Fatal(err)
	}
	if sent := drain(exchange(cp, first.ConnectionID, http.StatusOK)); sent == nil || sent.SessionGeneration != oldGen {
		t.Fatalf("confirmed withdrawal not delivered to its active session: %+v", sent)
	}
	for _, message := range exchange(cp, first.ConnectionID, http.StatusOK,
		syncv1.ControlMessage{RequestAdmission: &syncv1.RequestAdmission{Revision: revision, PlanDigest: digest, SessionGeneration: oldGen}}).Messages {
		if message.AdmissionGranted != nil {
			t.Fatal("confirmed withdrawal received a new admission grant")
		}
	}

	// Lose the poll reply and replace CP memory, but keep the authoritative Store.
	successor := newCP()
	hello.Hello.AppliedRevision = revision
	second := exchange(successor, "", http.StatusOK, hello)
	newGen := second.Messages[0].HelloAck.SessionGeneration
	if sent := drain(second); sent == nil || sent.SessionGeneration != newGen || sent.AdmissionGeneration != member.AdmissionGeneration {
		t.Fatalf("takeover did not reissue the pending drain for the current session: %+v", sent)
	}
	stale := syncv1.ControlMessage{InstanceDrained: &syncv1.InstanceDrained{WithdrawalID: "w", SessionGeneration: oldGen}}
	exchange(cp, first.ConnectionID, http.StatusConflict, stale)
	exchange(successor, second.ConnectionID, http.StatusOK, stale)
	op, err := successor.withdrawals.Get(ctx, "w")
	if err != nil || op.InstanceDrained {
		t.Fatalf("obsolete report changed the withdrawal: %+v, %v", op, err)
	}
	reply := exchange(successor, second.ConnectionID, http.StatusOK,
		syncv1.ControlMessage{Draining: &syncv1.Draining{WithdrawalID: "w", SessionGeneration: newGen}})
	if drain(reply) == nil || coordinator().Snapshot().Members[instance].State != release.MemberDraining {
		t.Fatal("current report did not exit the gate while retaining pending delivery")
	}
	reply = exchange(successor, second.ConnectionID, http.StatusOK,
		syncv1.ControlMessage{InstanceDrained: &syncv1.InstanceDrained{WithdrawalID: "w", SessionGeneration: newGen}})
	if drain(reply) != nil {
		t.Fatal("completed drain should no longer be delivered")
	}
	op, err = successor.withdrawals.Get(ctx, "w")
	if err != nil || !op.InstanceDrained || !op.LosslessComplete {
		t.Fatalf("withdrawal not finalized: %+v, %v", op, err)
	}
	if _, exists := coordinator().Snapshot().Members[instance]; exists {
		t.Fatal("drained session was not removed")
	}
}
