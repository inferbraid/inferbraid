package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/callerkeys"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	dpcallerkeys "github.com/inferbraid/inferbraid/internal/dataplane/callerkeys"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/auth/apikey"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestSplitCallerKeyExchangeAdvancesWithoutContentChange(t *testing.T) {
	const instance, group = "test-dp", "caller-keys"
	path := t.TempDir() + "/shared.db"
	newCP := func() *controlPlaneRuntime {
		t.Helper()
		st, err := sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close(context.Background()) })
		return &controlPlaneRuntime{
			store: st, group: group, bindings: credentials.NewMemoryBindings(),
			callerKeys: callerkeys.NewAuthority(st), sessions: make(map[string]*remoteSession),
		}
	}
	exchange := func(cp *controlPlaneRuntime, req controlExchangeRequest) controlExchangeResponse {
		t.Helper()
		payload, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, controlExchangePath, bytes.NewReader(payload))
		r.Header.Set("X-InferBraid-Service-ID", instance)
		r.Header.Set("X-InferBraid-Release-Group", group)
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Raw: []byte("mock authenticated peer")}}}
		w := httptest.NewRecorder()
		cp.handleExchange(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("exchange status=%d body=%s", w.Code, w.Body)
		}
		var response controlExchangeResponse
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	hello := []syncv1.ControlMessage{{Hello: &syncv1.Hello{InstanceID: instance, SyncVersions: []string{"sync/v1"}}}}
	firstCP, secondCP := newCP(), newCP()
	first := exchange(firstCP, controlExchangeRequest{Messages: hello})
	if first.CallerKeyAuthority == nil || first.CallerKeyAuthority.Status != syncv1.CallerKeySyncRequired || first.CallerKeys != nil {
		t.Fatal("unordered requests must negotiate without receiving verification records")
	}
	zero := uint64(0)
	first = exchange(firstCP, controlExchangeRequest{ConnectionID: first.ConnectionID, CallerKeyGeneration: &zero})
	if first.CallerKeys == nil || first.CallerKeys.Generation == 0 ||
		first.CallerKeyAuthority == nil || first.CallerKeyAuthority.Status != syncv1.CallerKeySyncSnapshot {
		t.Fatal("first exchange must return an ordered baseline")
	}
	created, err := firstCP.callerKeys.Put(t.Context(), "default", "example", adminv1.CallerKeyWrite{}, "", adminv1.Source{})
	if err != nil {
		t.Fatal(err)
	}
	middle, err := firstCP.callerKeys.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := firstCP.callerKeys.Delete(t.Context(), "default", "example", created.Meta.Revision); err != nil {
		t.Fatal(err)
	}
	takeover := exchange(secondCP, controlExchangeRequest{Messages: hello})
	latest := exchange(secondCP, controlExchangeRequest{
		ConnectionID: takeover.ConnectionID, CallerKeyVersion: first.CallerKeys.Version, CallerKeyGeneration: &first.CallerKeys.Generation,
	})
	if latest.CallerKeys == nil || latest.CallerKeys.Version != first.CallerKeys.Version ||
		latest.CallerKeys.Generation <= middle.Generation {
		t.Fatalf("failover exchange lost generation change at same content version: %+v", latest.CallerKeys)
	}
	view := dpcallerkeys.NewView()
	checkedAt := time.Now()
	applyCallerKeyUpdate(view, first, checkedAt, true)
	applyCallerKeyUpdate(view, latest, checkedAt, true)
	view.Replace(middle, checkedAt)
	if _, ok := view.Lookup("default", "chat", created.Secret); ok {
		t.Fatal("the ordered view must remain at the generation returned by the new control plane")
	}
	unchanged := exchange(secondCP, controlExchangeRequest{
		ConnectionID: latest.ConnectionID, CallerKeyVersion: latest.CallerKeys.Version,
		CallerKeyGeneration: &latest.CallerKeys.Generation,
	})
	if unchanged.CallerKeys != nil || unchanged.CallerKeyAuthority == nil ||
		unchanged.CallerKeyAuthority.Status != syncv1.CallerKeySyncUnchanged {
		t.Fatal("an acknowledged generation must be confirmed without sending records")
	}
	conflict := exchange(secondCP, controlExchangeRequest{
		ConnectionID: latest.ConnectionID, CallerKeyVersion: latest.CallerKeys.Version + 1,
		CallerKeyGeneration: &latest.CallerKeys.Generation,
	})
	if conflict.CallerKeys != nil || conflict.CallerKeyAuthority == nil ||
		conflict.CallerKeyAuthority.Status != syncv1.CallerKeySyncConflict {
		t.Fatal("an inconsistent cursor must not receive records or a freshness confirmation")
	}
	secondCP.callerKeys = callerkeys.NewAuthority(nil)
	unavailable := exchange(secondCP, controlExchangeRequest{
		ConnectionID: latest.ConnectionID, CallerKeyVersion: latest.CallerKeys.Version,
		CallerKeyGeneration: &latest.CallerKeys.Generation,
	})
	if unavailable.CallerKeys != nil || unavailable.CallerKeyAuthority == nil ||
		unavailable.CallerKeyAuthority.Status != syncv1.CallerKeySyncUnavailable {
		t.Fatal("a failed Store read must be distinguished from an unchanged response")
	}
}

