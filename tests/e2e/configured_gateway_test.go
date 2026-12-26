package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"

	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

const (
	configuredAdminToken = "test-token"
	configuredAPIKey     = "configured-e2e-key" //nolint:gosec // Deliberately fake local E2E credential.
	configuredHost       = "chat.example.test"
)

func TestConfiguredGatewayE2E(t *testing.T) {
	finalA := mockopenai.NewBarrier()
	finalB := mockopenai.NewBarrier()
	poolA := mockopenai.New(
		mockopenai.WithInstanceID("pool-a"),
		mockopenai.WithUsage(mockopenai.Usage{}),
		mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: "revision-a"}),
		mockopenai.WithFinalFrameBarrier(finalA),
	)
	disabled := mockopenai.New(mockopenai.WithInstanceID("pool-a-disabled"))
	poolB := mockopenai.New(
		mockopenai.WithInstanceID("pool-b"),
		mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: "revision-b"}),
		mockopenai.WithFinalFrameBarrier(finalB),
	)
	poolAURL := startMock(t, poolA)
	disabledURL := startMock(t, disabled)
	poolBURL := startMock(t, poolB)

	storePath := filepath.Join(t.TempDir(), "configured.db")
	process := startConfiguredProcess(t, storePath)
	firstProcess := process
	t.Cleanup(func() { firstProcess.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}

	t.Run("rejects before a plan is applied and admitted", func(t *testing.T) {
		response := chat(context.Background(), t, client, process.dataURL, "wrong", false)
		defer response.Body.Close()
		if response.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", response.StatusCode)
		}
		if poolA.ChatRequests.Load()+poolB.ChatRequests.Load()+disabled.ChatRequests.Load() != 0 {
			t.Fatal("request without plan reached an upstream")
		}
	})

	revisions := putConfiguredDeclarations(t, client, process.adminURL, poolAURL, disabledURL, poolBURL)
	previewPlan(t, client, process.adminURL, "", revisions)
	releaseA := publishPlan(t, client, process.adminURL, "configured-a", "", revisions)
	waitAdmitted(t, client, process.adminURL, releaseA.CandidateRevision)

	t.Run("routes revision A only to the selectable weighted endpoint", func(t *testing.T) {
		response := chat(context.Background(), t, client, process.dataURL, configuredAPIKey, false)
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(response.Body)
			t.Fatalf("status = %d body=%s", response.StatusCode, body)
		}
		var result struct {
			Model string `json:"model"`
			Usage struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
				TotalTokens      int `json:"total_tokens"`
			} `json:"usage"`
		}
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		if result.Model != "mock-a" {
			t.Fatalf("model = %q, want mock-a", result.Model)
		}
		if result.Usage.PromptTokens != 0 || result.Usage.CompletionTokens != 0 || result.Usage.TotalTokens != 0 {
			t.Fatalf("zero usage was not preserved: %+v", result.Usage)
		}
		if poolA.ChatRequests.Load() != 1 || disabled.ChatRequests.Load() != 0 || poolB.ChatRequests.Load() != 0 {
			t.Fatalf("request counts a=%d disabled=%d b=%d",
				poolA.ChatRequests.Load(), disabled.ChatRequests.Load(), poolB.ChatRequests.Load())
		}
	})

	t.Run("rejects a wrong key before upstream", func(t *testing.T) {
		beforeA, beforeB := poolA.ChatRequests.Load(), poolB.ChatRequests.Load()
		response := chat(context.Background(), t, client, process.dataURL, "wrong-key", false)
		defer response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized {
			body, _ := io.ReadAll(response.Body)
			t.Fatalf("status = %d body=%s", response.StatusCode, body)
		}
		if poolA.ChatRequests.Load() != beforeA || poolB.ChatRequests.Load() != beforeB ||
			disabled.ChatRequests.Load() != 0 {
			t.Fatal("rejected authentication reached an upstream")
		}
	})

	oldStream := beginStream(t, client, process.dataURL)
	if line := oldStream.readUntil(t, "revision-a"); !strings.Contains(line, "revision-a") {
		t.Fatalf("first stream frame = %q", line)
	}

	revisions.route = updateRouteWeights(t, client, process.adminURL, revisions.route, 0, 100)
	previewPlan(t, client, process.adminURL, releaseA.CandidateRevision, revisions)
	releaseB := publishPlan(t, client, process.adminURL, "configured-b", releaseA.CandidateRevision, revisions)
	waitAdmitted(t, client, process.adminURL, releaseB.CandidateRevision)

	t.Run("new requests use revision B while revision A stream remains pinned", func(t *testing.T) {
		response := chat(context.Background(), t, client, process.dataURL, configuredAPIKey, false)
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("mock-b")) {
			t.Fatalf("status = %d body=%s", response.StatusCode, body)
		}
		if disabled.ChatRequests.Load() != 0 {
			t.Fatalf("disabled endpoint requests = %d", disabled.ChatRequests.Load())
		}

		finalA.Release()
		streamBody := oldStream.finish(t)
		if !bytes.Contains(streamBody, []byte("[DONE]")) || !bytes.Contains(streamBody, []byte("revision-a")) {
			t.Fatalf("old stream body = %s", streamBody)
		}
		if poolA.ChatRequests.Load() != 2 {
			t.Fatalf("pool A requests = %d, want 2 (JSON + old SSE)", poolA.ChatRequests.Load())
		}
	})

	t.Run("propagates downstream cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		stream := beginStreamWithContext(ctx, t, client, process.dataURL, configuredAPIKey)
		stream.readUntil(t, "revision-b")
		cancel()
		select {
		case cancelled := <-poolB.Cancellations():
			if !cancelled.Cancelled {
				t.Fatalf("cancellation snapshot = %+v", cancelled)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("upstream did not observe cancellation")
		}
		_ = stream.response.Body.Close()
	})
	finalB.Release()

	process.stop(t)
	process = startConfiguredProcess(t, storePath)
	waitAdmitted(t, client, process.adminURL, releaseB.CandidateRevision)
	t.Cleanup(func() { process.stop(t) })

	t.Run("reopens SQLite and readmits the committed plan", func(t *testing.T) {
		before := poolB.ChatRequests.Load()
		response := chat(context.Background(), t, client, process.dataURL, configuredAPIKey, false)
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("mock-b")) {
			t.Fatalf("status = %d body=%s", response.StatusCode, body)
		}
		if poolB.ChatRequests.Load() != before+1 {
			t.Fatalf("pool B requests = %d, want %d", poolB.ChatRequests.Load(), before+1)
		}
	})
}

