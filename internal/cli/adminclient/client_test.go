package adminclient_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/cli/adminclient"
)

func TestPutEntryUsesAdminContractAndBearerIdentity(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("method = %s, want PUT", r.Method)
		}
		if r.URL.EscapedPath() != "/admin/v1/namespaces/team%20a/entries/chat%2Fprod" {
			t.Errorf("path = %q", r.URL.EscapedPath())
		}
		if got := r.Header.Get("Authorization"); got != "Bearer cli-token" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("If-Match"); got != "rev-1" {
			t.Errorf("If-Match = %q", got)
		}
		_ = json.NewEncoder(w).Encode(adminv1.Entry{
			Meta: adminv1.ResourceMeta{Namespace: "team a", Name: "chat/prod", Revision: "rev-2"},
			Spec: adminv1.EntrySpec{Listener: "public"},
		})
	}))
	t.Cleanup(server.Close)

	client, err := adminclient.New(adminclient.Config{
		Endpoint:    server.URL,
		BearerToken: "cli-token",
	})
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	got, err := client.PutEntry(
		context.Background(),
		"team a",
		"chat/prod",
		"rev-1",
		adminv1.EntrySpec{Listener: "public"},
	)
	if err != nil {
		t.Fatalf("PutEntry() error: %v", err)
	}
	if got.Meta.Revision != "rev-2" {
		t.Fatalf("PutEntry() revision = %q", got.Meta.Revision)
	}
}

func TestClientReturnsStructuredAdminError(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusPreconditionFailed)
		_ = json.NewEncoder(w).Encode(adminv1.APIError{
			Code:    adminv1.ErrorPreconditionMismatch,
			Message: "revision mismatch",
			Status:  http.StatusPreconditionFailed,
		})
	}))
	t.Cleanup(server.Close)

	client, err := adminclient.New(adminclient.Config{Endpoint: server.URL})
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	_, err = client.PutPool(context.Background(), "default", "pool", "old", adminv1.BackendPoolSpec{})
	if !adminv1.IsCode(err, adminv1.ErrorPreconditionMismatch) {
		t.Fatalf("PutPool() error = %v", err)
	}
}

func TestNewRejectsNonHTTPEndpoint(t *testing.T) {
	t.Parallel()
	if _, err := adminclient.New(adminclient.Config{Endpoint: "file:///tmp/admin.sock"}); err == nil {
		t.Fatal("New() accepted non-HTTP endpoint")
	}
}
