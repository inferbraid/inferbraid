package full_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func quotaProcess(t *testing.T, program string, args ...string) func() {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), program, args...) //nolint:gosec // isolated integration binaries
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	t.Cleanup(stop)
	return stop
}

func quotaGateway(t *testing.T, client *http.Client, addr, upstream, version, binary string) *fullProcess {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "quota.sock")
	config := filepath.Join(dir, "config.json")
	policy := fmt.Sprintf(`{"redis":%q,"namespace":"default","maxRpm":10,"maxConcurrent":1,"leaseTtlMs":2600}`, addr)
	if err := os.WriteFile(config, []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	id := "rrl@" + version
	impl := "example/rrl/" + version
	quotaProcess(t, binary, "--socket", socket, "--config", config, "--version", id)
	awaitGovernance(t, func() bool { _, err := os.Stat(socket); return err == nil })
	p := startQuotaHost(t, dir, version, impl)
	set := putFullDeclarations(t, client, p.admin, upstream, upstream, "self_hosted")
	publishQuota(t, client, p, &set, registerQuota(t, client, p, version, impl), "pool-a", "")
	return p
}

func startQuotaHost(t *testing.T, dir, version, impl string) *fullProcess {
	t.Helper()
	catalog := filepath.Join(dir, "catalog.json")
	var entries []map[string]any
	add := func(name, v, id, category, stage, socket string) {
		entries = append(entries, map[string]any{"name": name, "version": v, "implementationId": id, "category": category, "stages": []string{stage}, "socket": filepath.Join(dir, socket)})
	}
	add("rrl", version, impl, "l1", "RequestAdmit", "quota.sock")
	continuous := os.Getenv("IB_QUOTA_PROBE") == dir
	if continuous {
		add("rrl", "v2", "example/rrl/v2", "l1", "RequestAdmit", "second.sock")
		for _, v := range []string{"1", "2"} {
			add("stream-score", "v"+v, "example/stream-score/"+v, "l2", "Score", "score"+v+".sock")
		}
		for _, name := range continuousSinks {
			add(name, "v1", "example/"+name+"/1", "observer", "ConsumeEvents", name+".sock")
		}
	}
	manifest, err := developmentCatalog(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalog, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	p := startFullProcess(t, tempStore(t), func(opt *app.ServeOptions) {
		opt.DevelopmentPlugins = true
		opt.PluginCatalogFile = catalog
		opt.EnableTelemetry = continuous
		opt.WriteTimeout = 20 * time.Second
	})
	t.Cleanup(func() { p.stop(t) })
	return p
}

func registerQuota(t *testing.T, client *http.Client, p *fullProcess, version, impl string) adminv1.ResourceSelection {
	t.Helper()
	ns := p.admin + "/admin/v1/namespaces/default"
	rev := putDeclaration(t, client, ns+"/plugins/rrl/versions/"+version, "", adminv1.PluginVersionSpec{Category: "l1", Carrier: "grpc", ImplementationID: impl, Stages: []string{"RequestAdmit"}})
	return adminv1.ResourceSelection{Kind: "PluginVersion", Namespace: "default", Name: "rrl@" + version, Revision: rev}
}

func publishQuota(t *testing.T, client *http.Client, p *fullProcess, set *declarationSet, plugin adminv1.ResourceSelection, pool, base string) string {
	t.Helper()
	req := quotaRequest(t, client, p, set, plugin, pool, base)
	return submitQuota(t, client, p, req)
}

func quotaRequest(t *testing.T, client *http.Client, p *fullProcess, set *declarationSet, plugin adminv1.ResourceSelection, pool, base string) adminv1.ReleaseRequest {
	t.Helper()
	ns := p.admin + "/admin/v1/namespaces/default"
	set.route = putDeclaration(t, client, ns+"/entries/chat/routes/mock-gpt", set.route, adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat", Targets: []adminv1.RouteTarget{{Pool: pool, Weight: 100}}, RequestAdmitPipeline: []adminv1.PluginMount{{Active: plugin.Name, Config: json.RawMessage(`{"namespace":"default","maxRpm":10,"maxConcurrent":1,"leaseTtlMs":2600}`)}},
	})
	return adminv1.ReleaseRequest{
		RequestID: "redis-" + pool, BaseRevision: base, ReleaseGroup: fullGroup,
		Selections: append(selections(*set), plugin),
	}
}
func submitQuota(t *testing.T, client *http.Client, p *fullProcess, req adminv1.ReleaseRequest) string {
	t.Helper()
	target := p.admin + "/admin/v1/releases"
	preview := adminRequest(t, client, http.MethodPost, target+"/preview", "", adminv1.PreviewRequest{
		RequestID: req.RequestID, BaseRevision: req.BaseRevision, ReleaseGroup: req.ReleaseGroup, Selections: req.Selections,
	})
	defer preview.Body.Close()
	var candidate adminv1.PreviewResponse
	if err := json.NewDecoder(preview.Body).Decode(&candidate); err != nil || preview.StatusCode != http.StatusOK || candidate.Plan.Revision == "" || candidate.PreviewRef == "" {
		t.Fatalf("quota preview status=%d err=%v", preview.StatusCode, err)
	}
	req.PreviewRef = candidate.PreviewRef
	result := adminRequest(t, client, http.MethodPost, target, "", req)
	defer result.Body.Close()
	var release adminv1.Release
	if err := json.NewDecoder(result.Body).Decode(&release); err != nil || result.StatusCode != 202 {
		t.Fatalf("release %d %+v err %v", result.StatusCode, release, err)
	}
	if release.CandidateRevision != candidate.Plan.Revision || release.RequestID != req.RequestID {
		t.Fatalf("release does not match preview: request=%q revision=%q", release.RequestID, release.CandidateRevision)
	}
	waitAdmitted(t, client, p.admin, release.CandidateRevision)
	return release.CandidateRevision
}