type configuredProcess struct {
	cancel   context.CancelFunc
	errCh    chan error
	dataURL  string
	adminURL string
	stopped  bool
}

func startConfiguredProcess(t *testing.T, storePath string) *configuredProcess {
	t.Helper()
	return startTrackedProcess(t, storePath, nil)
}
func startTrackedProcess(t *testing.T, storePath string, facts *attribution.Buffer) *configuredProcess {
	t.Helper()
	dataAddr := reserveAddress(t)
	adminAddr := reserveAddress(t)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- app.Serve(ctx, app.ServeOptions{Attribution: facts,
			StoreDSN:      "sqlite://" + storePath,
			Listen:        dataAddr,
			AdminListen:   adminAddr,
			ReleaseGroup:  "configured-e2e",
			ReadTimeout:   5 * time.Second,
			WriteTimeout:  5 * time.Second,
			AllowLoopback: true,
		})
	}()
	process := &configuredProcess{
		cancel: cancel, errCh: errCh,
		dataURL: "http://" + dataAddr, adminURL: "http://" + adminAddr,
	}
	waitHTTP(t, &http.Client{Timeout: time.Second}, process.adminURL+"/healthz")
	waitHTTP(t, &http.Client{Timeout: time.Second}, process.dataURL+"/healthz")
	return process
}

