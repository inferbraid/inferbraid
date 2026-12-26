package full_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

// TestRateLimitDelivery is driven by examples/plugins/redis-rate-limit/run.sh.
func TestRateLimitDelivery(t *testing.T) {
	binary := os.Getenv("IB_LIMITER_BINARY")
	if binary == "" {
		t.Skip("run the redis-rate-limit delivery demo with its built plugin")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "admit.sock")
	plugins := make([]map[string]any, 0, 2)
	for i, limit := range []string{"1", "4"} {
		sock := socket
		if i == 1 {
			sock += "2"
		}
		plugins = append(plugins, map[string]any{"name": "admit", "version": fmt.Sprintf("v%d", i+1), "implementationId": fmt.Sprintf("example/admit/v%d", i+1), "category": "l1", "stages": []string{"RequestAdmit"}, "socket": sock})
		cmd := exec.CommandContext(t.Context(), binary, "--socket", sock, "--version", fmt.Sprintf("admit@v%d", i+1), "--max-concurrent", limit) //nolint:gosec // locally built example
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		awaitGovernance(t, func() bool { _, err := os.Stat(sock); return err == nil })
	}
	catalog := filepath.Join(dir, "catalog.json")
	raw, err := developmentCatalog(plugins)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalog, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	process := startFullProcess(t, tempStore(t), func(opt *app.ServeOptions) { opt.DevelopmentPlugins = true; opt.PluginCatalogFile = catalog })
	t.Cleanup(func() { process.stop(t) })
	barrier := mockopenai.NewBarrier()
	defer barrier.Release()
	a := mockopenai.New(mockopenai.WithFinalFrameBarrier(barrier))
	b := mockopenai.New()
	client := &http.Client{Timeout: 15 * time.Second}
	set := putFullDeclarations(t, client, process.admin, startMock(t, a), startMock(t, b), "self_hosted")
	const ns = "/admin/v1/namespaces/default"
	publish := func(id, base string, sel []adminv1.ResourceSelection) string {
		t.Helper()
		resp := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases", "", adminv1.ReleaseRequest{RequestID: id, BaseRevision: base, ReleaseGroup: fullGroup, Selections: sel})
		defer func() { _ = resp.Body.Close() }()
		var release adminv1.Release
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, &release); err != nil || resp.StatusCode != 202 {
			t.Fatalf("%s: %d %v %s", id, resp.StatusCode, err, body)
		}
		waitAdmitted(t, client, process.admin, release.CandidateRevision)
		t.Log(id, release.CandidateRevision)
		return release.CandidateRevision
	}
	configure := func(version string, limit int) []adminv1.ResourceSelection {
		t.Helper()
		rev := putDeclaration(t, client, process.admin+ns+"/plugins/admit/versions/"+version, "", adminv1.PluginVersionSpec{Category: "l1", Carrier: "grpc", ImplementationID: "example/admit/" + version, Stages: []string{"RequestAdmit"}})
		cfg := json.RawMessage(fmt.Sprintf(`{"namespace":"default","maxRpm":100,"maxConcurrent":%d}`, limit))
		route := adminv1.ModelRouteSpec{Model: "mock-gpt", OperationID: "openai.chat", Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}}, RequestAdmitPipeline: []adminv1.PluginMount{{Active: "admit@" + version, Config: cfg}}}
		set.route = putDeclaration(t, client, process.admin+ns+"/entries/chat/routes/mock-gpt", set.route, route)
		// Rollback must replay the exact selected declarations, excluding unused pool-b.
		selected := slices.DeleteFunc(selections(set), func(v adminv1.ResourceSelection) bool { return v.Kind == "BackendPool" && v.Name == "pool-b" })
		return append(selected, adminv1.ResourceSelection{Namespace: "default", Kind: "PluginVersion", Name: "admit@" + version, Revision: rev})
	}
	first := configure("v1", 1)
	v1 := publish("install", "", first)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, process.dataURL+"/v1/chat/completions", strings.NewReader(`{"model":"mock-gpt","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = fullHost
	req.Header.Set("Authorization", "Bearer "+fullAPIKey)
	req.Header.Set("Content-Type", "application/json")
	stream, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Body.Close() }()
	select {
	case <-barrier.Reached():
	case <-time.After(5 * time.Second):
		t.Fatalf("stream did not reach barrier: %d", stream.StatusCode)
	}
	check := func(want int, calls int64) {
		t.Helper()
		resp := chat(t, client, process.dataURL)
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != want || a.ChatRequests.Load() != calls || b.ChatRequests.Load() != 0 {
			t.Fatalf("status=%d calls=%d/%d body=%s err=%v", resp.StatusCode, a.ChatRequests.Load(), b.ChatRequests.Load(), body, err)
		}
	}
	check(429, 1)
	_ = stream.Body.Close()
	select {
	case <-a.Cancellations():
	case <-time.After(5 * time.Second):
		t.Fatal("upstream did not observe cancellation")
	}
	// Keep the previous version declaration in the replacement, mounting only v2.
	next := append(configure("v2", 4), first[len(first)-1])
	v2 := publish("upgrade", v1, next)
	check(200, 2)
	rollback := publish("rollback", v2, first)
	if rollback == v1 || rollback == v2 {
		t.Fatal("rollback reused a revision")
	}
	check(200, 3)
}
