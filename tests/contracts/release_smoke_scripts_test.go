package contracts_test

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/internal/testutil"
)

func TestRequiredGoTestGate(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go is required to exercise the required test gate: %v", err)
	}
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "plain"), 0o700); err != nil {
		t.Fatal(err)
	}
	write("plain/plain.go", "package plain\n")
	write("gate_test.go", `package gate
import (
	"fmt"
	"testing"
)
func TestPass(t *testing.T) {}
func TestSkip(t *testing.T) { t.Run("child", func(t *testing.T) { t.Skip("missing dependency") }) }
func TestFail(t *testing.T) { t.Fatal("fixture failure") }
func Example() {
	fmt.Println("example")
	// Output: example
}
func BenchmarkOnly(b *testing.B) {}
`)

	for _, tc := range []struct {
		name        string
		args        []string
		requiredEnv string
		wantError   string
	}{
		{name: "passing test", args: []string{".", "-run", "^TestPass$"}},
		{name: "passing example", args: []string{".", "-run", "^Example$"}},
		{name: "no test files", args: []string{"./plain"}, wantError: "executed zero tests"},
		{name: "unmatched filter", args: []string{".", "-run", "^TestAbsent$"}, wantError: "executed zero tests"},
		{name: "benchmark only", args: []string{".", "-run", "^$", "-bench", ".", "-benchtime=1x"}, wantError: "executed zero tests"},
		{name: "skipped subtest despite a pass", args: []string{".", "-run", "^Test(Pass|Skip)$"}, wantError: "contains skipped required cases"},
		{name: "failed test", args: []string{".", "-run", "^TestFail$"}, wantError: "fixture-suite failed"},
		{name: "missing environment", args: []string{"."}, requiredEnv: "FIXTURE_SCRIPT_REQUIRED", wantError: "requires FIXTURE_SCRIPT_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := releaseSmokeScript(t, "run-required-go-test.sh", append([]string{"fixture-suite"}, tc.args...)...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(),
				"GO="+goBin,
				"GO111MODULE=off", "GOFLAGS=", "REQUIRE_ENV="+tc.requiredEnv, "FIXTURE_SCRIPT_REQUIRED=")
			checkReleaseSmokeResult(t, cmd, tc.wantError)
		})
	}
}

