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
)

func protocolRequest(t *testing.T, client *http.Client, url, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = fullHost
	if req.URL.Path == "/v1/messages" {
		req.Header.Set("Anthropic-Version", "2023-06-01")
		req.Header.Set("X-Api-Key", "fake-caller")
	}
	req.Header.Set("Authorization", "Bearer "+fullAPIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestEmbeddingsGateway(t *testing.T) {
	var calls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var req struct {
			Model string
			Input []string
		}
		if r.URL.Path != "/v1/embeddings" || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "mock-a" || strings.Join(req.Input, ",") != "a,b" {
			t.Error("unexpected embedding request")
		}
		w.Header().Set("Content-Type", "application/json")
		if n == 3 {
			_, _ = io.WriteString(w, strings.Repeat(" ", 4<<20)+`{}`)
			return
		}
		if n == 2 {
			_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":[3]}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"model":"mock-a","data":[{"index":1,"embedding":[2]},{"index":0,"embedding":[1]}],"usage":{"prompt_tokens":0,"total_tokens":0}}`)
	}))
	defer backend.Close()
	p := startFullProcess(t, tempStore(t))
	defer p.stop(t)
	client := &http.Client{Timeout: 5 * time.Second}
	set := putProtocolDeclarations(t, client, p.admin, backend.URL, backend.URL, "self_hosted", "openai-embeddings@builtin", "openai.embeddings", "false")
	release := publishPlan(t, client, p.admin, "embeddings", "", set)
	waitAdmitted(t, client, p.admin, release.CandidateRevision)
	send := func(input string, want int) string {
		t.Helper()
		resp := protocolRequest(t, client, p.dataURL+"/v1/embeddings", `{"model":"mock-gpt","input":`+input+`}`)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("status %d want %d body %s err %v", resp.StatusCode, want, raw, err)
		}
		return string(raw)
	}
	for _, input := range []string{`"x","encoding_format":"base64","Encoding_Format":"float"`, `"x","input":"y"`, `"x","Stream":false`, `[]`, `[1,2]`, `"x","stream":true`, `"x","encoding_format":"base64"`} {
		send(input, 400)
	}
	if calls.Load() != 0 {
		t.Fatal("invalid request reached upstream")
	}
	const batch = `["a","b"]`
	got := send(batch, 200)
	if !strings.Contains(got, `"model":"mock-gpt"`) || !strings.Contains(got, `"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[2]}]`) {
		t.Fatal(got)
	}
	send(batch, 502)
	send(batch, 502)
	if calls.Load() != 3 {
		t.Fatalf("calls %d", calls.Load())
	}
}