func (p *configuredProcess) stop(t *testing.T) {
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
	case <-time.After(5 * time.Second):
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
	listener := mustListen(t)
	server := &http.Server{Handler: mock.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	return "http://" + listener.Addr().String()
}

type declarationRevisions struct {
	entry string
	route string
	poolA string
	poolB string
}

func putConfiguredDeclarations(
	t *testing.T,
	client *http.Client,
	adminURL, poolAURL, disabledURL, poolBURL string,
) declarationRevisions {
	t.Helper()
	return putConfiguredAtPrefix(t, client, adminURL, poolAURL, disabledURL, poolBURL, "/")
}

func putConfiguredAtPrefix(t *testing.T, client *http.Client, adminURL, poolAURL, disabledURL, poolBURL, prefix string) declarationRevisions {
	t.Helper()
	authConfig := json.RawMessage(fmt.Sprintf(`{"keys":{%q:"configured-user"}}`, configuredAPIKey))
	entry := struct {
		adminv1.EntrySpec
		AuthMode string `json:"authMode"`
	}{
		EntrySpec: adminv1.EntrySpec{
			ReleaseGroup: "configured-e2e",
			Listener:     "data",
			Host:         configuredHost,
			PathPrefix:   prefix,
			MatchMode:    "by_model",
			Protocol:     adminv1.PluginMount{Active: "openai-chat@builtin"},
			PrimaryAuth:  &adminv1.PluginMount{Active: "api-key@builtin", Config: authConfig},
		},
		AuthMode: "public",
	}
	poolA := adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		UpstreamModel: "mock-a", UpstreamAuth: "none",
		Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
		StaticEndpoints: []adminv1.Endpoint{
			{ID: "a-healthy", Generation: "a-1", Address: poolAURL, Selectable: true},
			{ID: "a-disabled", Generation: "a-2", Address: disabledURL, Selectable: false, ExclusionCode: "disabled"},
		},
	}
	poolB := adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		UpstreamModel: "mock-b", UpstreamAuth: "none",
		Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
		StaticEndpoints: []adminv1.Endpoint{
			{ID: "b-healthy", Generation: "b-1", Address: poolBURL, Selectable: true},
		},
	}
	route := routeSpec(100, 0)
	return declarationRevisions{
		entry: putDeclaration(t, client, adminURL+"/admin/v1/namespaces/default/entries/chat", "", entry),
		route: putDeclaration(t, client, adminURL+"/admin/v1/namespaces/default/entries/chat/routes/mock-gpt", "", route),
		poolA: putDeclaration(t, client, adminURL+"/admin/v1/namespaces/default/pools/pool-a", "", poolA),
		poolB: putDeclaration(t, client, adminURL+"/admin/v1/namespaces/default/pools/pool-b", "", poolB),
	}
}

func routeSpec(weightA, weightB int32) adminv1.ModelRouteSpec {
	return adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat",
		Targets: []adminv1.RouteTarget{
			{Pool: "pool-a", Weight: weightA},
			{Pool: "pool-b", Weight: weightB},
		},
	}
}

// putStreamTimeoutDeclarations installs a single-pool route for stream budget tests.
func putStreamTimeoutDeclarations(t *testing.T, client *http.Client, adminURL, upstreamURL string) declarationRevisions {
	t.Helper()
	authConfig := json.RawMessage(fmt.Sprintf(`{"keys":{%q:"configured-user"}}`, configuredAPIKey))
	entry := struct {
		adminv1.EntrySpec
		AuthMode string `json:"authMode"`
	}{
		EntrySpec: adminv1.EntrySpec{
			ReleaseGroup: "configured-e2e",
			Listener:     "data",
			Host:         configuredHost,
			PathPrefix:   "/",
			MatchMode:    "by_model",
			Protocol:     adminv1.PluginMount{Active: "openai-chat@builtin"},
			PrimaryAuth:  &adminv1.PluginMount{Active: "api-key@builtin", Config: authConfig},
		},
		AuthMode: "public",
	}
	poolA := adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		UpstreamModel: "mock-a", UpstreamAuth: "none",
		Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
		StaticEndpoints: []adminv1.Endpoint{
			{ID: "a-healthy", Generation: "a-1", Address: upstreamURL, Selectable: true},
		},
	}
	route := adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat",
		Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}},
	}
	return declarationRevisions{
		entry: putDeclaration(t, client, adminURL+"/admin/v1/namespaces/default/entries/chat", "", entry),
		route: putDeclaration(t, client, adminURL+"/admin/v1/namespaces/default/entries/chat/routes/mock-gpt", "", route),
		poolA: putDeclaration(t, client, adminURL+"/admin/v1/namespaces/default/pools/pool-a", "", poolA),
	}
}

