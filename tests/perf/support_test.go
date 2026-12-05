package perf_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
	"github.com/inferbraid/inferbraid/tests/perf"
)

const (
	perfAdminToken = "test-token"
	perfAPIKey     = "perf-baseline-key" //nolint:gosec // Deliberately fake local credential.
	perfHost       = "perf.example.test"
	perfGroup      = "perf-baseline"
)

func envInt(name string, fallback int) int {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func loadParams() (requests, concurrency, carrierIters int) {
	return envInt("INFERBRAID_PERF_REQUESTS", 40),
		envInt("INFERBRAID_PERF_CONCURRENCY", 8),
		envInt("INFERBRAID_PERF_CARRIER_ITERS", 200)
}

func templatePath() string {
	return filepath.Join("testdata", "report_template.md")
}

type serveProcess struct {
	cancel  context.CancelFunc
	errCh   <-chan error
	dataURL string
	admin   string
	stopped bool
}

func startMerged(t *testing.T, storePath, upstream string) *serveProcess {
	t.Helper()
	dataAddr := reserveAddress(t)
	adminAddr := reserveAddress(t)
	// Keep the metrics server goroutine alive for the fixture lifetime.
	metricsAddr := reserveAddress(t)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- app.Serve(ctx, app.ServeOptions{
			StoreDSN:      "sqlite://" + storePath,
			Listen:        dataAddr,
			AdminListen:   adminAddr,
			MetricsAddr:   metricsAddr,
			ReleaseGroup:  perfGroup,
			Upstream:      upstream,
			ReadTimeout:   10 * time.Second,
			WriteTimeout:  10 * time.Second,
			AllowLoopback: true,
			AdminToken:    perfAdminToken,
		})
	}()
	process := &serveProcess{
		cancel: cancel, errCh: errCh,
		dataURL: "http://" + dataAddr, admin: "http://" + adminAddr,
	}
	client := &http.Client{Timeout: time.Second}
	waitHTTP(t, client, process.admin+"/healthz")
	waitHTTP(t, client, process.dataURL+"/healthz")
	return process
}

func (p *serveProcess) stop(t *testing.T) {
	t.Helper()
	if p == nil || p.stopped {
		return
	}
	p.stopped = true
	p.cancel()
	select {
	case err := <-p.errCh:
		if err != nil {
			t.Fatalf("serve exit: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("serve did not stop")
	}
}

func reserveAddress(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func startMock(t *testing.T, mock *mockopenai.Server) string {
	t.Helper()
	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: mock.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	return "http://" + listener.Addr().String()
}

func startH2C(t *testing.T, handler http.Handler) string {
	t.Helper()
	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{
		Handler:           h2c.NewHandler(handler, &http2.Server{}),
		ReadHeaderTimeout: time.Second,
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
		_ = listener.Close()
	})
	return "http://" + listener.Addr().String()
}

type dialCountingTransport struct {
	base  *http.Transport
	dials atomic.Int64
}

func newReuseClient() (*http.Client, *dialCountingTransport) {
	base := &http.Transport{
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 64,
		IdleConnTimeout:     30 * time.Second,
		ForceAttemptHTTP2:   false,
	}
	wrapped := &dialCountingTransport{base: base}
	base.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		wrapped.dials.Add(1)
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, addr)
	}
	return &http.Client{Transport: base, Timeout: 15 * time.Second}, wrapped
}

func (d *dialCountingTransport) DialCount() int64 { return d.dials.Load() }

func newH2CClient() *http.Client {
	return &http.Client{
		Transport: &http2.Transport{
			AllowHTTP: true,
			DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, network, addr)
			},
		},
		Timeout: 15 * time.Second,
	}
}

func waitHTTP(t *testing.T, client *http.Client, target string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", target)
}

