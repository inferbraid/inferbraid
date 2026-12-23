package httpserver_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type nativeCase struct{ operation, path, body string }

func (c nativeCase) run(t *testing.T, payload string, stream bool, status int) meta.Usage {
	t.Helper()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		_, _ = io.WriteString(w, payload)
	}))
	defer up.Close()
	obs := &recordingObserver{events: make(chan plugin.Event, 32)}
	s := readinessServer(t, readinessOptions{operation: c.operation, upstream: up.URL, observer: obs, caps: map[string]string{"streaming": "true"}})
	// Exercise full streams under race instrumentation using the normal transport budget.
	if len(payload) > 4<<20 {
		s.RequestTimeout = 30 * time.Second
	}
	req := httptest.NewRequestWithContext(t.Context(), "POST", "http://chat.example.test/gateway"+c.path, strings.NewReader(c.body))
	req.Header.Set("Anthropic-Version", "2023-06-01")
	rec := httptest.NewRecorder()
	aborted := false
	func() {
		defer func() {
			if p := recover(); p != nil {
				if err, ok := p.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
					panic(p)
				}
				aborted = true
			}
		}()
		s.Handler().ServeHTTP(rec, req)
	}()
	wantCalls := int32(1)
	if status == 400 || status == 503 {
		wantCalls = 0
	}
	if aborted != (status == 0) || (status != 0 && rec.Code != status) || calls.Load() != wantCalls {
		t.Fatalf("%s status=%d calls=%d body=%.150s", c.operation, rec.Code, calls.Load(), rec.Body.String())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := s.WaitObservers(ctx); err != nil {
		t.Fatal(err)
	}
	var usage meta.Usage
	var terminal string
	for ((status == 200 || status == 0) && usage.Availability == "") || terminal == "" {
		select {
		case event := <-obs.events:
			switch event.Type {
			case "usage":
				usage, _ = event.Payload["usage"].(meta.Usage)
			case "request.completed", "request.failed":
				terminal = event.Type
				if status == 0 && event.Payload["failureKind"] != "stream_aborted" && event.Payload["failureKind"] != "upstream_incomplete" {
					t.Fatalf("unexpected stream failure %v", event.Payload)
				}
			}
		case <-ctx.Done():
			t.Fatalf("terminal=%s usage=%+v", terminal, usage)
		}
	}
	if (status == 200) != (terminal == "request.completed") {
		t.Fatalf("terminal=%s", terminal)
	}
	return usage
}

func TestNativeEmbeddings(t *testing.T) {
	c := nativeCase{"openai.embeddings", "/v1/embeddings", `{"model":"model-a","input":"hi"}`}
	c.cancel(t)
	c.run(t, "data: {}\n\n", true, 502)
	for _, bad := range []string{"-1", "1.5", "9223372036854775808"} {
		c.run(t, `{"data":[{"index":0,"embedding":[1]}],"usage":{"prompt_tokens":0,"total_tokens":`+bad+`}}`, false, 502)
	}
	partial := c.run(t, `{"data":[{"index":0,"embedding":[1]}],"usage":{"prompt_tokens":0}}`, false, 200)
	if partial.Availability != meta.UsagePartial || partial.InputTokens == nil || *partial.InputTokens != 0 || partial.TotalTokens != nil {
		t.Fatal(partial)
	}
	u := c.run(t, `{"data":[{"index":0,"embedding":[1]}],"usage":{"prompt_tokens":0,"total_tokens":0}}`, false, 200)
	if u.Availability != meta.UsageReported || u.InputTokens == nil || *u.InputTokens != 0 || u.OutputTokens != nil {
		t.Fatal(u)
	}
	c.run(t, `{"data":[{"index":1,"index":0,"embedding":[1]}]}`, false, 502)
}