func TestSplitCallerKeyExchangeComparesHighBitVersionExactly(t *testing.T) {
	const instance, group = "test-dp", "exact-caller-keys"
	// This fixed Store projection hashes to an odd uint64 above 2^63.
	const version uint64 = 16_744_025_699_505_758_023
	st, err := sqlite.Open(t.TempDir() + "/keys.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	ctx := t.Context()
	if err := st.Txn(ctx, func(tx store.Txn) error {
		return tx.Put(ctx, store.Object{
			Key: store.Key{Namespace: "default", Kind: callerkeys.StoreKind, Name: "exact"}, Revision: "ckv-2",
			Payload: []byte(`{"callerKey":{"meta":{"namespace":"default","name":"exact","revision":"ckv-2"},` +
				`"spec":{"subject":"exact","enabled":true}},"algorithm":"sha256","salt":"00","hash":"` +
				strings.Repeat("ab", 32) + `"}`),
		}, "")
	}); err != nil {
		t.Fatal(err)
	}
	cp := &controlPlaneRuntime{
		store: st, group: group, bindings: credentials.NewMemoryBindings(),
		callerKeys: callerkeys.NewAuthority(st), sessions: make(map[string]*remoteSession),
	}
	exchange := func(body string, status int) controlExchangeResponse {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, controlExchangePath, strings.NewReader(body))
		r.Header.Set("X-InferBraid-Service-ID", instance)
		r.Header.Set("X-InferBraid-Release-Group", group)
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Raw: []byte("mock authenticated peer")}}}
		w := httptest.NewRecorder()
		cp.handleExchange(w, r)
		if w.Code != status {
			t.Fatalf("exchange status=%d, want %d; body=%s", w.Code, status, w.Body)
		}
		var response controlExchangeResponse
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	hello := exchange(`{"messages":[{"hello":{"instanceId":"test-dp","appliedRevision":"","syncVersions":["sync/v1"]}}]}`, http.StatusOK)
	poll := fmt.Sprintf(`{"connectionId":%q,"callerKeyGeneration":`, hello.ConnectionID)
	snapshot := exchange(poll+`0}`, http.StatusOK)
	if snapshot.CallerKeys == nil || snapshot.CallerKeys.Version != version ||
		snapshot.CallerKeyAuthority == nil || snapshot.CallerKeyAuthority.Version != version {
		t.Fatalf("snapshot or authority rounded a high-bit version: %+v %+v", snapshot.CallerKeys, snapshot.CallerKeyAuthority)
	}
	cursor := fmt.Sprintf(`%d,"callerKeyVersion":`, snapshot.CallerKeys.Generation)
	unchanged := exchange(poll+cursor+fmt.Sprintf(`%d}`, version), http.StatusOK)
	if unchanged.CallerKeys != nil || unchanged.CallerKeyAuthority == nil ||
		unchanged.CallerKeyAuthority.Status != syncv1.CallerKeySyncUnchanged || unchanged.CallerKeyAuthority.Version != version {
		t.Fatalf("exact cursor was not confirmed: %+v", unchanged.CallerKeyAuthority)
	}
	conflict := exchange(poll+cursor+fmt.Sprintf(`%d}`, version+1), http.StatusOK)
	if conflict.CallerKeys != nil || conflict.CallerKeyAuthority == nil ||
		conflict.CallerKeyAuthority.Status != syncv1.CallerKeySyncConflict {
		t.Fatalf("adjacent high-bit cursor was not rejected: %+v", conflict.CallerKeyAuthority)
	}
	for _, malformed := range []string{
		`"16744025699505758023"`, `16744025699505758023.0`, `16744025699505758023e0`, `18446744073709551616`, `-1`,
	} {
		exchange(poll+cursor+malformed+`}`, http.StatusBadRequest)
	}

	view := dpcallerkeys.NewView()
	if _, status := applyCallerKeyUpdate(view, snapshot, time.Now(), true); status != syncv1.CallerKeySyncSnapshot || !view.Fresh() {
		t.Fatal("data plane did not install the exact snapshot")
	}
	if _, status := applyCallerKeyUpdate(view, unchanged, time.Now(), true); status != syncv1.CallerKeySyncUnchanged || !view.Fresh() {
		t.Fatal("data plane did not confirm the exact cursor")
	}
	unchanged.CallerKeyAuthority.Version++
	if _, status := applyCallerKeyUpdate(view, unchanged, time.Now(), true); status != "invalid_proof" || view.Fresh() {
		t.Fatal("data plane accepted a confirmation for an adjacent high-bit version")
	}
}

