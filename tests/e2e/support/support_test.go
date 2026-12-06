package support

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestStartMockOpenAIUsesHeldLoopbackListener(t *testing.T) {
	fixture := StartMockOpenAI(t, mockopenai.WithInstanceID("support-test"))
	req, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		fixture.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"mock","messages":[]}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "mock reply") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if fixture.Mock.ChatRequests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", fixture.Mock.ChatRequests.Load())
	}
}
