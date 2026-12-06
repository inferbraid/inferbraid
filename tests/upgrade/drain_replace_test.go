package upgrade_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/deploy/upgrade"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/dataplane/drain"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestConcurrentLongShortStreamsDualDPWithBarrier(t *testing.T) {
	fx := startDualDP(t)
	ctx := context.Background()

	st, err := sqlite.Open(filepath.Join(t.TempDir(), "upgrade.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	svc := withdrawal.New(st)

	var drainCmds []withdrawal.DrainCommand
	svc.SetDispatcher(dispatcherFunc(func(cmd withdrawal.DrainCommand) error {
		drainCmds = append(drainCmds, cmd)
		fx.oldCtrl.ActivateBarrier(cmd.WithdrawalID)
		return nil
	}))

	_, err = svc.Create(ctx, withdrawal.CreateRequest{
		ID: "upgrade-w1", ReleaseGroup: "upgrade", InstanceID: "dp-old",
		AdmissionGeneration: "1", SessionGeneration: "sess-1",
		IngressCoverage: []string{"l7-a", "l7-b"}, CoverageVersion: "cov-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	bodies := make(chan string, 32)

	doGet := func(url string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		return fx.client.Do(req)
	}

	// Concurrent long stream on old DP before barrier.
	wg.Go(func() {
		resp, err := doGet(fx.oldURL + "/long")
		if err != nil {
			errCh <- err
			return
		}
		defer resp.Body.Close()
		payload, err := io.ReadAll(resp.Body)
		if err != nil {
			errCh <- err
			return
		}
		if resp.StatusCode != http.StatusOK {
			errCh <- statusError{code: resp.StatusCode, body: string(payload)}
			return
		}
		bodies <- string(payload)
	})

	// Concurrent short streams before barrier.
	for range 4 {
		wg.Go(func() {
			resp, err := doGet(fx.oldURL + "/short")
			if err != nil {
				errCh <- err
				return
			}
			defer resp.Body.Close()
			payload, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK {
				errCh <- statusError{code: resp.StatusCode, body: string(payload)}
				return
			}
			bodies <- string(payload)
		})
	}

	time.Sleep(30 * time.Millisecond) // let long stream start

	// Replacement DP is capacity-ready; raise L7 barrier then handoff.
	fx.ingress.RaiseBarrier("dp-old", "dp-new")
	op, err := svc.ConfirmIngress(ctx, "upgrade-w1", withdrawal.IngressConfirmation{
		Evidence: withdrawal.EvidenceHandoff, CoverageVersion: "cov-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(drainCmds) != 1 || op.State != withdrawal.StateDrainIssued {
		t.Fatalf("handoff drain: cmds=%+v op=%+v", drainCmds, op)
	}

	// New requests go to replacement; barrier rejects new streams on old DP.
	for i := range 6 {
		wg.Go(func() {
			backend, err := fx.ingress.Allocate(
				fmt.Sprintf("post-%d", i),
				attempt.Evidence{SendEvidence: plugin.SendEvidence{
					State: plugin.SendStateNotSent, AllStepsNotSent: true,
				}},
			)
			if err != nil {
				errCh <- err
				return
			}
			url := fx.newURL + "/short"
			if backend != "dp-new" {
				errCh <- statusError{code: 500, body: "expected dp-new got " + backend}
				return
			}
			resp, err := doGet(url)
			if err != nil {
				errCh <- err
				return
			}
			defer resp.Body.Close()
			payload, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK || string(payload) != "new-short" {
				errCh <- statusError{code: resp.StatusCode, body: string(payload)}
				return
			}
			bodies <- string(payload)
		})
	}

	resp, err := doGet(fx.oldURL + "/short-after-barrier")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("old DP after barrier status = %d", resp.StatusCode)
	}

	waitGroup(t, &wg, 5*time.Second)
	close(errCh)
	for err := range errCh {
		t.Fatalf("stream error: %v", err)
	}

	// Unknown send state must not replay; sent must stick without re-execution.
	fx.ingress.MarkUnknown("unknown-1")
	if _, err := fx.ingress.Allocate("unknown-1", attempt.Evidence{SendEvidence: plugin.SendEvidence{
		State: plugin.SendStateUnknown,
	}}); !errors.Is(err, drain.ErrUnknownSend) {
		t.Fatalf("unknown replay err = %v", err)
	}
	fx.ingress.MarkSent("sent-1", "dp-old")
	if _, err := fx.ingress.Allocate("sent-1", attempt.Evidence{SendEvidence: plugin.SendEvidence{
		State: plugin.SendStateNotSent, AllStepsNotSent: true,
	}}); !errors.Is(err, drain.ErrAlreadySent) {
		t.Fatalf("sent replay err = %v", err)
	}

	failures, replays, cutoffs := fx.ingress.Stats()
	if failures != 1 || cutoffs != 0 {
		t.Fatalf("ingress stats failures=%d replays=%d cutoffs=%d", failures, replays, cutoffs)
	}
	if replays != 1 {
		t.Fatalf("expected one blocked replay attempt, got %d", replays)
	}

	if err := fx.oldCtrl.WaitInFlight(context.Background(), 5*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	snap := fx.oldCtrl.Snapshot()
	if !snap.Lossless || snap.Phase != drain.PhaseDrained {
		t.Fatalf("expected lossless drained old DP: %+v", snap)
	}
	op, err = svc.RecordDrainReport(ctx, withdrawal.DrainReport{
		WithdrawalID: "upgrade-w1", InstanceID: "dp-old",
		Draining: true, InstanceDrained: true,
	})
	if err != nil || !op.LosslessComplete {
		t.Fatalf("withdrawal lossless: %+v err=%v", op, err)
	}
}

func TestForceCancelCountedSeparately(t *testing.T) {
	ctrl := drain.New()
	admission, err := ctrl.BeginAdmission()
	if err != nil {
		t.Fatal(err)
	}
	ctrl.ActivateBarrier("w-force")
	ctx, cancel := context.WithCancel(context.Background())
	ctrl.ForceCancelOverBudget(cancel, 4)
	admission.Finish()
	snap := ctrl.Snapshot()
	if snap.Lossless || snap.ForceCancelCount != 4 || snap.ExitClass != drain.ExitForceCancel {
		t.Fatalf("force cancel snap = %+v", snap)
	}
	if ctx.Err() == nil {
		t.Fatal("expected cancel")
	}

	st, err := sqlite.Open(filepath.Join(t.TempDir(), "force.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	svc := withdrawal.New(st)
	_, err = svc.Create(context.Background(), withdrawal.CreateRequest{
		ID: "w-force", ReleaseGroup: "g", InstanceID: "dp",
		AdmissionGeneration: "1", IngressCoverage: []string{"l7"}, CoverageVersion: "c",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ConfirmIngress(context.Background(), "w-force", withdrawal.IngressConfirmation{
		Evidence: withdrawal.EvidenceHandoff, CoverageVersion: "c",
	}); err != nil {
		t.Fatal(err)
	}
	op, err := svc.RecordDrainReport(context.Background(), withdrawal.DrainReport{
		WithdrawalID: "w-force", Draining: true, InstanceDrained: true, ForceCancelCount: 4,
	})
	if err != nil || op.LosslessComplete || op.ForceCancelCount != 4 {
		t.Fatalf("op=%+v err=%v", op, err)
	}
}

func TestControlDisconnectAndSIGTERMAreNotLosslessProof(t *testing.T) {
	ctrl := drain.New()
	ctrl.MarkExit(drain.ExitControlLost)
	if ctrl.LosslessComplete() || ctrl.ExitClass() != drain.ExitControlLost {
		t.Fatalf("control disconnect treated as lossless: %+v", ctrl.Snapshot())
	}

	ctrl2 := drain.New()
	ctrl2.MarkExit(drain.ExitSIGTERM)
	ctrl2.ActivateBarrier("w-sig")
	if ctrl2.LosslessComplete() || ctrl2.ExitClass() != drain.ExitSIGTERM {
		t.Fatalf("SIGTERM treated as lossless: %+v", ctrl2.Snapshot())
	}

	st, err := sqlite.Open(filepath.Join(t.TempDir(), "iso.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	svc := withdrawal.New(st)
	_, err = svc.Create(context.Background(), withdrawal.CreateRequest{
		ID: "w-iso", ReleaseGroup: "g", InstanceID: "dp",
		AdmissionGeneration: "2", IngressCoverage: []string{"l7"}, CoverageVersion: "c",
	})
	if err != nil {
		t.Fatal(err)
	}
	op, err := svc.ConfirmIngress(context.Background(), "w-iso", withdrawal.IngressConfirmation{
		Evidence: withdrawal.EvidenceIsolated, CoverageVersion: "c",
	})
	if err != nil {
		t.Fatal(err)
	}
	if op.LosslessComplete || !op.ClearsUnknownBlock {
		t.Fatalf("isolated must clear Unknown only: %+v", op)
	}

	plan := upgrade.DefaultRollingPlan("rev-compat", 3, "7")
	if err := plan.Validate(3, "7"); err != nil {
		t.Fatal(err)
	}
}

func TestIncompleteIngressCoveragePausesReplace(t *testing.T) {
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "pause.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	svc := withdrawal.New(st)
	_, err = svc.Create(context.Background(), withdrawal.CreateRequest{
		ID: "w-pause", ReleaseGroup: "g", InstanceID: "dp",
		AdmissionGeneration: "3", IngressCoverage: []string{"l7-a"}, CoverageVersion: "c",
	})
	if err != nil {
		t.Fatal(err)
	}
	op, err := svc.ConfirmIngress(context.Background(), "w-pause", withdrawal.IngressConfirmation{
		Evidence: withdrawal.EvidenceHandoff, CoverageVersion: "c", IncompleteCoverage: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.MayReplace(op); err == nil {
		t.Fatal("expected pause")
	}
}

type statusError struct {
	code int
	body string
}

func (e statusError) Error() string {
	return http.StatusText(e.code) + ": " + e.body
}

// DispatcherFunc adapts a function to withdrawal.Dispatcher.
type dispatcherFunc func(withdrawal.DrainCommand) error

func (f dispatcherFunc) IssueDrain(cmd withdrawal.DrainCommand) error { return f(cmd) }
