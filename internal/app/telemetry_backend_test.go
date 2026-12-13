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
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/telemetry"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestTelemetryRuntimeRejectsUnsupportedDriversWithoutCreatingPaths(t *testing.T) {
	t.Parallel()
	for _, dsn := range []string{
		"mysql://user:secret@127.0.0.1:3306/inferbraid",
		"unknown://user:secret@127.0.0.1:1234/inferbraid",
	} {
		opt := ServeOptions{EnableTelemetry: true, StoreDSN: dsn}
		runtime, err := startTelemetryRuntime(context.Background(), opt, nil)
		if err == nil || !strings.Contains(err.Error(), "telemetry_store_unsupported") || runtime != nil {
			t.Fatalf("dsn %s: runtime = %#v, err = %v", mainStoreDriver(dsn), runtime, err)
		}
		if got := mainStoreDriver(dsn); got == "sqlite" || got == "postgres" {
			t.Errorf("main driver = %q, want unsupported", got)
		}
		if _, err := resolveTelemetrySQLitePath(opt); err == nil {
			t.Errorf("resolveTelemetrySQLitePath accepted non-sqlite dsn %s", mainStoreDriver(dsn))
		}
	}
	if got := mainStoreDriver("postgres://user@host/db"); got != "postgres" {
		t.Errorf("postgres main driver = %q", got)
	}
	if got := mainStoreDriver("sqlite:///tmp/inferbraid.db"); got != "sqlite" {
		t.Errorf("sqlite main driver = %q", got)
	}
	if runtime, err := startTelemetryRuntime(context.Background(), ServeOptions{
		StoreDSN: "mysql://127.0.0.1:3306/inferbraid",
	}, nil); err != nil || runtime != nil {
		t.Fatalf("disabled telemetry runtime = %#v, err = %v", runtime, err)
	}
}

func TestMergedTelemetryRejectsNonSQLiteDSNBeforeCreatingPaths(t *testing.T) {
	t.Parallel()
	err := serveMerged(context.Background(), ServeOptions{
		EnableTelemetry: true,
		StoreDSN:        "mysql://127.0.0.1:3306/inferbraid",
	})
	if err == nil || !strings.Contains(err.Error(), "telemetry_store_unsupported") {
		t.Fatalf("merged startup error = %v", err)
	}
}

func TestTelemetryRuntimeOpensDedicatedSQLiteFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	opt := ServeOptions{
		EnableTelemetry: true, StoreDSN: "sqlite://" + filepath.Join(dir, "config.db"),
		TelemetryDSN: "sqlite://" + filepath.Join(dir, "nested", "telemetry.db"),
	}
	runtime, err := startTelemetryRuntime(t.Context(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { runtime.close(context.Background()) })
	if runtime.store == nil || runtime.store.Status().Driver != "sqlite" || runtime.observer == nil {
		t.Fatalf("runtime = %#v, status = %#v", runtime, runtime.store.Status())
	}
	path, err := resolveTelemetrySQLitePath(opt)
	if err != nil || path != filepath.Join(dir, "nested", "telemetry.db") {
		t.Fatalf("path = %q, err = %v", path, err)
	}
}

func ingestCall(
	certs *testutil.TestCertificates, store telemetry.Store, runtime *controlPlaneRuntime, body []byte, group string,
) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, telemetryIngestPath, bytes.NewReader(body))
	req.Header.Set("X-InferBraid-Service-ID", "dp-a")
	req.Header.Set("X-InferBraid-Release-Group", group)
	req.TLS = &tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{{Raw: certs.Client.Certificate[0]}},
	}
	res := httptest.NewRecorder()
	handleTelemetryIngest(res, req, store, runtime)
	return res
}

func terminalEvent(id, instanceID, releaseGroup string) plugin.Event {
	return plugin.Event{
		Type: "request.completed", RequestID: id,
		Payload: map[string]any{
			"event": "request.completed", "hostRequestId": id,
			"instanceId": instanceID, "releaseGroup": releaseGroup,
			"namespace": "default", "status": 200, "result": "completed",
			"tsUnixMs": int64(1_700_000_000_000),
		},
	}
}

func TestTelemetryIngestLimitsAndPeerIdentityBinding(t *testing.T) {
	t.Parallel()
	store, err := telemetry.OpenSQLite(telemetry.SQLiteOptions{Path: filepath.Join(t.TempDir(), "ingest.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	runtime := &controlPlaneRuntime{group: "group-a"}
	certs := testutil.NewTestCertificates(t)
	if got := ingestCall(certs, store, runtime, bytes.Repeat([]byte("a"), maxTelemetryIngestBody+1), "group-a"); got.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d", got.Code)
	}
	tooMany, err := json.Marshal(telemetryIngestRequest{Events: make([]plugin.Event, maxTelemetryIngestEvents+1)})
	if err != nil {
		t.Fatal(err)
	}
	if got := ingestCall(certs, store, runtime, tooMany, "group-a"); got.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized batch status = %d", got.Code)
	}
	if got := ingestCall(certs, store, runtime, []byte(`{"events":[]}`), "group-b"); got.Code != http.StatusForbidden {
		t.Fatalf("wrong release group status = %d", got.Code)
	}
	payload, err := json.Marshal(telemetryIngestRequest{Events: []plugin.Event{
		terminalEvent("req-1", "spoofed-instance", "spoofed-group"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := ingestCall(certs, store, runtime, payload, "group-a"); got.Code != http.StatusAccepted {
		t.Fatalf("ingest status = %d body=%s", got.Code, got.Body.String())
	}
	page, err := store.QueryLogs(context.Background(), telemetry.LogFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].InstanceID != "dp-a" || page.Items[0].ReleaseGroup != "group-a" ||
		page.Items[0].TSUnixMs != 1_700_000_000_000 {
		t.Fatalf("ingested row = %#v", page.Items)
	}
}

func TestSplitTelemetrySinkTimesOutAndCountsDropped(t *testing.T) {
	t.Parallel()
	certs := testutil.NewTestCertificates(t)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second): // Bounded so server.Close never waits forever.
		}
	}))
	server.TLS = certs.ServerTLSConfig()
	server.StartTLS()
	t.Cleanup(server.Close)
	plane := &splitDataPlane{
		options: ServeOptions{
			ServiceID: "dp-a", ReleaseGroup: "group-a",
			TLSCertFile: certs.ClientCertPath, TLSKeyFile: certs.ClientKeyPath,
			TLSCAFile: certs.CAPath, WriteTimeout: 30 * time.Second,
		},
		urls: []string{server.URL},
	}
	sink := &splitTelemetrySink{plane: plane}
	start := time.Now()
	err := sink.WriteBatch(context.Background(), []plugin.Event{terminalEvent("req-1", "", "")})
	if err == nil {
		t.Fatal("unreachable ingest must return an error without blocking inference")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("sink blocked for %s, want the 2s timeout", elapsed)
	}
	if got := sink.DroppedCount(); got != 1 {
		t.Fatalf("dropped = %d, want 1", got)
	}
}
