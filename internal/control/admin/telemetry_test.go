package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	configsqlite "github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/control/telemetry"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

func newTelemetryAdmin(t *testing.T) *admin.Server {
	t.Helper()
	st, err := configsqlite.Open(filepath.Join(t.TempDir(), "config.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	store, err := telemetry.OpenSQLite(telemetry.SQLiteOptions{Path: filepath.Join(t.TempDir(), "telemetry.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	now := time.Now().UTC()
	rows := []telemetry.RequestLogRow{
		{TSUnixMs: now.Add(-time.Hour).UnixMilli(), RequestID: "req-1", Namespace: "default", ReleaseGroup: "group-a",
			Subject: "caller-1", RouteKey: "model-a", PoolID: "pool-a", StatusCode: 200, Result: "completed",
			DurationMs: 20, TTFTMs: 4, UsageAvailability: "reported", TotalTokens: new(int64(6))},
		{TSUnixMs: now.Add(-2 * time.Hour).UnixMilli(), RequestID: "req-2", Namespace: "default", ReleaseGroup: "group-a",
			Subject: "caller-1", RouteKey: "model-a", PoolID: "pool-a", StatusCode: 503, Result: "failed",
			FailureKind: "upstream_failed", AttemptFailures: `[{"poolId":"pool-a","failureKind":"upstream_not_sent"}]`, DurationMs: 90},
		{TSUnixMs: now.Add(-time.Hour).UnixMilli(), RequestID: "req-3", Namespace: "default", ReleaseGroup: "group-b",
			Subject: "caller-2", StatusCode: 200},
	}
	if err := store.InsertBatch(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	srv := admin.New(st, registry.New())
	srv.TelemetryStore = store
	return srv
}

func telemetryCall(t *testing.T, handler http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	return res
}

func TestTelemetryCallerKeyStatsEndpoint(t *testing.T) {
	t.Parallel()
	srv := newTelemetryAdmin(t)
	res := telemetryCall(t, srv.Handler(), "/admin/v1/telemetry/caller-keys/stats?releaseGroup=group-a&window=7d")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	var stats adminv1.TelemetryCallerKeyStats
	if err := json.Unmarshal(res.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if stats.Window != "7d" || len(stats.Items) != 1 || stats.Items[0].Subject != "caller-1" ||
		stats.Items[0].Requests != 2 || stats.Items[0].Errors != 1 || stats.Items[0].TotalTokens != 6 ||
		stats.Items[0].LastSeenAt == "" {
		t.Fatalf("stats = %#v", stats)
	}
	if got := telemetryCall(t, srv.Handler(), "/admin/v1/telemetry/caller-keys/stats?window=1y"); got.Code != http.StatusBadRequest {
		t.Fatalf("invalid window status = %d", got.Code)
	}
}

func TestTelemetryReadsRequireScopedPermission(t *testing.T) {
	t.Parallel()
	srv := newTelemetryAdmin(t)
	srv.Tokens["limited"] = admin.TokenGrant{
		Subject:       "limited",
		Permissions:   map[string]bool{adminv1.PermissionTelemetryRead: true},
		Namespaces:    map[string]bool{"team-a": true},
		ReleaseGroups: map[string]bool{"group-a": true},
	}
	limited := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer limited")
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		return res
	}
	for _, path := range []string{
		"/admin/v1/telemetry/overview?releaseGroup=group-b",
		"/admin/v1/telemetry/logs?releaseGroup=group-b",
		"/admin/v1/telemetry/caller-keys/stats?releaseGroup=group-b",
		"/admin/v1/telemetry/overview",
		"/admin/v1/telemetry/logs",
		"/admin/v1/telemetry/caller-keys/stats",
	} {
		if got := limited(path); got.Code != http.StatusForbidden {
			t.Errorf("%s status = %d, want 403", path, got.Code)
		}
	}
	if got := limited("/admin/v1/telemetry/overview?namespace=team-b&releaseGroup=group-a"); got.Code != http.StatusForbidden {
		t.Errorf("other namespace status = %d, want 403", got.Code)
	}
	if got := limited("/admin/v1/telemetry/overview?namespace=team-a&releaseGroup=group-a"); got.Code != http.StatusOK {
		t.Errorf("authorized namespace status = %d, want 200, body=%s", got.Code, got.Body.String())
	}
	delete(srv.Tokens, "test-token")
	for _, path := range []string{
		"/admin/v1/telemetry/status", "/admin/v1/telemetry/overview",
		"/admin/v1/telemetry/logs", "/admin/v1/telemetry/caller-keys/stats",
	} {
		if got := telemetryCall(t, srv.Handler(), path); got.Code != http.StatusUnauthorized {
			t.Errorf("%s status = %d, want 401", path, got.Code)
		}
	}
	srv.Tokens["read-only"] = admin.TokenGrant{Subject: "reader", Permissions: map[string]bool{adminv1.PermissionPoolRead: true}}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/telemetry/caller-keys/stats", nil)
	req.Header.Set("Authorization", "Bearer read-only")
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("missing telemetry permission status = %d", res.Code)
	}
}

func TestTelemetryOverviewAndLogsWireFields(t *testing.T) {
	t.Parallel()
	srv := newTelemetryAdmin(t)
	overview := telemetryCall(t, srv.Handler(), "/admin/v1/telemetry/overview?releaseGroup=group-a")
	if overview.Code != http.StatusOK {
		t.Fatalf("overview status = %d body=%s", overview.Code, overview.Body.String())
	}
	var result telemetry.OverviewResult
	if err := json.Unmarshal(overview.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Summary.TotalRequests != 2 || result.Latency == nil || !result.Latency.Exact ||
		len(result.Timeseries) == 0 || len(result.TopModels) != 1 || len(result.TopSubjects) != 1 || len(result.TopPools) != 1 {
		t.Fatalf("overview = %#v", result)
	}
	logs := telemetryCall(t, srv.Handler(), "/admin/v1/telemetry/logs?releaseGroup=group-a&limit=1")
	if logs.Code != http.StatusOK {
		t.Fatalf("logs status = %d body=%s", logs.Code, logs.Body.String())
	}
	var page map[string]any
	if err := json.Unmarshal(logs.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	items, ok := page["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("page = %#v", page)
	}
	row := items[0].(map[string]any)
	if _, ok := row["attemptsSummary"]; !ok {
		t.Errorf("log row has no attemptsSummary: %#v", row)
	}
	if cursor, ok := page["nextCursor"].(float64); !ok || cursor <= 0 {
		t.Errorf("nextCursor = %#v, want positive int64", page["nextCursor"])
	}
}

func TestFeatureVisibilityAndUnknownEvidence(t *testing.T) {
	s := newTelemetryAdmin(t)
	g := admin.TokenGrant{Subject: "reader", Namespaces: map[string]bool{"a": true, "hidden": false}, ReleaseGroups: map[string]bool{"blue": true}}
	for action, key := range map[string]string{admin.PermissionStats: "telemetry.callerKeyStats", admin.PermissionLogs: "telemetry.logs", admin.PermissionExport: "observer.export", adminv1.PermissionTelemetryRead: "telemetry.overview"} {
		g.Permissions = map[string]bool{action: true}
		s.Tokens["test-token"] = g
		res := telemetryCall(t, s.Handler(), "/admin/v1/capabilities")
		var view struct {
			Features        map[string]map[string]any
			AsOf, ExpiresAt time.Time
		}
		want := 1
		if action == admin.PermissionLogs {
			want = 2
		}
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &view) != nil || len(view.Features) != want || !view.ExpiresAt.After(view.AsOf) {
			t.Fatal(res.Body)
		}
		if action == admin.PermissionLogs && view.Features["telemetry.executions"]["queryable"] != false {
			t.Fatal(view.Features)
		}
		f := view.Features[key]
		if f == nil || f["applied"] != nil || f["dropped"] != nil || f["coverage"] != nil || f["watermark"] != nil || strings.Contains(res.Body.String(), "hidden") || strings.Contains(res.Body.String(), "operationId") != (action == admin.PermissionLogs) {
			t.Fatal(res.Body)
		}
		if action == admin.PermissionExport {
			if f["supported"] != true || f["queryable"] != false || f["enabled"] != nil {
				t.Fatal(f)
			}
		} else if f["enabled"] != true || f["queryable"] != true {
			t.Fatal(f)
		}
	}
	s.Tokens["test-token"] = admin.TokenGrant{Subject: "status", Permissions: map[string]bool{adminv1.PermissionStatusRead: true}}
	if res := telemetryCall(t, s.Handler(), "/admin/v1/telemetry/status"); res.Code != 403 {
		t.Fatal(res.Body)
	}
}
