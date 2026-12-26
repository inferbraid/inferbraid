package e2e_test

import (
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

	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestGatewayE2E_WithMockUpstream(t *testing.T) {
	t.Parallel()

	mock := mockopenai.New()
	mockLn := mustListen(t)
	mockSrv := &http.Server{Handler: mock.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = mockSrv.Serve(mockLn) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = mockSrv.Shutdown(ctx)
	})
	mockURL := "http://" + mockLn.Addr().String()

	dataLn := mustListen(t)
	adminLn := mustListen(t)
	dataAddr := dataLn.Addr().String()
	adminAddr := adminLn.Addr().String()
	_ = dataLn.Close()
	_ = adminLn.Close()

	storePath := filepath.Join(t.TempDir(), "e2e.db")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- app.Serve(ctx, app.ServeOptions{
			StoreDSN:     "sqlite://" + storePath,
			Listen:       dataAddr,
			AdminListen:  adminAddr,
			ReleaseGroup: "e2e",
			Upstream:     mockURL,
			ReadTimeout:  5 * time.Second,
			WriteTimeout: 5 * time.Second,
		})
	}()

	client := &http.Client{Timeout: 5 * time.Second}
	waitHTTP(t, client, "http://"+adminAddr+"/healthz")
	waitHTTP(t, client, "http://"+dataAddr+"/healthz")

	t.Run("admin_version", func(t *testing.T) {
		body := getJSON(t, client, "http://"+adminAddr+"/admin/v1/version")
		if body["store"] != "sqlite" {
			t.Fatalf("store = %v", body["store"])
		}
		if body["version"] == "" {
			t.Fatal("missing version")
		}
	})

	t.Run("admin_plugins", func(t *testing.T) {
		raw := getRaw(t, client, "http://"+adminAddr+"/admin/v1/plugins")
		for _, key := range []string{"api-key@builtin", "openai-chat@builtin", "httpexec@builtin"} {
			if !strings.Contains(raw, key) {
				t.Fatalf("plugins missing %s: %s", key, raw)
			}
		}
	})

	t.Run("release_group_status", func(t *testing.T) {
		body := getJSON(t, client, "http://"+adminAddr+"/admin/v1/release-groups/e2e/status")
		if body["releaseGroup"] != "e2e" {
			t.Fatalf("releaseGroup = %v", body["releaseGroup"])
		}
	})

	t.Run("chat_completions", func(t *testing.T) {
		before := mock.ChatRequests.Load()
		payload := `{"model":"mock-gpt","messages":[{"role":"user","content":"e2e hello"}]}`
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
			"http://"+dataAddr+"/v1/chat/completions", strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("status=%d body=%s", resp.StatusCode, b)
		}
		var out struct {
			Model   string `json:"model"`
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		if out.Model != "mock-gpt" {
			t.Fatalf("model = %q", out.Model)
		}
		if len(out.Choices) == 0 || !strings.Contains(out.Choices[0].Message.Content, "e2e hello") {
			t.Fatalf("unexpected choices: %+v", out.Choices)
		}
		if mock.ChatRequests.Load() != before+1 {
			t.Fatalf("mock chat requests = %d want %d", mock.ChatRequests.Load(), before+1)
		}
	})

	t.Run("chat_stream", func(t *testing.T) {
		payload := `{"model":"mock-gpt","stream":true,"messages":[{"role":"user","content":"stream me"}]}`
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
			"http://"+dataAddr+"/v1/chat/completions", strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("status=%d body=%s", resp.StatusCode, b)
		}
		ct := resp.Header.Get("Content-Type")
		if !strings.Contains(ct, "text/event-stream") {
			t.Fatalf("content-type = %q", ct)
		}
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(b, []byte("[DONE]")) || !bytes.Contains(b, []byte("stream me")) {
			t.Fatalf("stream body = %s", b)
		}
	})

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("serve exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not shut down")
	}
}

func mustListen(t *testing.T) net.Listener {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func waitHTTP(t *testing.T, client *http.Client, url string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
			last = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			last = err
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("wait %s: %v", url, last)
}

func getRaw(t *testing.T, client *http.Client, url string) string {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(req.URL.Path, "/admin/") {
		req.Header.Set("Authorization", "Bearer test-token")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s status=%d body=%s", url, resp.StatusCode, b)
	}
	return string(b)
}

func getJSON(t *testing.T, client *http.Client, url string) map[string]any {
	t.Helper()
	raw := getRaw(t, client, url)
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("json %s: %v (%s)", url, err, raw)
	}
	return out
}
