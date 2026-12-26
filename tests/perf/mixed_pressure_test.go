package perf_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/drain"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
	"github.com/inferbraid/inferbraid/tests/perf"
)

// TestMixedPressure exercises dynamic endpoints, slow client, failover, long
// stream, and hot switch under shared load, recording peak resources and recovery.
func TestMixedPressure(t *testing.T) {
	agg := sharedAggregator(t)
	finalA := mockopenai.NewBarrier()
	poolA := mockopenai.New(
		mockopenai.WithInstanceID("mixed-a"),
		mockopenai.WithStreamFrames(
			mockopenai.StreamFrame{Content: "a-1"},
			mockopenai.StreamFrame{Content: "a-2"},
		),
		mockopenai.WithFinalFrameBarrier(finalA),
	)
	poolB := mockopenai.New(
		mockopenai.WithInstanceID("mixed-b"),
		mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: "b-1"}),
	)
	poolAURL := startMock(t, poolA)
	poolBURL := startMock(t, poolB)

	store := filepath.Join(t.TempDir(), "mixed.db")
	process := startMerged(t, store, "")
	t.Cleanup(func() { process.stop(t) })

	adminClient, _ := newReuseClient()
	set := putPerfDeclarations(t, adminClient, process.admin, poolAURL, poolBURL, true)
	release := publishPlan(t, adminClient, process.admin, "mixed-a", "", set)
	waitAdmitted(t, adminClient, process.admin, release.CandidateRevision)

	client, _ := newReuseClient()
	marks := &perf.Watermarks{}
	sampler := perf.StartSampler(15 * time.Millisecond)

	var (
		longOK         atomic.Int64
		slowOK         atomic.Int64
		hotHits        atomic.Int64
		failovers      atomic.Int64
		dynamicUpdates atomic.Int64
	)

	var wg sync.WaitGroup
	errCh := make(chan error, 32)

	// Background short traffic while mutations run.
	stopTraffic := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stopTraffic:
					return
				default:
				}
				marks.Enter()
				_ = doChat(context.Background(), client, process.dataURL, perfAPIKey, perfHost, false)
				marks.Leave()
				time.Sleep(5 * time.Millisecond)
			}
		})
	}

	// Long stream with final-frame barrier.
	wg.Go(func() {
		marks.Enter()
		defer marks.Leave()
		var releaseOnce sync.Once
		go func() {
			select {
			case <-poolA.FirstFrameWritten():
				time.Sleep(30 * time.Millisecond)
				releaseOnce.Do(finalA.Release)
			case <-time.After(3 * time.Second):
				releaseOnce.Do(finalA.Release)
				errCh <- fmt.Errorf("long stream first frame timeout")
			}
		}()
		sample := doChat(context.Background(), client, process.dataURL, perfAPIKey, perfHost, true)
		releaseOnce.Do(finalA.Release)
		if sample.Err != nil {
			errCh <- sample.Err
			return
		}
		longOK.Add(1)
	})

	// Slow client think-time after a completed request.
	wg.Go(func() {
		marks.Enter()
		defer marks.Leave()
		sample := doChat(context.Background(), client, process.dataURL, perfAPIKey, perfHost, false)
		time.Sleep(80 * time.Millisecond)
		if sample.Err == nil {
			slowOK.Add(1)
		} else {
			errCh <- sample.Err
		}
	})

	// Dynamic endpoint generation bump (test goroutine).
	poolSpec := adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		UpstreamModel: "mock-a", UpstreamAuth: "none",
		Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
		StaticEndpoints: []adminv1.Endpoint{
			{ID: "a-1", Generation: "g2", Address: poolAURL, Selectable: true},
			{ID: "a-2", Generation: "g2", Address: poolAURL, Selectable: true},
		},
	}
	set.poolA = putDeclaration(t, adminClient,
		process.admin+"/admin/v1/namespaces/default/pools/pool-a", set.poolA, poolSpec)
	dynamicUpdates.Add(1)

	// Failover / hot switch to pool-b.
	route := adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat",
		Targets: []adminv1.RouteTarget{
			{Pool: "pool-a", Weight: 0},
			{Pool: "pool-b", Weight: 100},
		},
	}
	set.route = putDeclaration(t, adminClient,
		process.admin+"/admin/v1/namespaces/default/entries/chat/routes/mock-gpt", set.route, route)
	switched := publishPlan(t, adminClient, process.admin, "mixed-b", release.CandidateRevision, set)
	waitAdmitted(t, adminClient, process.admin, switched.CandidateRevision)
	failovers.Add(1)

	beforeB := poolB.ChatRequests.Load()
	for range 6 {
		marks.Enter()
		sample := doChat(context.Background(), client, process.dataURL, perfAPIKey, perfHost, false)
		marks.Leave()
		if sample.Err != nil {
			t.Fatalf("post-switch chat: %v", sample.Err)
		}
		hotHits.Add(1)
	}
	if poolB.ChatRequests.Load() <= beforeB {
		t.Fatal("hot switch did not reach pool-b")
	}

	close(stopTraffic)
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("mixed pressure timed out")
	}
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Logf("mixed pressure worker note: %v", err)
		}
	}

	recovered := 0
	for range 5 {
		sample := doChat(context.Background(), client, process.dataURL, perfAPIKey, perfHost, false)
		if sample.Err == nil {
			recovered++
		}
	}
	peakRSS, _ := sampler.Stop()

	// Reuse R-01 drain barrier fixture for L7 reject-after-barrier proof.
	ctrl := drain.New()
	h2URL := startH2C(t, ctrl.Listener("data").Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	})))
	h2Client := newH2CClient()
	pingReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, h2URL+"/ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := h2Client.Do(pingReq)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	ctrl.ActivateBarrier("mixed-barrier")
	pingReq2, err := http.NewRequestWithContext(context.Background(), http.MethodGet, h2URL+"/ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp2, err := h2Client.Do(pingReq2)
	if err != nil {
		t.Fatal(err)
	}
	if resp2.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("barrier status=%d", resp2.StatusCode)
	}
	_ = resp2.Body.Close()

	row := perf.MixedPressureRow{
		PeakInFlight:           marks.PeakInFlight(),
		External:               sampler.External(),
		PeakRSSMiB:             float64(peakRSS) / (1024 * 1024),
		FailoverRecoveries:     int(failovers.Load()),
		HotSwitchHits:          int(hotHits.Load()),
		LongStreamOK:           int(longOK.Load()),
		SlowClientOK:           int(slowOK.Load()),
		DynamicEndpointUpdates: int(dynamicUpdates.Load()),
		Recovered:              recovered >= 4,
		Notes: "Mock configured Core + R-01 drain barrier reuse; TLS-off loopback. " +
			"Long-stream final barrier released after first frame.",
	}
	if !row.Recovered || row.HotSwitchHits == 0 || row.DynamicEndpointUpdates == 0 {
		t.Fatalf("mixed pressure did not recover cleanly: %+v", row)
	}
	agg.SetMixed(row)
}