func streamTimeoutSelections(revisions declarationRevisions) []adminv1.ResourceSelection {
	return []adminv1.ResourceSelection{
		{Namespace: "default", Kind: "Entry", Name: "chat", Revision: revisions.entry},
		{Namespace: "default", Kind: "ModelRoute", Name: "mock-gpt", Revision: revisions.route},
		{Namespace: "default", Kind: "BackendPool", Name: "pool-a", Revision: revisions.poolA},
	}
}

func publishStreamTimeoutPlan(
	t *testing.T,
	client *http.Client,
	adminURL, requestID, base string,
	revisions declarationRevisions,
) adminv1.Release {
	t.Helper()
	response := adminRequest(t, client, http.MethodPost, adminURL+"/admin/v1/releases", "",
		adminv1.ReleaseRequest{
			RequestID: requestID, ReleaseGroup: "configured-e2e",
			BaseRevision: base, Selections: streamTimeoutSelections(revisions),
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

func updateRouteWeights(t *testing.T, client *http.Client, adminURL, revision string, weightA, weightB int32) string {
	t.Helper()
	return putDeclaration(t, client,
		adminURL+"/admin/v1/namespaces/default/entries/chat/routes/mock-gpt",
		revision, routeSpec(weightA, weightB))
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

func selections(revisions declarationRevisions) []adminv1.ResourceSelection {
	return []adminv1.ResourceSelection{
		{Namespace: "default", Kind: "Entry", Name: "chat", Revision: revisions.entry},
		{Namespace: "default", Kind: "ModelRoute", Name: "mock-gpt", Revision: revisions.route},
		{Namespace: "default", Kind: "BackendPool", Name: "pool-a", Revision: revisions.poolA},
		{Namespace: "default", Kind: "BackendPool", Name: "pool-b", Revision: revisions.poolB},
	}
}

func previewPlan(t *testing.T, client *http.Client, adminURL, base string, revisions declarationRevisions) {
	t.Helper()
	response := adminRequest(t, client, http.MethodPost, adminURL+"/admin/v1/releases/preview", "",
		adminv1.PreviewRequest{ReleaseGroup: "configured-e2e", BaseRevision: base, Selections: selections(revisions)})
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", response.StatusCode, body)
	}
}

func publishPlan(
	t *testing.T,
	client *http.Client,
	adminURL, requestID, base string,
	revisions declarationRevisions,
) adminv1.Release {
	t.Helper()
	response := adminRequest(t, client, http.MethodPost, adminURL+"/admin/v1/releases", "",
		adminv1.ReleaseRequest{
			RequestID: requestID, ReleaseGroup: "configured-e2e",
			BaseRevision: base, Selections: selections(revisions),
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
	type admissionStatus struct {
		CommittedRevision string `json:"committedRevision"`
		AppliedRevision   string `json:"appliedRevision"`
		Admitted          bool   `json:"admitted"`
		Error             string `json:"error,omitempty"`
	}
	var last admissionStatus
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, adminURL+"/admin/v1/status", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err == nil {
			var status admissionStatus
			decodeErr := json.NewDecoder(response.Body).Decode(&status)
			_ = response.Body.Close()
			if decodeErr == nil && response.StatusCode == http.StatusOK {
				last = status
			}
			if decodeErr == nil && response.StatusCode == http.StatusOK &&
				status.CommittedRevision == revision &&
				status.AppliedRevision == revision && status.Admitted {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("revision %q was not applied and admitted; last status=%+v", revision, last)
}

func adminRequest(t *testing.T, client *http.Client, method, target, ifMatch string, value any) *http.Response {
	t.Helper()
	if req, ok := value.(adminv1.ReleaseRequest); ok && req.PreviewRef == "" {
		value = testutil.PreviewSubmission(t, client, target, req, adminRequest)
	}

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
	request.Header.Set("Authorization", "Bearer "+configuredAdminToken)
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

func chat(
	ctx context.Context,
	t *testing.T,
	client *http.Client,
	dataURL, key string,
	stream bool,
) *http.Response {
	t.Helper()
	payload := fmt.Sprintf(`{"model":"mock-gpt","stream":%t,"messages":[{"role":"user","content":"configured"}]}`, stream)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, dataURL+"/v1/chat/completions", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Host = configuredHost
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Request-ID", "forged")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if ids := response.Header.Values("X-Request-ID"); len(ids) != 1 || len(ids[0]) != 32 {
		response.Body.Close()
		t.Fatalf("request IDs: %v", ids)
	}
	return response
}

type activeStream struct {
	response *http.Response
	reader   *bufio.Reader
	prefix   bytes.Buffer
}

func beginStream(t *testing.T, client *http.Client, dataURL string) *activeStream {
	t.Helper()
	return beginStreamWithContext(context.Background(), t, client, dataURL, configuredAPIKey)
}

func beginStreamWithContext(
	ctx context.Context,
	t *testing.T,
	client *http.Client,
	dataURL, key string,
) *activeStream {
	t.Helper()
	response := chat(ctx, t, client, dataURL, key, true)
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("stream status=%d body=%s", response.StatusCode, body)
	}
	return &activeStream{response: response, reader: bufio.NewReader(response.Body)}
}

func (s *activeStream) readUntil(t *testing.T, contains string) string {
	t.Helper()
	for {
		line, err := s.reader.ReadString('\n')
		s.prefix.WriteString(line)
		if strings.Contains(line, contains) {
			return line
		}
		if err != nil {
			t.Fatalf("read stream before %q: %v body=%s", contains, err, s.prefix.String())
		}
	}
}

func (s *activeStream) finish(t *testing.T) []byte {
	t.Helper()
	rest, err := io.ReadAll(s.reader)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.response.Body.Close()
	return append(s.prefix.Bytes(), rest...)
}

func TestAttributionThroughRollback(t *testing.T) {
	facts := attribution.New(256)
	process := startTrackedProcess(t, filepath.Join(t.TempDir(), "facts.db"), facts)
	defer process.stop(t)
	barrier := mockopenai.NewBarrier()
	defer barrier.Release()
	a := startMock(t, mockopenai.New(mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: "pinned"}), mockopenai.WithFinalFrameBarrier(barrier)))
	b := startMock(t, mockopenai.New())
	client := &http.Client{Timeout: 10 * time.Second}
	original := putConfiguredDeclarations(t, client, process.adminURL, a, a, b)
	publish := func(id, base string, rev declarationRevisions) string {
		release := publishPlan(t, client, process.adminURL, id, base, rev)
		waitAdmitted(t, client, process.adminURL, release.CandidateRevision)
		return release.CandidateRevision
	}
	first := publish("first", "", original)
	stream := beginStream(t, client, process.dataURL)
	stream.readUntil(t, "pinned")
	oldID := stream.response.Header.Get("X-Request-ID")
	next := original
	next.route = updateRouteWeights(t, client, process.adminURL, next.route, 0, 100)
	second := publish("second", first, next)
	request := func() string {
		resp := chat(t.Context(), t, client, process.dataURL, configuredAPIKey, false)
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		return resp.Header.Get("X-Request-ID")
	}
	secondID := request()
	third := publish("rollback", second, original)
	thirdID := request()
	barrier.Release()
	stream.finish(t)
	want := map[string]string{oldID: first, secondID: second, thirdID: third}
	if len(want) != 3 || first == third {
		t.Fatal("reused request or revision")
	}
	calls := map[string]bool{}
	sends, events := map[string]bool{}, map[string]bool{}
	deadline := time.After(3 * time.Second)
	for len(events) < 3 {
		select {
		case r := <-facts.Records():
			if r.Revision != want[r.RequestID] || r.InstanceID == "" || r.SessionGeneration == "" || r.Digest == "" || r.ReleaseGroup != "configured-e2e" || r.Namespace != "default" {
				t.Fatalf("pin: %+v", r)
			}
			if r.Phase == "called" && r.Stage == "Authenticate" && r.MountID != "" && r.Version != "" && r.Implementation != "" {
				calls[r.RequestID] = true
			}
			if r.Phase == "send" && r.AttemptID == r.RequestID+"/attempt/1" && r.Result != "" {
				sends[r.RequestID] = true
			}
			if r.EventType == "request.completed" && r.EventID != "" {
				events[r.RequestID] = true
			}
		case <-deadline:
			t.Fatalf("events: %v", events)
		}
	}
	if len(calls) != 3 {
		t.Fatalf("calls %v", calls)
	}
	if len(sends) != 3 || facts.Dropped() != 0 {
		t.Fatalf("sends %v dropped %d", sends, facts.Dropped())
	}
}