func TestCoreDeploymentSmokeReplies(t *testing.T) {
	for _, tool := range []string{"curl", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required to exercise the deployment script: %v", tool, err)
		}
	}
	const (
		reply = `{"object":"chat.completion","choices":[{"message":{"role":"assistant","content":"verified"}}]}`
		chunk = "data: {\"object\":\"chat.completion.chunk\",\"choices\":[{\"delta\":{\"content\":\"verified\"}}]}\n\n"
		done  = "data: [DONE]\n\n"
	)
	for _, tc := range []struct {
		name, json, sse, sseType, wantError string
		adminMTLS                           bool
	}{
		{name: "complete with Admin mTLS", json: reply, sse: chunk + done, adminMTLS: true},
		{name: "CRLF with comments multiline data and usage", json: reply,
			sseType: "Text/Event-Stream ; charset=utf-8",
			sse: ": keepalive\r\nevent: message\r\ndata: {\"choices\":\r\ndata: [{\"delta\":{\"content\":\"verified\"}}]}\r\n\r\n" +
				"data: {\"choices\":[],\"usage\":{\"total_tokens\":3}}\r\n\r\n" +
				"data: [DONE]\r\n\r\n"},
		{name: "truncated JSON", json: reply[:len(reply)-1], sse: chunk + done, wantError: "JSON completion"},
		{name: "non-JSON constant", json: `{"count":NaN,` + reply[1:], sse: chunk + done, wantError: "JSON completion"},
		{name: "invalid JSON shape", json: `{"choices":[{"message":{}}]}`, sse: chunk + done, wantError: "JSON completion"},
		{name: "JSON error envelope", json: `{"error":{"message":"unavailable"}}`, sse: chunk + done, wantError: "JSON completion"},
		{name: "truncated SSE", json: reply, sse: chunk, wantError: "SSE completion"},
		{name: "undispatched SSE marker", json: reply, sse: chunk + "data: [DONE]\n", wantError: "SSE completion"},
		{name: "done-only SSE", json: reply, sse: done, wantError: "SSE completion"},
		{name: "role-only SSE", json: reply, sse: "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n" + done, wantError: "SSE completion"},
		{name: "malformed SSE JSON", json: reply, sse: "data: {broken}\n\n" + chunk + done, wantError: "SSE completion"},
		{name: "SSE error payload", json: reply, sse: chunk + "data: {\"error\":{\"message\":\"unavailable\"}}\n\n" + done, wantError: "SSE completion"},
		{name: "SSE error choice", json: reply, sse: chunk + "data: {\"choices\":[{\"delta\":{},\"error\":{\"message\":\"unavailable\"}}]}\n\n" + done, wantError: "SSE completion"},
		{name: "SSE error event", json: reply, sse: chunk + "event: error\n" + chunk + done, wantError: "SSE completion"},
		{name: "SSE duplicate marker", json: reply, sse: chunk + done + done, wantError: "SSE completion"},
		{name: "SSE data after marker", json: reply, sse: chunk + done + "data: {truncated", wantError: "SSE completion"},
		{name: "wrong stream media type", json: reply, sse: chunk + done, sseType: "text/plain", wantError: "expected a 2xx text/event-stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
				writeReleaseSmokeReply(t, w, "application/json", `{"status":"ready"}`)
			})
			for path, body := range map[string]string{
				"/admin/v1/version": `{"version":"fixture-release"}`,
				"/admin/v1/status":  `{"admitted":true}`,
			} {
				mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Authorization") != "Bearer fixture-admin-token" {
						t.Errorf("%s missing Admin authorization", r.URL.Path)
					}
					writeReleaseSmokeReply(t, w, "application/json", body)
				})
			}
			mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
				if r.Host != "fixture.example.test" ||
					r.Header.Get("Authorization") != "Bearer fixture-caller-key" ||
					r.Header.Get("Content-Type") != "application/json" {
					t.Errorf("unexpected chat request host or headers: %q, %v", r.Host, r.Header)
				}
				var request struct {
					Model    string `json:"model"`
					Stream   *bool  `json:"stream"`
					Messages []struct {
						Role    string `json:"role"`
						Content string `json:"content"`
					} `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("decode chat request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if request.Model != "fixture-model" || request.Stream == nil || len(request.Messages) != 1 ||
					request.Messages[0].Role != "user" || request.Messages[0].Content != "deployment verification" {
					t.Errorf("unexpected chat request: %+v", request)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if *request.Stream {
					contentType := tc.sseType
					if contentType == "" {
						contentType = "text/event-stream; charset=utf-8"
					}
					writeReleaseSmokeReply(t, w, contentType, tc.sse)
					return
				}
				writeReleaseSmokeReply(t, w, "application/json; charset=utf-8", tc.json)
			})
			server := httptest.NewServer(mux)
			t.Cleanup(server.Close)

			tmp := t.TempDir()
			cmd := releaseSmokeScript(t, "verify-core-deployment.sh")
			cmd.Env = append(os.Environ(), "ADMIN_URL="+server.URL, "DATA_URL="+server.URL,
				"VERSION=fixture-release", "ADMIN_TOKEN=fixture-admin-token", "MODEL=fixture-model",
				"CALLER_KEY=fixture-caller-key", "HOST_HEADER=fixture.example.test", "NO_PROXY=127.0.0.1",
				"no_proxy=127.0.0.1", "CURL_HOME="+tmp, "TMPDIR="+tmp)
			if tc.adminMTLS {
				certs := testutil.NewTestCertificates(t)
				admin := httptest.NewUnstartedServer(mux)
				admin.TLS = certs.ServerTLSConfig()
				admin.StartTLS()
				t.Cleanup(admin.Close)
				cmd.Env = append(cmd.Env, "ADMIN_URL="+admin.URL, "ADMIN_CA_FILE="+certs.CAPath,
					"ADMIN_CERT_FILE="+certs.ClientCertPath, "ADMIN_KEY_FILE="+certs.ClientKeyPath)
			}
			checkReleaseSmokeResult(t, cmd, tc.wantError)
			checkReleaseSmokeTempCleanup(t, tmp)
		})
	}
}

func TestLocalSmokeScript(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skipf("curl is required to exercise the local smoke script: %v", err)
	}
	ports := make([]string, 0, 3)
	listeners := make([]net.Listener, 0, 3)
	for range 3 {
		listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		listeners = append(listeners, listener)
		ports = append(ports, strings.TrimPrefix(listener.Addr().String(), "127.0.0.1"))
	}
	// Release the unique ports just before the script launches its own listeners.
	for _, listener := range listeners {
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
	}
	tmp := t.TempDir()
	cmd := releaseSmokeScript(t, "local-smoke.sh")
	cmd.Env = append(os.Environ(), "DATA_LISTEN="+ports[0], "ADMIN_LISTEN="+ports[1], "MOCK_LISTEN="+ports[2],
		"STORE_DSN=", "TMPDIR="+tmp)
	out := checkReleaseSmokeResult(t, cmd, "")
	if !strings.Contains(out, "mock reply from mock-gpt: hello inferbraid") || !strings.Contains(out, "smoke ok") {
		t.Fatalf("local smoke did not return the mock model's reply:\n%s", out)
	}
	checkReleaseSmokeTempCleanup(t, tmp)
}

func checkReleaseSmokeTempCleanup(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("script left temporary files: %v", entries)
	}
}

func releaseSmokeScript(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "scripts", name))
	if err != nil {
		t.Fatal(err)
	}
	return exec.CommandContext(t.Context(), path, args...)
}

func checkReleaseSmokeResult(t *testing.T, cmd *exec.Cmd, wantError string) string {
	t.Helper()
	output, err := cmd.CombinedOutput()
	if wantError == "" && err != nil {
		t.Fatalf("script failed: %v\n%s", err, output)
	}
	if wantError != "" && (err == nil || !strings.Contains(string(output), wantError)) {
		t.Fatalf("script returned %v, want failure containing %q:\n%s", err, wantError, output)
	}
	return string(output)
}

func writeReleaseSmokeReply(t *testing.T, w http.ResponseWriter, contentType, body string) {
	t.Helper()
	w.Header().Set("Content-Type", contentType)
	if _, err := w.Write([]byte(body)); err != nil {
		t.Errorf("write mock response: %v", err)
	}
}
