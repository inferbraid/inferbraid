package integration_test

import (
	"bytes"
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestSplitIdleRestartSQLite(t *testing.T) {
	certs := testutil.NewTestCertificates(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.db")
	opts := app.ServeOptions{
		Mode: "cp", Production: true, StoreDSN: "sqlite://" + path, ReleaseGroup: integrationGroup,
		TLSCertFile: certs.ServerCertPath, TLSKeyFile: certs.ServerKeyPath, TLSCAFile: certs.CAPath,
		WrappingKeyFile: writeFixture(t, dir, "wrapping.key", bytes.Repeat([]byte{0x42}, 32)),
		AdminTokenFile:  writeFixture(t, dir, "admin.token", []byte(adminToken)),
	}
	probe := mtlsClient(certs.ClientTLSConfigWithURIs(t, peerURI+"probe"))
	cp, admin, _ := startControlProcess(t, opts, "cp-idle")
	waitProcessStatus(t, probe, admin+"/readyz", cp, http.StatusOK)
	// Let both one-second expiry loops run without any DP or Admin writes.
	time.Sleep(2200 * time.Millisecond)
	stopProcess(t, cp)
	st, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := st.List(t.Context(), store.ListFilter{})
	_ = st.Close(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("idle CP wrote %d objects, first key: %+v", len(rows), rows[0].Key)
	}

	cp, admin, control := startControlProcess(t, opts, "cp-idle")
	waitProcessStatus(t, probe, admin+"/readyz", cp, http.StatusOK)
	// Once a real session exists the next restart must still require a witness.
	dp := mtlsClient(certs.ClientTLSConfigWithURIs(t, dpPeerURI(integrationGroup, "dp-1")))
	openStalledSession(t, dp, control, "dp-1")
	stopProcess(t, cp)
	cp, admin, _ = startControlProcess(t, opts, "cp-idle")
	waitProcessStatus(t, probe, admin+"/readyz", cp, http.StatusServiceUnavailable)
	stopProcess(t, cp)
}
