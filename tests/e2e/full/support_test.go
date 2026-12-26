package full_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

const (
	fullAdminToken = "test-token"
	fullAPIKey     = "full-e2e-key" //nolint:gosec // Deliberately fake local E2E credential.
	fullHost       = "full.example.test"
	fullGroup      = "full-e2e"
)

type fullProcess struct {
	cancel  context.CancelFunc
	errCh   <-chan error
	dataURL string
	admin   string
	stopped bool
}

func startFullProcess(t *testing.T, storePath string, configure ...func(*app.ServeOptions)) *fullProcess {
	t.Helper()
	dataAddr := reserveAddress(t)
	adminAddr := reserveAddress(t)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	opt := app.ServeOptions{
		StoreDSN:      "sqlite://" + storePath,
		Listen:        dataAddr,
		AdminListen:   adminAddr,
		ReleaseGroup:  fullGroup,
		ReadTimeout:   5 * time.Second,
		WriteTimeout:  5 * time.Second,
		AllowLoopback: true,
	}
	for _, apply := range configure {
		apply(&opt)
	}
	go func() {
		errCh <- app.Serve(ctx, opt)
	}()
	process := &fullProcess{
		cancel: cancel, errCh: errCh,
		dataURL: "http://" + dataAddr, admin: "http://" + adminAddr,
	}
	waitHTTP(t, &http.Client{Timeout: time.Second}, process.admin+"/healthz")
	waitHTTP(t, &http.Client{Timeout: time.Second}, process.dataURL+"/healthz")
	return process
}

func (p *fullProcess) stop(t *testing.T) {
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

func waitHTTP(t *testing.T, client *http.Client, target string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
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
	request.Header.Set("Authorization", "Bearer "+fullAdminToken)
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

func putFullDeclarations(
	t *testing.T,
	client *http.Client,
	adminURL, poolAURL, poolBURL string,
	poolAKind string,
) declarationSet {
	t.Helper()
	return putProtocolDeclarations(t, client, adminURL, poolAURL, poolBURL, poolAKind, "openai-chat@builtin", "openai.chat", "true")
}
func putProtocolDeclarations(t *testing.T, client *http.Client, adminURL, poolAURL, poolBURL, poolAKind, mount, operation, streaming string) declarationSet {
	t.Helper()
	authConfig := json.RawMessage(fmt.Sprintf(`{"keys":{%q:"full-user"}}`, fullAPIKey))
	entry := struct {
		adminv1.EntrySpec
		AuthMode string `json:"authMode"`
	}{
		EntrySpec: adminv1.EntrySpec{
			ReleaseGroup: fullGroup,
			Listener:     "data",
			Host:         fullHost,
			PathPrefix:   "/",
			MatchMode:    "by_model",
			Protocol:     adminv1.PluginMount{Active: mount},
			PrimaryAuth:  &adminv1.PluginMount{Active: "api-key@builtin", Config: authConfig},
		},
		AuthMode: "public",
	}
	if poolAKind == "" {
		poolAKind = "self_hosted"
	}
	caps := map[string]string{"operation": operation, "streaming": streaming}
	if operation == "anthropic.messages" || operation == "openai.responses" {
		caps["tools"] = "true"
		caps["tool_stream"] = "true"
		caps["structured_output"] = "true"
	}
	poolA := adminv1.BackendPoolSpec{
		Kind: poolAKind, Protocol: adminv1.PluginMount{Active: mount},
		UpstreamModel: "mock-a", UpstreamAuth: "none",
		Capabilities: caps,
		StaticEndpoints: []adminv1.Endpoint{
			{ID: "a-healthy", Generation: "a-1", Address: poolAURL, Selectable: true},
		},
	}
	poolB := adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: mount},
		UpstreamModel: "mock-b", UpstreamAuth: "none",
		Capabilities: caps,
		StaticEndpoints: []adminv1.Endpoint{
			{ID: "b-healthy", Generation: "b-1", Address: poolBURL, Selectable: true},
		},
	}
	route := adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: operation,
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
			RequestID: requestID, ReleaseGroup: fullGroup,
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

func chat(t *testing.T, client *http.Client, dataURL string) *http.Response {
	t.Helper()
	payload := `{"model":"mock-gpt","stream":false,"messages":[{"role":"user","content":"full"}]}`
	request, err := http.NewRequestWithContext(
		context.Background(), http.MethodPost, dataURL+"/v1/chat/completions",
		bytes.NewReader([]byte(payload)),
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = fullHost
	request.Header.Set("Authorization", "Bearer "+fullAPIKey)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func tempStore(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "full.db")
}
