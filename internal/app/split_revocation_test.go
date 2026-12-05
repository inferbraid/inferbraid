package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/release"
	controlrev "github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	dprev "github.com/inferbraid/inferbraid/internal/dataplane/revocations"
)

func TestSplitDataPlaneProcessesRevocationPush(t *testing.T) {
	const (
		group      = "split-revocations"
		generation = "generation-1"
		versionID  = "default/upstream@v1"
	)
	runtime, err := newSplitDataPlane(ServeOptions{
		ServiceID:    "split-dp",
		ReleaseGroup: group,
	}, []string{"https://control.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		runtime.client.Close()
		_ = runtime.engine.host.Close(context.Background())
	})
	runtime.session = runtime.client.BeginSession()

	replies, err := runtime.process(t.Context(), []syncv1.ControlMessage{{HelloAck: &syncv1.HelloAck{
		ReleaseGroup:        group,
		SelectedSyncVersion: "sync/v1",
		SessionGeneration:   generation,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(replies) != 1 || replies[0].Refresh == nil {
		t.Fatalf("hello revocation refresh = %+v", replies)
	}

	payload, err := json.Marshal(syncv1.RevocationSnapshot{
		ReleaseGroup: group,
		Watermark:    1,
		Records: []syncv1.RevocationRecord{{
			RequestID:    "revoke-1",
			ReleaseGroup: group,
			Kind:         syncv1.RevocationKindCredential,
			VersionID:    versionID,
			Watermark:    1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	replies, err = runtime.process(t.Context(), []syncv1.ControlMessage{{Snapshot: &syncv1.Snapshot{
		Scope: syncv1.StreamScope{
			Kind:         syncv1.StreamRevocations,
			ReleaseGroup: group,
		},
		Version:           "1",
		Digest:            syncv1.Digest(payload),
		Payload:           payload,
		SessionGeneration: generation,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(replies) != 0 {
		t.Fatalf("revocation push replies = %+v", replies)
	}
	if err := runtime.client.CheckNewUse(syncv1.RevocationKindCredential, versionID); !errors.Is(err, dprev.ErrRevoked) {
		t.Fatalf("revoked credential new use = %v", err)
	}
}

func TestSplitControlPlaneAdminRevocationPushRejectsNewUse(t *testing.T) {
	const (
		group     = "split-revocations"
		instance  = "split-dp"
		versionID = "default/upstream@v1"
	)
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "split-revocations.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	coordinator, err := release.OpenCoordinator(t.Context(), group, st, []string{"sync/v1"})
	if err != nil {
		t.Fatal(err)
	}
	authority := controlrev.NewAuthority(st)
	runtime := &controlPlaneRuntime{
		store: st, group: group,
		bindings:    credentials.NewMemoryBindings(),
		withdrawals: newWithdrawalService(st, coordinator),
		sessions:    make(map[string]*remoteSession),
		revocations: newSplitRevocationHub(st, authority),
	}
	dataPlane, err := newSplitDataPlane(ServeOptions{
		ServiceID:    instance,
		ReleaseGroup: group,
	}, []string{"https://control.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		dataPlane.client.Close()
		_ = dataPlane.engine.host.Close(context.Background())
	})
	dataPlane.session = dataPlane.client.BeginSession()
	exchange := func(connectionID string, messages ...syncv1.ControlMessage) controlExchangeResponse {
		t.Helper()
		payload, err := json.Marshal(controlExchangeRequest{
			ConnectionID: connectionID,
			Messages:     messages,
		})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequestWithContext(
			t.Context(), http.MethodPost, controlExchangePath, bytes.NewReader(payload),
		)
		request.Header.Set("X-InferBraid-Service-ID", instance)
		request.Header.Set("X-InferBraid-Release-Group", group)
		request.TLS = &tls.ConnectionState{
			PeerCertificates: []*x509.Certificate{{Raw: []byte("mock authenticated peer")}},
		}
		response := httptest.NewRecorder()
		runtime.handleExchange(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("exchange status=%d body=%s", response.Code, response.Body)
		}
		var result controlExchangeResponse
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}

	hello := dataPlane.session.Hello()
	first := exchange("", syncv1.ControlMessage{Hello: &hello})
	if len(first.Messages) == 0 || first.Messages[0].HelloAck == nil {
		t.Fatalf("hello response = %+v", first.Messages)
	}
	generation := first.Messages[0].HelloAck.SessionGeneration

	refreshRequest, err := dataPlane.process(t.Context(), first.Messages)
	if err != nil {
		t.Fatal(err)
	}
	refresh := exchange(first.ConnectionID, refreshRequest...)
	if len(refresh.Messages) != 1 || refresh.Messages[0].RefreshResult == nil {
		t.Fatalf("refresh response = %+v", refresh.Messages)
	}
	if _, err := dataPlane.process(t.Context(), refresh.Messages); err != nil {
		t.Fatal(err)
	}
	if err := dataPlane.client.CheckNewUse(syncv1.RevocationKindCredential, versionID); err != nil {
		t.Fatalf("fresh loaded credential was rejected before revocation: %v", err)
	}

	adminServer := admin.New(st, nil)
	adminServer.Revocations = authority
	adminRequest := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/admin/v1/revocations",
		bytes.NewBufferString(`{"requestId":"revoke-1","releaseGroup":"split-revocations","kind":"credential","versionId":"default/upstream@v1"}`),
	)
	adminRequest.Header.Set("Content-Type", "application/json")
	adminRequest.Header.Set("Authorization", "Bearer test-token")
	adminResponse := httptest.NewRecorder()
	adminServer.Handler().ServeHTTP(adminResponse, adminRequest)
	if adminResponse.Code != http.StatusAccepted {
		t.Fatalf("admin revocation status=%d body=%s", adminResponse.Code, adminResponse.Body)
	}
	push := exchange(first.ConnectionID)
	if len(push.Messages) != 1 || push.Messages[0].Snapshot == nil {
		t.Fatalf("revocation push = %+v", push.Messages)
	}
	if push.Messages[0].Snapshot.SessionGeneration != generation {
		t.Fatalf("push generation = %q, want %q", push.Messages[0].Snapshot.SessionGeneration, generation)
	}
	var snapshot syncv1.RevocationSnapshot
	if err := json.Unmarshal(push.Messages[0].Snapshot.Payload, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Watermark != 1 || len(snapshot.Records) != 1 ||
		snapshot.Records[0].VersionID != versionID {
		t.Fatalf("revocation snapshot = %+v", snapshot)
	}
	if _, err := dataPlane.process(t.Context(), push.Messages); err != nil {
		t.Fatal(err)
	}
	if err := dataPlane.client.CheckNewUse(syncv1.RevocationKindCredential, versionID); !errors.Is(err, dprev.ErrRevoked) {
		t.Fatalf("admin-revoked loaded credential new use = %v", err)
	}
	if err := dataPlane.engine.useGuard.CheckUse(t.Context(), httpserver.UseCheck{
		CredentialVersionID: versionID,
	}); !errors.Is(err, dprev.ErrRevoked) {
		t.Fatalf("use guard accepted admin-revoked loaded credential: %v", err)
	}
}
