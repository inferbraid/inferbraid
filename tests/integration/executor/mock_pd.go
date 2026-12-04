package executor_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
)

// mockPDCluster is a dual-role Prefill/Decode mock using the mock-pd/v1 dialect.
// Prefill returns a handoff token; Decode requires that token. This is a
// reference fixture only and does not claim production engine compatibility.
type mockPDCluster struct {
	Prefill *httptest.Server
	Decode  *httptest.Server

	mu sync.Mutex

	prefillHits atomic.Int64
	decodeHits  atomic.Int64

	prefillOrder []string
	decodeOrder  []string
	failPrefill  bool
	failDecode   bool
}

func newMockPDCluster() *mockPDCluster {
	c := &mockPDCluster{}
	c.Prefill = httptest.NewServer(http.HandlerFunc(c.handlePrefill))
	c.Decode = httptest.NewServer(http.HandlerFunc(c.handleDecode))
	return c
}

func (c *mockPDCluster) Close() {
	c.Prefill.Close()
	c.Decode.Close()
}

func (c *mockPDCluster) handlePrefill(w http.ResponseWriter, r *http.Request) {
	c.prefillHits.Add(1)
	body, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	c.prefillOrder = append(c.prefillOrder, r.Method+" "+r.URL.Path)
	fail := c.failPrefill
	c.mu.Unlock()
	if fail {
		http.Error(w, "prefill failed", http.StatusBadGateway)
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/prefill" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	token := "handoff-" + string(body)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"handoff_token": token,
		"role":          "prefill",
	})
}

func (c *mockPDCluster) handleDecode(w http.ResponseWriter, r *http.Request) {
	c.decodeHits.Add(1)
	c.mu.Lock()
	c.decodeOrder = append(c.decodeOrder, r.Method+" "+r.URL.Path+" token="+r.Header.Get("X-Mock-PD-Handoff"))
	fail := c.failDecode
	c.mu.Unlock()
	if fail {
		http.Error(w, "decode failed", http.StatusBadGateway)
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/decode" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if r.Header.Get("X-Mock-PD-Handoff") == "" {
		http.Error(w, "missing handoff", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, "data: {\"role\":\"decode\",\"ok\":true}\n\n")
}
