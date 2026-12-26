package full_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

// Cross-built Linux test containers may supply the unmodified scaffold binary.
func scaffoldBinary(t *testing.T) string {
	t.Helper()
	if binary := os.Getenv("IB_SCAFFOLD_BINARY"); binary != "" {
		return binary
	}
	dir := filepath.Join(t.TempDir(), "generated scorer")
	initCmd := exec.CommandContext(t.Context(), "../../../scripts/plugin-tool.sh", "init", "demo-score", dir)
	if output, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("generate scorer: %v: %s", err, output)
	}
	binary := filepath.Join(dir, "scorer")
	build := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-o", binary, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOWORK=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build scorer: %v: %s", err, output)
	}
	return binary
}

// Observe the actual aggregate without changing the picker decision.
type scaffoldPicker struct {
	testExternalPicker
	calls atomic.Int64
}

func (p *scaffoldPicker) Pick(ctx context.Context, req *pluginv1.L2DecisionRequest) (*pluginv1.PickResponse, error) {
	for _, score := range req.GetAggregatedScores() {
		if score.GetCandidateId() == "preferred" && score.GetScore() == 1 {
			p.calls.Add(1)
		}
	}
	return p.testExternalPicker.Pick(ctx, req)
}

func TestScaffoldScoreRelease(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	scoreSocket, pickSocket := filepath.Join(dir, "s"), filepath.Join(dir, "p")
	cmd := exec.CommandContext(t.Context(), scaffoldBinary(t), "-socket", scoreSocket) //nolint:gosec // locally generated scorer
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	awaitGovernance(t, func() bool { _, err := os.Stat(scoreSocket); return err == nil })
	picker := &scaffoldPicker{}
	serveProtoPlugin(t, pickSocket, func(server *grpc.Server) {
		pluginv1.RegisterPluginInfoServer(server, picker)
		pluginv1.RegisterL2Server(server, picker)
	})
	catalogFile := filepath.Join(dir, "plugins.json")
	raw, err := developmentCatalog([]map[string]any{{
		"name": "demo-score", "version": "v1", "implementationId": "example/demo-score/1",
		"category": "l2", "stages": []string{"Score"}, "socket": scoreSocket,
	}, {
		"name": "demo-pick", "version": "v1", "implementationId": "example/picker/1",
		"category": "l2", "stages": []string{"Pick"}, "socket": pickSocket,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalogFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	storePath := tempStore(t)
	process := startFullProcess(t, storePath, func(opt *app.ServeOptions) {
		opt.DevelopmentPlugins = true
		opt.PluginCatalogFile = catalogFile
	})
	t.Cleanup(func() { process.stop(t) })

	first, preferred := mockopenai.New(), mockopenai.New()
	firstURL, preferredURL := startMock(t, first), startMock(t, preferred)
	client := &http.Client{Timeout: 5 * time.Second}
	set := putFullDeclarations(t, client, process.admin, firstURL, preferredURL, "self_hosted")
	baseline := publishPlan(t, client, process.admin, "scaffold-baseline", "", set)
	waitAdmitted(t, client, process.admin, baseline.CandidateRevision)

	const ns = "/admin/v1/namespaces/default"
	scoreRev := putDeclaration(t, client, process.admin+ns+"/plugins/demo-score/versions/v1", "", adminv1.PluginVersionSpec{
		Category: "l2", Carrier: "grpc", ImplementationID: "example/demo-score/1", Stages: []string{"Score"},
	})
	pickRev := putDeclaration(t, client, process.admin+ns+"/plugins/demo-pick/versions/v1", "", adminv1.PluginVersionSpec{
		Category: "l2", Carrier: "grpc", ImplementationID: "example/picker/1", Stages: []string{"Pick"},
	})
	poolURL := process.admin + ns + "/pools/pool-a"
	poolSpec := func(config string) adminv1.BackendPoolSpec {
		return adminv1.BackendPoolSpec{
			Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}, UpstreamAuth: "none",
			Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
			StaticEndpoints: []adminv1.Endpoint{
				{ID: "first", Generation: "1", Address: firstURL, Selectable: true, Capabilities: map[string]string{"role": "prefill"}},
				{ID: "preferred", Generation: "1", Address: preferredURL, Selectable: true, Capabilities: map[string]string{"role": "decode"}},
			},
			L2Pipeline: adminv1.StagePipeline{
				Score: []adminv1.PluginMount{{Active: "demo-score@v1", Config: json.RawMessage(config)}},
				Pick:  []adminv1.PluginMount{{Active: "demo-pick@v1", Config: json.RawMessage(`{"mode":"highest"}`)}},
			},
		}
	}
	submit := func(id, base, config string) adminv1.Release {
		t.Helper()
		set.poolA = putDeclaration(t, client, poolURL, set.poolA, poolSpec(config))
		sel := append(selections(set),
			adminv1.ResourceSelection{Kind: "PluginVersion", Namespace: "default", Name: "demo-score@v1", Revision: scoreRev},
			adminv1.ResourceSelection{Kind: "PluginVersion", Namespace: "default", Name: "demo-pick@v1", Revision: pickRev},
		)
		relResp := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases", "", adminv1.ReleaseRequest{
			RequestID: id, ReleaseGroup: fullGroup,
			BaseRevision: base, Selections: sel,
		})
		var rel adminv1.Release
		if err := json.NewDecoder(relResp.Body).Decode(&rel); err != nil {
			t.Fatal(err)
		}
		_ = relResp.Body.Close()
		if relResp.StatusCode != http.StatusAccepted {
			t.Fatalf("submit release status = %d release=%+v", relResp.StatusCode, rel)
		}
		return rel
	}

	active := submit("scaffold-good", baseline.CandidateRevision, `{"preferredId":"preferred","weight":1,"optional":false}`)
	waitAdmitted(t, client, process.admin, active.CandidateRevision)
	readRelease := func(id string) adminv1.Release {
		t.Helper()
		resp := adminRequest(t, client, http.MethodGet, process.admin+"/admin/v1/releases/"+id, "", nil)
		defer resp.Body.Close()
		var rel adminv1.Release
		if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("read release %s: %s %v", id, resp.Status, err)
		}
		return rel
	}
	t.Logf("active history: %+v", readRelease(active.ID).History)
	var want int64
	check := func() {
		want++
		t.Helper()
		resp := chat(t, client, process.dataURL)
		_ = resp.Body.Close()
		t.Logf("status=%d first=%d preferred=%d", resp.StatusCode, first.ChatRequests.Load(), preferred.ChatRequests.Load())
		if resp.StatusCode != http.StatusOK || picker.calls.Load() != want || first.ChatRequests.Load() != 0 || preferred.ChatRequests.Load() != want {
			t.Fatalf("status=%s first=%d preferred=%d", resp.Status, first.ChatRequests.Load(), preferred.ChatRequests.Load())
		}
	}
	check()
	for _, raw := range []string{
		`{"preferredId":"preferred","preferredId":"first"}`,
		`{"preferredId":"preferred","preferred\u0049d":"first"}`,
		`{"preferredId":"first","weight":0,"weight":1}`,
		`{"preferredId":"first","nested":[{"a":0,"a":1}]}`,
	} {
		resp := adminRequest(t, client, http.MethodPut, poolURL, set.poolA, poolSpec(raw))
		var failure adminv1.APIError
		err := json.NewDecoder(resp.Body).Decode(&failure)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusBadRequest || !strings.Contains(failure.Message, "duplicate JSON") {
			t.Fatalf("ambiguous PUT: %s %+v %v", resp.Status, failure, err)
		}
		got := adminRequest(t, client, http.MethodGet, poolURL, "", nil)
		var pool adminv1.BackendPool
		err = json.NewDecoder(got.Body).Decode(&pool)
		_ = got.Body.Close()
		if err != nil || got.StatusCode != http.StatusOK || pool.Meta.Revision != set.poolA || len(pool.Spec.L2Pipeline.Score) != 1 || !strings.Contains(string(pool.Spec.L2Pipeline.Score[0].Config), `"preferredId":"preferred"`) {
			t.Fatalf("draft changed after rejected PUT: %s %v", pool.Meta.Revision, err)
		}
		t.Logf("ambiguous PUT=%d unchanged draft=%s", resp.StatusCode, pool.Meta.Revision)
		waitAdmitted(t, client, process.admin, active.CandidateRevision)
		check()
	}
	for _, tc := range []struct{ id, config string }{
		{"scaffold-empty", `{}`},
		{"scaffold-unknown", `{"preferredId":"first","extra":true}`},
	} {
		failed := submit(tc.id, active.CandidateRevision, tc.config)
		awaitGovernance(t, func() bool {
			failed = readRelease(failed.ID)
			return failed.State == "Failed"
		})
		n := len(failed.History)
		// Admin intentionally omits raw failure details. Verify the cause against
		// the test-owned ledger without returning the reason through Admin.
		var ledger struct {
			Releases map[string]struct{ FailureReason string }
		}
		if err := json.Unmarshal(fixtureLedger(t, storePath), &ledger); err != nil {
			t.Fatal(err)
		}
		reason := ledger.Releases[failed.ID].FailureReason
		if n < 2 || failed.History[n-2].Status != "Warming" || failed.History[n-1].Reason != "" || !strings.Contains(reason, "external plugin rejected mount config") {
			t.Fatalf("unexpected failure: %+v", failed.History)
		}
		t.Logf("failed candidate: %+v", failed.History)
		waitAdmitted(t, client, process.admin, active.CandidateRevision)
		check()
	}
}