// TestSharedRedisGateways is opt-in because the fixture builds a separate module.
func TestSharedRedisGateways(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("IB_REDIS_E2E") != "1" {
		t.Skip("run the isolated Linux Redis fixture")
	}
	addr, stop := startQuotaRedis(t)
	barrier := mockopenai.NewBarrier()
	defer barrier.Release()
	upstream := mockopenai.New(mockopenai.WithFinalFrameBarrier(barrier))
	url := startMock(t, upstream)
	client := &http.Client{Timeout: 10 * time.Second}
	a := quotaGateway(t, client, addr, url, "v1", "/previous")
	b := quotaGateway(t, client, addr, url, "v2", "/rrl")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.dataURL+"/v1/chat/completions", strings.NewReader(`{"model":"mock-gpt","stream":true,"messages":[{"role":"user","content":"hold"}]}`))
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
	defer stream.Body.Close()
	if stream.StatusCode != 200 {
		t.Fatalf("stream status %d", stream.StatusCode)
	}
	select {
	case <-barrier.Reached():
	case <-time.After(2 * time.Second):
		t.Fatal("no stream")
	}
	// Exceed the initial lease and require renewals to preserve the shared limit.
	time.Sleep(3 * time.Second)
	send := func() int { resp := chat(t, client, b.dataURL); _ = resp.Body.Close(); return resp.StatusCode }
	if got := send(); got != 429 || upstream.ChatRequests.Load() != 1 {
		t.Fatalf("held status=%d calls=%d", got, upstream.ChatRequests.Load())
	}
	cancel()
	select {
	case <-upstream.Cancellations():
	case <-time.After(time.Second):
		t.Fatal("cancellation did not reach upstream")
	}
	deadline := time.Now().Add(time.Second)
	for {
		got := send()
		if got == 200 {
			break
		}
		if got != 429 || time.Now().After(deadline) {
			t.Fatalf("release status=%d", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if got := send(); got != 503 || upstream.ChatRequests.Load() != 2 {
		t.Fatalf("outage status=%d calls=%d", got, upstream.ChatRequests.Load())
	}
}

func startQuotaRedis(t *testing.T) (addr string, stop func()) {
	t.Helper()
	addr = reserveAddress(t)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	stop = quotaProcess(t, "redis-server", "--bind", "127.0.0.1", "--port", port, "--dir", t.TempDir(), "--appendonly", "no", "--save", "")
	awaitGovernance(t, func() bool {
		d := net.Dialer{Timeout: 50 * time.Millisecond}
		conn, err := d.DialContext(t.Context(), "tcp", addr)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	})
	return addr, stop
}
