package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

func TestAdminWithdrawalRoutes(t *testing.T) {
	t.Parallel()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "admin-w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })

	server := admin.New(st, registry.New())
	server.Withdrawals = withdrawal.New(st)

	body, _ := json.Marshal(adminv1.WithdrawalRequest{
		RequestID: "w-admin", ReleaseGroup: "rg", InstanceID: "dp-1",
		AdmissionGeneration: "1", SessionGeneration: "s1",
		IngressCoverage: []string{"l7-a"}, CoverageVersion: "cov-1",
	})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/admin/v1/withdrawals", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}

	confirm, _ := json.Marshal(adminv1.Confirmation{
		Generation: "cov-1", Evidence: withdrawal.EvidenceHandoff,
	})
	server.Tokens["scoped-admin"] = admin.TokenGrant{
		Subject: "scoped-admin",
		Permissions: map[string]bool{
			adminv1.PermissionWithdrawalRead: true, adminv1.PermissionWithdrawalConfirm: true,
		},
		ReleaseGroups: map[string]bool{"another-group": true},
	}
	for _, path := range []string{"", "/ingress-confirmation", "/termination-confirmation"} {
		method := http.MethodPut
		if path == "" {
			method = http.MethodGet
		}
		req := httptest.NewRequestWithContext(t.Context(), method, "/admin/v1/withdrawals/w-admin"+path, bytes.NewReader(confirm))
		req.Header.Set("Authorization", "Bearer scoped-admin")
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %q outside release group: status=%d, want 403", method, path, rec.Code)
		}
	}

	req = httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/admin/v1/withdrawals/w-admin/ingress-confirmation", bytes.NewReader(confirm))
	req.Header.Set("Authorization", "Bearer test-token")
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm status=%d body=%s", rec.Code, rec.Body.String())
	}
	var op adminv1.Withdrawal
	if err := json.Unmarshal(rec.Body.Bytes(), &op); err != nil {
		t.Fatal(err)
	}
	if !op.IngressConfirmed || op.TerminationConfirmed || op.Evidence != withdrawal.EvidenceHandoff {
		t.Fatalf("op=%+v", op)
	}
}