func adminRequest(t *testing.T, client *http.Client, method, target, ifMatch string, value any) *http.Response {
	t.Helper()
	var body io.Reader
	if value != nil {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(context.Background(), method, target, body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+perfAdminToken)
	request.Header.Set("Content-Type", "application/json")
	if ifMatch != "" {
		request.Header.Set("If-Match", ifMatch)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func putDeclaration(t *testing.T, client *http.Client, target, ifMatch string, value any) string {
	t.Helper()
	response := adminRequest(t, client, http.MethodPut, target, ifMatch, value)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("%s status=%d body=%s", target, response.StatusCode, body)
	}
	var result struct {
		Meta adminv1.ResourceMeta `json:"meta"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	return result.Meta.Revision
}

type declarationSet struct {
	entry string
	route string
	poolA string
	poolB string
}

func putPerfDeclarations(
	t *testing.T,
	client *http.Client,
	adminURL, poolAURL, poolBURL string,
	twoEndpoints bool,
) declarationSet {
	t.Helper()
	authConfig := json.RawMessage(fmt.Sprintf(`{"keys":{%q:"perf-user"}}`, perfAPIKey))
	entry := struct {
		adminv1.EntrySpec
		AuthMode string `json:"authMode"`
	}{
		EntrySpec: adminv1.EntrySpec{
			ReleaseGroup: perfGroup,
			Listener:     "data",
			Host:         perfHost,
			PathPrefix:   "/",
			MatchMode:    "by_model",
			Protocol:     adminv1.PluginMount{Active: "openai-chat@builtin"},
			PrimaryAuth:  &adminv1.PluginMount{Active: "api-key@builtin", Config: authConfig},
		},
		AuthMode: "public",
	}
	endpoints := []adminv1.Endpoint{
		{ID: "a-1", Generation: "g1", Address: poolAURL, Selectable: true},
	}
	if twoEndpoints {
		endpoints = append(endpoints,
			adminv1.Endpoint{ID: "a-2", Generation: "g1", Address: poolAURL, Selectable: true},
		)
	}
	poolA := adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		UpstreamModel: "mock-a", UpstreamAuth: "none",
		Capabilities:    map[string]string{"operation": "openai.chat", "streaming": "true"},
		StaticEndpoints: endpoints,
	}
	poolB := adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		UpstreamModel: "mock-b", UpstreamAuth: "none",
		Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
		StaticEndpoints: []adminv1.Endpoint{
			{ID: "b-1", Generation: "g1", Address: poolBURL, Selectable: true},
		},
	}
	route := adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat",
		Targets: []adminv1.RouteTarget{
			{Pool: "pool-a", Weight: 100},
			{Pool: "pool-b", Weight: 0},
		},
	}
	return declarationSet{
		entry: putDeclaration(t, client, adminURL+"/admin/v1/namespaces/default/entries/chat", "", entry),
		route: putDeclaration(t, client, adminURL+"/admin/v1/namespaces/default/entries/chat/routes/mock-gpt", "", route),
		poolA: putDeclaration(t, client, adminURL+"/admin/v1/namespaces/default/pools/pool-a", "", poolA),
		poolB: putDeclaration(t, client, adminURL+"/admin/v1/namespaces/default/pools/pool-b", "", poolB),
	}
}

func selections(set declarationSet) []adminv1.ResourceSelection {
	return []adminv1.ResourceSelection{
		{Namespace: "default", Kind: "Entry", Name: "chat", Revision: set.entry},
		{Namespace: "default", Kind: "ModelRoute", Name: "mock-gpt", Revision: set.route},
		{Namespace: "default", Kind: "BackendPool", Name: "pool-a", Revision: set.poolA},
		{Namespace: "default", Kind: "BackendPool", Name: "pool-b", Revision: set.poolB},
	}
}

func publishPlan(
	t *testing.T,
	client *http.Client,
	adminURL, requestID, base string,
	set declarationSet,
) adminv1.Release {
	t.Helper()
	response := adminRequest(t, client, http.MethodPost, adminURL+"/admin/v1/releases", "",
		adminv1.ReleaseRequest{
			RequestID: requestID, ReleaseGroup: perfGroup,
			BaseRevision: base, Selections: selections(set),
		})
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("publish status=%d body=%s", response.StatusCode, body)
	}
	var release adminv1.Release
	if err := json.Unmarshal(body, &release); err != nil {
		t.Fatal(err)
	}
	return release
}

func waitAdmitted(t *testing.T, client *http.Client, adminURL, revision string) {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, adminURL+"/admin/v1/status", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err == nil {
			var status struct {
				CommittedRevision string `json:"committedRevision"`
				AppliedRevision   string `json:"appliedRevision"`
				Admitted          bool   `json:"admitted"`
			}
			decodeErr := json.NewDecoder(response.Body).Decode(&status)
			_ = response.Body.Close()
			if decodeErr == nil && response.StatusCode == http.StatusOK &&
				status.CommittedRevision == revision &&
				status.AppliedRevision == revision && status.Admitted {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("revision %q was not applied and admitted", revision)
}

func chatPayload(stream bool) []byte {
	return []byte(fmt.Sprintf(
		`{"model":"mock-gpt","stream":%t,"messages":[{"role":"user","content":"perf"}]}`,
		stream,
	))
}

func doChat(
	ctx context.Context,
	client *http.Client,
	dataURL, apiKey, host string,
	stream bool,
) perf.LatencySample {
	start := time.Now()
	request, err := http.NewRequestWithContext(
		ctx, http.MethodPost, dataURL+"/v1/chat/completions", bytes.NewReader(chatPayload(stream)),
	)
	if err != nil {
		return perf.LatencySample{Err: err}
	}
	if host != "" {
		request.Host = host
	}
	if apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+apiKey)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return perf.LatencySample{Total: time.Since(start), Err: err}
	}
	defer response.Body.Close()
	firstByte := time.Duration(0)
	buf := make([]byte, 1)
	n, readErr := response.Body.Read(buf)
	if n > 0 {
		firstByte = time.Since(start)
	}
	rest, _ := io.ReadAll(response.Body)
	total := time.Since(start)
	if readErr != nil && readErr != io.EOF {
		return perf.LatencySample{FirstByte: firstByte, Total: total, Err: readErr}
	}
	if response.StatusCode != http.StatusOK {
		return perf.LatencySample{
			FirstByte: firstByte, Total: total,
			Err: fmt.Errorf("status=%d body=%s", response.StatusCode, rest),
		}
	}
	if firstByte == 0 {
		firstByte = total
	}
	return perf.LatencySample{FirstByte: firstByte, Total: total}
}

func runLoad(
	t *testing.T,
	client *http.Client,
	dialer *dialCountingTransport,
	dataURL, apiKey, host string,
	requests, concurrency int,
	stream bool,
) (stats perf.Stats, marks *perf.Watermarks, peakRSS int64, cpuSeconds float64) {
	t.Helper()
	marks = &perf.Watermarks{}
	sampler := perf.StartSampler(15 * time.Millisecond)
	samples := make([]perf.LatencySample, requests)
	start := time.Now()

	jobs := make(chan int, requests)
	for i := range requests {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	workers := min(concurrency, requests)
	for range workers {
		wg.Go(func() {
			for idx := range jobs {
				marks.Enter()
				samples[idx] = doChat(context.Background(), client, dataURL, apiKey, host, stream)
				marks.Leave()
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(start)
	peakRSS, cpuSeconds = sampler.Stop()
	if dialer != nil {
		// Dial count is the connection-reuse signal (dials << N ⇒ reuse worked).
		marks.ObserveIdle(dialer.DialCount())
	}
	return perf.Summarize(samples, elapsed), marks, peakRSS, cpuSeconds
}
