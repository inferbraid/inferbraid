package perf_test

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

type comparisonPair [2]*mockopenai.Server

func newComparisonPair(models [2]string) comparisonPair {
	var pair comparisonPair
	// Each backend receives JSON first, then SSE. Match the mock's second
	// request ID and emit a stop chunk before its usage and [DONE] frames.
	for i, id := range []string{"a", "b"} {
		stop := fmt.Sprintf(`{"id":"%s-2","object":"chat.completion.chunk","model":%q,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`, id, models[i])
		pair[i] = mockopenai.New(mockopenai.WithInstanceID(id), mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: "perf"}, mockopenai.StreamFrame{Raw: stop}))
	}
	return pair
}

func (p comparisonPair) hits() [2]int64 {
	return [2]int64{p[0].ChatRequests.Load(), p[1].ChatRequests.Load()}
}

func (p comparisonPair) replay(t *testing.T, url, key, host, model string, target int, want [2]int64) {
	t.Helper()
	client, _ := newReuseClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	defer client.CloseIdleConnections()
	for _, stream := range []bool{false, true} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/v1/chat/completions", bytes.NewReader(chatPayload(stream)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		if host != "" {
			req.Host = host
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		sample, err := comparisonAnswer(response, stream, model)
		_ = response.Body.Close()
		want[target]++
		got := p.hits()
		t.Logf("target=%d stream=%t cumulative_hits=%v terminal=%v error=%v", target, stream, got, sample.Terminal > 0, err)
		if err != nil || got != want {
			t.Fatalf("expected successful chat and cumulative hits %v", want)
		}
	}
}

func TestGatewayComparisonCore(t *testing.T) {
	pair := newComparisonPair([2]string{"mock-a", "mock-b"})
	a, b := startMock(t, pair[0]), startMock(t, pair[1])
	process := startMerged(t, filepath.Join(t.TempDir(), "comparison.db"), "")
	t.Cleanup(func() { process.stop(t) })
	client, _ := newReuseClient()
	set := putPerfDeclarations(t, client, process.admin, a, b, false)
	release := publishPlan(t, client, process.admin, "comparison-a", "", set)
	waitAdmitted(t, client, process.admin, release.CandidateRevision)
	if sample := doChat(t.Context(), client, process.dataURL, "invalid", perfHost, false); sample.Err == nil || sample.Err.Error() != "chat status=401" || pair.hits() != [2]int64{} {
		t.Fatal("invalid key must fail before inference")
	}
	pair.replay(t, process.dataURL, perfAPIKey, perfHost, "mock-a", 0, [2]int64{})
	set.route = putDeclaration(t, client, process.admin+"/admin/v1/namespaces/default/entries/chat/routes/"+set.model, set.route, adminv1.ModelRouteSpec{
		Model: set.model, OperationID: "openai.chat", Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 0}, {Pool: "pool-b", Weight: 100}},
	})
	switched := publishPlan(t, client, process.admin, "comparison-b", release.CandidateRevision, set)
	waitAdmitted(t, client, process.admin, switched.CandidateRevision)
	pair.replay(t, process.dataURL, perfAPIKey, perfHost, "mock-b", 1, [2]int64{2, 0})
	if pair.hits() != [2]int64{2, 2} {
		t.Fatal("unexpected upstream traffic")
	}
}

// Only the isolated container runner sets this variable. No external URLs are accepted.
func TestGatewayComparisonContainer(t *testing.T) {
	phase := os.Getenv("INFERBRAID_COMPARISON_PHASE")
	if phase == "" {
		t.Skip("requires isolated gateway runner")
	}
	if phase != "a" && phase != "b" {
		t.Fatal("invalid phase")
	}
	pair := newComparisonPair([2]string{"mock-gpt", "mock-gpt"})
	var lc net.ListenConfig
	for i, addr := range []string{"127.0.0.1:19081", "127.0.0.1:19082"} {
		listener, err := lc.Listen(t.Context(), "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewUnstartedServer(pair[i].Handler())
		_ = server.Listener.Close()
		server.Listener = listener
		server.Start()
		t.Cleanup(server.Close)
	}
	const addr = "127.0.0.1:19080"
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	var dialer net.Dialer
	for {
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err == nil {
			_ = conn.Close()
			break
		}
		if ctx.Err() != nil {
			t.Fatal("gateway did not listen")
		}
		time.Sleep(200 * time.Millisecond)
	}
	pair.replay(t, "http://"+addr, os.Getenv("INFERBRAID_COMPARISON_KEY"), "", "mock-gpt", int(phase[0]-'a'), [2]int64{})
}
