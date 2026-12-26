package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	api "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/telemetry"
	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	"github.com/inferbraid/inferbraid/internal/testutil"
)

func TestA3ScopedEvidence(t *testing.T) {
	for _, mode := range []string{"merged", "cp"} {
		t.Run(mode, func(t *testing.T) {
			opt := ServeOptions{Mode: mode, AdminToken: "root", AdminGrantsFile: t.TempDir() + "/grants.json"}
			if err := os.WriteFile(opt.AdminGrantsFile, []byte(`[{"token":"reader","subject":"fixture","permissions":["telemetry.logs.read"],"namespaces":["a"],"releaseGroups":["group-a"]}]`), 0o600); err != nil {
				t.Fatal(err)
			}
			s := admin.New(nil, nil)
			if err := bindRestricted(s, opt); err != nil {
				t.Fatal(err)
			}
			store := startEvidence(t.Context(), &opt, nil)
			s.Executions = store
			f := api.ExecutionFact{Namespace: "a", RequestID: "id", AttemptID: "id/attempt/1", Revision: "pinned", Observed: time.Now().UnixMilli()}
			var base http.Handler
			if mode == "cp" {
				runtime := &controlPlaneRuntime{group: "group-a", evidence: store, adminToken: "root"}
				base = cpAdminHandler(s.Handler(), runtime, declarationVersions{})
				db, err := telemetry.OpenSQLite(telemetry.SQLiteOptions{Path: t.TempDir() + "/log.db"})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close(t.Context()) }()
				f.InstanceID = "forged"
				f.ReleaseGroup = "forged"
				raw, _ := json.Marshal(telemetryIngestRequest{Facts: []api.ExecutionFact{f}})
				if res := ingestCall(testutil.NewTestCertificates(t), db, runtime, raw, "group-a"); res.Code != 202 {
					t.Fatal(res.Code)
				}
			} else {
				base = mergedAdminHandler(s.Handler(), nil, declarationVersions{})
				tr := attribution.Trace{Buffer: opt.Attribution}
				for _, phase := range []string{"dispatch", "engine_lookup", "dispatch_result"} {
					record := attribution.Record{Namespace: "a", ReleaseGroup: "group-a", RequestID: "id", AttemptID: f.AttemptID, Revision: "pinned", Phase: phase}
					if phase == "engine_lookup" {
						record.SignalName, record.SignalSource, record.EndpointGeneration = "private-metric", "private-source", "private-generation"
						record.SignalAgeKnown, record.SignalAgeMillis = true, 123
					}
					tr.Publish(record)
				}
				deadline := time.Now().Add(time.Second)
				for len(store.Executions("a", "group-a", "id", "").Items) < 3 && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if p := store.Executions("a", "group-a", "id", ""); len(p.Items) != 3 || p.Items[0].DurationUs == nil {
					t.Fatal(p)
				}
			}
			f.Namespace = "hidden"
			f.ReleaseGroup = "group-a"
			f.Revision = "foreign"
			store.Append(f)
			ts := httptest.NewServer(newAdminSurfaceWithOptions(s, base, "root", "", true, true))
			defer ts.Close()
			for _, tc := range []struct {
				query string
				code  int
				pin   bool
			}{
				{"namespace=a&releaseGroup=group-a&requestId=id&attemptId=id/attempt/1", 200, true},
				{"namespace=a&releaseGroup=group-a&requestId=id&attemptId=id/attempt/2", 200, false},
				{"namespace=a&releaseGroup=group-a&requestId=absent", 200, false},
				{"namespace=a&releaseGroup=group-a&requestId=id&attemptId=other/attempt/1", 400, false},
				{"namespace=hidden&releaseGroup=group-a&requestId=id", 403, false},
				{"namespace=a&releaseGroup=other&requestId=id", 403, false},
				{"requestId=id", 403, false},
			} {
				req, _ := http.NewRequestWithContext(t.Context(), "GET", ts.URL+"/admin/v1/telemetry/executions?"+tc.query, nil)
				req.Header.Set("Authorization", "Bearer reader")
				res, err := ts.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				var raw json.RawMessage
				err = json.NewDecoder(res.Body).Decode(&raw)
				_ = res.Body.Close()
				if mode == "merged" && (strings.Contains(string(raw), "engine_lookup") != tc.pin || strings.Contains(string(raw), "private-") || strings.Contains(string(raw), "signalAge")) {
					t.Fatalf("unexpected engine projection: %s", raw)
				}
				if err != nil || res.StatusCode != tc.code || strings.Contains(string(raw), "foreign") || strings.Contains(string(raw), "forged") || strings.Contains(string(raw), "pinned") != tc.pin {
					t.Errorf("%s %d %s %v", tc.query, res.StatusCode, raw, err)
				}
			}
		})
	}
}
