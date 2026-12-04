package mockopenai

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestServersHaveIndependentIdentityAndRequestCounts(t *testing.T) {
	first := New()
	second := New()
	if first.InstanceID() == second.InstanceID() {
		t.Fatalf("instance IDs are equal: %q", first.InstanceID())
	}

	srv := httptest.NewServer(first.Handler())
	t.Cleanup(srv.Close)
	resp := postChat(t, srv.Client(), srv.URL, `{"model":"mock","messages":[]}`)
	_ = resp.Body.Close()

	if got := first.ChatRequests.Load(); got != 1 {
		t.Fatalf("first request count = %d, want 1", got)
	}
	if got := second.ChatRequests.Load(); got != 0 {
		t.Fatalf("second request count = %d, want 0", got)
	}
}

func TestStreamFinalBarrierAndCancellationCapture(t *testing.T) {
	final := NewBarrier()
	mock := New(
		WithStreamFrames(
			StreamFrame{Content: "first"},
			StreamFrame{Content: "second"},
		),
		WithFinalFrameBarrier(final),
	)
	srv := httptest.NewServer(mock.Handler())
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"mock","stream":true,"messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer must-not-be-captured")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(line, "first") {
		t.Fatalf("first SSE line = %q", line)
	}

	select {
	case <-mock.FirstFrameWritten():
	case <-time.After(time.Second):
		t.Fatal("first-frame signal was not emitted")
	}
	select {
	case <-final.Reached():
	case <-time.After(time.Second):
		t.Fatal("final barrier was not reached")
	}

	cancel()
	select {
	case captured := <-mock.Cancellations():
		if !captured.Cancelled {
			t.Fatal("cancellation was not marked")
		}
		if got := captured.Header.Get("Authorization"); got != RedactedValue {
			t.Fatalf("authorization header = %q, want redacted", got)
		}
	case <-time.After(time.Second):
		t.Fatal("client cancellation was not captured")
	}

	snap := mock.Snapshot()
	if snap.Counters["chat_requests"] != 1 || snap.Counters["cancellations"] != 1 {
		t.Fatalf("snapshot counters = %#v", snap.Counters)
	}
	if snap.Counters["active_streams"] != 0 {
		t.Fatalf("active streams = %d, want 0", snap.Counters["active_streams"])
	}
}

func TestConfigurableJSONUsageAndBusinessError(t *testing.T) {
	usage := Usage{PromptTokens: 2, CompletionTokens: 3, TotalTokens: 5}
	mock := New(WithUsage(usage))
	srv := httptest.NewServer(mock.Handler())
	t.Cleanup(srv.Close)

	resp := postChat(t, srv.Client(), srv.URL, `{"model":"mock","messages":[]}`)
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Usage Usage `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Usage != usage {
		t.Fatalf("usage = %+v, want %+v", body.Usage, usage)
	}

	failing := New(WithBusinessError(BusinessError{
		Status:  http.StatusTooManyRequests,
		Code:    "rate_limit",
		Type:    "requests",
		Message: "try later",
	}))
	failSrv := httptest.NewServer(failing.Handler())
	t.Cleanup(failSrv.Close)
	failResp := postChat(t, failSrv.Client(), failSrv.URL, `{"model":"mock","messages":[]}`)
	defer func() { _ = failResp.Body.Close() }()
	if failResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d", failResp.StatusCode, http.StatusTooManyRequests)
	}
}

func TestExplicitZeroUsageIsPresentInStream(t *testing.T) {
	mock := New(WithUsage(Usage{}))
	srv := httptest.NewServer(mock.Handler())
	t.Cleanup(srv.Close)

	resp := postChat(t, srv.Client(), srv.URL, `{"model":"mock","stream":true,"messages":[]}`)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`) {
		t.Fatalf("stream body = %q, want explicit zero usage", body)
	}
}

func TestMidStreamInterruptStopsBeforeDone(t *testing.T) {
	mock := New(
		WithStreamFrames(
			StreamFrame{Content: "first"},
			StreamFrame{Content: "second"},
		),
		WithInterruptAfterFrames(1),
	)
	srv := httptest.NewServer(mock.Handler())
	t.Cleanup(srv.Close)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"mock","stream":true,"messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "first") {
		t.Fatalf("stream body = %q, want first frame", body)
	}
	if strings.Contains(string(body), "[DONE]") || strings.Contains(string(body), "second") {
		t.Fatalf("stream body = %q, want interrupted stream", body)
	}
}

func postChat(t *testing.T, client *http.Client, baseURL, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}
