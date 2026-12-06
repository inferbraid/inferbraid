package drain_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/dataplane/drain"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestBarrierRejectsNewRequestsAndReportsDrained(t *testing.T) {
	t.Parallel()
	ctrl := drain.New()
	var draining, drained string
	var force int64
	ctrl.SetHooks(func(id string) { draining = id }, func(id string, n int64) {
		drained = id
		force = n
	})

	a1, err := ctrl.BeginAdmission()
	if err != nil {
		t.Fatal(err)
	}
	ctrl.ActivateBarrier("w-1")
	if draining != "w-1" || ctrl.Phase() != drain.PhaseDraining {
		t.Fatalf("draining hook/phase: %s %s", draining, ctrl.Phase())
	}
	if _, err := ctrl.BeginAdmission(); err == nil {
		t.Fatal("expected barrier rejection")
	}
	a1.Promote(drain.ClassRunning)
	a1.Promote(drain.ClassResponse)
	a1.Finish()
	if drained != "w-1" || force != 0 || !ctrl.LosslessComplete() {
		t.Fatalf("drained=%s force=%d snap=%+v", drained, force, ctrl.Snapshot())
	}
}

func TestForceCancelAndSIGTERMAreNotLossless(t *testing.T) {
	t.Parallel()
	ctrl := drain.New()
	a, err := ctrl.BeginAdmission()
	if err != nil {
		t.Fatal(err)
	}
	ctrl.ActivateBarrier("w-2")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctrl.ForceCancelOverBudget(cancel, 3)
	a.Finish()
	if ctrl.LosslessComplete() || ctrl.ForceCancelCount() != 3 {
		t.Fatalf("force cancel counted as lossless: %+v", ctrl.Snapshot())
	}
	if ctx.Err() == nil {
		t.Fatal("expected cancel invoked")
	}

	ctrl2 := drain.New()
	ctrl2.MarkExit(drain.ExitSIGTERM)
	ctrl2.ActivateBarrier("w-3")
	if ctrl2.LosslessComplete() || ctrl2.ExitClass() != drain.ExitSIGTERM {
		t.Fatalf("SIGTERM must not be lossless: %+v", ctrl2.Snapshot())
	}

	ctrl3 := drain.New()
	ctrl3.MarkExit(drain.ExitControlLost)
	if ctrl3.ExitClass() != drain.ExitControlLost || ctrl3.LosslessComplete() {
		t.Fatalf("control loss must not be lossless: %+v", ctrl3.Snapshot())
	}
}

func TestNewListenerInheritsBarrier(t *testing.T) {
	t.Parallel()
	ctrl := drain.New()
	first := ctrl.Listener("a")
	ctrl.ActivateBarrier("w-4")
	second := ctrl.Listener("b")
	if !first.Active() || !second.Active() {
		t.Fatal("new listener must inherit barrier")
	}
	handler := second.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestHTTP2KeepAliveNewStreamsHitBarrier(t *testing.T) {
	t.Parallel()
	ctrl := drain.New()
	var started sync.WaitGroup
	started.Add(1)
	release := make(chan struct{})
	handler := ctrl.Listener("data").Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/long" {
			started.Done()
			flusher, _ := w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("part1"))
			if flusher != nil {
				flusher.Flush()
			}
			<-release
			_, _ = w.Write([]byte("part2"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "short-ok")
	}))

	server := httptest.NewUnstartedServer(h2c.NewHandler(handler, &http2.Server{}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	client := server.Client()

	longDone := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+"/long", nil)
		if err != nil {
			longDone <- err
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			longDone <- err
			return
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		longDone <- err
	}()
	started.Wait()

	ctrl.ActivateBarrier("w-h2")
	shortReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+"/short", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(shortReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("new stream status = %d", resp.StatusCode)
	}
	close(release)
	if err := <-longDone; err != nil {
		t.Fatalf("long stream: %v", err)
	}
	if !ctrl.LosslessComplete() {
		t.Fatalf("expected lossless after long finish: %+v", ctrl.Snapshot())
	}
}

func TestUpgradeReplayRules(t *testing.T) {
	t.Parallel()
	if !drain.MayReplayForUpgrade(attempt.Evidence{SendEvidence: plugin.SendEvidence{
		State: plugin.SendStateNotSent, AllStepsNotSent: true,
	}}) {
		t.Fatal("not-sent must allow reassign")
	}
	if err := drain.DecideReassign(attempt.Evidence{SendEvidence: plugin.SendEvidence{
		State: plugin.SendStateSent, AllStepsNotSent: false,
	}}); !errors.Is(err, drain.ErrAlreadySent) {
		t.Fatalf("err = %v", err)
	}
	if err := drain.DecideReassign(attempt.Evidence{SendEvidence: plugin.SendEvidence{
		State: plugin.SendStateUnknown, AllStepsNotSent: false,
	}}); !errors.Is(err, drain.ErrUnknownSend) {
		t.Fatalf("err = %v", err)
	}

	sim := drain.NewIngressSimulator("dp-old", "dp-new")
	backend, err := sim.Allocate("r1", attempt.Evidence{SendEvidence: plugin.SendEvidence{
		State: plugin.SendStateNotSent, AllStepsNotSent: true,
	}})
	if err != nil || backend != "dp-old" {
		t.Fatalf("allocate before barrier: %s %v", backend, err)
	}
	sim.RaiseBarrier("dp-old", "dp-new")
	backend, err = sim.Allocate("r2", attempt.Evidence{SendEvidence: plugin.SendEvidence{
		State: plugin.SendStateNotSent, AllStepsNotSent: true,
	}})
	if err != nil || backend != "dp-new" {
		t.Fatalf("allocate after barrier: %s %v", backend, err)
	}
	sim.MarkSent("r3", "dp-old")
	if _, err := sim.Allocate("r3", attempt.Evidence{SendEvidence: plugin.SendEvidence{
		State: plugin.SendStateNotSent, AllStepsNotSent: true,
	}}); !errors.Is(err, drain.ErrAlreadySent) {
		t.Fatalf("sent replay err = %v", err)
	}
	failures, replays, cutoffs := sim.Stats()
	if failures != 0 || replays != 1 || cutoffs != 0 {
		t.Fatalf("stats failures=%d replays=%d cutoffs=%d", failures, replays, cutoffs)
	}
}
