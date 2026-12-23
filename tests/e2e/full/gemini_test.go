package full_test

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/gemini"
)

func TestGeminiGateway(t *testing.T) {
	const body = `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`
	const path = "/v1beta/models/mock-gpt:"
	var calls atomic.Int32
	send := nativeGateway(t, "gemini@builtin", gemini.Operation, "true", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil || string(raw) != body || r.Header.Get("Authorization") != "" || r.Header.Get("X-Goog-Api-Key") != "" {
			t.Error("unexpected payload or credentials")
		}
		switch r.URL.RequestURI() {
		case "/v1beta/models/mock-a:generateContent":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":0}}`)
		case "/v1beta/models/mock-a:streamGenerateContent?alt=sse":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"usageMetadata":
data: {"promptTokenCount":3}}

data: {"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"candidatesTokenCount":2,"totalTokenCount":5}}

`)
		default:
			t.Error("unexpected generation path")
		}
	})
	send(path+"generateContent", `{"contents":[{"parts":[{"text":"a","Text":"b"}]}]}`, 400)
	send(path+"generateContent", `{"contents":[],"contents":[{"parts":[{"text":"b"}]}]}`, 400)
	send(path+"generateContent?key=fake", body, 400)
	send(path+"streamGenerateContent", body, 400)
	send(path+"generateContent", `{"contents":[{"parts":[{"fileData":{"fileUri":"test"}}]}]}`, 400)
	send(path+"generateContent", `{"contents":[],"model":"another"}`, 400)
	if calls.Load() != 0 {
		t.Fatal("unsupported request sent")
	}
	result := send(path+"generateContent", body, 200)
	u := gemini.Usage([]byte(result), false)
	if u.Availability != "partial" || u.InputTokens == nil || *u.InputTokens != 0 || u.TotalTokens != nil {
		t.Fatal(result)
	}
	stream := send(path+"streamGenerateContent?alt=sse", body, 200)
	u = gemini.Usage([]byte(stream), true)
	if !strings.Contains(stream, "STOP") || u.Availability != "reported" || u.InputTokens == nil || *u.InputTokens != 3 || u.OutputTokens == nil || *u.OutputTokens != 2 || u.TotalTokens == nil || *u.TotalTokens != 5 || calls.Load() != 2 {
		t.Fatal(stream)
	}
}