func (c nativeCase) cancel(t *testing.T) {
	t.Helper()
	started, stopped := make(chan struct{}, 2), make(chan struct{}, 2)
	up := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		started <- struct{}{}
		select {
		case <-r.Context().Done():
			stopped <- struct{}{}
		case <-time.After(4 * time.Second):
		}
	}))
	defer up.Close()
	s := readinessServer(t, readinessOptions{operation: c.operation, upstream: up.URL, caps: map[string]string{"streaming": "true"}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "POST", "http://chat.example.test/gateway"+c.path, strings.NewReader(c.body))
	req.Header.Set("Anthropic-Version", "2023-06-01")
	done := make(chan struct{})
	go func() { defer close(done); s.Handler().ServeHTTP(httptest.NewRecorder(), req) }()
	select {
	case <-started:
		cancel()
	case <-time.After(2 * time.Second):
		t.Fatal("no upstream request")
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream not canceled")
	}
	<-done
	if len(started) != 0 {
		t.Fatal("canceled request replayed")
	}
}

func TestMessageEventConsistency(t *testing.T) {
	c := nativeCase{"anthropic.messages", "/v1/messages", `{"model":"model-a","messages":[{"role":"user","content":"hi"}],"max_tokens":0,"max_toKens":1}`}
	c.run(t, "", false, 400)
	c.body = `{"model":"model-a","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`
	c.run(t, `{"type":"message","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":-1}}`, false, 502)
	c.body = strings.TrimSuffix(c.body, "}") + `,"stream":true}`
	const start = "event: message_start\r\ndata: " + `{"type":"message_start","message":{"usage":{"input_tokens":0}}}` + "\r\n\r\n"
	c.run(t, strings.Replace(start, "input_tokens\":0", "input_tokens\":-1", 1), true, 502)
	c.run(t, strings.Replace(start, "event: message_start", "event: message_delta", 1), true, 502)
	for _, bad := range []string{
		"event: message_delta\ndata: {\"type\":\"message_stop\"}\n\n",
		"event: message_delta\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		"data: " + `{"type":"message_delta","delta":{},"usage":{"output_tokens":-1}}` + "\n\n",
	} {
		u := c.run(t, start+bad, true, 0)
		if u.InputTokens == nil || *u.InputTokens != 0 || u.OutputTokens != nil || u.Availability != meta.UsagePartial {
			t.Fatal(u)
		}
	}
}

func TestNativeMessages(t *testing.T) {
	const start = "data: " + `{"type":"message_start","message":{"usage":{"input_tokens":0}}}` + "\n\n"
	c := nativeCase{"anthropic.messages", "/v1/messages", ""}
	for _, content := range []string{`[42]`, `[]`, `[{"type":"text","Text":"x"}]`, `[{"type":"text","type":"text","text":"x"}]`} {
		c.body = `{"model":"model-a","max_tokens":5,"messages":[{"role":"user","content":` + content + `}]}`
		c.run(t, "", false, 400)
	}
	c.body = `{"model":"model-a","max_tokens":5,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"b","input":{}}]}]}`
	c.run(t, "", false, 503)
	const prefix = `{"model":"model-a","max_tokens":5,"messages":[{"role":"user","content":"hello"}]`
	c.body = prefix + "}"
	c.httpErrors(t)
	for _, bad := range []string{"oops", `{"type":"error"}`, `{"type":"message","content":[42]}`} {
		c.run(t, bad, false, 502)
	}
	c.body = prefix + `,"stream":true}`
	c.run(t, start, true, 0)
	c.run(t, "data: {\"type\":\"error\"}\n\n", true, 502)
	c.run(t, start+"event: error\ndata: {}\n\n", true, 0)
	padding := strings.Repeat("data: "+`{"type":"ping","padding":"`+strings.Repeat("x", 128<<10)+`"}`+"\n\n", 33)
	u := c.run(t, start+padding+`data: {"type":"message_delta","delta":{},"usage":
data: {"output_tokens":7}}

data: {"type":"message_stop"}

`, true, 200)
	if u.Availability != meta.UsageReported || u.InputTokens == nil || *u.InputTokens != 0 || u.OutputTokens == nil || *u.OutputTokens != 7 || u.TotalTokens != nil {
		t.Fatal(u)
	}
}

