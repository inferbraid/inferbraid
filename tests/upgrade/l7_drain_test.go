package upgrade_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestRealL7HTTP2NewStreamAfterBarrier verifies a real ingress barrier on an
// already-established HTTP/2 connection. It is skipped unless an external L7
// fixture is configured; production scripts treat that skip as a failure.
func TestRealL7HTTP2NewStreamAfterBarrier(t *testing.T) {
	target := os.Getenv("INFERBRAID_L7_DRAIN_URL")
	if target == "" {
		t.Skip("SKIP: INFERBRAID_L7_DRAIN_URL is not configured")
	}
	trigger := os.Getenv("INFERBRAID_L7_BARRIER_TRIGGER")
	if trigger == "" {
		t.Skip("SKIP: INFERBRAID_L7_BARRIER_TRIGGER is not configured")
	}
	path := envOr("INFERBRAID_L7_DRAIN_PATH", "/v1/chat/completions")
	expected := envIntOr("INFERBRAID_L7_DRAIN_EXPECTED_STATUS", http.StatusServiceUnavailable)
	marker := os.Getenv("INFERBRAID_L7_UPSTREAM_MARKER")

	parsed := requireLoopbackURL(t, "INFERBRAID_L7_DRAIN_URL", target)
	requireLoopbackURL(t, "INFERBRAID_L7_BARRIER_TRIGGER", trigger)
	caPath := localCAFile(t)

	var dials atomic.Int64
	var protocols http.Protocols
	protocols.SetUnencryptedHTTP2(parsed.Scheme == "http")
	protocols.SetHTTP2(parsed.Scheme == "https")
	transport := &http.Transport{
		Protocols: &protocols,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dials.Add(1)
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, addr)
		},
	}
	if parsed.Scheme == "https" {
		config, err := l7TLSConfig(caPath)
		if err != nil {
			t.Fatal(err)
		}
		transport.TLSClientConfig = config
	}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	endpoint := strings.TrimRight(target, "/") + path

	request, err := http.NewRequestWithContext( //nolint:gosec // endpoint host is validated as loopback by requireLoopbackURL.
		context.Background(), http.MethodPost, endpoint,
		strings.NewReader(`{"model":"l7-drain-check","messages":[{"role":"user","content":"ping"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	before, err := client.Do(request) //nolint:gosec // endpoint host is validated as loopback above.
	if err != nil {
		t.Fatalf("pre-barrier request: %v", err)
	}
	_, _ = io.Copy(io.Discard, before.Body)
	_ = before.Body.Close()
	if before.StatusCode != http.StatusOK {
		t.Fatalf("pre-barrier status = %d, want 200", before.StatusCode)
	}
	dialsBefore := dials.Load()

	barrierRequest, err := http.NewRequestWithContext( //nolint:gosec // trigger host is validated as loopback by requireLoopbackURL.
		context.Background(), http.MethodPost, trigger, nil)
	if err != nil {
		t.Fatal(err)
	}
	barrierResponse, err := http.DefaultClient.Do(barrierRequest) //nolint:gosec // trigger host is validated as loopback above.
	if err != nil {
		t.Fatalf("barrier trigger: %v", err)
	}
	_, _ = io.Copy(io.Discard, barrierResponse.Body)
	_ = barrierResponse.Body.Close()
	if barrierResponse.StatusCode < 200 || barrierResponse.StatusCode >= 300 {
		t.Fatalf("barrier trigger status = %d", barrierResponse.StatusCode)
	}

	afterRequest, err := http.NewRequestWithContext( //nolint:gosec // endpoint host is validated as loopback above.
		context.Background(), http.MethodPost, endpoint,
		strings.NewReader(`{"model":"l7-drain-check","messages":[{"role":"user","content":"after"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	afterRequest.Header.Set("Content-Type", "application/json")
	after, err := client.Do(afterRequest) //nolint:gosec // endpoint host is validated as loopback above.
	if err != nil {
		t.Fatalf("post-barrier new stream: %v", err)
	}
	body, _ := io.ReadAll(after.Body)
	_ = after.Body.Close()

	if before.ProtoMajor != 2 || after.ProtoMajor != 2 {
		t.Fatalf("expected HTTP/2, got %s and %s", before.Proto, after.Proto)
	}
	if got := dials.Load(); got != dialsBefore {
		t.Fatalf("client opened %d new connections after barrier; same-connection HTTP/2 check failed", got-dialsBefore)
	}
	if after.StatusCode != expected {
		t.Fatalf("post-barrier status = %d, want %d body=%s", after.StatusCode, expected, body)
	}
	if marker != "" && strings.Contains(string(body), marker) {
		t.Fatalf("post-barrier response reached upstream marker %q", marker)
	}

	reportDir := os.Getenv("INFERBRAID_EVIDENCE_DIR")
	if reportDir == "" {
		reportDir = filepath.Join("out", "upgrade")
	}
	reportDir = validateLocalPath(t, "INFERBRAID_EVIDENCE_DIR", reportDir)
	if err := os.MkdirAll(filepath.Clean(reportDir), 0o755); err != nil {
		t.Fatal(err)
	}
	resolvedReportDir, err := filepath.EvalSymlinks(reportDir)
	if err != nil {
		t.Fatal(err)
	}
	if !withinLocalRoots(resolvedReportDir, localRoots(t)...) {
		t.Fatalf("evidence directory %q resolves outside the local roots", reportDir)
	}
	report := "L7 HTTP/2 drain check: PASS\n" +
		"evidence=Real-L7\n" +
		"target=" + target + "\n" +
		"preBarrier=200\n" +
		"postBarrier=" + http.StatusText(expected) + "\n" +
		"newConnectionsAfterBarrier=0\n"
	if err := os.WriteFile(filepath.Clean(filepath.Join(resolvedReportDir, "L7_DRAIN_REPORT.md")), []byte(report), 0o600); err != nil { //nolint:gosec // Path is validated local; report includes the validated loopback target.
		t.Fatal(err)
	}
}

func l7TLSConfig(caPath string) (*tls.Config, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if caPath == "" {
		return config, nil
	}
	pem, err := os.ReadFile(caPath)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, io.ErrUnexpectedEOF
	}
	config.RootCAs = pool
	return config, nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func envIntOr(name string, fallback int) int {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func requireLoopbackURL(t *testing.T, name, value string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		t.Fatalf("invalid %s %q", name, value)
	}
	if parsed.User != nil {
		t.Fatalf("%s must not include credentials", name)
	}
	host := parsed.Hostname()
	if !strings.EqualFold(host, "localhost") {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			t.Fatalf("%s host %q must be loopback", name, host)
		}
	}
	return parsed
}

func localCAFile(t *testing.T) string {
	t.Helper()
	raw := os.Getenv("INFERBRAID_L7_CA_FILE")
	if raw == "" {
		return ""
	}
	path := validateLocalPath(t, "INFERBRAID_L7_CA_FILE", raw)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if !withinLocalRoots(resolved, localRoots(t)...) {
		t.Fatalf("CA file %q resolves outside the local roots", raw)
	}
	info, err := os.Stat(filepath.Clean(resolved))
	if err != nil {
		t.Fatal(err)
	}
	if info.IsDir() {
		t.Fatalf("CA file %q is a directory", raw)
	}
	return resolved
}

func validateLocalPath(t *testing.T, name, raw string) string {
	t.Helper()
	abs, err := filepath.Abs(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !withinLocalRoots(abs, localRoots(t)...) {
		t.Fatalf("%s %q must be inside the working directory or temp directory", name, raw)
	}
	return abs
}

func localRoots(t *testing.T) []string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tempDir := os.TempDir()
	roots := []string{cwd, tempDir}
	if resolved, err := filepath.EvalSymlinks(tempDir); err == nil && resolved != tempDir {
		roots = append(roots, resolved)
	}
	return roots
}

func withinLocalRoots(candidate string, roots ...string) bool {
	for _, root := range roots {
		rel, err := filepath.Rel(root, candidate)
		if err != nil {
			continue
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		return true
	}
	return false
}
