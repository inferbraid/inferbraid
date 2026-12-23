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

func TestMessagesGateway(t *testing.T) {
	var calls atomic.Int32
	canceled := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var req struct {
			Model  string
			Stream bool
			Tools  []struct{ Name string }
			Output json.RawMessage `json:"output_config"`
		}
		if r.URL.Path != "/v1/messages" || r.Header.Get("Anthropic-Version") != "2023-06-01" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "mock-a" {
			t.Error("unexpected upstream request")
		}
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			if req.Output == nil {
				t.Error("missing output config")
			}
			_, _ = io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"{\"ok\":true}"}],"usage":{"input_tokens":0,"output_tokens":4}}`)
			return
		}
		if len(req.Tools) != 1 || req.Tools[0].Name != "weather" {
			t.Error("tool missing")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: "+`{"type":"message_start","message":{"usage":{"input_tokens":7}}}`+"\n\n")
		w.(http.Flusher).Flush()
		if n == 3 {
			select {
			case <-r.Context().Done():
				close(canceled)
			case <-time.After(4 * time.Second):
				t.Error("upstream did not observe cancellation")
			}
			return
		}
		for _, frame := range []string{
			`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tool_42","name":"weather","input":{}}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\":\"Paris\"}"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
			`{"type":"message_stop"}`,
		} {
			_, _ = io.WriteString(w, "data: "+frame+"\n\n")
		}
	}))
	defer backend.Close()
	p := startFullProcess(t, tempStore(t))
	defer p.stop(t)
	client := &http.Client{Timeout: 6 * time.Second}
	set := putProtocolDeclarations(t, client, p.admin, backend.URL, backend.URL, "self_hosted", "anthropic-messages@builtin", "anthropic.messages", "true")
	release := publishPlan(t, client, p.admin, "messages", "", set)
	waitAdmitted(t, client, p.admin, release.CandidateRevision)
	send := func(extra string, want int) string {
		t.Helper()
		resp := protocolRequest(t, client, p.dataURL+"/v1/messages", `{"model":"mock-gpt","messages":[{"role":"user","content":"hello"}],"max_tokens":32,`+extra+`}`)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("status %d want %d body %s", resp.StatusCode, want, raw)
		}
		if calls.Load() == 3 {
			return ""
		}
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	send(`"n":2`, 400)
	send(`"response_format":{"type":"json_object"}`, 400)
	if calls.Load() != 0 {
		t.Fatal("rejected request reached upstream")
	}
	raw := send(`"output_config":{"format":{"type":"json_schema","schema":{"type":"object"}}}`, 200)
	u, ok := meta.ParseAnthropicMessagesUsage([]byte(raw), false)
	if !ok || u.InputTokens == nil || *u.InputTokens != 0 || u.OutputTokens == nil || *u.OutputTokens != 4 || !strings.Contains(raw, `{\"ok\":true}`) {
		t.Fatal(raw)
	}
	const tools = `"stream":true,"tools":[{"name":"weather","input_schema":{"type":"object"}}]`
	stream := send(tools, 200)
	usage, ok := meta.ParseAnthropicMessagesUsage([]byte(stream), true)
	if !ok || usage.InputTokens == nil || *usage.InputTokens != 7 || usage.OutputTokens == nil || *usage.OutputTokens != 5 || usage.TotalTokens != nil || usage.Semantics != "cumulative" || !strings.Contains(stream, "tool_42") || !strings.Contains(stream, "Paris") || !strings.HasSuffix(strings.TrimSpace(stream), `{"type":"message_stop"}`) {
		t.Fatal(stream)
	}
	send(tools, 200)
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation timed out")
	}
	if calls.Load() != 3 {
		t.Fatalf("calls=%d", calls.Load())
	}
}