func TestResponseWireConflicts(t *testing.T) {
	const prefix = `{"model":"model-a","input":"hi","store":false`
	c := nativeCase{"openai.responses", "/v1/responses", prefix + `,"bacKground":true,"background":false}`}
	c.run(t, "", false, 400)
	c.body = prefix + `,"bac\u212aground":false}`
	c.run(t, "", false, 400)
	c.body = prefix + "}"
	const invalid = `{"object":"response","status":"completed","output":[],"usage":{"input_tokens":0,"total_tokens":-1}}`
	c.run(t, invalid, false, 502)
	c.body = prefix + `,"stream":true}`
	const start = "data: " + `{"type":"response.created","response":{"status":"in_progress"}}` + "\n\n"
	bad := "data: " + `{"type":"response.completed","response":` + invalid + "}\n\n"
	c.run(t, bad, true, 502)
	u := c.run(t, start+bad, true, 0)
	if u.Availability != meta.UsageMissing || u.InputTokens != nil || u.TotalTokens != nil {
		t.Fatal(u)
	}
	valid := strings.Replace(bad, "-1", "0", 1)
	c.run(t, start+"event: response.failed\n"+valid, true, 0)
	u = c.run(t, start+"event: response.completed\n"+valid, true, 200)
	if u.Availability != meta.UsagePartial || u.TotalTokens == nil || *u.TotalTokens != 0 || u.OutputTokens != nil {
		t.Fatal(u)
	}
}

func TestNativeResponses(t *testing.T) {
	const prefix = `{"model":"model-a","input":"hi","store":false`
	c := nativeCase{"openai.responses", "/v1/responses", prefix + "}"}
	c.httpErrors(t)
	c.cancel(t)
	for _, bad := range []string{"oops", `{"object":"response","output":[],"status":"failed"}`, `{"object":"response","status":"incomplete","output":[]}`, `{"object":"response","status":"completed","output":[42]}`} {
		c.run(t, bad, false, 502)
	}
	c.body = prefix + `,"stream":true}`
	start := `data: {"type":"response.created","response":{"status":"in_progress"}}

`
	c.run(t, start, true, 0)
	for _, kind := range []string{"response.failed", "response.incomplete", "error"} {
		frame := "data: " + `{"type":"` + kind + `"}` + "\n\n"
		c.run(t, frame, true, 502)
		c.run(t, start+frame, true, 0)
	}
	padding := strings.Repeat("data: "+`{"type":"response.output_text.delta","delta":"`+strings.Repeat("x", 128<<10)+`"}`+"\n\n", 33)
	u := c.run(t, start+padding+`data: {"type":"response.completed","response":{"object":"response","status":"completed","output":[],"usage":
data: {"input_tokens":1,"output_tokens":0,"total_tokens":1}}}

`, true, 200)
	if u.Availability != meta.UsageReported || u.OutputTokens == nil || *u.OutputTokens != 0 {
		t.Fatal(u)
	}
}

func TestNativeRerank(t *testing.T) {
	c := nativeCase{"rerank.v1", "/v1/rerank", `{"model":"model-a","query":"q","documents":["a"]}`}
	c.httpErrors(t)
	c.cancel(t)
	u := c.run(t, `{"results":[{"index":0,"relevance_score":0}]}`, false, 200)
	if u.Availability != meta.UsageNotApplicable || u.InputTokens != nil || u.OutputTokens != nil || u.TotalTokens != nil {
		t.Fatal(u)
	}
	c.run(t, `{"results":[{"index":0,"Index":0,"relevance_score":1}]}`, false, 502)
	c.run(t, strings.Repeat(" ", 4<<20)+`{"results":[{"index":0,"relevance_score":1}]}`, false, 502)
}

