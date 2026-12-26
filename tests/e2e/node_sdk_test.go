package e2e_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestNodeSDK(t *testing.T) {
	if os.Getenv("INFERBRAID_NODE_E2E") != "1" {
		t.Skip("install examples/node dependencies and set INFERBRAID_NODE_E2E=1")
	}
	barrier := mockopenai.NewBarrier()
	backend := mockopenai.New(mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: "first"}), mockopenai.WithFinalFrameBarrier(barrier))
	addr := startMock(t, backend)
	process := startConfiguredProcess(t, filepath.Join(t.TempDir(), "node.db"))
	defer process.stop(t)
	defer barrier.Release()
	client := &http.Client{Timeout: 5 * time.Second}
	const prefix = "/sdk"
	rev := putConfiguredAtPrefix(t, client, process.adminURL, addr, addr, addr, prefix)
	release := publishPlan(t, client, process.adminURL, "node", "", rev)
	waitAdmitted(t, client, process.adminURL, release.CandidateRevision)
	target, err := url.Parse(process.dataURL)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	run := func(host, key, status string, cancelStream bool) {
		t.Helper()
		proxy := httputil.NewSingleHostReverseProxy(target)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Host = host
			r.Header.Set("X-Request-ID", strings.Repeat("a", 32))
			proxy.ServeHTTP(w, r)
		}))
		defer server.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "node", "chat.mjs")
		checkSDKNode(t, cmd)
		if cancelStream {
			cmd.Args = append(cmd.Args, "--stream", "--cancel")
		}
		cmd.Dir = "../../examples/node"
		cmd.Env = []string{"INFERBRAID_KEY=" + key, "INFERBRAID_MODEL=mock-gpt", "INFERBRAID_BASE_URL=" + server.URL + prefix + "/v1"}
		out, err := cmd.CombinedOutput()
		fields := strings.Fields(string(out))
		if (err == nil) != (status == "200") || len(fields) != 2 || fields[0] != status || !regexp.MustCompile("^[a-f0-9]{32}$").MatchString(fields[1]) || fields[1] == strings.Repeat("a", 32) || ids[fields[1]] {
			t.Fatalf("SDK want %s: %s %v", status, out, err)
		}
		ids[fields[1]] = true
	}
	run("wrong.example.test", configuredAPIKey, "404", false)
	run(configuredHost, "invalid", "401", false)
	if backend.ChatRequests.Load() != 0 {
		t.Fatal("rejection reached upstream")
	}
	run(configuredHost, configuredAPIKey, "200", false)
	run(configuredHost, configuredAPIKey, "200", true)
	select {
	case event := <-backend.Cancellations():
		if !event.Cancelled {
			t.Fatal("stream not cancelled")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("upstream still running")
	}
	if backend.ChatRequests.Load() != 2 {
		t.Fatal("unexpected upstream count")
	}
	t.Run("stream-complete", func(t *testing.T) { checkSDKStream(t, true) })
	t.Run("stream-cut", func(t *testing.T) { checkSDKStream(t, false) })
}

// Wait for the SDK to see HTTP 200 before ending the upstream response. A
// clean HTTP EOF without [DONE] must fail iteration even after that point.
func checkSDKStream(t *testing.T, complete bool) {
	t.Helper()
	var calls atomic.Int32
	received := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		var out io.Writer = w
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			defer z.Close()
			out = z
		}
		_, _ = io.WriteString(out, `data: {"choices":[{"index":0,"delta":{"content":"first"}}]}`+"\n\n")
		if z, ok := out.(*gzip.Writer); ok {
			_ = z.Flush()
		}
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			return
		case <-received:
			if complete {
				_, _ = io.WriteString(out, "data: [DONE]\n\n")
			}
		}
	}))
	defer up.Close()
	process := startConfiguredProcess(t, filepath.Join(t.TempDir(), "stream.db"))
	defer process.stop(t)
	client := &http.Client{Timeout: 5 * time.Second}
	rev := putConfiguredAtPrefix(t, client, process.adminURL, up.URL, up.URL, up.URL, "/sdk")
	release := publishPlan(t, client, process.adminURL, "stream", "", rev)
	waitAdmitted(t, client, process.adminURL, release.CandidateRevision)
	target, err := url.Parse(process.dataURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = configuredHost
		if complete {
			r.Header.Set("Accept-Encoding", "gzip")
		} else {
			r.Header.Set("Accept-Encoding", "identity")
		}
		proxy.ServeHTTP(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "chat.mjs", "--stream")
	checkSDKNode(t, cmd)
	cmd.Dir = "../../examples/node"
	cmd.Env = []string{"INFERBRAID_KEY=" + configuredAPIKey, "INFERBRAID_MODEL=mock-gpt", "INFERBRAID_BASE_URL=" + server.URL + "/sdk/v1"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	status, readErr := bufio.NewReader(stdout).ReadString('\n')
	close(received)
	err = cmd.Wait()
	if ctx.Err() != nil || readErr != nil || !strings.HasPrefix(status, "200 ") || calls.Load() != 1 ||
		(err == nil) != complete || (!complete && !strings.Contains(stderr.String(), "Stream interrupted")) {
		t.Fatalf("complete=%t status=%q calls=%d read=%v exit=%v stderr=%s", complete, status, calls.Load(), readErr, err, stderr.String())
	}
}

// Accept system installations and user-managed Node toolchains, never a
// repository-local executable or a binary from a temporary PATH entry.
func checkSDKNode(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Err != nil {
		t.Fatal(cmd.Err)
	}
	resolved, err := filepath.EvalSymlinks(cmd.Path)
	if err != nil || !filepath.IsAbs(resolved) {
		t.Fatal("invalid Node executable")
	}
	for _, pattern := range []string{
		"/usr/bin/node", "/usr/local/bin/node", "/opt/homebrew/Cellar/node*/*/bin/node", "/usr/local/Cellar/node*/*/bin/node",
		filepath.Join(home, ".npm", "_npx", "*", "node_modules", "node", "bin", "node"),
		filepath.Join(home, ".nvm", "versions", "node", "*", "bin", "node"),
		filepath.Join(home, ".local", "bin", "node"),
	} {
		if ok, err := filepath.Match(pattern, resolved); err == nil && ok {
			cmd.Path = resolved
			return
		}
	}
	t.Fatal("node must resolve to a trusted installation")
}
