package credentials_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	sqlitestore "github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestCredentialVersionsAreImmutableEncryptedAndRedacted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newMemoryStore()
	keys, err := credentials.NewEphemeralKeyProvider()
	if err != nil {
		t.Fatal(err)
	}
	service := credentials.NewStore(st, keys)
	secretOne := []byte("credential-plaintext-one")
	secretTwo := []byte("credential-plaintext-two")

	first, err := service.PutCredential(ctx, "default", "upstream", "", adminv1.CredentialWrite{
		Material: secretOne,
		Metadata: map[string]string{
			"scope": credentials.ScopeUpstreamOutbound.String(),
			"owner": "payments-team",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.PutCredential(ctx, "default", "upstream", first.Meta.Revision, adminv1.CredentialWrite{
		Material: secretTwo,
		Metadata: map[string]string{
			"scope": credentials.ScopeUpstreamOutbound.String(),
			"owner": "payments-team",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Versions) != 2 {
		t.Fatalf("versions = %d, want 2", len(second.Versions))
	}
	if second.Versions[0].Version == first.Versions[0].Version {
		t.Fatal("rotation reused an immutable version")
	}
	if second.Versions[0].Status != "active" || second.Versions[1].Status != "superseded" {
		t.Fatalf("unexpected statuses: %+v", second.Versions)
	}
	if got := second.Versions[0].Masked["owner"]; got != credentials.RedactedValue {
		t.Fatalf("owner metadata was not redacted: %q", got)
	}

	meta, err := service.GetCredential(ctx, "default", "upstream")
	if err != nil {
		t.Fatal(err)
	}
	encoded := st.allPayloads()
	for _, plaintext := range [][]byte{secretOne, secretTwo} {
		if bytes.Contains(encoded, plaintext) {
			t.Fatalf("stored payload contains plaintext %q", plaintext)
		}
		if bytes.Contains(mustJSON(t, meta), plaintext) {
			t.Fatalf("metadata response contains plaintext %q", plaintext)
		}
	}

	oldVersionID := credentials.VersionID("default", "upstream", first.Versions[0].Version)
	oldSecret, err := service.OpenVersion(ctx, oldVersionID)
	if err != nil {
		t.Fatal(err)
	}
	defer oldSecret.Destroy()
	if !bytes.Equal(oldSecret.Material(), secretOne) {
		t.Fatal("old immutable version did not retain its original material")
	}
}

func TestCredentialOptimisticConcurrencyAndDeletePreserveVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newMemoryStore()
	keys, err := credentials.NewEphemeralKeyProvider()
	if err != nil {
		t.Fatal(err)
	}
	service := credentials.NewStore(st, keys)
	credential, err := service.PutCredential(ctx, "default", "upstream", "", adminv1.CredentialWrite{
		Material: []byte("secret"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.PutCredential(ctx, "default", "upstream", "stale", adminv1.CredentialWrite{
		Material: []byte("replacement"),
	}); !adminv1.IsCode(err, adminv1.ErrorPreconditionMismatch) {
		t.Fatalf("stale put error = %v", err)
	}
	if err := service.DeleteCredential(ctx, "default", "upstream", "stale"); !adminv1.IsCode(err, adminv1.ErrorPreconditionMismatch) {
		t.Fatalf("stale delete error = %v", err)
	}
	if err := service.DeleteCredential(ctx, "default", "upstream", credential.Meta.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := service.GetCredential(ctx, "default", "upstream"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("get after delete error = %v", err)
	}
	versionID := credentials.VersionID("default", "upstream", credential.Versions[0].Version)
	opened, err := service.OpenVersion(ctx, versionID)
	if err != nil {
		t.Fatalf("delete removed an immutable version needed by an undrained plan: %v", err)
	}
	opened.Destroy()
}

func TestSQLitePersistenceContainsNoCredentialPlaintext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "credentials.db")
	st, err := sqlitestore.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := credentials.NewEphemeralKeyProvider()
	if err != nil {
		t.Fatal(err)
	}
	service := credentials.NewStore(st, keys)
	plaintext := []byte("sqlite-unique-credential-plaintext")
	if _, err := service.PutCredential(ctx, "default", "sqlite-key", "", adminv1.CredentialWrite{
		Material: plaintext,
		Metadata: map[string]string{"description": "sqlite-unique-metadata-value"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(ctx); err != nil {
		t.Fatal(err)
	}
	database, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(database, plaintext) {
		t.Fatal("SQLite database contains credential plaintext")
	}
	if bytes.Contains(database, []byte("sqlite-unique-metadata-value")) {
		t.Fatal("SQLite database contains unredacted credential metadata")
	}
}

func TestDeliveryBindsIdentityPlanGenerationScopeAndRevocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newMemoryStore()
	keys, err := credentials.NewEphemeralKeyProvider()
	if err != nil {
		t.Fatal(err)
	}
	vault := credentials.NewStore(st, keys)
	meta, err := vault.PutCredential(ctx, "ns-a", "upstream", "", adminv1.CredentialWrite{
		Material: []byte("outbound-secret"),
		Metadata: map[string]string{"scope": credentials.ScopeUpstreamOutbound.String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	versionID := credentials.VersionID("ns-a", "upstream", meta.Versions[0].Version)

	bindings := credentials.NewMemoryBindings()
	identity := credentials.DeliveryIdentity{InstanceID: "dp-1", ReleaseGroup: "group-a"}
	if err := bindings.BindSession(identity, "generation-7"); err != nil {
		t.Fatal(err)
	}
	if err := bindings.AllocatePlan(credentials.PlanAllocation{
		Identity:          identity,
		SessionGeneration: "generation-7",
		PlanIdentity:      "revision-1@digest-1",
		State:             credentials.PlanCandidate,
		Versions: []credentials.AllocatedVersion{{
			VersionID: versionID,
			Scope:     credentials.ScopeUpstreamOutbound,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	revoked := &fakeRevocations{versions: make(map[string]bool)}
	delivery := credentials.NewDeliveryService(vault, bindings, revoked)

	response, err := delivery.GetVersions(credentials.WithDeliveryIdentity(ctx, identity), syncv1.GetVersionsRequest{
		PlanIdentity:       "revision-1@digest-1",
		CredentialVersions: []string{versionID},
		SessionGeneration:  "generation-7",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Credentials) != 1 || string(response.Credentials[0].Ciphertext) != "outbound-secret" {
		t.Fatalf("unexpected delivery: %+v", response.Credentials)
	}

	cases := []struct {
		name     string
		identity credentials.DeliveryIdentity
		request  syncv1.GetVersionsRequest
		code     string
	}{
		{
			name: "cross group",
			identity: credentials.DeliveryIdentity{
				InstanceID: "dp-1", ReleaseGroup: "group-b",
			},
			request: syncv1.GetVersionsRequest{
				PlanIdentity:       "revision-1@digest-1",
				CredentialVersions: []string{versionID},
				SessionGeneration:  "generation-7",
			},
			code: credentials.RejectUnauthorized,
		},
		{
			name:     "wrong generation",
			identity: identity,
			request: syncv1.GetVersionsRequest{
				PlanIdentity:       "revision-1@digest-1",
				CredentialVersions: []string{versionID},
				SessionGeneration:  "generation-6",
			},
			code: credentials.RejectWrongGeneration,
		},
		{
			name:     "unallocated version",
			identity: identity,
			request: syncv1.GetVersionsRequest{
				PlanIdentity:       "revision-1@digest-1",
				CredentialVersions: []string{"ns-a/other@v1"},
				SessionGeneration:  "generation-7",
			},
			code: credentials.RejectUnallocated,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, getErr := delivery.GetVersions(credentials.WithDeliveryIdentity(ctx, tc.identity), tc.request)
			if getErr != nil {
				t.Fatal(getErr)
			}
			if len(got.Credentials) != 1 || got.Credentials[0].RejectCode != tc.code {
				t.Fatalf("response = %+v, want reject %q", got, tc.code)
			}
		})
	}

	revoked.versions["group-a\x00credential\x00"+versionID] = true
	response, err = delivery.GetVersions(credentials.WithDeliveryIdentity(ctx, identity), syncv1.GetVersionsRequest{
		PlanIdentity:       "revision-1@digest-1",
		CredentialVersions: []string{versionID},
		SessionGeneration:  "generation-7",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Credentials[0].RejectCode != credentials.RejectRevoked {
		t.Fatalf("revoked delivery = %+v", response.Credentials[0])
	}
}

func TestDeliveryMissingWrappingKeyFailsWarmupWithoutLeakingMaterial(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newMemoryStore()
	keys, err := credentials.NewEphemeralKeyProvider()
	if err != nil {
		t.Fatal(err)
	}
	writer := credentials.NewStore(st, keys)
	meta, err := writer.PutCredential(ctx, "default", "upstream", "", adminv1.CredentialWrite{
		Material: []byte("must-not-appear-in-error"),
	})
	if err != nil {
		t.Fatal(err)
	}
	versionID := credentials.VersionID("default", "upstream", meta.Versions[0].Version)
	identity := credentials.DeliveryIdentity{InstanceID: "dp-1", ReleaseGroup: "default"}
	bindings := credentials.NewMemoryBindings()
	if err := bindings.BindSession(identity, "1"); err != nil {
		t.Fatal(err)
	}
	if err := bindings.AllocatePlan(credentials.PlanAllocation{
		Identity: identity, SessionGeneration: "1", PlanIdentity: "plan-1",
		State: credentials.PlanCandidate,
		Versions: []credentials.AllocatedVersion{{
			VersionID: versionID, Scope: credentials.ScopeUpstreamOutbound,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	reader := credentials.NewStore(st, credentials.EmptyKeyProvider{})
	delivery := credentials.NewDeliveryService(reader, bindings, nil)
	response, err := delivery.GetVersions(credentials.WithDeliveryIdentity(ctx, identity), syncv1.GetVersionsRequest{
		PlanIdentity:       "plan-1",
		CredentialVersions: []string{versionID},
		SessionGeneration:  "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	result := response.Credentials[0]
	if result.RejectCode != credentials.RejectKeyUnavailable {
		t.Fatalf("result = %+v", result)
	}
	if bytes.Contains([]byte(result.RejectReason), []byte("must-not-appear-in-error")) {
		t.Fatal("delivery error leaked credential material")
	}
}

type fakeRevocations struct {
	versions map[string]bool
}

func (f *fakeRevocations) IsRevoked(
	_ context.Context,
	group, kind, versionID string,
) (bool, error) {
	return f.versions[group+"\x00"+kind+"\x00"+versionID], nil
}

type memoryStore struct {
	mu      sync.Mutex
	objects map[store.Key]store.Object
}

func newMemoryStore() *memoryStore {
	return &memoryStore{objects: make(map[store.Key]store.Object)}
}

func (s *memoryStore) Name() string { return "memory" }
func (s *memoryStore) Close(context.Context) error {
	return nil
}
func (s *memoryStore) Snapshot(_ context.Context, key store.Key) (store.Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	obj, ok := s.objects[key]
	if !ok {
		return store.Object{}, store.ErrNotFound
	}
	obj.Payload = append([]byte(nil), obj.Payload...)
	return obj, nil
}
func (s *memoryStore) Txn(ctx context.Context, fn func(store.Txn) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	working := make(map[store.Key]store.Object, len(s.objects))
	for key, obj := range s.objects {
		obj.Payload = append([]byte(nil), obj.Payload...)
		working[key] = obj
	}
	tx := &memoryTxn{objects: working}
	if err := fn(tx); err != nil {
		return err
	}
	s.objects = working
	return ctx.Err()
}
func (s *memoryStore) allPayloads() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []byte
	for _, obj := range s.objects {
		out = append(out, obj.Payload...)
	}
	return out
}

type memoryTxn struct {
	objects map[store.Key]store.Object
}

func (t *memoryTxn) Get(_ context.Context, key store.Key) (store.Object, error) {
	obj, ok := t.objects[key]
	if !ok {
		return store.Object{}, store.ErrNotFound
	}
	obj.Payload = append([]byte(nil), obj.Payload...)
	return obj, nil
}
func (t *memoryTxn) Put(_ context.Context, obj store.Object, expected string) error {
	current, ok := t.objects[obj.Key]
	if (!ok && expected != "") || (ok && current.Revision != expected) {
		return store.ErrConflict
	}
	obj.Payload = append([]byte(nil), obj.Payload...)
	t.objects[obj.Key] = obj
	return nil
}
func (t *memoryTxn) Delete(_ context.Context, key store.Key, expected string) error {
	current, ok := t.objects[key]
	if !ok {
		return store.ErrNotFound
	}
	if current.Revision != expected {
		return store.ErrConflict
	}
	delete(t.objects, key)
	return nil
}
func (t *memoryTxn) CommitReleaseAtomic(context.Context, store.CommitReleaseRequest) (store.CommitReleaseResult, error) {
	return store.CommitReleaseResult{}, store.ErrNotSupported
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (t *memoryTxn) List(_ context.Context, f store.ListFilter) ([]store.Object, error) {
	var out []store.Object
	for k, v := range t.objects {
		if (f.Namespace == "" || f.Namespace == k.Namespace) && (f.Kind == "" || f.Kind == k.Kind) {
			out = append(out, v)
		}
	}
	return out, nil
}