func TestNativeGemini(t *testing.T) {
	const base = "/v1beta/models/model-a:"
	c := nativeCase{"gemini.generateContent", base + "generateContent", `{"contents":[{"parts":[{"text":"hi"}]}]}`}
	c.httpErrors(t)
	c.cancel(t)
	const block = `{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":0}}`
	u := c.run(t, block, false, 200)
	if u.Availability != meta.UsagePartial || u.InputTokens == nil || *u.InputTokens != 0 {
		t.Fatal(u)
	}
	for _, bad := range []string{"oops", `{"error":{"code":403}}`, `{"candidates":[]}`, `{"candidates":[{"finishReason":"invalid"}]}`} {
		c.run(t, bad, false, 502)
	}
	c.path = base + "streamGenerateContent?alt=sse"
	c.run(t, "data: "+block+"\n\n", true, 200)
	c.run(t, "data: {\"candidates\":[]}\n\n", true, 502)
	start := `data: {"usageMetadata":
data: {"promptTokenCount":0}}

`
	c.run(t, start, true, 0)
	c.run(t, start+"data: {\"error\":{}}\n\n", true, 0)
	padding := strings.Repeat("data: "+`{"candidates":[{"content":{"parts":[{"text":"`+strings.Repeat("x", 128<<10)+`"}]}}]}`+"\n\n", 33)
	u = c.run(t, start+padding+`data: {"candidates":[{"finishReason":"STOP"}]}

data: {"usageMetadata":
data: {"candidatesTokenCount":3,"totalTokenCount":3}}

`, true, 200)
	if u.Availability != meta.UsageReported || u.InputTokens == nil || *u.InputTokens != 0 || u.OutputTokens == nil || *u.OutputTokens != 3 {
		t.Fatal(u)
	}
}

func TestGeminiAccountingTrailers(t *testing.T) {
	const base = "/v1beta/models/model-a:"
	c := nativeCase{"gemini.generateContent", base + "generateContent", `{"contents":[{"parts":[{"text":"hi"}]}]}`}
	const stop = `{"candidates":[{"finishReason":"STOP"}]}`
	const withZero = `{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"totalTokenCount":0}}`
	c.run(t, strings.Replace(withZero, ":0", ":-1", 1), false, 502)
	c.path = base + "streamGenerateContent?alt=sse"
	frame := func(raw string) string { return "data: " + raw + "\n\n" }
	good := frame(`{"usageMetadata":{"totalTokenCount":3}}`)
	for _, bad := range []string{`{"usageMetadata":{"totalTokenCount":-1}}`, `{"usageMetadata":{"promptTokenCount":-1}}`, `{"usageMetadata":{"candidatesTokenCount":-1}}`, `{"usageMetadata":{"totalTokenCount":3,"totalTokenCount":4}}`, `{"usageMetadata":{"totalToKenCount":-1}}`, `{"usageMetadata":{"totalTokenCount":"3"}}`} {
		c.run(t, frame(bad), true, 502)
		u := c.run(t, frame(stop)+frame(bad), true, 0)
		if u.Availability != meta.UsageMissing || u.TotalTokens != nil {
			t.Fatal(u)
		}
	}
	for _, extra := range []string{good, frame(`{"usageMetadata":{"totalTokenCount":4}}`), frame(`{"usageMetadata":{"totalTokenCount":-1}}`)} {
		u := c.run(t, frame(stop)+good+extra, true, 0)
		if u.Availability != meta.UsagePartial || u.TotalTokens == nil || *u.TotalTokens != 3 || u.InputTokens != nil {
			t.Fatal(u)
		}
	}
	u := c.run(t, frame(withZero)+good, true, 0)
	if u.TotalTokens == nil || *u.TotalTokens != 0 {
		t.Fatal(u)
	}
}
