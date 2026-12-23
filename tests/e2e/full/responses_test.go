package full_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

func nativeGateway(t *testing.T, mount, operation, streaming string, handler http.HandlerFunc) func(string, string, int) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	p := startFullProcess(t, tempStore(t))
	t.Cleanup(func() { p.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}
	set := putProtocolDeclarations(t, client, p.admin, server.URL, server.URL, "self_hosted", mount, operation, streaming)
	release := publishPlan(t, client, p.admin, "native", "", set)
	waitAdmitted(t, client, p.admin, release.CandidateRevision)
	return func(path, body string, want int) string {
		t.Helper()
		resp := protocolRequest(t, client, p.dataURL+path, body)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("status %d want %d body %s err %v", resp.StatusCode, want, raw, err)
		}
		return string(raw)
	}
}

func TestStatelessResponsesGateway(t *testing.T) {
	var calls atomic.Int32
	const path = "/v1/responses"
	send := nativeGateway(t, "openai-responses@builtin", "openai.responses", "true", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Model  string
			Store  *bool
			Stream bool
			Input  string
		}
		if r.URL.Path != path || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "mock-a" || req.Store == nil || *req.Store || req.Input != "hello" {
			t.Error("unexpected upstream request")
		}
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `event: response.completed
data: {"type":"response.completed","response":{"object":"response","status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":0,"total_tokens":2}}}

`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"response","status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":0,"total_tokens":2}}`)
	})
	const prefix = `{"model":"mock-gpt","input":"hello"`
	for _, suffix := range []string{`,"store":true,"store":false}`, `,"store":false,"Stream":true}`, `,"store":false,"text":{"format":{"type":"other"}}}`, `,"store":false,"text":{"format":{"type":"json_schema","name":"x"}}}`, `,"store":false,"tools":[{"type":"function"}]}`, `}`, `,"store":true}`, `,"store":false,"previous_response_id":"other"}`, `,"store":false,"background":true}`, `,"store":false,"conversation":"other"}`, `,"store":false,"tools":[{"type":"file_search"}]}`} {
		send(path, prefix+suffix, 400)
	}
	if calls.Load() != 0 {
		t.Fatal("stateful request reached upstream")
	}
	for _, stream := range []bool{false, true} {
		extra := ""
		if stream {
			extra = `,"stream":true`
		}
		body := send(path, prefix+extra+`,"store":false}`, 200)
		u, ok := meta.ParseOpenAIResponsesUsage([]byte(body), stream)
		if !ok || u.InputTokens == nil || *u.InputTokens != 2 || u.OutputTokens == nil || *u.OutputTokens != 0 || u.TotalTokens == nil || *u.TotalTokens != 2 || (stream && !strings.Contains(body, "response.completed")) {
			t.Fatal(body)
		}
	}
	send(path, prefix+`,"store":false,"tools":[{"type":"function","name":"f","parameters":{"type":"object"}}],"text":{"format":{"type":"json_schema","name":"out","schema":{"type":"object"}}}}`, 200)
	if calls.Load() != 3 {
		t.Fatalf("calls %d", calls.Load())
	}
}
