package full_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

var continuousSinks = []string{"slow-one", "slow-two", "fast"}

type continuousObserver struct {
	*testGovernancePlugin
	name              string
	gate              <-chan struct{}
	entered, finished atomic.Int32
}

func (o *continuousObserver) Describe(ctx context.Context, req *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	d, err := o.testGovernancePlugin.Describe(ctx, req)
	if err != nil {
		return nil, err
	}
	d.Name = o.name
	d.ImplementationId = "example/" + o.name + "/1"
	return d, nil
}

func (o *continuousObserver) ConsumeEvents(_ context.Context, b *pluginv1.EventBatch) (*pluginv1.EventAck, error) {
	var n int32
	for range b.GetEvents() {
		n++
	}
	o.entered.Add(n)
	if o.gate != nil {
		<-o.gate
	}
	o.finished.Add(n)
	return &pluginv1.EventAck{Accepted: n}, nil
}

func startContinuousObservers(t *testing.T, dir string) (observers []*continuousObserver, unblock func()) {
	t.Helper()
	gate := make(chan struct{})
	unblock = sync.OnceFunc(func() { close(gate) })
	observers = make([]*continuousObserver, 0, len(continuousSinks))
	for _, name := range continuousSinks {
		o := &continuousObserver{testGovernancePlugin: &testGovernancePlugin{mode: "observer"}, name: name}
		if name != "fast" {
			o.gate = gate
		}
		serveProtoPlugin(t, filepath.Join(dir, name+".sock"), func(server *grpc.Server) {
			pluginv1.RegisterPluginInfoServer(server, o)
			pluginv1.RegisterObserverServer(server, o)
		})
		observers = append(observers, o)
	}
	t.Cleanup(unblock)
	return observers, unblock
}

func checkContinuousObservers(t *testing.T, client *http.Client, host *fullProcess, observers []*continuousObserver, unblock func()) {
	t.Helper()
	defer func() {
		for _, o := range observers {
			t.Logf("%s entered=%d finished=%d", o.name, o.entered.Load(), o.finished.Load())
		}
	}()
	// Each K2 produces attempt and completion events. Streaming K2 also
	// reports its first token. Both K2 responses must reach the fast observer and host telemetry
	// before releasing either slow receiver or finishing the original K1.
	awaitGovernance(t, func() bool {
		if observers[0].entered.Load() == 0 || observers[1].entered.Load() == 0 || observers[2].finished.Load() != 5 {
			return false
		}
		res := adminRequest(t, client, http.MethodGet, host.admin+"/admin/v1/telemetry/caller-keys/stats?releaseGroup="+fullGroup+"&window=7d", "", nil)
		defer res.Body.Close()
		var stats adminv1.TelemetryCallerKeyStats
		if err := json.NewDecoder(res.Body).Decode(&stats); err != nil || res.StatusCode != 200 {
			t.Fatalf("telemetry %d %v", res.StatusCode, err)
		}

		for _, item := range stats.Items {
			if item.Subject == "second-user" && item.Requests == 2 {
				return true
			}
		}
		return false
	})
	for _, o := range observers[:2] {
		if o.finished.Load() != 0 {
			t.Fatal("slow receiver finished before release")
		}
	}
	unblock()
	awaitGovernance(t, func() bool { return observers[0].finished.Load() == 5 && observers[1].finished.Load() == 5 })
	t.Log("K1 open: two K2 requests in host telemetry, five fast events, both slow receivers drained")
}