func TestApplyCallerKeyUpdateRequiresFreshOrderedProof(t *testing.T) {
	view := dpcallerkeys.NewView()
	now := time.Now()
	snapshot := syncv1.CallerKeySnapshot{Generation: 3, Version: syncv1.CallerKeyContentVersion(nil)}
	proof := func(status string, version, generation uint64) controlExchangeResponse {
		return controlExchangeResponse{CallerKeyAuthority: &syncv1.CallerKeyAuthority{
			Protocol: syncv1.CallerKeyAuthorityProtocol, Status: status,
			Version: version, Generation: generation,
		}}
	}
	first := proof(syncv1.CallerKeySyncSnapshot, snapshot.Version, snapshot.Generation)
	first.CallerKeys = &snapshot
	applyCallerKeyUpdate(view, first, now.Add(-dpcallerkeys.MaxFreshness), true)
	applyCallerKeyUpdate(view, proof(syncv1.CallerKeySyncUnavailable, 0, 0), now, true)
	if view.Fresh() {
		t.Fatal("a Store read failure must not renew an expired view")
	}
	unchanged := proof(syncv1.CallerKeySyncUnchanged, snapshot.Version, snapshot.Generation)
	applyCallerKeyUpdate(view, unchanged, now, true)
	if !view.Fresh() {
		t.Fatal("a matching freshness confirmation should recover without records")
	}
	if ordered, status := applyCallerKeyUpdate(view, controlExchangeResponse{CallerKeys: &snapshot}, now, false); ordered ||
		status != "incompatible" || view.Fresh() {
		t.Fatal("an unordered peer cannot authorize via a bare snapshot")
	}
	if version, generation := view.Versions(); version != snapshot.Version || generation != snapshot.Generation {
		t.Fatalf("the legacy peer reset the ordered floor: (%d, %d)", version, generation)
	}
}

func TestExpiredCallerKeyViewDoesNotBlockInlineAuthentication(t *testing.T) {
	st, err := sqlite.Open(t.TempDir() + "/keys.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	ctx := t.Context()
	authority := callerkeys.NewAuthority(st)
	created, err := authority.Put(ctx, "default", "example", adminv1.CallerKeyWrite{}, "", adminv1.Source{})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := authority.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	view := dpcallerkeys.NewView()
	view.Replace(snapshot, time.Now().Add(-dpcallerkeys.MaxFreshness))
	instance, err := (apikey.Factory{Store: view}).Create(ctx, []byte(`{"keys":{"inline-fixture":"inline"},"useGlobalKeys":true}`))
	if err != nil {
		t.Fatal(err)
	}
	authenticator := instance.(plugin.Authenticator)
	authenticate := func(token string) plugin.AuthResult {
		t.Helper()
		result, err := authenticator.Authenticate(apikey.WithEntryScope(ctx, "default", "chat"), plugin.AuthInput{
			Headers: map[string]string{"Authorization": "Bearer " + token},
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := authenticate(created.Secret); !result.Rejected {
		t.Fatal("an expired view must reject namespace-scoped keys")
	}
	if result := authenticate("inline-fixture"); result.Rejected || result.Subject.ID != "inline" {
		t.Fatal("an expired CallerKey view must not block inline keys")
	}
	view.Confirm(snapshot.Version, snapshot.Generation, time.Now())
	if result := authenticate(created.Secret); result.Rejected || result.Subject.ID != "example" {
		t.Fatal("a renewed view must restore namespace-scoped key authentication")
	}
}
